package store

import (
	"context"
	"errors"
	"time"
)

// ErrNoSnapshots is returned when a stack has no stored snapshots.
var ErrNoSnapshots = errors.New("no snapshots found")

// Snapshot represents one stored backup snapshot.
type Snapshot struct {
	ID        string    `json:"id"`
	StackName string    `json:"stack_name"`
	CreatedAt time.Time `json:"created_at"`
	Tags      []string  `json:"tags,omitempty"`
	SizeBytes int64     `json:"size_bytes,omitempty"`
}

// Store persists and restores Rehearse backup bundles.
type Store interface {
	Init(ctx context.Context) error
	Save(ctx context.Context, stackName, srcDir string, tags []string) (Snapshot, error)
	Restore(ctx context.Context, snapshotID, destDir string) error
	List(ctx context.Context, stackName string) ([]Snapshot, error)
	Latest(ctx context.Context, stackName string) (Snapshot, error)
}
