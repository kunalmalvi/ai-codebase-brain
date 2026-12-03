package watcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/indexer"
	"github.com/kunalmalvi/ai-codebase-brain/internal/storage"
)

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestWatcherKeepsIndexCurrent(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx := indexer.New(root, 2, storage.NewMemoryStorage())
	defer idx.Close()
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	watch, err := NewFileWatcher(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := watch.Start(root); err != nil {
		t.Fatal(err)
	}
	defer watch.Close()

	created := filepath.Join(root, "pkg", "new.go")
	if err := os.MkdirAll(filepath.Dir(created), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(created, []byte("package pkg\n\nfunc Fresh() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a file in a new directory to be indexed", func() bool {
		_, ok := idx.GetFileInfo(created)
		return ok
	})

	if err := os.Remove(created); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a deleted file to leave the index", func() bool {
		_, ok := idx.GetFileInfo(created)
		return !ok
	})
}

func TestIgnoreRulesAreRelativeToRoot(t *testing.T) {
	if shouldIgnore("/home/build/app", "/home/build/app/src/main.go") {
		t.Fatal("an ancestor directory name must not hide project files")
	}
	for _, ignored := range []string{".git/HEAD", ".ai-codebase-brain/index/x", ".ai-coder-context/index/x", "node_modules/a/b.js"} {
		if !shouldIgnore("/repo", "/repo/"+ignored) {
			t.Fatalf("%s must be ignored", ignored)
		}
	}
	if !shouldIgnore("/repo", "/elsewhere/file.go") {
		t.Fatal("paths outside the root must be ignored")
	}
}
