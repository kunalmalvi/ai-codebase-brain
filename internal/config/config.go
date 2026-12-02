// Package config resolves server configuration from defaults, an optional
// YAML file, environment variables, and command-line flags (in that order).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultRefreshInterval is how stale the index may get before a query
// triggers a cheap incremental rescan.
const DefaultRefreshInterval = 2 * time.Second

type Config struct {
	ProjectPath string `yaml:"project_path"`
	// Port is kept for configuration compatibility. The server speaks MCP over
	// stdio and does not listen on a port.
	Port    int  `yaml:"port"`
	Watch   bool `yaml:"watch"`
	Verbose bool `yaml:"verbose"`
	Workers int  `yaml:"workers"`

	// RefreshIntervalRaw accepts a Go duration ("2s", "500ms"), a number of
	// seconds ("5"), "0" to rescan before every query, or "off" to scan only
	// once per process.
	RefreshIntervalRaw string        `yaml:"refresh_interval"`
	RefreshInterval    time.Duration `yaml:"-"`

	// HistoryDir stores cross-project history. Empty means the user config
	// directory (for example ~/.config/ai-codebase-brain on Linux).
	HistoryDir string `yaml:"history_dir"`
}

func Load(filePath string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file %s: %w", filePath, err)
	}
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func Default() *Config {
	return &Config{
		ProjectPath:     ".",
		Port:            8080,
		Watch:           false,
		Verbose:         false,
		Workers:         4,
		RefreshInterval: DefaultRefreshInterval,
	}
}

// ApplyEnv overlays explicitly set environment variables on the current
// configuration. Values from a config file are kept when a variable is unset.
func (c *Config) ApplyEnv() error {
	if value := strings.TrimSpace(os.Getenv("PROJECT_PATH")); value != "" {
		c.ProjectPath = value
	}
	if value := strings.TrimSpace(os.Getenv("PORT")); value != "" {
		port, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid PORT %q: %w", value, err)
		}
		c.Port = port
	}
	if value := strings.TrimSpace(os.Getenv("WATCH")); value != "" {
		watch, err := ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid WATCH %q: %w", value, err)
		}
		c.Watch = watch
	}
	if value := strings.TrimSpace(os.Getenv("VERBOSE")); value != "" {
		verbose, err := ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid VERBOSE %q: %w", value, err)
		}
		c.Verbose = verbose
	}
	if value := strings.TrimSpace(os.Getenv("WORKERS")); value != "" {
		workers, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid WORKERS %q: %w", value, err)
		}
		c.Workers = workers
	}
	if value := strings.TrimSpace(os.Getenv("REFRESH_INTERVAL")); value != "" {
		c.RefreshIntervalRaw = value
	}
	if value := strings.TrimSpace(os.Getenv("HISTORY_DIR")); value != "" {
		c.HistoryDir = value
	}
	return c.Normalize()
}

// FromEnv returns defaults overlaid with environment variables.
func FromEnv() *Config {
	cfg := Default()
	if err := cfg.ApplyEnv(); err != nil {
		return Default()
	}
	return cfg
}

func (c *Config) Normalize() error {
	if c.Workers <= 0 {
		c.Workers = 4
	}
	if c.Workers > 64 {
		c.Workers = 64
	}
	if c.Port == 0 {
		c.Port = 8080
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535")
	}
	if strings.TrimSpace(c.RefreshIntervalRaw) != "" {
		interval, err := ParseRefreshInterval(c.RefreshIntervalRaw)
		if err != nil {
			return err
		}
		c.RefreshInterval = interval
		c.RefreshIntervalRaw = ""
	}
	if strings.TrimSpace(c.ProjectPath) == "" {
		c.ProjectPath = "."
	}
	absolute, err := filepath.Abs(c.ProjectPath)
	if err != nil {
		return fmt.Errorf("invalid project path: %w", err)
	}
	c.ProjectPath = filepath.Clean(absolute)
	if strings.TrimSpace(c.HistoryDir) != "" {
		historyDir, err := filepath.Abs(c.HistoryDir)
		if err != nil {
			return fmt.Errorf("invalid history dir: %w", err)
		}
		c.HistoryDir = filepath.Clean(historyDir)
	}
	return nil
}

// ParseRefreshInterval parses the refresh interval syntax described on
// Config.RefreshIntervalRaw. A negative result means "never rescan".
func ParseRefreshInterval(value string) (time.Duration, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "off", "never", "false", "disabled", "-1":
		return -1, nil
	case "0", "always":
		return 0, nil
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if seconds < 0 {
			return -1, nil
		}
		return time.Duration(seconds * float64(time.Second)), nil
	}
	interval, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid refresh interval %q: use a duration like 2s, 0, or off", value)
	}
	if interval < 0 {
		return -1, nil
	}
	return interval, nil
}

// ParseBool accepts common boolean spellings.
func ParseBool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("expected a boolean")
	}
}
