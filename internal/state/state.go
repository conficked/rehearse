package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// StackState tracks the latest backup, restore verification, and upgrade rehearsal
// for a single Compose stack.
type StackState struct {
	StackName         string            `json:"stack_name"`
	LastBackupAt      *time.Time        `json:"last_backup_at,omitempty"`
	LastSnapshotID    string            `json:"last_snapshot_id,omitempty"`
	LastVerifiedAt    *time.Time        `json:"last_verified_at,omitempty"`
	LastVerifyPassed  bool              `json:"last_verify_passed"`
	LastVerifyDetail  string            `json:"last_verify_detail,omitempty"`
	LastUpgradeAt     *time.Time        `json:"last_upgrade_at,omitempty"`
	LastUpgradePassed bool              `json:"last_upgrade_passed"`
	LastUpgradeImages map[string]string `json:"last_upgrade_images,omitempty"`
	LastUpgradeDetail string            `json:"last_upgrade_detail,omitempty"`
}

// File holds the persisted state across all stacks.
type File struct {
	Version int                   `json:"version"`
	Stacks  map[string]StackState `json:"stacks"`
}

// Load reads state from path, returning an empty state if the file does not exist yet.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &File{Version: 1, Stacks: map[string]StackState{}}, nil
		}
		return nil, fmt.Errorf("read state %s: %w", path, err)
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if f.Stacks == nil {
		f.Stacks = map[string]StackState{}
	}
	if f.Version == 0 {
		f.Version = 1
	}
	return &f, nil
}

// Save writes f atomically to path using a temp file and rename.
func Save(path string, f *File) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write temp state: %w", err)
	}
	return os.Rename(tmp, path)
}
