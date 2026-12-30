package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// LocalStore stores snapshots as directories on the local filesystem.
// Ideal for local development, tests, and single-machine setups without Restic.
type LocalStore struct {
	RootDir string
}

// NewLocalStore creates a LocalStore rooted at dir.
func NewLocalStore(dir string) *LocalStore {
	return &LocalStore{RootDir: dir}
}

func (s *LocalStore) Init(_ context.Context) error {
	return os.MkdirAll(filepath.Join(s.RootDir, "snapshots"), 0o755)
}

func (s *LocalStore) Save(ctx context.Context, stackName, srcDir string, tags []string) (Snapshot, error) {
	if err := s.Init(ctx); err != nil {
		return Snapshot{}, err
	}
	id := generateID()
	snapDir := filepath.Join(s.RootDir, "snapshots", id)
	dataDir := filepath.Join(snapDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return Snapshot{}, fmt.Errorf("create snapshot dir: %w", err)
	}

	size, err := copyDir(srcDir, dataDir)
	if err != nil {
		_ = os.RemoveAll(snapDir)
		return Snapshot{}, fmt.Errorf("copy bundle to local store: %w", err)
	}

	snap := Snapshot{
		ID:        id,
		StackName: stackName,
		CreatedAt: time.Now().UTC(),
		Tags:      append([]string{"rehearse", "stack:" + stackName}, tags...),
		SizeBytes: size,
	}
	metaBytes, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return Snapshot{}, err
	}
	if err := os.WriteFile(filepath.Join(snapDir, "snapshot.json"), metaBytes, 0o644); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

func (s *LocalStore) Restore(_ context.Context, snapshotID, destDir string) error {
	dataDir := filepath.Join(s.RootDir, "snapshots", snapshotID, "data")
	if _, err := os.Stat(dataDir); err != nil {
		return fmt.Errorf("snapshot %s not found: %w", snapshotID, err)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	_, err := copyDir(dataDir, destDir)
	return err
}

func (s *LocalStore) List(_ context.Context, stackName string) ([]Snapshot, error) {
	snapsDir := filepath.Join(s.RootDir, "snapshots")
	entries, err := os.ReadDir(snapsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var snaps []Snapshot
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		metaPath := filepath.Join(snapsDir, entry.Name(), "snapshot.json")
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			continue
		}
		var snap Snapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			continue
		}
		if stackName != "" && snap.StackName != stackName {
			continue
		}
		snaps = append(snaps, snap)
	}

	sort.Slice(snaps, func(i, j int) bool {
		return snaps[i].CreatedAt.After(snaps[j].CreatedAt)
	})
	return snaps, nil
}

func (s *LocalStore) Latest(ctx context.Context, stackName string) (Snapshot, error) {
	snaps, err := s.List(ctx, stackName)
	if err != nil {
		return Snapshot{}, err
	}
	if len(snaps) == 0 {
		return Snapshot{}, fmt.Errorf("%w for stack %q", ErrNoSnapshots, stackName)
	}
	return snaps[0], nil
}

func generateID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s", time.Now().UTC().Format("20060102T150405Z"), hex.EncodeToString(b))
}

func copyDir(src, dst string) (int64, error) {
	var total int64
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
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
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(linkTarget, target)
		}
		n, err := copyFile(path, target, info.Mode().Perm())
		if err != nil {
			return err
		}
		total += n
		return nil
	})
	return total, err
}

func copyFile(src, dst string, perm os.FileMode) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	return io.Copy(out, in)
}
