package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIHelpVersionInitDiscover(t *testing.T) {
	ctx := context.Background()
	var stdout, stderr bytes.Buffer
	app := &App{Stdout: &stdout, Stderr: &stderr}

	if code := app.Run(ctx, []string{"--help"}); code != 0 {
		t.Fatalf("--help exit = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "rehearse <command>") {
		t.Fatalf("unexpected help output: %s", stdout.String())
	}

	stdout.Reset()
	if code := app.Run(ctx, []string{"version"}); code != 0 {
		t.Fatalf("version exit = %d, want 0", code)
	}

	dir := t.TempDir()
	stackDir := filepath.Join(dir, "demo")
	if err := os.MkdirAll(stackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte("services:\n  web:\n    image: nginx:1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	if code := app.Run(ctx, []string{"discover", "--json", dir}); code != 0 {
		t.Fatalf("discover exit = %d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "\"name\": \"demo\"") {
		t.Fatalf("discover json missing demo stack: %s", stdout.String())
	}

	cfgPath := filepath.Join(dir, "rehearse.yaml")
	stdout.Reset()
	if code := app.Run(ctx, []string{"init", "--config", cfgPath, dir}); code != 0 {
		t.Fatalf("init exit = %d, stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("expected rehearse.yaml to exist: %v", err)
	}
}
