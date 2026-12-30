package adapter

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/conficked/rehearse/internal/discover"
	"github.com/conficked/rehearse/internal/manifest"
	"github.com/conficked/rehearse/internal/runner"
	_ "modernc.org/sqlite"
)

// BackupSQLite takes a transactionally consistent online snapshot of srcDB
// using SQLite's VACUUM INTO statement (pure Go, zero CGO).
func BackupSQLite(ctx context.Context, srcDB, dstDB string) error {
	if err := os.MkdirAll(filepath.Dir(dstDB), 0o755); err != nil {
		return fmt.Errorf("create sqlite backup dir: %w", err)
	}
	_ = os.Remove(dstDB)

	db, err := sql.Open("sqlite", srcDB)
	if err != nil {
		return fmt.Errorf("open sqlite %s: %w", srcDB, err)
	}
	defer db.Close()

	escapedDst := strings.ReplaceAll(dstDB, "'", "''")
	if _, err := db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escapedDst)); err != nil {
		return fmt.Errorf("sqlite VACUUM INTO %s: %w", dstDB, err)
	}
	return nil
}

// VerifySQLite runs PRAGMA integrity_check on dbPath and returns an error if
// the result is not "ok".
func VerifySQLite(ctx context.Context, dbPath string) error {
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		return fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	defer db.Close()

	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("sqlite integrity_check on %s: %w", dbPath, err)
	}
	if strings.ToLower(strings.TrimSpace(result)) != "ok" {
		return fmt.Errorf("sqlite integrity_check failed on %s: %s", dbPath, result)
	}
	return nil
}

// DumpPostgres runs pg_dump inside a running Postgres Compose service.
func DumpPostgres(ctx context.Context, r runner.Runner, stack discover.Stack, svc discover.Service, dstFile string) error {
	if err := os.MkdirAll(filepath.Dir(dstFile), 0o755); err != nil {
		return err
	}
	user := svc.Environment["POSTGRES_USER"]
	if user == "" {
		user = "postgres"
	}
	dbName := svc.Environment["POSTGRES_DB"]
	args := []string{"compose", "-f", stack.ComposeFile, "exec", "-T", svc.Name, "pg_dump", "-U", user}
	if dbName != "" {
		args = append(args, dbName)
	} else {
		args = []string{"compose", "-f", stack.ComposeFile, "exec", "-T", svc.Name, "pg_dumpall", "-U", user}
	}

	res, err := r.Run(ctx, runner.CommandSpec{
		Name: "docker",
		Args: args,
		Dir:  stack.Dir,
	})
	if err != nil {
		return fmt.Errorf("postgres dump for %s: %w: %s", svc.Name, err, strings.TrimSpace(res.Stderr))
	}
	return os.WriteFile(dstFile, []byte(res.Stdout), 0o644)
}

// DumpMySQL runs mysqldump/mariadb-dump inside a running MySQL/MariaDB service.
func DumpMySQL(ctx context.Context, r runner.Runner, stack discover.Stack, svc discover.Service, dstFile string) error {
	if err := os.MkdirAll(filepath.Dir(dstFile), 0o755); err != nil {
		return err
	}
	dumpBin := "mysqldump"
	if strings.Contains(strings.ToLower(svc.Image), "mariadb") {
		dumpBin = "mariadb-dump"
	}
	user := svc.Environment["MYSQL_USER"]
	if user == "" {
		user = "root"
	}
	args := []string{"compose", "-f", stack.ComposeFile, "exec", "-T", svc.Name, dumpBin, "-u" + user, "--all-databases", "--single-transaction"}
	res, err := r.Run(ctx, runner.CommandSpec{
		Name: "docker",
		Args: args,
		Dir:  stack.Dir,
	})
	if err != nil {
		return fmt.Errorf("mysql dump for %s: %w: %s", svc.Name, err, strings.TrimSpace(res.Stderr))
	}
	return os.WriteFile(dstFile, []byte(res.Stdout), 0o644)
}

// DetectFilesystem checks whether dir resides on ZFS or Btrfs.
func DetectFilesystem(ctx context.Context, r runner.Runner, dir string) string {
	res, err := r.Run(ctx, runner.CommandSpec{
		Name: "stat",
		Args: []string{"-f", "-c", "%T", dir},
	})
	if err != nil {
		return ""
	}
	fsType := strings.ToLower(strings.TrimSpace(res.Stdout))
	switch {
	case strings.Contains(fsType, "zfs"):
		return "zfs"
	case strings.Contains(fsType, "btrfs"):
		return "btrfs"
	default:
		return ""
	}
}

// RunAll executes all detected stateful adapters for a stack into bundleDir.
func RunAll(ctx context.Context, r runner.Runner, stack discover.Stack, bundleDir string) ([]manifest.AdapterRecord, error) {
	var records []manifest.AdapterRecord

	for _, svc := range stack.Services {
		for _, hint := range svc.Adapters {
			switch hint.Type {
			case "sqlite":
				for _, dbPath := range hint.Paths {
					rel, err := filepath.Rel(stack.Dir, dbPath)
					if err != nil || strings.HasPrefix(rel, "..") {
						rel = filepath.Base(dbPath)
					}
					dst := filepath.Join(bundleDir, "binds", rel)
					if err := BackupSQLite(ctx, dbPath, dst); err != nil {
						return nil, err
					}
					records = append(records, manifest.AdapterRecord{
						Type:         "sqlite",
						Service:      svc.Name,
						ArtifactPath: filepath.ToSlash(filepath.Join("binds", rel)),
						OriginalPath: dbPath,
					})
				}
			case "postgres":
				relOut := filepath.ToSlash(filepath.Join("adapters", svc.Name+"-postgres.sql"))
				dst := filepath.Join(bundleDir, filepath.FromSlash(relOut))
				if err := DumpPostgres(ctx, r, stack, svc, dst); err != nil {
					return nil, err
				}
				records = append(records, manifest.AdapterRecord{
					Type:         "postgres",
					Service:      svc.Name,
					ArtifactPath: relOut,
				})
			case "mysql":
				relOut := filepath.ToSlash(filepath.Join("adapters", svc.Name+"-mysql.sql"))
				dst := filepath.Join(bundleDir, filepath.FromSlash(relOut))
				if err := DumpMySQL(ctx, r, stack, svc, dst); err != nil {
					return nil, err
				}
				records = append(records, manifest.AdapterRecord{
					Type:         "mysql",
					Service:      svc.Name,
					ArtifactPath: relOut,
				})
			}
		}
	}
	return records, nil
}
