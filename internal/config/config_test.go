package config

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rehearse.yaml")

	cfg := DefaultConfig("/srv/stacks")
	cfg.Stacks["notes"] = StackConfig{
		Path:          "notes",
		VerifyTimeout: "45s",
		SkipServices:  []string{"metrics"},
	}

	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.RootDir != "/srv/stacks" {
		t.Fatalf("RootDir = %q, want /srv/stacks", loaded.RootDir)
	}
	if got := loaded.ParseVerifyTimeout("notes"); got != 45*time.Second {
		t.Fatalf("ParseVerifyTimeout(notes) = %v, want 45s", got)
	}
	if got := loaded.ParseVerifyTimeout("other"); got != 90*time.Second {
		t.Fatalf("ParseVerifyTimeout(other) = %v, want 90s", got)
	}
	if got := loaded.ParseProbeInterval(); got != 2*time.Second {
		t.Fatalf("ParseProbeInterval() = %v, want 2s", got)
	}
}
