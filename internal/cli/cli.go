package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/conficked/rehearse/internal/config"
	"github.com/conficked/rehearse/internal/discover"
	"github.com/conficked/rehearse/internal/engine"
	"github.com/conficked/rehearse/internal/runner"
	"github.com/conficked/rehearse/internal/store"
)

// Build metadata injected via -ldflags.
var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

// App holds injectable I/O and runner for CLI execution and testing.
type App struct {
	Stdout io.Writer
	Stderr io.Writer
	Runner runner.Runner
}

// NewApp creates a CLI App wired to stdout/stderr and the default ExecRunner.
func NewApp() *App {
	return &App{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Runner: runner.ExecRunner{},
	}
}

// Run dispatches CLI arguments and returns a process exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		a.printUsage()
		return 0
	}

	switch args[0] {
	case "-h", "--help", "help":
		a.printUsage()
		return 0
	case "version", "--version":
		fmt.Fprintf(a.Stdout, "rehearse %s (commit %s, built %s)\n", Version, Commit, BuildDate)
		return 0
	case "init":
		return a.cmdInit(args[1:])
	case "discover":
		return a.cmdDiscover(args[1:])
	case "backup":
		return a.cmdBackup(ctx, args[1:])
	case "verify":
		return a.cmdVerify(ctx, args[1:])
	case "upgrade":
		return a.cmdUpgrade(ctx, args[1:])
	case "status":
		return a.cmdStatus(args[1:])
	default:
		fmt.Fprintf(a.Stderr, "unknown command %q\n\n", args[0])
		a.printUsage()
		return 2
	}
}

func (a *App) printUsage() {
	lines := []string{
		"rehearse - verified backups and safe upgrade rehearsals for Docker Compose stacks",
		"",
		"Usage:",
		"  rehearse <command> [flags]",
		"",
		"Commands:",
		"  init [dir]          Scan Compose stacks and write a starter rehearse.yaml",
		"  discover [dir]      List Compose stacks, services, volumes, and detected adapters",
		"  backup [stack]      Take consistent, checksummed backups (or --all)",
		"  verify [stack]      Restore into an isolated network namespace and prove it boots",
		"  upgrade <stack>     Rehearse image tag upgrade against restored copy (add --apply to promote)",
		"  status              Show last backup, last verified restore, and upgrade rehearsal status",
		"  version             Print build version information",
		"",
		"Run \"rehearse <command> --help\" for command-specific flags.",
	}
	fmt.Fprintln(a.Stdout, strings.Join(lines, "\n"))
}

func (a *App) cmdInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	outPath := fs.String("config", "rehearse.yaml", "path to write rehearse.yaml")
	storeType := fs.String("store", "local", "snapshot store backend (local or restic)")
	resticRepo := fs.String("repo", "", "restic repository URL (when --store restic)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}

	stacks, err := discover.Discover(dir)
	if err != nil {
		fmt.Fprintf(a.Stderr, "discover failed: %v\n", err)
		return 1
	}

	cfg := config.DefaultConfig(dir)
	cfg.Store.Type = *storeType
	if *storeType == "restic" {
		cfg.Store.LocalDir = ""
		cfg.Store.Repo = *resticRepo
		cfg.Store.PasswordEnv = "RESTIC_PASSWORD"
	}
	for _, s := range stacks {
		relPath, err := filepath.Rel(dir, s.Dir)
		if err != nil {
			relPath = s.Dir
		}
		cfg.Stacks[s.Name] = config.StackConfig{
			Path:        relPath,
			ComposeFile: filepath.Base(s.ComposeFile),
		}
	}

	if err := config.Save(*outPath, cfg); err != nil {
		fmt.Fprintf(a.Stderr, "write config failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(a.Stdout, "Wrote %s with %d discovered stack(s).\n", *outPath, len(stacks))
	return 0
}

func (a *App) cmdDiscover(args []string) int {
	fs := flag.NewFlagSet("discover", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	dir := "."
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}

	stacks, err := discover.Discover(dir)
	if err != nil {
		fmt.Fprintf(a.Stderr, "discover failed: %v\n", err)
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(stacks)
		return 0
	}

	if len(stacks) == 0 {
		fmt.Fprintf(a.Stdout, "No Docker Compose stacks found under %s.\n", dir)
		return 0
	}

	tw := tabwriter.NewWriter(a.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "STACK\tSERVICES\tADAPTERS\tCOMPOSE FILE")
	for _, s := range stacks {
		var adapters []string
		for _, svc := range s.Services {
			for _, h := range svc.Adapters {
				adapters = append(adapters, fmt.Sprintf("%s:%s", svc.Name, h.Type))
			}
		}
		adapterStr := "-"
		if len(adapters) > 0 {
			adapterStr = strings.Join(adapters, ",")
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", s.Name, len(s.Services), adapterStr, s.ComposeFile)
	}
	_ = tw.Flush()
	return 0
}

func (a *App) cmdBackup(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	cfgPath := fs.String("config", "rehearse.yaml", "path to rehearse.yaml")
	all := fs.Bool("all", false, "back up all discovered stacks")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	_, eng, stacks, err := a.loadEngine(*cfgPath)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%v\n", err)
		return 1
	}

	targets, err := selectStacks(stacks, fs.Args(), *all)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%v\n", err)
		return 2
	}

	var results []*engine.BackupResult
	for _, s := range targets {
		res, err := eng.Backup(ctx, s)
		if err != nil {
			fmt.Fprintf(a.Stderr, "backup %s failed: %v\n", s.Name, err)
			return 1
		}
		results = append(results, res)
		if !*asJSON {
			fmt.Fprintf(a.Stdout, "Backed up %s -> snapshot %s (%d files, %d adapter artifacts)\n",
				s.Name, res.Snapshot.ID, len(res.Manifest.Files), len(res.Manifest.Adapters))
		}
	}
	if *asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
	}
	return 0
}

func (a *App) cmdVerify(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	cfgPath := fs.String("config", "rehearse.yaml", "path to rehearse.yaml")
	snapshotID := fs.String("snapshot", "latest", "snapshot ID to restore and verify")
	all := fs.Bool("all", false, "verify all discovered stacks")
	keepOnFail := fs.Bool("keep-on-fail", false, "preserve temp workspace on failure for debugging")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	_, eng, stacks, err := a.loadEngine(*cfgPath)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%v\n", err)
		return 1
	}

	targets, err := selectStacks(stacks, fs.Args(), *all)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%v\n", err)
		return 2
	}

	var results []*engine.VerifyResult
	exitCode := 0
	for _, s := range targets {
		res, err := eng.Verify(ctx, s, engine.VerifyOptions{
			SnapshotID: *snapshotID,
			KeepOnFail: *keepOnFail,
		})
		if res != nil {
			results = append(results, res)
		}
		if !*asJSON {
			if err != nil {
				fmt.Fprintf(a.Stderr, "FAIL %s (snapshot %s): %v\n", s.Name, *snapshotID, err)
				if res != nil && res.Logs != "" {
					fmt.Fprintf(a.Stderr, "--- container logs ---\n%s\n", res.Logs)
				}
			} else {
				fmt.Fprintf(a.Stdout, "PASS %s (snapshot %s, %d probes passed in %s)\n",
					s.Name, res.SnapshotID, len(res.Probes), res.Duration.Round(1e6))
			}
		}
		if err != nil {
			exitCode = 1
		}
	}
	if *asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
	}
	return exitCode
}

type imageFlags map[string]string

func (f imageFlags) String() string { return "" }
func (f imageFlags) Set(v string) error {
	svc, img, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(svc) == "" || strings.TrimSpace(img) == "" {
		return fmt.Errorf("expected service=image:tag, got %q", v)
	}
	f[strings.TrimSpace(svc)] = strings.TrimSpace(img)
	return nil
}

func (a *App) cmdUpgrade(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	cfgPath := fs.String("config", "rehearse.yaml", "path to rehearse.yaml")
	snapshotID := fs.String("snapshot", "latest", "snapshot ID to rehearse against")
	apply := fs.Bool("apply", false, "apply upgrade to live stack ONLY if isolated rehearsal passes")
	keepOnFail := fs.Bool("keep-on-fail", false, "preserve temp workspace on failure")
	asJSON := fs.Bool("json", false, "output JSON")
	imgs := imageFlags{}
	fs.Var(imgs, "image", "candidate image override in service=image:tag form (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 || len(imgs) == 0 {
		fmt.Fprintln(a.Stderr, "usage: rehearse upgrade <stack> --image service=image:tag [--apply]")
		return 2
	}

	_, eng, stacks, err := a.loadEngine(*cfgPath)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%v\n", err)
		return 1
	}

	targets, err := selectStacks(stacks, []string{fs.Arg(0)}, false)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%v\n", err)
		return 2
	}

	res, err := eng.Upgrade(ctx, targets[0], engine.UpgradeOptions{
		SnapshotID:     *snapshotID,
		ImageOverrides: imgs,
		Apply:          *apply,
		KeepOnFail:     *keepOnFail,
	})
	if *asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
	} else {
		if err != nil {
			fmt.Fprintf(a.Stderr, "UPGRADE REHEARSAL FAILED for %s: %v\n", targets[0].Name, err)
			if res != nil && res.Rehearsal.Logs != "" {
				fmt.Fprintf(a.Stderr, "--- container logs ---\n%s\n", res.Rehearsal.Logs)
			}
		} else if res.Applied {
			fmt.Fprintf(a.Stdout, "UPGRADE PASSED AND APPLIED for %s\n", targets[0].Name)
		} else {
			fmt.Fprintf(a.Stdout, "UPGRADE REHEARSAL PASSED for %s (dry run; re-run with --apply to promote)\n", targets[0].Name)
		}
	}
	if err != nil {
		return 1
	}
	return 0
}

func (a *App) cmdStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	cfgPath := fs.String("config", "rehearse.yaml", "path to rehearse.yaml")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	_, eng, stacks, err := a.loadEngine(*cfgPath)
	if err != nil {
		fmt.Fprintf(a.Stderr, "%v\n", err)
		return 1
	}

	rows, err := eng.Status(stacks)
	if err != nil {
		fmt.Fprintf(a.Stderr, "load status failed: %v\n", err)
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(a.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rows)
		return 0
	}

	tw := tabwriter.NewWriter(a.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "STACK\tLAST BACKUP\tLAST VERIFIED\tVERIFY\tUPGRADE")
	for _, r := range rows {
		backupStr := "never"
		if r.LastBackupAt != nil {
			backupStr = r.LastBackupAt.Format("2006-01-02 15:04Z")
		}
		verifiedStr := "never"
		verifyStatus := "-"
		if r.LastVerifiedAt != nil {
			verifiedStr = r.LastVerifiedAt.Format("2006-01-02 15:04Z")
			if r.LastVerifyPassed {
				verifyStatus = "PASS"
			} else {
				verifyStatus = "FAIL"
			}
		}
		upgradeStatus := "-"
		if r.LastUpgradeAt != nil {
			if r.LastUpgradePassed {
				upgradeStatus = "PASS"
			} else {
				upgradeStatus = "FAIL"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.StackName, backupStr, verifiedStr, verifyStatus, upgradeStatus)
	}
	_ = tw.Flush()
	return 0
}

func (a *App) loadEngine(cfgPath string) (*config.Config, *engine.Engine, []discover.Stack, error) {
	var cfg *config.Config
	var err error
	if _, statErr := os.Stat(cfgPath); statErr == nil {
		cfg, err = config.Load(cfgPath)
		if err != nil {
			return nil, nil, nil, err
		}
	} else {
		cfg = config.DefaultConfig(".")
	}

	var st store.Store
	switch cfg.Store.Type {
	case "restic":
		st = store.NewResticStore(cfg.Store.Repo, cfg.Store.PasswordEnv, cfg.Store.PasswordFile, a.Runner)
	default:
		st = store.NewLocalStore(cfg.Store.LocalDir)
	}

	stacks, err := discover.Discover(cfg.RootDir)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("discover stacks in %s: %w", cfg.RootDir, err)
	}

	return cfg, engine.New(cfg, st, a.Runner, Version), stacks, nil
}

func selectStacks(stacks []discover.Stack, names []string, all bool) ([]discover.Stack, error) {
	if all {
		if len(stacks) == 0 {
			return nil, fmt.Errorf("no stacks discovered")
		}
		return stacks, nil
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("specify a stack name or pass --all")
	}
	byName := map[string]discover.Stack{}
	for _, s := range stacks {
		byName[s.Name] = s
	}
	var out []discover.Stack
	for _, n := range names {
		s, ok := byName[n]
		if !ok {
			return nil, fmt.Errorf("stack %q not found", n)
		}
		out = append(out, s)
	}
	return out, nil
}
