package discover

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestDiscoverAndDetectAdapters(t *testing.T) {
	root := t.TempDir()

	stackDir := filepath.Join(root, "homelab-app")
	dataDir := filepath.Join(stackDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dataDir, "app.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items(name) VALUES ('hello');"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	compose := `services:
  web:
    image: ghcr.io/example/notes:1.0.0
    ports:
      - "8080:8080"
    volumes:
      - ./data:/app/data
    healthcheck:
      test: ["CMD", "curl", "-f", "http://localhost:8080/health"]
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_DB: notes
    volumes:
      - pgdata:/var/lib/postgresql/data
  cache:
    image: redis:7-alpine
volumes:
  pgdata:
`
	if err := os.WriteFile(filepath.Join(stackDir, "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}

	hidden := filepath.Join(root, ".rehearse", "tmp")
	if err := os.MkdirAll(hidden, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hidden, "compose.yaml"), []byte("services:\n  ignored:\n    image: alpine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stacks, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(stacks) != 1 {
		t.Fatalf("got %d stacks, want 1", len(stacks))
	}

	st := stacks[0]
	if st.Name != "homelab-app" {
		t.Fatalf("stack name = %q, want homelab-app", st.Name)
	}

	found := map[string]string{}
	for _, svc := range st.Services {
		for _, a := range svc.Adapters {
			found[svc.Name] = a.Type
		}
	}
	if found["web"] != "sqlite" {
		t.Errorf("web adapter = %q, want sqlite", found["web"])
	}
	if found["db"] != "postgres" {
		t.Errorf("db adapter = %q, want postgres", found["db"])
	}
	if found["cache"] != "redis" {
		t.Errorf("cache adapter = %q, want redis", found["cache"])
	}
}
