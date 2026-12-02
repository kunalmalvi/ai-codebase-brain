package contextpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kunalmalvi/ai-codebase-brain/internal/indexer"
	"github.com/kunalmalvi/ai-codebase-brain/internal/storage"
)

func project(t *testing.T) *indexer.Indexer {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod":            "module example.com/app\n\ngo 1.23\n",
		"retry/retry.go":    "package retry\n\n// Retry runs fn with backoff.\nfunc Retry(fn func() error) error { return fn() }\n",
		"client/client.go":  "package client\n\nimport \"example.com/app/retry\"\n\n// Get performs an HTTP request with retry.\nfunc Get(url string) error { return retry.Retry(func() error { return nil }) }\n",
		"unrelated/math.go": "package unrelated\n\nfunc Sum(values []int) int { return 0 }\n",
		"big/big.go":        "package big\n\nfunc Huge() {}\n" + strings.Repeat("// padding line for size\n", 3000) + "func retryBigThing() {}\n",
	}
	for rel, content := range files {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx := indexer.New(root, 2, storage.NewMemoryStorage())
	t.Cleanup(func() { _ = idx.Close() })
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestBuildRespectsBudgetAndRelevance(t *testing.T) {
	idx := project(t)
	result, err := Build(idx, Request{Task: "add retry to the http client", Budget: 1500})
	if err != nil {
		t.Fatal(err)
	}
	if result.Used > result.Budget {
		t.Fatalf("used %d tokens of a %d budget", result.Used, result.Budget)
	}
	if len(result.Entries) == 0 {
		t.Fatal("expected relevant files")
	}
	paths := make([]string, 0, len(result.Entries))
	for _, entry := range result.Entries {
		paths = append(paths, entry.Path)
		if entry.Path == "unrelated/math.go" {
			t.Fatalf("unrelated file included: %v", paths)
		}
	}
	if paths[0] != "client/client.go" && paths[0] != "retry/retry.go" {
		t.Fatalf("expected the client or retry file first, got %v", paths)
	}
}

func TestAnchorComesFirstWithItsImports(t *testing.T) {
	idx := project(t)
	result, err := Build(idx, Request{Anchor: "client/client.go", Budget: 4000})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) < 2 || result.Entries[0].Path != "client/client.go" || result.Entries[0].Mode != ModeFull {
		t.Fatalf("anchor must be first and complete: %+v", result.Entries)
	}
	if result.Entries[1].Path != "retry/retry.go" {
		t.Fatalf("anchor's import should follow it, got %+v", result.Entries)
	}
	if _, err := Build(idx, Request{Anchor: "missing.go"}); err == nil {
		t.Fatal("an anchor that is not indexed must be an error")
	}
}

func TestLargeFilesBecomeExcerpts(t *testing.T) {
	idx := project(t)
	result, err := Build(idx, Request{Task: "retryBigThing", Budget: 1200, MaxFiles: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 1 || result.Entries[0].Path != "big/big.go" || result.Entries[0].Mode != ModeExcerpt {
		t.Fatalf("expected an excerpt of big/big.go, got %+v", result.Entries)
	}
	if !strings.Contains(result.Entries[0].Body, "retryBigThing") {
		t.Fatal("the excerpt must contain the matching line")
	}
	rendered := Render(result)
	if !strings.Contains(rendered, "```go") || !strings.Contains(rendered, "big/big.go") {
		t.Fatalf("unexpected rendering:\n%s", rendered)
	}
}
