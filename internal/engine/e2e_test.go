package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/conficked/rehearse/internal/config"
	"github.com/conficked/rehearse/internal/discover"
	"github.com/conficked/rehearse/internal/isolate"
	"github.com/conficked/rehearse/internal/runner"
	"github.com/conficked/rehearse/internal/store"
	_ "modernc.org/sqlite"
)

type recordingDockerRunner struct {
	mu               sync.Mutex
	liveStackDir     string
	failContainerPS  bool
	commands         []runner.CommandSpec
	isolatedComposes [][]byte
	teardownCount    int
	liveApplyCount   int
}

func (r *recordingDockerRunner) Run(_ context.Context, spec runner.CommandSpec) (runner.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commands = append(r.commands, spec)

	if spec.Name == "stat" {
		return runner.Result{Stdout: "ext4\n"}, nil
	}
	if spec.Name != "docker" {
		return runner.Result{}, nil
	}

	joined := strings.Join(spec.Args, " ")

	if strings.Contains(joined, "pg_dump") {
		return runner.Result{Stdout: "-- PostgreSQL dump\nCREATE TABLE demo(id int);\n"}, nil
	}

	if strings.Contains(joined, "up -d") {
		isIsolated := strings.Contains(joined, "rehearse-verify-")
		if isIsolated {
			for i := 0; i < len(spec.Args)-1; i++ {
				if spec.Args[i] == "-f" {
					data, err := os.ReadFile(spec.Args[i+1])
					if err != nil {
						return runner.Result{}, err
					}
					if err := isolate.Validate(data, r.liveStackDir, spec.Dir); err != nil {
						return runner.Result{Stderr: err.Error()}, err
					}
					r.isolatedComposes = append(r.isolatedComposes, data)
				}
			}
			return runner.Result{Stdout: "started"}, nil
		}
		r.liveApplyCount++
		return runner.Result{Stdout: "live applied"}, nil
	}

	if strings.Contains(joined, "ps --format json") {
		if r.failContainerPS {
			return runner.Result{
				Stdout: "{\"Service\":\"app\",\"State\":\"exited\",\"Health\":\"unhealthy\"}\n{\"Service\":\"db\",\"State\":\"running\",\"Health\":\"healthy\"}\n",
			}, nil
		}
		return runner.Result{
			Stdout: "{\"Service\":\"app\",\"State\":\"running\",\"Health\":\"healthy\"}\n{\"Service\":\"db\",\"State\":\"running\",\"Health\":\"healthy\"}\n",
		}, nil
	}

	if strings.Contains(joined, "logs --tail") {
		return runner.Result{Stdout: "app-1 | migration failed: column missing"}, nil
	}

	if strings.Contains(joined, "down -v --remove-orphans") {
		r.teardownCount++
		return runner.Result{Stdout: "removed"}, nil
	}

	return runner.Result{}, errors.New("unexpected docker command: " + joined)
}

func TestEndToEndBackupVerifyAndUpgradeGating(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	stackDir := filepath.Join(workspace, "notes")
	dataDir := filepath.Join(stackDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dataDir, "notes.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT); INSERT INTO notes(text) VALUES ('remember backups');"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	composePath := filepath.Join(stackDir, "compose.yaml")
	origCompose := `services:
  app:
    image: ghcr.io/example/notes:1.0.0
    container_name: live_notes_app
    ports:
      - "8080:8080"
    volumes:
      - ./data:/data
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: notes
      POSTGRES_DB: notes
    volumes:
      - pgdata:/var/lib/postgresql/data
volumes:
  pgdata:
`
	if err := os.WriteFile(composePath, []byte(origCompose), 0o644); err != nil {
		t.Fatal(err)
	}

	stacks, err := discover.Discover(workspace)
	if err != nil || len(stacks) != 1 {
		t.Fatalf("Discover: %v (len=%d)", err, len(stacks))
	}

	cfg := config.DefaultConfig(workspace)
	cfg.StateFile = filepath.Join(workspace, ".rehearse", "state.json")
	cfg.Store.LocalDir = filepath.Join(workspace, ".rehearse", "store")
	cfg.Defaults.VerifyTimeout = "5s"
	cfg.Defaults.ProbeInterval = "10ms"

	fakeDocker := &recordingDockerRunner{liveStackDir: stackDir}
	eng := New(cfg, store.NewLocalStore(cfg.Store.LocalDir), fakeDocker, "test")

	// 1. Backup
	bRes, err := eng.Backup(ctx, stacks[0])
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if len(bRes.Manifest.Adapters) != 2 {
		t.Fatalf("expected 2 adapter artifacts (sqlite + postgres), got %d", len(bRes.Manifest.Adapters))
	}

	// 2. Verify (passing)
	vRes, err := eng.Verify(ctx, stacks[0], VerifyOptions{SnapshotID: "latest"})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !vRes.Passed {
		t.Fatal("expected Verify to pass")
	}
	if fakeDocker.teardownCount != 1 {
		t.Fatalf("teardownCount = %d, want 1", fakeDocker.teardownCount)
	}

	// 3. Upgrade with --apply when rehearsal FAILS -> live stack must NOT be touched!
	fakeDocker.failContainerPS = true
	uFail, err := eng.Upgrade(ctx, stacks[0], UpgradeOptions{
		SnapshotID:     "latest",
		ImageOverrides: map[string]string{"app": "ghcr.io/example/notes:2.0.0-broken"},
		Apply:          true,
	})
	if err == nil {
		t.Fatal("expected failing upgrade rehearsal to return error")
	}
	if uFail.Applied {
		t.Fatal("failing upgrade rehearsal must NEVER set Applied=true")
	}
	if fakeDocker.liveApplyCount != 0 {
		t.Fatalf("liveApplyCount = %d, want 0 after failed rehearsal", fakeDocker.liveApplyCount)
	}
	if fakeDocker.teardownCount != 2 {
		t.Fatalf("teardownCount = %d, want 2 (teardown must run even on failure)", fakeDocker.teardownCount)
	}
	liveAfterFail, _ := os.ReadFile(composePath)
	if !strings.Contains(string(liveAfterFail), "notes:1.0.0") {
		t.Fatal("live compose file was modified despite failed upgrade rehearsal")
	}

	// 4. Upgrade with --apply when rehearsal PASSES -> live stack IS updated!
	fakeDocker.failContainerPS = false
	uPass, err := eng.Upgrade(ctx, stacks[0], UpgradeOptions{
		SnapshotID:     "latest",
		ImageOverrides: map[string]string{"app": "ghcr.io/example/notes:2.0.0"},
		Apply:          true,
	})
	if err != nil {
		t.Fatalf("passing Upgrade: %v", err)
	}
	if !uPass.Applied || fakeDocker.liveApplyCount != 1 {
		t.Fatalf("expected live apply once, got Applied=%v liveApplyCount=%d", uPass.Applied, fakeDocker.liveApplyCount)
	}
	liveAfterPass, _ := os.ReadFile(composePath)
	if !strings.Contains(string(liveAfterPass), "notes:2.0.0") {
		t.Fatal("live compose file was not updated to notes:2.0.0 after passing rehearsal")
	}

	// 5. Status reflects backup, verified restore, and upgrade rehearsal.
	rows, err := eng.Status(stacks)
	if err != nil || len(rows) != 1 {
		t.Fatalf("Status: %v", err)
	}
	if !rows[0].LastVerifyPassed || !rows[0].LastUpgradePassed || rows[0].LastBackupAt == nil {
		t.Fatalf("unexpected status row: %+v", rows[0])
	}
}
