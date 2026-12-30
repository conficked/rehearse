package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const Filename = "rehearse-manifest.json"
const CurrentSchemaVersion = 1

// AdapterRecord records an artifact produced by a backup adapter.
type AdapterRecord struct {
	Type         string `json:"type"`
	Service      string `json:"service"`
	ArtifactPath string `json:"artifact_path"`
	OriginalPath string `json:"original_path,omitempty"`
}

// FileEntry stores checksum metadata for one file in a backup bundle.
type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest describes a complete, checksummed Rehearse backup bundle.
type Manifest struct {
	SchemaVersion   int               `json:"schema_version"`
	ID              string            `json:"id"`
	StackName       string            `json:"stack_name"`
	ComposeFile     string            `json:"compose_file"`
	CreatedAt       time.Time         `json:"created_at"`
	RehearseVersion string            `json:"rehearse_version"`
	Images          map[string]string `json:"images,omitempty"`
	Adapters        []AdapterRecord   `json:"adapters,omitempty"`
	FilesystemSnap  string            `json:"filesystem_snapshot,omitempty"`
	Files           []FileEntry       `json:"files"`
}

// BuildMetadata supplies non-file metadata when building a manifest.
type BuildMetadata struct {
	ID              string
	StackName       string
	ComposeFile     string
	RehearseVersion string
	Images          map[string]string
	Adapters        []AdapterRecord
	FilesystemSnap  string
}

// Build walks dir, computes SHA-256 checksums for every file (excluding
// rehearse-manifest.json itself), and returns a populated Manifest.
func Build(dir string, meta BuildMetadata) (*Manifest, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve bundle dir: %w", err)
	}

	var files []FileEntry
	err = filepath.WalkDir(absDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(absDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == Filename {
			return nil
		}
		size, sum, err := hashFile(path)
		if err != nil {
			return fmt.Errorf("hash %s: %w", rel, err)
		}
		files = append(files, FileEntry{
			Path:   rel,
			Size:   size,
			SHA256: sum,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].Path < files[j].Path
	})

	return &Manifest{
		SchemaVersion:   CurrentSchemaVersion,
		ID:              meta.ID,
		StackName:       meta.StackName,
		ComposeFile:     meta.ComposeFile,
		CreatedAt:       time.Now().UTC(),
		RehearseVersion: meta.RehearseVersion,
		Images:          meta.Images,
		Adapters:        meta.Adapters,
		FilesystemSnap:  meta.FilesystemSnap,
		Files:           files,
	}, nil
}

// Write serializes m to <dir>/rehearse-manifest.json.
func Write(dir string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, Filename), append(data, '\n'), 0o644)
}

// Read parses <dir>/rehearse-manifest.json.
func Read(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, Filename))
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	return &m, nil
}

// Verify checks that every file listed in <dir>/rehearse-manifest.json exists,
// stays inside dir, and matches its recorded size and SHA-256 checksum.
func Verify(dir string) (*Manifest, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	m, err := Read(absDir)
	if err != nil {
		return nil, err
	}
	if m.SchemaVersion != CurrentSchemaVersion {
		return nil, fmt.Errorf("unsupported manifest schema version %d", m.SchemaVersion)
	}
	for _, f := range m.Files {
		cleanRel := filepath.Clean(filepath.FromSlash(f.Path))
		if filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, "..") {
			return nil, fmt.Errorf("unsafe manifest path %q", f.Path)
		}
		fullPath := filepath.Join(absDir, cleanRel)
		size, sum, err := hashFile(fullPath)
		if err != nil {
			return nil, fmt.Errorf("verify file %s: %w", f.Path, err)
		}
		if size != f.Size {
			return nil, fmt.Errorf("size mismatch for %s: got %d, want %d", f.Path, size, f.Size)
		}
		if sum != f.SHA256 {
			return nil, fmt.Errorf("checksum mismatch for %s: got %s, want %s", f.Path, sum, f.SHA256)
		}
	}
	return m, nil
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
