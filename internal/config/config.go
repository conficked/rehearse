package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the top-level rehearse.yaml configuration.
type Config struct {
	Version   int                    `yaml:"version" json:"version"`
	RootDir   string                 `yaml:"root_dir" json:"root_dir"`
	StateFile string                 `yaml:"state_file" json:"state_file"`
	Store     StoreConfig            `yaml:"store" json:"store"`
	Defaults  DefaultsConfig         `yaml:"defaults" json:"defaults"`
	Stacks    map[string]StackConfig `yaml:"stacks,omitempty" json:"stacks,omitempty"`
}

// StoreConfig configures where backup snapshots are persisted.
type StoreConfig struct {
	Type         string `yaml:"type" json:"type"` // "local" or "restic"
	LocalDir     string `yaml:"local_dir,omitempty" json:"local_dir,omitempty"`
	Repo         string `yaml:"repo,omitempty" json:"repo,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty" json:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty" json:"password_file,omitempty"`
}

// DefaultsConfig holds default rehearsal timeouts and polling intervals.
type DefaultsConfig struct {
	VerifyTimeout string `yaml:"verify_timeout" json:"verify_timeout"`
	ProbeInterval string `yaml:"probe_interval" json:"probe_interval"`
}

// ProbeConfig defines an optional verification probe for a stack.
type ProbeConfig struct {
	Type    string   `yaml:"type" json:"type"` // "http", "tcp", "command", "sqlite"
	Service string   `yaml:"service,omitempty" json:"service,omitempty"`
	Target  string   `yaml:"target,omitempty" json:"target,omitempty"`
	Command []string `yaml:"command,omitempty" json:"command,omitempty"`
	Expect  int      `yaml:"expect,omitempty" json:"expect,omitempty"`
}

// StackConfig allows per-stack overrides in rehearse.yaml.
type StackConfig struct {
	Path          string        `yaml:"path" json:"path"`
	ComposeFile   string        `yaml:"compose_file,omitempty" json:"compose_file,omitempty"`
	SkipServices  []string      `yaml:"skip_services,omitempty" json:"skip_services,omitempty"`
	Probes        []ProbeConfig `yaml:"probes,omitempty" json:"probes,omitempty"`
	VerifyTimeout string        `yaml:"verify_timeout,omitempty" json:"verify_timeout,omitempty"`
}

// DefaultConfig returns a ready-to-use local-store configuration for rootDir.
func DefaultConfig(rootDir string) *Config {
	if rootDir == "" {
		rootDir = "."
	}
	return &Config{
		Version:   1,
		RootDir:   rootDir,
		StateFile: filepath.Join(".rehearse", "state.json"),
		Store: StoreConfig{
			Type:     "local",
			LocalDir: filepath.Join(".rehearse", "store"),
		},
		Defaults: DefaultsConfig{
			VerifyTimeout: "90s",
			ProbeInterval: "2s",
		},
		Stacks: map[string]StackConfig{},
	}
}

// Load reads and validates a rehearse.yaml file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	cfg := DefaultConfig(".")
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if cfg.Store.Type == "" {
		cfg.Store.Type = "local"
	}
	if cfg.Store.Type == "local" && cfg.Store.LocalDir == "" {
		cfg.Store.LocalDir = filepath.Join(".rehearse", "store")
	}
	if cfg.StateFile == "" {
		cfg.StateFile = filepath.Join(".rehearse", "state.json")
	}
	if cfg.Defaults.VerifyTimeout == "" {
		cfg.Defaults.VerifyTimeout = "90s"
	}
	if cfg.Defaults.ProbeInterval == "" {
		cfg.Defaults.ProbeInterval = "2s"
	}
	if cfg.Stacks == nil {
		cfg.Stacks = map[string]StackConfig{}
	}
	return cfg, nil
}

// Save writes cfg as formatted YAML to path.
func Save(path string, cfg *Config) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create config dir: %w", err)
		}
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	header := "# Rehearse configuration - verified backups and safe upgrade rehearsals\n"
	if err := os.WriteFile(path, append([]byte(header), data...), 0o644); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

// ParseVerifyTimeout resolves the effective verification timeout for a stack.
func (c *Config) ParseVerifyTimeout(stackName string) time.Duration {
	if sc, ok := c.Stacks[stackName]; ok && sc.VerifyTimeout != "" {
		if d, err := time.ParseDuration(sc.VerifyTimeout); err == nil && d > 0 {
			return d
		}
	}
	if d, err := time.ParseDuration(c.Defaults.VerifyTimeout); err == nil && d > 0 {
		return d
	}
	return 90 * time.Second
}

// ParseProbeInterval resolves the polling interval for readiness probes.
func (c *Config) ParseProbeInterval() time.Duration {
	if d, err := time.ParseDuration(c.Defaults.ProbeInterval); err == nil && d > 0 {
		return d
	}
	return 2 * time.Second
}
