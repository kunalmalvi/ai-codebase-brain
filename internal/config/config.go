package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	ProjectPath string `yaml:"project_path"`
	Port        int    `yaml:"port"`
	Watch       bool   `yaml:"watch"`
	Verbose     bool   `yaml:"verbose"`
	Workers     int    `yaml:"workers"`
}

func Load(filePath string) (*Config, error) {
	cfg := Default()
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func Default() *Config {
	return &Config{
		ProjectPath: ".",
		Port:        8080,
		Watch:       false,
		Verbose:     false,
		Workers:     4,
	}
}

// ApplyEnv overlays explicitly set environment variables on the current
// configuration. File values are preserved when an environment variable is
// absent.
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
		watch, err := parseBool(value)
		if err != nil {
			return fmt.Errorf("invalid WATCH %q: %w", value, err)
		}
		c.Watch = watch
	}
	if value := strings.TrimSpace(os.Getenv("VERBOSE")); value != "" {
		verbose, err := parseBool(value)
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
	if strings.TrimSpace(c.ProjectPath) == "" {
		c.ProjectPath = "."
	}
	absolute, err := filepath.Abs(c.ProjectPath)
	if err != nil {
		return fmt.Errorf("invalid project path: %w", err)
	}
	c.ProjectPath = filepath.Clean(absolute)
	return nil
}

func parseBool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("expected a boolean")
	}
}

func getEnv(key, def string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return def
}

func getEnvInt(key string, def int) int {
	if value := os.Getenv(key); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil {
			return parsed
		}
	}
	return def
}

func getEnvBool(key string, def bool) bool {
	if value := os.Getenv(key); value != "" {
		if parsed, err := parseBool(value); err == nil {
			return parsed
		}
	}
	return def
}
