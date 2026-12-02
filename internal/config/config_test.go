package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileThenEnvironmentPrecedence(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	content := "project_path: " + dir + "\nworkers: 8\nwatch: true\nrefresh_interval: 5s\nhistory_dir: " + filepath.Join(dir, "history") + "\n"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProjectPath != dir || cfg.Workers != 8 || !cfg.Watch || cfg.RefreshInterval != 5*time.Second {
		t.Fatalf("file values not applied: %+v", cfg)
	}

	t.Setenv("WORKERS", "2")
	t.Setenv("REFRESH_INTERVAL", "off")
	t.Setenv("WATCH", "")
	if err := cfg.ApplyEnv(); err != nil {
		t.Fatal(err)
	}
	if cfg.Workers != 2 {
		t.Fatalf("environment must override the file, got workers=%d", cfg.Workers)
	}
	if !cfg.Watch {
		t.Fatal("an empty environment variable must not override the file")
	}
	if cfg.RefreshInterval >= 0 {
		t.Fatalf("REFRESH_INTERVAL=off must disable rescans, got %v", cfg.RefreshInterval)
	}
}

func TestInvalidValuesAreRejected(t *testing.T) {
	for name, value := range map[string]string{"WORKERS": "many", "WATCH": "maybe", "REFRESH_INTERVAL": "soon", "PORT": "70000"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if err := Default().ApplyEnv(); err == nil {
				t.Fatalf("%s=%s must be rejected", name, value)
			}
		})
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("a missing config file must be an error")
	}
}

func TestParseRefreshInterval(t *testing.T) {
	cases := map[string]time.Duration{
		"2s": 2 * time.Second, "500ms": 500 * time.Millisecond, "3": 3 * time.Second,
		"0": 0, "always": 0, "off": -1, "never": -1, "-5s": -1,
	}
	for input, want := range cases {
		got, err := ParseRefreshInterval(input)
		if err != nil || got != want {
			t.Fatalf("ParseRefreshInterval(%q) = %v, %v; want %v", input, got, err, want)
		}
	}
}

func TestNormalizeClampsWorkers(t *testing.T) {
	cfg := &Config{Workers: 500, ProjectPath: "."}
	if err := cfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	if cfg.Workers != 64 || !filepath.IsAbs(cfg.ProjectPath) {
		t.Fatalf("unexpected normalized config: %+v", cfg)
	}
}
