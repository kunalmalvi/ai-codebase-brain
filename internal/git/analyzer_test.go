package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// testRepo creates a repository with identity set per command, so tests never
// touch global git configuration.
type testRepo struct {
	t    *testing.T
	root string
}

func newTestRepo(t *testing.T) *testRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := &testRepo{t: t, root: t.TempDir()}
	repo.git("init", "-q", "-b", "main")
	return repo
}

func (r *testRepo) git(args ...string) string {
	r.t.Helper()
	full := append([]string{"-c", "user.name=Test User", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = r.root
	output, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func (r *testRepo) write(rel, content string) {
	r.t.Helper()
	full := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *testRepo) commit(message string) string {
	r.git("add", "-A")
	r.git("commit", "-q", "-m", message)
	return r.git("rev-parse", "HEAD")
}

func TestCommitsAndHistory(t *testing.T) {
	repo := newTestRepo(t)
	repo.write("a.go", "package a\n")
	repo.commit("first | with a pipe")
	repo.write("a.go", "package a\n\nfunc A() {}\n")
	repo.write("b.go", "package a\n")
	head := repo.commit("second")

	analyzer, err := NewGitAnalyzer(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	commits, err := analyzer.GetCommits(10)
	if err != nil || len(commits) != 2 {
		t.Fatalf("commits: %v %+v", err, commits)
	}
	if commits[0].Hash != head || commits[1].Message != "first | with a pipe" || commits[0].Author != "Test User" {
		t.Fatalf("commit parsing: %+v", commits)
	}
	history, err := analyzer.GetFileHistory("a.go", 10)
	if err != nil || len(history) != 2 {
		t.Fatalf("file history: %v %+v", err, history)
	}
	found, err := analyzer.SearchCommits("PIPE", 10)
	if err != nil || len(found) != 1 {
		t.Fatalf("case-insensitive commit search: %v %+v", err, found)
	}
	contributors, err := analyzer.GetContributors()
	if err != nil || contributors["Test User"] != 2 {
		t.Fatalf("contributors: %v %+v", err, contributors)
	}
}

func TestChangedFilesIncludingShortHashAndMerge(t *testing.T) {
	repo := newTestRepo(t)
	repo.write("base.go", "package a\n")
	root := repo.commit("root")
	repo.git("checkout", "-q", "-b", "feature")
	repo.write("feature.go", "package a\n")
	repo.commit("feature work")
	repo.git("checkout", "-q", "main")
	repo.write("main_only.go", "package a\n")
	repo.commit("main work")
	repo.git("merge", "-q", "--no-ff", "-m", "merge feature", "feature")

	analyzer, err := NewGitAnalyzer(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	rootChanges, err := analyzer.GetChangedFiles(root[:7])
	if err != nil || len(rootChanges) != 1 || rootChanges[0].File != "base.go" || rootChanges[0].Type != "added" {
		t.Fatalf("root commit by short hash: %v %+v", err, rootChanges)
	}
	mergeChanges, err := analyzer.GetChangedFiles("HEAD")
	if err != nil || len(mergeChanges) != 1 || mergeChanges[0].File != "feature.go" {
		t.Fatalf("merge commit must list what it brought in: %v %+v", err, mergeChanges)
	}
}

func TestDiffModes(t *testing.T) {
	repo := newTestRepo(t)
	repo.write("a.go", "package a\n")
	repo.write("b.go", "package b\n")
	repo.commit("root")
	repo.write("a.go", "package a\n\n// changed in commit\n")
	repo.commit("edit a")
	repo.write("b.go", "package b\n\n// uncommitted\n")

	analyzer, err := NewGitAnalyzer(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	last, err := analyzer.GetDiff("", "")
	if err != nil || !strings.Contains(last, "changed in commit") || strings.Contains(last, "uncommitted") {
		t.Fatalf("default diff must show the last commit: %v\n%s", err, last)
	}
	working, err := analyzer.GetDiff("", WorkingTree)
	if err != nil || !strings.Contains(working, "uncommitted") {
		t.Fatalf("WORKTREE diff must show uncommitted changes: %v\n%s", err, working)
	}
	scoped, err := analyzer.GetDiff("HEAD~1", WorkingTree, "a.go")
	if err != nil || strings.Contains(scoped, "uncommitted") || !strings.Contains(scoped, "changed in commit") {
		t.Fatalf("path-limited diff: %v\n%s", err, scoped)
	}
	rootDiff, err := analyzer.GetDiff("", "HEAD~1")
	if err != nil || !strings.Contains(rootDiff, "package a") {
		t.Fatalf("diff of the root commit: %v\n%s", err, rootDiff)
	}
}

func TestRejectsOptionInjectionAndEscapes(t *testing.T) {
	repo := newTestRepo(t)
	repo.write("a.go", "package a\n")
	repo.commit("root")
	analyzer, err := NewGitAnalyzer(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := analyzer.GetDiff("--output=/tmp/pwned", "HEAD"); err == nil {
		t.Fatal("option-like ref must be rejected")
	}
	if _, err := analyzer.GetChangedFiles("--help"); err == nil {
		t.Fatal("option-like commit must be rejected")
	}
	if _, err := analyzer.GetFileHistory("../outside.go", 5); err == nil {
		t.Fatal("paths outside the repository must be rejected")
	}
	if _, err := analyzer.GetDiff("", "HEAD", "/etc/passwd"); err == nil {
		t.Fatal("absolute diff paths must be rejected")
	}
}

func TestParseNameStatusHandlesRenames(t *testing.T) {
	output := "M\x00a.go\x00R100\x00old.go\x00new.go\x00D\x00gone.go\x00"
	changes := parseNameStatus(output)
	if len(changes) != 3 || changes[1].Type != "renamed" || changes[1].File != "new.go" || changes[2].Type != "deleted" {
		t.Fatalf("unexpected parse: %+v", changes)
	}
}

func TestNotARepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	// GIT_CEILING_DIRECTORIES stops discovery at the temp dir even if a
	// parent directory happens to be a repository.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	if _, err := NewGitAnalyzer(dir); err == nil {
		t.Fatal("expected an error outside a repository")
	}
}
