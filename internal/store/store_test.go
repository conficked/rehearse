package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/conficked/rehearse/internal/runner"
)

func TestLocalStoreSaveListRestore(t *testing.T) {
	ctx := context.Background()
	st := NewLocalStore(filepath.Join(t.TempDir(), "store"))

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "hello.txt"), []byte("world"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap, err := st.Save(ctx, "app", src, []string{"test"})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	latest, err := st.Latest(ctx, "app")
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if latest.ID != snap.ID {
		t.Fatalf("Latest.ID = %s, want %s", latest.ID, snap.ID)
	}

	dest := t.TempDir()
	if err := st.Restore(ctx, snap.ID, dest); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "world" {
		t.Fatalf("restored content = %q, want world", string(got))
	}
}

type fakeResticRunner struct {
	calls []runner.CommandSpec
}

func (f *fakeResticRunner) Run(_ context.Context, spec runner.CommandSpec) (runner.Result, error) {
	f.calls = append(f.calls, spec)
	if len(spec.Args) == 0 {
		return runner.Result{}, nil
	}
	switch spec.Args[0] {
	case "backup":
		return runner.Result{
			Stdout: "{\"message_type\":\"status\"}\n{\"message_type\":\"summary\",\"snapshot_id\":\"a1b2c3d4\"}\n",
		}, nil
	case "snapshots":
		return runner.Result{
			Stdout: "[{\"short_id\":\"a1b2c3d4\",\"time\":\"2026-12-30T12:00:00Z\",\"tags\":[\"rehearse\",\"stack:immich\"]}]",
		}, nil
	default:
		return runner.Result{}, nil
	}
}

func TestResticStoreWrapper(t *testing.T) {
	ctx := context.Background()
	fr := &fakeResticRunner{}
	rs := NewResticStore("s3:s3.amazonaws.com/bucket/repo", "RESTIC_PASSWORD", "", fr)

	if err := rs.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	snap, err := rs.Save(ctx, "immich", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if snap.ID != "a1b2c3d4" {
		t.Fatalf("snap.ID = %q, want a1b2c3d4", snap.ID)
	}
	latest, err := rs.Latest(ctx, "immich")
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if latest.ID != "a1b2c3d4" {
		t.Fatalf("latest.ID = %q, want a1b2c3d4", latest.ID)
	}
	if err := rs.Restore(ctx, "a1b2c3d4", t.TempDir()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	var sawRestore bool
	for _, c := range fr.calls {
		if strings.Join(c.Args[:2], " ") == "restore a1b2c3d4" {
			sawRestore = true
		}
	}
	if !sawRestore {
		t.Fatal("expected restic restore command to be invoked")
	}
}
