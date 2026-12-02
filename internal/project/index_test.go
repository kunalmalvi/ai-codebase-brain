package project

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestTwoProcessesShareHistory(t *testing.T) {
	dir := t.TempDir()
	first, err := NewIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.RegisterProject("/work/alpha", "Go", "fixed login"); err != nil {
		t.Fatal(err)
	}
	if err := second.RecordSession("/work/beta", "Python"); err != nil {
		t.Fatal(err)
	}
	projects := first.GetRecentProjects(10)
	if len(projects) != 2 {
		t.Fatalf("each instance must see the other's writes, got %+v", projects)
	}
	if projects[0].Name != "beta" {
		t.Fatalf("expected the most recently active project first, got %+v", projects)
	}
	if found := second.SearchProjects("login"); len(found) != 1 || found[0].Name != "alpha" {
		t.Fatalf("search by last work failed: %+v", found)
	}
}

func TestConcurrentUpdatesAreNotLost(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		index, err := NewIndex(dir)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if err := index.RecordSession("/work/shared", "Go"); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	index, _ := NewIndex(dir)
	project, ok := index.GetProject("/work/shared")
	if !ok || project.SessionCount != 40 {
		t.Fatalf("expected 40 sessions, got %+v", project)
	}
}

func TestStaleLockIsRecovered(t *testing.T) {
	dir := t.TempDir()
	index, err := NewIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "projects.lock")
	if err := os.WriteFile(lock, []byte("12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	if err := index.RecordIndex("/work/gamma", "Rust", 12); err != nil {
		t.Fatalf("a lock left by a crashed process must not block writes: %v", err)
	}
	project, ok := index.GetProject("/work/gamma")
	if !ok || project.IndexedFiles != 12 || project.LastIndexed.IsZero() {
		t.Fatalf("index record missing: %+v", project)
	}
}

func TestCorruptHistoryIsReported(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "projects.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewIndex(dir); err == nil {
		t.Fatal("a corrupt history file must be reported, not silently overwritten")
	}
}
