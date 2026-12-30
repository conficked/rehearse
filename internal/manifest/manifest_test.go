package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildWriteVerifyAndTamperDetection(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  app:\n    image: nginx:1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "binds"), 0o755); err != nil {
		t.Fatal(err)
	}
	dataFile := filepath.Join(dir, "binds", "config.txt")
	if err := os.WriteFile(dataFile, []byte("original-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := Build(dir, BuildMetadata{
		ID:        "abc123",
		StackName: "demo",
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(m.Files) != 2 {
		t.Fatalf("len(Files) = %d, want 2", len(m.Files))
	}
	if err := Write(dir, m); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := Verify(dir); err != nil {
		t.Fatalf("Verify valid bundle: %v", err)
	}

	// Tamper with a file and ensure Verify catches it.
	if err := os.WriteFile(dataFile, []byte("corrupted-data!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(dir); err == nil {
		t.Fatal("expected Verify to fail on tampered file")
	}

	// Restore valid file, then test path traversal rejection.
	if err := os.WriteFile(dataFile, []byte("original-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.Files = append(m.Files, FileEntry{Path: "../escape.txt", Size: 1, SHA256: "00"})
	if err := Write(dir, m); err != nil {
		t.Fatal(err)
	}
	_, err = Verify(dir)
	if err == nil || !strings.Contains(err.Error(), "unsafe manifest path") {
		t.Fatalf("expected unsafe manifest path error, got %v", err)
	}
}
