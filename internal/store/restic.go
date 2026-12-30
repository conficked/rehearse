package store

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/conficked/rehearse/internal/runner"
)

// ResticStore delegates snapshot storage to the restic CLI.
type ResticStore struct {
	Repo         string
	PasswordEnv  string
	PasswordFile string
	Binary       string
	Runner       runner.Runner
}

// NewResticStore creates a ResticStore backed by the restic binary.
func NewResticStore(repo, passwordEnv, passwordFile string, r runner.Runner) *ResticStore {
	if r == nil {
		r = runner.ExecRunner{}
	}
	return &ResticStore{
		Repo:         repo,
		PasswordEnv:  passwordEnv,
		PasswordFile: passwordFile,
		Binary:       "restic",
		Runner:       r,
	}
}

func (s *ResticStore) env() []string {
	env := []string{"RESTIC_REPOSITORY=" + s.Repo}
	if s.PasswordFile != "" {
		env = append(env, "RESTIC_PASSWORD_FILE="+s.PasswordFile)
	} else if s.PasswordEnv != "" {
		if val := os.Getenv(s.PasswordEnv); val != "" {
			env = append(env, "RESTIC_PASSWORD="+val)
		}
	}
	return env
}

func (s *ResticStore) Init(ctx context.Context) error {
	// Check if repo already exists with "snapshots --latest 1"
	_, err := s.Runner.Run(ctx, runner.CommandSpec{
		Name: s.Binary,
		Args: []string{"snapshots", "--json"},
		Env:  s.env(),
	})
	if err == nil {
		return nil
	}
	res, err := s.Runner.Run(ctx, runner.CommandSpec{
		Name: s.Binary,
		Args: []string{"init"},
		Env:  s.env(),
	})
	if err != nil {
		return fmt.Errorf("restic init failed: %w: %s", err, strings.TrimSpace(res.Stderr))
	}
	return nil
}

func (s *ResticStore) Save(ctx context.Context, stackName, srcDir string, tags []string) (Snapshot, error) {
	args := []string{"backup", "--json", "--tag", "rehearse", "--tag", "stack:" + stackName}
	for _, t := range tags {
		args = append(args, "--tag", t)
	}
	args = append(args, ".")

	res, err := s.Runner.Run(ctx, runner.CommandSpec{
		Name: s.Binary,
		Args: args,
		Dir:  srcDir,
		Env:  s.env(),
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("restic backup failed: %w: %s", err, strings.TrimSpace(res.Stderr))
	}

	snapID := parseResticBackupSummary(res.Stdout)
	if snapID == "" {
		return Snapshot{}, fmt.Errorf("restic backup succeeded but no snapshot_id found in output")
	}

	return Snapshot{
		ID:        snapID,
		StackName: stackName,
		CreatedAt: time.Now().UTC(),
		Tags:      append([]string{"rehearse", "stack:" + stackName}, tags...),
	}, nil
}

func (s *ResticStore) Restore(ctx context.Context, snapshotID, destDir string) error {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	res, err := s.Runner.Run(ctx, runner.CommandSpec{
		Name: s.Binary,
		Args: []string{"restore", snapshotID, "--target", absDest},
		Env:  s.env(),
	})
	if err != nil {
		return fmt.Errorf("restic restore %s failed: %w: %s", snapshotID, err, strings.TrimSpace(res.Stderr))
	}
	return nil
}

type resticSnapshotJSON struct {
	ShortID string    `json:"short_id"`
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Tags    []string  `json:"tags"`
}

func (s *ResticStore) List(ctx context.Context, stackName string) ([]Snapshot, error) {
	args := []string{"snapshots", "--json", "--tag", "rehearse"}
	if stackName != "" {
		args = append(args, "--tag", "stack:"+stackName)
	}
	res, err := s.Runner.Run(ctx, runner.CommandSpec{
		Name: s.Binary,
		Args: args,
		Env:  s.env(),
	})
	if err != nil {
		return nil, fmt.Errorf("restic snapshots failed: %w: %s", err, strings.TrimSpace(res.Stderr))
	}

	var raw []resticSnapshotJSON
	if strings.TrimSpace(res.Stdout) != "" {
		if err := json.Unmarshal([]byte(res.Stdout), &raw); err != nil {
			return nil, fmt.Errorf("parse restic snapshots json: %w", err)
		}
	}

	snaps := make([]Snapshot, 0, len(raw))
	for _, r := range raw {
		id := r.ShortID
		if id == "" {
			id = r.ID
		}
		sn := stackName
		if sn == "" {
			for _, t := range r.Tags {
				if strings.HasPrefix(t, "stack:") {
					sn = strings.TrimPrefix(t, "stack:")
					break
				}
			}
		}
		snaps = append(snaps, Snapshot{
			ID:        id,
			StackName: sn,
			CreatedAt: r.Time.UTC(),
			Tags:      r.Tags,
		})
	}

	sort.Slice(snaps, func(i, j int) bool {
		return snaps[i].CreatedAt.After(snaps[j].CreatedAt)
	})
	return snaps, nil
}

func (s *ResticStore) Latest(ctx context.Context, stackName string) (Snapshot, error) {
	snaps, err := s.List(ctx, stackName)
	if err != nil {
		return Snapshot{}, err
	}
	if len(snaps) == 0 {
		return Snapshot{}, fmt.Errorf("%w for stack %q", ErrNoSnapshots, stackName)
	}
	return snaps[0], nil
}

func parseResticBackupSummary(stdout string) string {
	scanner := bufio.NewScanner(strings.NewReader(stdout))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg struct {
			MessageType string `json:"message_type"`
			SnapshotID  string `json:"snapshot_id"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err == nil {
			if msg.MessageType == "summary" && msg.SnapshotID != "" {
				return msg.SnapshotID
			}
		}
	}
	return ""
}
