package adapter

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestSQLiteOnlineBackupAndVerify(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src := filepath.Join(dir, "live.db")
	dst := filepath.Join(dir, "backup.db")

	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT); INSERT INTO notes(body) VALUES ('alpha'), ('beta');"); err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := BackupSQLite(ctx, src, dst); err != nil {
		t.Fatalf("BackupSQLite: %v", err)
	}
	if err := VerifySQLite(ctx, dst); err != nil {
		t.Fatalf("VerifySQLite: %v", err)
	}

	bdb, err := sql.Open("sqlite", dst+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer bdb.Close()
	var count int
	if err := bdb.QueryRow("SELECT COUNT(*) FROM notes").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("row count = %d, want 2", count)
	}

	corrupt := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("not a sqlite database at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifySQLite(ctx, corrupt); err == nil {
		t.Fatal("expected VerifySQLite to fail on corrupt file")
	}
}
