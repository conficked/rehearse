package isolate

import (
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestGenerateEnforcesIsolationInvariants(t *testing.T) {
	liveDir := filepath.Join(t.TempDir(), "live-stack")
	restoredDir := filepath.Join(t.TempDir(), "restored")

	orig := `services:
  app:
    image: example/app:1.0
    container_name: prod_app
    restart: always
    network_mode: host
    ports:
      - "80:8080"
      - "443:8443"
    volumes:
      - ./data:/var/lib/app
      - type: volume
        source: uploads
        target: /uploads
    networks:
      - proxy
  db:
    image: postgres:16
    ports:
      - "5432:5432"
    volumes:
      - pgdata:/var/lib/postgresql/data
volumes:
  uploads:
  pgdata:
networks:
  proxy:
    external: true
`
	out, err := Generate(Options{
		ComposeBytes:    []byte(orig),
		LiveStackDir:    liveDir,
		RestoredDataDir: restoredDir,
		ProjectName:     "rehearse-verify-test",
		ImageOverrides:  map[string]string{"app": "example/app:2.0"},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	if err := Validate(out, liveDir, restoredDir); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	var doc map[string]any
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}

	svcs := doc["services"].(map[string]any)
	app := svcs["app"].(map[string]any)
	if app["image"] != "example/app:2.0" {
		t.Fatalf("app image = %v, want example/app:2.0", app["image"])
	}
	if _, hasPorts := app["ports"]; hasPorts {
		t.Fatal("app still has ports")
	}
	if _, hasName := app["container_name"]; hasName {
		t.Fatal("app still has container_name")
	}
	if app["restart"] != "no" {
		t.Fatalf("app restart = %v, want no", app["restart"])
	}

	bad := strings.Replace(string(out), "restart: \"no\"", "restart: \"no\"\n    ports:\n      - \"80:80\"", 1)
	if err := Validate([]byte(bad), liveDir, restoredDir); err == nil {
		t.Fatal("expected Validate to reject leaked host port")
	}
}
