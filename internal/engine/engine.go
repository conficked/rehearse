package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/conficked/rehearse/internal/adapter"
	"github.com/conficked/rehearse/internal/config"
	"github.com/conficked/rehearse/internal/discover"
	"github.com/conficked/rehearse/internal/isolate"
	"github.com/conficked/rehearse/internal/manifest"
	"github.com/conficked/rehearse/internal/probe"
	"github.com/conficked/rehearse/internal/runner"
	"github.com/conficked/rehearse/internal/state"
	"github.com/conficked/rehearse/internal/store"
	"gopkg.in/yaml.v3"
)

// Engine coordinates backup, isolated restore verification, upgrade rehearsal, and status.
type Engine struct {
	Config  *config.Config
	Store   store.Store
	Runner  runner.Runner
	Version string
}

// New constructs an Engine from config.
func New(cfg *config.Config, st store.Store, r runner.Runner, version string) *Engine {
	if r == nil {
		r = runner.ExecRunner{}
	}
	if version == "" {
		version = "dev"
	}
	return &Engine{
		Config:  cfg,
		Store:   st,
		Runner:  r,
		Version: version,
	}
}

// BackupResult summarizes a completed stack backup.
type BackupResult struct {
	StackName string             `json:"stack_name"`
	Snapshot  store.Snapshot     `json:"snapshot"`
	Manifest  *manifest.Manifest `json:"manifest"`
}

// VerifyOptions controls isolated restore verification.
type VerifyOptions struct {
	SnapshotID     string
	KeepOnFail     bool
	ImageOverrides map[string]string
}

// VerifyResult summarizes an isolated verification or upgrade rehearsal.
type VerifyResult struct {
	StackName   string         `json:"stack_name"`
	SnapshotID  string         `json:"snapshot_id"`
	ProjectName string         `json:"project_name"`
	Passed      bool           `json:"passed"`
	Probes      []probe.Result `json:"probes"`
	Logs        string         `json:"logs,omitempty"`
	Duration    time.Duration  `json:"duration_ns"`
	KeptDir     string         `json:"kept_dir,omitempty"`
}

// UpgradeOptions controls an isolated image upgrade rehearsal.
type UpgradeOptions struct {
	SnapshotID     string
	ImageOverrides map[string]string
	Apply          bool
	KeepOnFail     bool
}

// UpgradeResult summarizes an upgrade rehearsal and optional live apply.
type UpgradeResult struct {
	Rehearsal VerifyResult `json:"rehearsal"`
	Applied   bool         `json:"applied"`
}

// StatusRow is one line of rehearse status.
type StatusRow struct {
	StackName         string     `json:"stack_name"`
	ComposeFile       string     `json:"compose_file"`
	LastBackupAt      *time.Time `json:"last_backup_at,omitempty"`
	LastSnapshotID    string     `json:"last_snapshot_id,omitempty"`
	LastVerifiedAt    *time.Time `json:"last_verified_at,omitempty"`
	LastVerifyPassed  bool       `json:"last_verify_passed"`
	DaysSinceVerified *int       `json:"days_since_verified,omitempty"`
	LastUpgradeAt     *time.Time `json:"last_upgrade_at,omitempty"`
	LastUpgradePassed bool       `json:"last_upgrade_passed"`
}

// Backup creates a consistent, checksummed backup bundle for stack and saves it to Store.
func (e *Engine) Backup(ctx context.Context, stack discover.Stack) (*BackupResult, error) {
	if err := e.Store.Init(ctx); err != nil {
		return nil, fmt.Errorf("init store: %w", err)
	}

	stagingDir, err := os.MkdirTemp("", "rehearse-backup-*")
	if err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	composeBytes, err := os.ReadFile(stack.ComposeFile)
	if err != nil {
		return nil, fmt.Errorf("read compose file: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "compose.yaml"), composeBytes, 0o644); err != nil {
		return nil, fmt.Errorf("stage compose file: %w", err)
	}

	if err := copyStackBinds(stack, filepath.Join(stagingDir, "binds")); err != nil {
		return nil, fmt.Errorf("copy bind mounts: %w", err)
	}

	adapterRecords, err := adapter.RunAll(ctx, e.Runner, stack, stagingDir)
	if err != nil {
		return nil, fmt.Errorf("run adapters: %w", err)
	}

	fsType := adapter.DetectFilesystem(ctx, e.Runner, stack.Dir)

	images := map[string]string{}
	for _, svc := range stack.Services {
		if svc.Image != "" {
			images[svc.Name] = svc.Image
		}
	}

	m, err := manifest.Build(stagingDir, manifest.BuildMetadata{
		ID:              shortID(),
		StackName:       stack.Name,
		ComposeFile:     filepath.Base(stack.ComposeFile),
		RehearseVersion: e.Version,
		Images:          images,
		Adapters:        adapterRecords,
		FilesystemSnap:  fsType,
	})
	if err != nil {
		return nil, fmt.Errorf("build manifest: %w", err)
	}
	if err := manifest.Write(stagingDir, m); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}

	snap, err := e.Store.Save(ctx, stack.Name, stagingDir, nil)
	if err != nil {
		return nil, fmt.Errorf("save snapshot: %w", err)
	}

	now := time.Now().UTC()
	if err := e.updateState(stack.Name, func(st *state.StackState) {
		st.LastBackupAt = &now
		st.LastSnapshotID = snap.ID
	}); err != nil {
		return nil, err
	}

	return &BackupResult{
		StackName: stack.Name,
		Snapshot:  snap,
		Manifest:  m,
	}, nil
}

// Verify restores a snapshot into an isolated temp workspace, verifies checksums
// and SQLite integrity, boots the stack in an isolated internal network namespace,
// runs all probes, and unconditionally tears down the isolated environment.
func (e *Engine) Verify(ctx context.Context, stack discover.Stack, opts VerifyOptions) (*VerifyResult, error) {
	return e.runRehearsal(ctx, stack, opts, true)
}

func (e *Engine) runRehearsal(ctx context.Context, stack discover.Stack, opts VerifyOptions, recordAsVerify bool) (*VerifyResult, error) {
	start := time.Now()

	snapID := opts.SnapshotID
	if snapID == "" || snapID == "latest" {
		snap, err := e.Store.Latest(ctx, stack.Name)
		if err != nil {
			return nil, fmt.Errorf("find latest snapshot for %s: %w", stack.Name, err)
		}
		snapID = snap.ID
	}

	tempDir, err := os.MkdirTemp("", "rehearse-verify-*")
	if err != nil {
		return nil, fmt.Errorf("create temp workspace: %w", err)
	}

	projectName := fmt.Sprintf("rehearse-verify-%s", shortID())
	isolatedComposePath := filepath.Join(tempDir, "compose.rehearse.yaml")
	booted := false
	result := &VerifyResult{
		StackName:   stack.Name,
		SnapshotID:  snapID,
		ProjectName: projectName,
	}

	defer func() {
		if booted {
			teardownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, _ = e.Runner.Run(teardownCtx, runner.CommandSpec{
				Name: "docker",
				Args: []string{"compose", "-p", projectName, "-f", isolatedComposePath, "down", "-v", "--remove-orphans"},
				Dir:  tempDir,
			})
		}
		if opts.KeepOnFail && !result.Passed {
			result.KeptDir = tempDir
		} else {
			_ = os.RemoveAll(tempDir)
		}
	}()

	if err := e.Store.Restore(ctx, snapID, tempDir); err != nil {
		return nil, fmt.Errorf("restore snapshot %s: %w", snapID, err)
	}

	chkStart := time.Now()
	m, err := manifest.Verify(tempDir)
	if err != nil {
		result.Probes = append(result.Probes, probe.Result{
			Name:     "manifest-checksums",
			Passed:   false,
			Detail:   err.Error(),
			Duration: time.Since(chkStart),
		})
		result.Duration = time.Since(start)
		if recordAsVerify {
			_ = e.recordVerifyState(stack.Name, false, err.Error())
		}
		return result, fmt.Errorf("manifest verification failed: %w", err)
	}
	result.Probes = append(result.Probes, probe.Result{
		Name:     "manifest-checksums",
		Passed:   true,
		Detail:   fmt.Sprintf("%d files verified", len(m.Files)),
		Duration: time.Since(chkStart),
	})

	for _, rec := range m.Adapters {
		if rec.Type != "sqlite" {
			continue
		}
		sStart := time.Now()
		dbPath := filepath.Join(tempDir, filepath.FromSlash(rec.ArtifactPath))
		if err := adapter.VerifySQLite(ctx, dbPath); err != nil {
			result.Probes = append(result.Probes, probe.Result{
				Name:     "sqlite-integrity:" + rec.ArtifactPath,
				Passed:   false,
				Detail:   err.Error(),
				Duration: time.Since(sStart),
			})
			result.Duration = time.Since(start)
			if recordAsVerify {
				_ = e.recordVerifyState(stack.Name, false, err.Error())
			}
			return result, err
		}
		result.Probes = append(result.Probes, probe.Result{
			Name:     "sqlite-integrity:" + rec.ArtifactPath,
			Passed:   true,
			Detail:   "PRAGMA integrity_check: ok",
			Duration: time.Since(sStart),
		})
	}

	composeBytes, err := os.ReadFile(filepath.Join(tempDir, "compose.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read restored compose.yaml: %w", err)
	}
	var skipServices []string
	var customProbes []config.ProbeConfig
	if sc, ok := e.Config.Stacks[stack.Name]; ok {
		skipServices = sc.SkipServices
		customProbes = sc.Probes
	}
	isolatedBytes, err := isolate.Generate(isolate.Options{
		ComposeBytes:    composeBytes,
		LiveStackDir:    stack.Dir,
		RestoredDataDir: tempDir,
		ProjectName:     projectName,
		ImageOverrides:  opts.ImageOverrides,
		SkipServices:    skipServices,
	})
	if err != nil {
		return nil, fmt.Errorf("generate isolated compose: %w", err)
	}
	if err := os.WriteFile(isolatedComposePath, isolatedBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write isolated compose: %w", err)
	}

	upRes, err := e.Runner.Run(ctx, runner.CommandSpec{
		Name: "docker",
		Args: []string{"compose", "-p", projectName, "-f", isolatedComposePath, "up", "-d"},
		Dir:  tempDir,
	})
	booted = true
	if err != nil {
		result.Logs = strings.TrimSpace(upRes.Stderr)
		result.Probes = append(result.Probes, probe.Result{
			Name:   "compose-up",
			Passed: false,
			Detail: fmt.Sprintf("docker compose up failed: %v", err),
		})
		result.Duration = time.Since(start)
		if recordAsVerify {
			_ = e.recordVerifyState(stack.Name, false, "compose up failed")
		}
		return result, fmt.Errorf("isolated compose up failed: %w: %s", err, result.Logs)
	}

	cProbe := probe.WaitForContainers(
		ctx,
		e.Runner,
		projectName,
		isolatedComposePath,
		e.Config.ParseVerifyTimeout(stack.Name),
		e.Config.ParseProbeInterval(),
	)
	result.Probes = append(result.Probes, cProbe)

	allPassed := cProbe.Passed
	if allPassed && len(customProbes) > 0 {
		for _, pr := range probe.RunCustom(ctx, e.Runner, projectName, isolatedComposePath, customProbes) {
			result.Probes = append(result.Probes, pr)
			if !pr.Passed {
				allPassed = false
			}
		}
	}

	if !allPassed {
		result.Logs = probe.FetchLogs(ctx, e.Runner, projectName, isolatedComposePath)
	}

	result.Passed = allPassed
	result.Duration = time.Since(start)

	if recordAsVerify {
		summary := "all probes passed"
		if !allPassed {
			summary = "one or more probes failed"
		}
		_ = e.recordVerifyState(stack.Name, allPassed, summary)
	}

	if !allPassed {
		return result, fmt.Errorf("verification failed for stack %s", stack.Name)
	}
	return result, nil
}

// Upgrade rehearses candidate image tag(s) against a restored copy of the stack
// in an isolated network namespace. Live services are NEVER touched unless
// opts.Apply is true AND the isolated rehearsal passes completely.
func (e *Engine) Upgrade(ctx context.Context, stack discover.Stack, opts UpgradeOptions) (*UpgradeResult, error) {
	if len(opts.ImageOverrides) == 0 {
		return nil, fmt.Errorf("at least one --image service=tag override is required")
	}

	rehearsal, err := e.runRehearsal(ctx, stack, VerifyOptions{
		SnapshotID:     opts.SnapshotID,
		KeepOnFail:     opts.KeepOnFail,
		ImageOverrides: opts.ImageOverrides,
	}, false)

	now := time.Now().UTC()
	passed := err == nil && rehearsal != nil && rehearsal.Passed
	detail := "rehearsal passed"
	if !passed {
		if err != nil {
			detail = err.Error()
		} else {
			detail = "rehearsal failed"
		}
	}
	_ = e.updateState(stack.Name, func(st *state.StackState) {
		st.LastUpgradeAt = &now
		st.LastUpgradePassed = passed
		st.LastUpgradeImages = opts.ImageOverrides
		st.LastUpgradeDetail = detail
	})

	out := &UpgradeResult{}
	if rehearsal != nil {
		out.Rehearsal = *rehearsal
	}

	if !passed {
		return out, fmt.Errorf("upgrade rehearsal failed; live stack was not modified: %w", err)
	}

	if !opts.Apply {
		return out, nil
	}

	if err := applyImagesToComposeFile(stack.ComposeFile, opts.ImageOverrides); err != nil {
		return out, fmt.Errorf("update live compose file: %w", err)
	}
	res, err := e.Runner.Run(ctx, runner.CommandSpec{
		Name: "docker",
		Args: []string{"compose", "-f", stack.ComposeFile, "up", "-d"},
		Dir:  stack.Dir,
	})
	if err != nil {
		return out, fmt.Errorf("apply live upgrade: %w: %s", err, strings.TrimSpace(res.Stderr))
	}
	out.Applied = true
	return out, nil
}

// Status returns verification and backup status rows for all discovered stacks.
func (e *Engine) Status(stacks []discover.Stack) ([]StatusRow, error) {
	sf, err := state.Load(e.Config.StateFile)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	rows := make([]StatusRow, 0, len(stacks))
	for _, s := range stacks {
		row := StatusRow{
			StackName:   s.Name,
			ComposeFile: s.ComposeFile,
		}
		if st, ok := sf.Stacks[s.Name]; ok {
			row.LastBackupAt = st.LastBackupAt
			row.LastSnapshotID = st.LastSnapshotID
			row.LastVerifiedAt = st.LastVerifiedAt
			row.LastVerifyPassed = st.LastVerifyPassed
			row.LastUpgradeAt = st.LastUpgradeAt
			row.LastUpgradePassed = st.LastUpgradePassed
			if st.LastVerifiedAt != nil && st.LastVerifyPassed {
				days := int(now.Sub(*st.LastVerifiedAt).Hours() / 24)
				row.DaysSinceVerified = &days
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (e *Engine) recordVerifyState(stackName string, passed bool, detail string) error {
	now := time.Now().UTC()
	return e.updateState(stackName, func(st *state.StackState) {
		st.LastVerifiedAt = &now
		st.LastVerifyPassed = passed
		st.LastVerifyDetail = detail
	})
}

func (e *Engine) updateState(stackName string, fn func(*state.StackState)) error {
	sf, err := state.Load(e.Config.StateFile)
	if err != nil {
		return err
	}
	st := sf.Stacks[stackName]
	st.StackName = stackName
	fn(&st)
	sf.Stacks[stackName] = st
	return state.Save(e.Config.StateFile, sf)
}

func applyImagesToComposeFile(composePath string, overrides map[string]string) error {
	raw, err := os.ReadFile(composePath)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	svcs, ok := doc["services"].(map[string]any)
	if !ok {
		return fmt.Errorf("compose file has no services")
	}
	for svcName, newImg := range overrides {
		svc, ok := svcs[svcName].(map[string]any)
		if !ok {
			return fmt.Errorf("service %q not found in %s", svcName, composePath)
		}
		svc["image"] = newImg
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(composePath, out, 0o644)
}

func copyStackBinds(stack discover.Stack, bindsDir string) error {
	seen := map[string]bool{}
	for _, svc := range stack.Services {
		for _, m := range svc.Mounts {
			if m.Type != "bind" || m.HostPath == "" {
				continue
			}
			if seen[m.HostPath] {
				continue
			}
			seen[m.HostPath] = true

			info, err := os.Stat(m.HostPath)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			rel, err := filepath.Rel(stack.Dir, m.HostPath)
			if err != nil || strings.HasPrefix(rel, "..") {
				rel = strings.TrimPrefix(filepath.Clean(m.HostPath), "/")
			}
			dst := filepath.Join(bindsDir, rel)
			if info.IsDir() {
				if err := copyTree(m.HostPath, dst); err != nil {
					return err
				}
			} else {
				if err := copySingleFile(m.HostPath, dst, info.Mode().Perm()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		lower := strings.ToLower(d.Name())
		if strings.HasSuffix(lower, "-wal") || strings.HasSuffix(lower, "-shm") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copySingleFile(path, target, info.Mode().Perm())
	})
}

func copySingleFile(src, dst string, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func shortID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
