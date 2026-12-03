package datadir_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dgraph-io/badger/v4"
	"github.com/kunalmalvi/ai-codebase-brain/internal/datadir"
)

// TestLegacyFolderInUseIsNotMoved simulates an older server that still has
// its index open in the legacy folder.
func TestLegacyFolderInUseIsNotMoved(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, datadir.LegacyNames[0])
	db, err := badger.Open(badger.DefaultOptions(filepath.Join(legacy, "index")).WithLogger(nil))
	if err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS != "windows" {
		if got := datadir.Path(root); got != legacy {
			t.Fatalf("a folder in use must be used in place, got %s", got)
		}
	}
	if _, err := os.Stat(filepath.Join(legacy, "index")); err != nil {
		t.Fatalf("the folder in use must stay where it is: %v", err)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// Windows can release file handles a moment after Close returns.
	want := filepath.Join(root, datadir.Name)
	got := ""
	for attempt := 0; attempt < 40; attempt++ {
		if got = datadir.Path(root); got == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("after the other server stops, the folder should move, got %s", got)
}
