package datadir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureCreatesIgnoredDirectory(t *testing.T) {
	root := t.TempDir()
	dir, err := Ensure(root, "index")
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(root, Name, "index") {
		t.Fatalf("unexpected directory %s", dir)
	}
	data, err := os.ReadFile(filepath.Join(root, Name, ".gitignore"))
	if err != nil || !strings.Contains(string(data), "*") {
		t.Fatalf("expected a .gitignore that ignores everything, got %q, %v", data, err)
	}
}

func TestLegacyDirectoryIsMoved(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, LegacyNames[0])
	if err := os.MkdirAll(filepath.Join(legacy, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "sessions", "s.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := Ensure(root, "sessions")
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(root, Name, "sessions") {
		t.Fatalf("expected the current name, got %s", dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "s.json")); err != nil {
		t.Fatalf("existing data was not carried over: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy directory should be gone, stat err = %v", err)
	}
}

func TestCurrentDirectoryWinsOverLegacy(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{Name, LegacyNames[0]} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if got := Path(root); got != filepath.Join(root, Name) {
		t.Fatalf("expected the current directory, got %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, LegacyNames[0])); err != nil {
		t.Fatalf("an unrelated legacy directory must be left alone: %v", err)
	}
}
