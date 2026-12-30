package isolate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const IsolatedNetworkName = "rehearse_isolated"

// Options controls how an isolated Compose file is generated from a restored backup.
type Options struct {
	ComposeBytes    []byte
	LiveStackDir    string
	RestoredDataDir string
	ProjectName     string
	ImageOverrides  map[string]string
	SkipServices    []string
}

// Generate transforms a Compose file into a standalone, strictly isolated
// Compose specification suitable for booting a restored backup safely alongside
// live production containers.
//
// Invariants enforced:
//   - All host port bindings ("ports") and "network_mode" are stripped.
//   - All "container_name" directives are stripped to prevent live collisions.
//   - Restart policies are forced to "no".
//   - Every service is attached exclusively to a private internal bridge network
//     (internal: true) with no external network attachments.
//   - Every bind mount and named volume is remapped into RestoredDataDir so
//     live host paths and live Docker volumes can never be touched.
//   - Optional ImageOverrides replace service images for upgrade rehearsals.
func Generate(opts Options) ([]byte, error) {
	if opts.RestoredDataDir == "" {
		return nil, fmt.Errorf("RestoredDataDir is required")
	}
	absRestored, err := filepath.Abs(opts.RestoredDataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve restored data dir: %w", err)
	}
	absLive := ""
	if opts.LiveStackDir != "" {
		absLive, err = filepath.Abs(opts.LiveStackDir)
		if err != nil {
			return nil, fmt.Errorf("resolve live stack dir: %w", err)
		}
	}

	var doc map[string]any
	if err := yaml.Unmarshal(opts.ComposeBytes, &doc); err != nil {
		return nil, fmt.Errorf("parse compose yaml: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("compose file is empty")
	}

	skipSet := map[string]bool{}
	for _, s := range opts.SkipServices {
		skipSet[s] = true
	}

	namedVolumes := map[string]bool{}
	if vols, ok := doc["volumes"].(map[string]any); ok {
		for k := range vols {
			namedVolumes[k] = true
		}
	}

	// Remove top-level named volumes and replace networks with a single internal bridge.
	delete(doc, "volumes")
	if opts.ProjectName != "" {
		doc["name"] = opts.ProjectName
	}
	doc["networks"] = map[string]any{
		IsolatedNetworkName: map[string]any{
			"driver":   "bridge",
			"internal": true,
		},
	}

	svcs, ok := doc["services"].(map[string]any)
	if !ok || len(svcs) == 0 {
		return nil, fmt.Errorf("compose file defines no services")
	}

	for svcName, rawSvc := range svcs {
		if skipSet[svcName] {
			delete(svcs, svcName)
			continue
		}
		svc, ok := rawSvc.(map[string]any)
		if !ok || svc == nil {
			svc = map[string]any{}
			svcs[svcName] = svc
		}

		// Strip host-impacting directives.
		delete(svc, "ports")
		delete(svc, "container_name")
		delete(svc, "network_mode")
		delete(svc, "external_links")
		svc["restart"] = "no"
		svc["networks"] = []string{IsolatedNetworkName}

		// Apply candidate image override for upgrade rehearsal.
		if img, ok := opts.ImageOverrides[svcName]; ok && img != "" {
			svc["image"] = img
			delete(svc, "build")
		}

		// Remap volumes and bind mounts into RestoredDataDir.
		if rawVols, exists := svc["volumes"]; exists {
			remapped, err := remapVolumes(rawVols, svcName, absLive, absRestored, namedVolumes)
			if err != nil {
				return nil, fmt.Errorf("service %s: %w", svcName, err)
			}
			svc["volumes"] = remapped
		}

		// Clean depends_on references to skipped services.
		if dep, exists := svc["depends_on"]; exists && len(skipSet) > 0 {
			svc["depends_on"] = filterDependsOn(dep, skipSet)
		}
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshal isolated compose: %w", err)
	}
	if err := Validate(out, absLive, absRestored); err != nil {
		return nil, fmt.Errorf("isolation invariant check failed: %w", err)
	}
	return out, nil
}

func remapVolumes(raw any, svcName, absLive, absRestored string, namedVolumes map[string]bool) ([]any, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, nil
	}
	var out []any
	for idx, item := range list {
		switch v := item.(type) {
		case string:
			parts := strings.Split(v, ":")
			if len(parts) < 2 {
				// Anonymous container-only volume; safe to keep as-is.
				out = append(out, v)
				continue
			}
			src := parts[0]
			tgt := parts[1]
			mode := ""
			if len(parts) >= 3 {
				mode = parts[2]
			}
			newSrc, err := resolveRestoredSource(src, svcName, idx, absLive, absRestored, namedVolumes)
			if err != nil {
				return nil, err
			}
			if mode != "" {
				out = append(out, fmt.Sprintf("%s:%s:%s", newSrc, tgt, mode))
			} else {
				out = append(out, fmt.Sprintf("%s:%s", newSrc, tgt))
			}
		case map[string]any:
			cp := make(map[string]any, len(v))
			for k, val := range v {
				cp[k] = val
			}
			src, _ := cp["source"].(string)
			if src != "" {
				newSrc, err := resolveRestoredSource(src, svcName, idx, absLive, absRestored, namedVolumes)
				if err != nil {
					return nil, err
				}
				cp["type"] = "bind"
				cp["source"] = newSrc
			}
			out = append(out, cp)
		}
	}
	return out, nil
}

func resolveRestoredSource(src, svcName string, idx int, absLive, absRestored string, namedVolumes map[string]bool) (string, error) {
	isBind := strings.HasPrefix(src, ".") ||
		strings.HasPrefix(src, "/") ||
		strings.HasPrefix(src, "~") ||
		(!namedVolumes[src] && strings.Contains(src, "/"))

	var candidate string
	if isBind {
		// Check if a bind copy exists under <absRestored>/binds/<clean-rel>
		rel := strings.TrimPrefix(filepath.Clean(src), "./")
		rel = strings.TrimPrefix(rel, "/")
		rel = strings.ReplaceAll(rel, "..", "_up_")
		if absLive != "" {
			hostPath := src
			if !filepath.IsAbs(hostPath) {
				hostPath = filepath.Join(absLive, hostPath)
			}
			if r, err := filepath.Rel(absLive, filepath.Clean(hostPath)); err == nil && !strings.HasPrefix(r, "..") {
				rel = r
			}
		}
		candidate = filepath.Join(absRestored, "binds", rel)
	} else {
		safeName := strings.ReplaceAll(src, "/", "_")
		if safeName == "" {
			safeName = fmt.Sprintf("%s-vol-%d", svcName, idx)
		}
		candidate = filepath.Join(absRestored, "volumes", safeName)
	}

	if err := os.MkdirAll(candidate, 0o755); err != nil {
		// If candidate already exists as a regular file (e.g., a mounted single sqlite file), that's fine.
		if st, statErr := os.Stat(candidate); statErr != nil || st.IsDir() {
			return "", fmt.Errorf("prepare restored mount %s: %w", candidate, err)
		}
	}
	return candidate, nil
}

func filterDependsOn(dep any, skipSet map[string]bool) any {
	switch d := dep.(type) {
	case []any:
		var out []any
		for _, item := range d {
			if s, ok := item.(string); ok && skipSet[s] {
				continue
			}
			out = append(out, item)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, v := range d {
			if skipSet[k] {
				continue
			}
			out[k] = v
		}
		return out
	default:
		return dep
	}
}

// Validate parses an isolated Compose YAML and verifies all safety invariants:
// no host ports, internal-only network, no external networks, no container_name,
// no host networking, and every mount source stays strictly inside restoredRootDir
// and outside liveRootDir.
func Validate(composeBytes []byte, liveRootDir, restoredRootDir string) error {
	var doc map[string]any
	if err := yaml.Unmarshal(composeBytes, &doc); err != nil {
		return fmt.Errorf("parse isolated compose: %w", err)
	}

	absRestored, err := filepath.Abs(restoredRootDir)
	if err != nil {
		return err
	}
	absLive := ""
	if liveRootDir != "" {
		absLive, err = filepath.Abs(liveRootDir)
		if err != nil {
			return err
		}
	}

	// Verify networks.
	nets, ok := doc["networks"].(map[string]any)
	if !ok || len(nets) == 0 {
		return fmt.Errorf("isolated compose must define an internal network")
	}
	for name, rawNet := range nets {
		netMap, _ := rawNet.(map[string]any)
		if ext, _ := netMap["external"].(bool); ext {
			return fmt.Errorf("network %q must not be external", name)
		}
		internal, _ := netMap["internal"].(bool)
		if !internal {
			return fmt.Errorf("network %q must have internal: true", name)
		}
	}

	// Verify no top-level named volumes remain.
	if vols, ok := doc["volumes"].(map[string]any); ok && len(vols) > 0 {
		return fmt.Errorf("top-level named volumes must be remapped to restored bind directories")
	}

	svcs, ok := doc["services"].(map[string]any)
	if !ok {
		return fmt.Errorf("no services defined")
	}

	names := make([]string, 0, len(svcs))
	for k := range svcs {
		names = append(names, k)
	}
	sort.Strings(names)

	for _, svcName := range names {
		svc, _ := svcs[svcName].(map[string]any)
		if _, hasPorts := svc["ports"]; hasPorts {
			return fmt.Errorf("service %q still exposes host ports", svcName)
		}
		if _, hasName := svc["container_name"]; hasName {
			return fmt.Errorf("service %q still sets container_name", svcName)
		}
		if nm, ok := svc["network_mode"].(string); ok && nm != "" {
			return fmt.Errorf("service %q still sets network_mode=%q", svcName, nm)
		}

		if rawVols, ok := svc["volumes"].([]any); ok {
			for _, item := range rawVols {
				var src string
				switch v := item.(type) {
				case string:
					parts := strings.Split(v, ":")
					if len(parts) < 2 {
						continue
					}
					src = parts[0]
				case map[string]any:
					src, _ = v["source"].(string)
				}
				if src == "" {
					continue
				}
				absSrc, err := filepath.Abs(src)
				if err != nil {
					return fmt.Errorf("service %q volume source %q: %w", svcName, src, err)
				}
				if !isSubpath(absRestored, absSrc) {
					return fmt.Errorf("service %q volume source %q escapes restored dir %q", svcName, absSrc, absRestored)
				}
				if absLive != "" && absLive != absRestored && isSubpath(absLive, absSrc) {
					return fmt.Errorf("service %q volume source %q points inside live dir %q", svcName, absSrc, absLive)
				}
			}
		}
	}

	return nil
}

func isSubpath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}
