package indexer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/storage"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ageFiles moves every file's mtime outside the racy window so unchanged
// files take the stat-only fast path.
func ageFiles(t *testing.T, root string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			return os.Chtimes(path, old, old)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func sampleProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example.com/app\n\ngo 1.23\n")
	writeFile(t, root, "main.go", `package main

import "example.com/app/lib"

func main() { println(lib.Add(1, 2)) }
`)
	writeFile(t, root, "lib/util.go", `package lib

// Add returns the sum of two integers.
func Add(a, b int) int { return a + b }
`)
	writeFile(t, root, "web/auth.ts", `import { hash } from "./crypto";

export function loginUser(user: string, password: string) {
  return fetch("/api/login", { method: "POST" });
}
`)
	writeFile(t, root, "web/crypto.ts", "export function hash(value: string) { return value; }\n")
	writeFile(t, root, "README.md", "not indexed\n")
	return root
}

func newTestIndexer(t *testing.T, root string) *Indexer {
	t.Helper()
	idx := New(root, 2, storage.NewMemoryStorage())
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

func TestIndexFindsSupportedFiles(t *testing.T) {
	idx := newTestIndexer(t, sampleProject(t))
	result, err := idx.Index("")
	if err != nil {
		t.Fatal(err)
	}
	if result.Files != 4 || result.Added != 4 {
		t.Fatalf("expected 4 added files, got %+v", result)
	}
	if _, ok := idx.GetFileInfo("README.md"); ok {
		t.Fatal("markdown files must not be indexed")
	}
}

func TestSearchRanksSymbolDefinitionFirst(t *testing.T) {
	idx := newTestIndexer(t, sampleProject(t))
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	results := idx.Search(SearchOptions{Query: "Add"})
	if len(results) == 0 || results[0].FilePath != "lib/util.go" {
		t.Fatalf("expected lib/util.go first, got %+v", results)
	}
	if results[0].Symbol != "Add" || results[0].Line != 4 {
		t.Fatalf("expected symbol Add at line 4, got %q line %d", results[0].Symbol, results[0].Line)
	}
	if len(results[0].Lines) == 0 {
		t.Fatal("expected matching lines")
	}
}

func TestSearchMultiWordQuery(t *testing.T) {
	idx := newTestIndexer(t, sampleProject(t))
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	results := idx.Search(SearchOptions{Query: "login user password"})
	if len(results) == 0 || results[0].FilePath != "web/auth.ts" {
		t.Fatalf("expected web/auth.ts first, got %+v", results)
	}
	if results[0].Symbol != "loginUser" {
		t.Fatalf("expected loginUser symbol, got %q", results[0].Symbol)
	}
}

func TestSearchScopeAndGlob(t *testing.T) {
	idx := newTestIndexer(t, sampleProject(t))
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	for _, result := range idx.Search(SearchOptions{Query: "function", Scope: "web"}) {
		if !strings.HasPrefix(result.FilePath, "web/") {
			t.Fatalf("result outside scope: %s", result.FilePath)
		}
	}
	glob := idx.Search(SearchOptions{Query: "*.ts"})
	if len(glob) != 2 {
		t.Fatalf("expected 2 TypeScript files, got %+v", glob)
	}
	if got := idx.Search(SearchOptions{Query: "web/**/*.ts"}); len(got) != 2 {
		t.Fatalf("expected ** glob to match 2 files, got %+v", got)
	}
	if got := idx.Search(SearchOptions{Query: "anything", Scope: "../outside"}); len(got) != 0 {
		t.Fatalf("scope outside the project must return nothing, got %+v", got)
	}
}

func TestRelatedFilesInBothDirections(t *testing.T) {
	idx := newTestIndexer(t, sampleProject(t))
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	deps := idx.GetRelated("main.go", 1, "dependencies")
	if len(deps) != 1 || deps[0].FilePath != "lib/util.go" {
		t.Fatalf("main.go dependencies: %+v", deps)
	}
	users := idx.GetRelated("lib/util.go", 1, "dependents")
	if len(users) != 1 || users[0].FilePath != "main.go" || users[0].Type != "dependent" {
		t.Fatalf("lib/util.go dependents: %+v", users)
	}
	writeFile(t, idx.Root(), "lib/util_test.go", "package lib\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {}\n")
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	if deps := idx.GetRelated("main.go", 1, "dependencies"); len(deps) != 1 || deps[0].FilePath != "lib/util.go" {
		t.Fatalf("a package import must not resolve to _test.go files: %+v", deps)
	}
	tsDeps := idx.GetRelated("web/auth.ts", 1, "both")
	if len(tsDeps) != 1 || tsDeps[0].FilePath != "web/crypto.ts" {
		t.Fatalf("relative TS import not resolved: %+v", tsDeps)
	}
}

func TestRescanOfUnchangedProjectDoesNoWork(t *testing.T) {
	root := sampleProject(t)
	idx := newTestIndexer(t, root)
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	ageFiles(t, root)
	if _, err := idx.Index(""); err != nil { // record aged mtimes
		t.Fatal(err)
	}
	result, err := idx.Index("")
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed() || result.Unchanged != 4 {
		t.Fatalf("expected an unchanged rescan, got %+v", result)
	}
}

func TestRescanDetectsEditsAdditionsAndDeletions(t *testing.T) {
	root := sampleProject(t)
	idx := newTestIndexer(t, root)
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "lib/util.go", "package lib\n\nfunc Subtract(a, b int) int { return a - b }\n")
	writeFile(t, root, "lib/extra.go", "package lib\n\nfunc Multiply(a, b int) int { return a * b }\n")
	if err := os.Remove(filepath.Join(root, "web/crypto.ts")); err != nil {
		t.Fatal(err)
	}
	result, err := idx.Index("")
	if err != nil {
		t.Fatal(err)
	}
	if result.Added != 1 || result.Updated != 1 || result.Removed != 1 {
		t.Fatalf("unexpected rescan result: %+v", result)
	}
	if got := idx.Search(SearchOptions{Query: "Subtract"}); len(got) == 0 || got[0].FilePath != "lib/util.go" {
		t.Fatalf("edited content not searchable: %+v", got)
	}
	if got := idx.Search(SearchOptions{Query: "Add"}); len(got) > 0 && got[0].Symbol == "Add" {
		t.Fatalf("stale symbol still indexed: %+v", got)
	}
	if _, ok := idx.GetFileInfo("web/crypto.ts"); ok {
		t.Fatal("deleted file still indexed")
	}
	if related := idx.GetRelated("web/auth.ts", 1, "dependencies"); len(related) != 0 {
		t.Fatalf("dependency on a deleted file remains: %+v", related)
	}
}

func TestEnsureFreshHonorsInterval(t *testing.T) {
	root := sampleProject(t)
	idx := newTestIndexer(t, root)
	if err := idx.EnsureFresh(time.Hour); err != nil {
		t.Fatal(err)
	}
	if idx.NodeCount() != 4 {
		t.Fatalf("first EnsureFresh must scan, got %d files", idx.NodeCount())
	}
	writeFile(t, root, "lib/new.go", "package lib\n\nfunc Brand() {}\n")
	if err := idx.EnsureFresh(time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.GetFileInfo("lib/new.go"); ok {
		t.Fatal("a fresh index must not rescan before the interval")
	}
	if err := idx.EnsureFresh(0); err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.GetFileInfo("lib/new.go"); !ok {
		t.Fatal("EnsureFresh(0) must rescan")
	}
}

func TestScopedIndexLeavesOtherDirectoriesAlone(t *testing.T) {
	root := sampleProject(t)
	idx := newTestIndexer(t, root)
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "web/new.ts", "export const fresh = 1;\n")
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
		t.Fatal(err)
	}
	result, err := idx.Index("web")
	if err != nil {
		t.Fatal(err)
	}
	if result.Added != 1 || result.Removed != 0 {
		t.Fatalf("scoped scan result: %+v", result)
	}
	if _, ok := idx.GetFileInfo("main.go"); !ok {
		t.Fatal("a scoped scan must not touch files outside its directory")
	}
	if _, err := idx.Index("../"); err == nil {
		t.Fatal("indexing outside the project must fail")
	}
}

func TestSkipsBinaryMinifiedAndLargeFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "ok.js", "export function ok() {}\n")
	writeFile(t, root, "binary.js", "abc\x00def")
	writeFile(t, root, "bundle.min.js", strings.Repeat("var a=1;", 4000))
	writeFile(t, root, "huge.js", strings.Repeat("// filler line\n", MaxFileSize/10))
	writeFile(t, root, "node_modules/dep/index.js", "export const dep = 1;\n")
	idx := newTestIndexer(t, root)
	result, err := idx.Index("")
	if err != nil {
		t.Fatal(err)
	}
	if result.Files != 1 {
		t.Fatalf("expected only ok.js, got %+v", idx.Files(0))
	}
}

func TestBrokenSourceStaysSearchable(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "broken.go", "package broken\n\nfunc Working() {}\n\nfunc Broken( {\n\tneedle := 1\n")
	idx := newTestIndexer(t, root)
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	if got := idx.Search(SearchOptions{Query: "needle"}); len(got) != 1 {
		t.Fatalf("file with a syntax error must stay searchable: %+v", got)
	}
}

func TestRespectsGitignore(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := sampleProject(t)
	writeFile(t, root, ".gitignore", "generated/\n")
	writeFile(t, root, "generated/out.go", "package generated\n")
	writeFile(t, root, "build/tool.go", "package build\n")
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, output)
	}
	idx := newTestIndexer(t, root)
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.GetFileInfo("generated/out.go"); ok {
		t.Fatal("gitignored file was indexed")
	}
	if _, ok := idx.GetFileInfo("build/tool.go"); !ok {
		t.Fatal("a non-ignored build/ directory in a git repo must be indexed")
	}
	if err := idx.UpdateFiles([]string{filepath.Join(root, "generated/out.go")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.GetFileInfo("generated/out.go"); ok {
		t.Fatal("watcher updates must respect .gitignore")
	}
}

func TestUpdateAndRemoveFiles(t *testing.T) {
	root := sampleProject(t)
	idx := newTestIndexer(t, root)
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "lib/more.go", "package lib\n\nfunc More() {}\n")
	if err := idx.UpdateFiles([]string{filepath.Join(root, "lib/more.go")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.GetFileInfo("lib/more.go"); !ok {
		t.Fatal("UpdateFiles did not add the file")
	}
	if err := idx.RemovePrefix(filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	for _, file := range idx.Files(0) {
		if strings.HasPrefix(file.Path, "lib/") {
			t.Fatalf("RemovePrefix left %s", file.Path)
		}
	}
}

func TestPersistedIndexSurvivesRestart(t *testing.T) {
	root := sampleProject(t)
	store := storage.NewMemoryStorage()
	first := New(root, 2, store)
	if _, err := first.Index(""); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// MemoryStorage is not "persistent", so persist via Badger for this check.
	badgerStore, err := storage.NewBadgerStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	second := New(root, 2, badgerStore)
	if _, err := second.Index(""); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storage.NewBadgerStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	third := New(root, 2, reopened)
	defer third.Close()
	if third.NodeCount() != 4 {
		t.Fatalf("expected 4 files loaded from disk, got %d", third.NodeCount())
	}
	if got := third.Search(SearchOptions{Query: "Add"}); len(got) == 0 || got[0].FilePath != "lib/util.go" {
		t.Fatalf("loaded index is not searchable: %+v", got)
	}
}

func TestSecondProcessFallsBackToMemory(t *testing.T) {
	root := sampleProject(t)
	holder, err := storage.NewBadgerStorage(root)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	store, openErr := storage.Open(root)
	if openErr == nil {
		t.Fatal("expected the locked index to fail to open")
	}
	idx := New(root, 2, store)
	defer idx.Close()
	if _, err := idx.Index(""); err != nil {
		t.Fatalf("indexing must still work in memory: %v", err)
	}
	if idx.Status().Persistent {
		t.Fatal("status must report that persistence is off")
	}
}

func TestConcurrentSearchesDuringUpdates(t *testing.T) {
	root := sampleProject(t)
	idx := newTestIndexer(t, root)
	if _, err := idx.Index(""); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				idx.Search(SearchOptions{Query: "Add lib"})
				idx.GetRelated("main.go", 2, "both")
				idx.Stats()
			}
		}()
	}
	for i := 0; i < 20; i++ {
		writeFile(t, root, fmt.Sprintf("lib/gen%d.go", i), fmt.Sprintf("package lib\n\nfunc Gen%d() {}\n", i))
		if i%2 == 0 {
			if _, err := idx.Index(""); err != nil {
				t.Fatal(err)
			}
		} else if err := idx.UpdateFiles([]string{filepath.Join(root, fmt.Sprintf("lib/gen%d.go", i))}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if idx.NodeCount() != 24 {
		t.Fatalf("expected 24 files, got %d", idx.NodeCount())
	}
}

func TestResolvePath(t *testing.T) {
	idx := newTestIndexer(t, t.TempDir())
	cases := map[string]string{
		"a/b.go":                       "a/b.go",
		"./a/../c.go":                  "c.go",
		filepath.Join(idx.Root(), "x"): "x",
	}
	for input, want := range cases {
		got, err := idx.ResolvePath(input)
		if err != nil || got != want {
			t.Fatalf("ResolvePath(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	outside := filepath.Join(t.TempDir(), "elsewhere.go")
	for _, bad := range []string{"../escape.go", outside, ""} {
		if _, err := idx.ResolvePath(bad); err == nil {
			t.Fatalf("ResolvePath(%q) must fail", bad)
		}
	}
}

func TestBuildTermsSplitsIdentifiersAndStems(t *testing.T) {
	terms, tokens := buildTerms("how are sessions persisted in handleIndexProject", nil)
	want := map[string]bool{"session": false, "persist": false, "handleindexproject": false, "index": false}
	for _, term := range terms {
		if _, ok := want[term.text]; ok {
			want[term.text] = true
		}
		if term.text == "how" || term.text == "are" {
			t.Fatalf("stop word %q kept", term.text)
		}
	}
	for text, found := range want {
		if !found {
			t.Fatalf("missing term %q in %+v", text, terms)
		}
	}
	if len(tokens) != 3 {
		t.Fatalf("expected 3 primary tokens, got %v", tokens)
	}
}
