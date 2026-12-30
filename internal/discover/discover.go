package discover

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var composeFilenames = map[string]bool{
	"compose.yaml":        true,
	"compose.yml":         true,
	"docker-compose.yml":  true,
	"docker-compose.yaml": true,
}

var skipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".rehearse":    true,
	"vendor":       true,
}

var sqliteMagic = []byte("SQLite format 3\x00")

// Stack represents a discovered Docker Compose stack.
type Stack struct {
	Name        string    `json:"name"`
	Dir         string    `json:"dir"`
	ComposeFile string    `json:"compose_file"`
	Services    []Service `json:"services"`
	Volumes     []string  `json:"volumes,omitempty"`
	Networks    []string  `json:"networks,omitempty"`
}

// Service represents a single service parsed from a Compose file.
type Service struct {
	Name           string            `json:"name"`
	Image          string            `json:"image,omitempty"`
	HasBuild       bool              `json:"has_build,omitempty"`
	Ports          []string          `json:"ports,omitempty"`
	Mounts         []Mount           `json:"mounts,omitempty"`
	HasHealthcheck bool              `json:"has_healthcheck,omitempty"`
	Environment    map[string]string `json:"environment,omitempty"`
	Adapters       []AdapterHint     `json:"adapters,omitempty"`
}

// Mount describes a bind mount or named volume attached to a service.
type Mount struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	HostPath string `json:"host_path,omitempty"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// AdapterHint records an auto-detected stateful backup adapter.
type AdapterHint struct {
	Type    string   `json:"type"`
	Service string   `json:"service"`
	Paths   []string `json:"paths,omitempty"`
}

// Discover walks rootDir and returns all Docker Compose stacks found.
func Discover(rootDir string) ([]Stack, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve root dir: %w", err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, fmt.Errorf("stat root dir %s: %w", absRoot, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("root path %s is not a directory", absRoot)
	}

	seenDirs := map[string]string{}
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if path != absRoot && (skipDirs[name] || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if composeFilenames[d.Name()] {
			dir := filepath.Dir(path)
			if existing, ok := seenDirs[dir]; !ok || preferComposeFile(d.Name(), filepath.Base(existing)) {
				seenDirs[dir] = path
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", absRoot, err)
	}

	dirs := make([]string, 0, len(seenDirs))
	for dir := range seenDirs {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	stacks := make([]Stack, 0, len(dirs))
	usedNames := map[string]int{}
	for _, dir := range dirs {
		st, err := ParseComposeFile(seenDirs[dir])
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", seenDirs[dir], err)
		}
		baseName := st.Name
		if count := usedNames[baseName]; count > 0 {
			st.Name = fmt.Sprintf("%s-%d", baseName, count+1)
		}
		usedNames[baseName]++
		stacks = append(stacks, st)
	}
	return stacks, nil
}

func preferComposeFile(candidate, existing string) bool {
	order := map[string]int{
		"compose.yaml":        1,
		"compose.yml":         2,
		"docker-compose.yaml": 3,
		"docker-compose.yml":  4,
	}
	return order[candidate] < order[existing]
}

// ParseComposeFile parses a single Docker Compose file and detects adapters.
func ParseComposeFile(composePath string) (Stack, error) {
	absFile, err := filepath.Abs(composePath)
	if err != nil {
		return Stack{}, err
	}
	data, err := os.ReadFile(absFile)
	if err != nil {
		return Stack{}, err
	}

	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return Stack{}, fmt.Errorf("unmarshal yaml: %w", err)
	}

	dir := filepath.Dir(absFile)
	stackName := filepath.Base(dir)
	if n, ok := doc["name"].(string); ok && strings.TrimSpace(n) != "" {
		stackName = strings.TrimSpace(n)
	}

	namedVolumes := map[string]bool{}
	var volList []string
	if vols, ok := doc["volumes"].(map[string]any); ok {
		for k := range vols {
			namedVolumes[k] = true
			volList = append(volList, k)
		}
		sort.Strings(volList)
	}

	var netList []string
	if nets, ok := doc["networks"].(map[string]any); ok {
		for k := range nets {
			netList = append(netList, k)
		}
		sort.Strings(netList)
	}

	var services []Service
	if svcs, ok := doc["services"].(map[string]any); ok {
		svcNames := make([]string, 0, len(svcs))
		for k := range svcs {
			svcNames = append(svcNames, k)
		}
		sort.Strings(svcNames)

		for _, svcName := range svcNames {
			raw, _ := svcs[svcName].(map[string]any)
			svc := parseService(svcName, raw, dir, namedVolumes)
			services = append(services, svc)
		}
	}

	return Stack{
		Name:        stackName,
		Dir:         dir,
		ComposeFile: absFile,
		Services:    services,
		Volumes:     volList,
		Networks:    netList,
	}, nil
}

func parseService(name string, raw map[string]any, stackDir string, namedVolumes map[string]bool) Service {
	svc := Service{Name: name}
	if raw == nil {
		return svc
	}
	if img, ok := raw["image"].(string); ok {
		svc.Image = strings.TrimSpace(img)
	}
	if _, ok := raw["build"]; ok {
		svc.HasBuild = true
	}
	if _, ok := raw["healthcheck"]; ok {
		svc.HasHealthcheck = true
	}
	svc.Ports = parsePorts(raw["ports"])
	svc.Environment = parseEnv(raw["environment"])
	svc.Mounts = parseMounts(raw["volumes"], stackDir, namedVolumes)
	svc.Adapters = detectAdapters(svc)
	return svc
}

func parsePorts(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range list {
		switch p := item.(type) {
		case string:
			out = append(out, p)
		case int:
			out = append(out, fmt.Sprintf("%d", p))
		case map[string]any:
			pub := fmt.Sprint(p["published"])
			tgt := fmt.Sprint(p["target"])
			if pub != "" && pub != "<nil>" {
				out = append(out, pub+":"+tgt)
			} else if tgt != "" && tgt != "<nil>" {
				out = append(out, tgt)
			}
		}
	}
	return out
}

func parseEnv(v any) map[string]string {
	out := map[string]string{}
	switch e := v.(type) {
	case map[string]any:
		for k, val := range e {
			if val == nil {
				out[k] = ""
			} else {
				out[k] = fmt.Sprint(val)
			}
		}
	case []any:
		for _, item := range e {
			s, ok := item.(string)
			if !ok {
				continue
			}
			k, val, found := strings.Cut(s, "=")
			if found {
				out[k] = val
			} else {
				out[k] = ""
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseMounts(v any, stackDir string, namedVolumes map[string]bool) []Mount {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	var mounts []Mount
	for _, item := range list {
		switch m := item.(type) {
		case string:
			parts := strings.Split(m, ":")
			if len(parts) < 2 {
				continue
			}
			src := parts[0]
			tgt := parts[1]
			ro := len(parts) >= 3 && strings.Contains(parts[2], "ro")
			mounts = append(mounts, classifyMount(src, tgt, ro, "", stackDir, namedVolumes))
		case map[string]any:
			mType, _ := m["type"].(string)
			src, _ := m["source"].(string)
			tgt, _ := m["target"].(string)
			ro, _ := m["read_only"].(bool)
			if tgt == "" {
				continue
			}
			mounts = append(mounts, classifyMount(src, tgt, ro, mType, stackDir, namedVolumes))
		}
	}
	return mounts
}

func classifyMount(src, tgt string, ro bool, explicitType, stackDir string, namedVolumes map[string]bool) Mount {
	isBind := explicitType == "bind" ||
		strings.HasPrefix(src, ".") ||
		strings.HasPrefix(src, "/") ||
		strings.HasPrefix(src, "~") ||
		(!namedVolumes[src] && strings.Contains(src, "/"))

	if isBind {
		hostPath := src
		if !filepath.IsAbs(hostPath) {
			hostPath = filepath.Join(stackDir, hostPath)
		}
		hostPath = filepath.Clean(hostPath)
		return Mount{
			Type:     "bind",
			Source:   src,
			HostPath: hostPath,
			Target:   tgt,
			ReadOnly: ro,
		}
	}
	return Mount{
		Type:     "volume",
		Source:   src,
		Target:   tgt,
		ReadOnly: ro,
	}
}

func detectAdapters(svc Service) []AdapterHint {
	var hints []AdapterHint
	img := strings.ToLower(svc.Image)
	repo := img
	if i := strings.LastIndex(repo, ":"); i != -1 && !strings.Contains(repo[i:], "/") {
		repo = repo[:i]
	}

	switch {
	case matchesImage(repo, "postgres", "postgis", "timescaledb", "pgvector"):
		hints = append(hints, AdapterHint{Type: "postgres", Service: svc.Name})
	case matchesImage(repo, "mysql", "mariadb", "percona"):
		hints = append(hints, AdapterHint{Type: "mysql", Service: svc.Name})
	case matchesImage(repo, "redis", "valkey"):
		hints = append(hints, AdapterHint{Type: "redis", Service: svc.Name})
	}

	var sqliteFiles []string
	for _, m := range svc.Mounts {
		if m.Type == "bind" && m.HostPath != "" {
			sqliteFiles = append(sqliteFiles, findSQLiteFiles(m.HostPath)...)
		}
	}
	if len(sqliteFiles) > 0 {
		sort.Strings(sqliteFiles)
		hints = append(hints, AdapterHint{
			Type:    "sqlite",
			Service: svc.Name,
			Paths:   sqliteFiles,
		})
	}

	if len(hints) == 0 && len(svc.Mounts) > 0 {
		var paths []string
		for _, m := range svc.Mounts {
			if m.HostPath != "" {
				paths = append(paths, m.HostPath)
			} else {
				paths = append(paths, m.Source)
			}
		}
		hints = append(hints, AdapterHint{
			Type:    "volume",
			Service: svc.Name,
			Paths:   paths,
		})
	}

	return hints
}

func matchesImage(repo string, keywords ...string) bool {
	parts := strings.Split(repo, "/")
	base := parts[len(parts)-1]
	for _, kw := range keywords {
		if base == kw || strings.Contains(base, kw) {
			return true
		}
	}
	return false
}

func findSQLiteFiles(hostPath string) []string {
	info, err := os.Stat(hostPath)
	if err != nil {
		return nil
	}
	if !info.IsDir() {
		if isSQLiteFile(hostPath) {
			return []string{hostPath}
		}
		return nil
	}

	var found []string
	_ = filepath.WalkDir(hostPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if isSQLiteFile(p) {
			found = append(found, p)
		}
		return nil
	})
	return found
}

func isSQLiteFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	hasExt := ext == ".db" || ext == ".sqlite" || ext == ".sqlite3"
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, len(sqliteMagic))
	n, err := io.ReadFull(f, buf)
	if err == nil && n == len(sqliteMagic) && bytes.Equal(buf, sqliteMagic) {
		return true
	}
	if hasExt {
		if st, err := f.Stat(); err == nil && st.Size() == 0 {
			return true
		}
	}
	return false
}
