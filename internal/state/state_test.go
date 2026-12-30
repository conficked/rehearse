package state

import (
	"path/filepath"
	"testing"
	"time"
)

func TestStateLoadSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".rehearse", "state.json")
	f, err := Load(path)
	if err != nil {
		t.Fatalf("Load missing: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	f.Stacks["notes"] = StackState{
		StackName:        "notes",
		LastBackupAt:     &now,
		LastSnapshotID:   "snap-1",
		LastVerifiedAt:   &now,
		LastVerifyPassed: true,
	}
	if err := Save(path, f); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load saved: %v", err)
	}
	if !loaded.Stacks["notes"].LastVerifyPassed || loaded.Stacks["notes"].LastSnapshotID != "snap-1" {
		t.Fatalf("unexpected loaded state: %+v", loaded.Stacks["notes"])
	}
}
