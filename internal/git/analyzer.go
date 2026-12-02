package git

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	gitTimeout   = 30 * time.Second
	commitFormat = "%H%x1f%an%x1f%ae%x1f%at%x1f%s%x1e"
)

type Commit struct {
	Hash    string
	Author  string
	Email   string
	Date    time.Time
	Message string
	Files   []string
}

type Branch struct {
	Name     string
	IsActive bool
}

type FileChange struct {
	File      string
	Type      string
	Additions int
	Deletions int
}

type RepoInfo struct {
	Root         string
	Branches     []Branch
	ActiveBranch string
	Remotes      []string
}

type GitAnalyzer struct {
	repoPath string
}

func NewGitAnalyzer(repoPath string) (*GitAnalyzer, error) {
	if _, err := runGitCommand(repoPath, "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	return &GitAnalyzer{repoPath: repoPath}, nil
}

func (g *GitAnalyzer) GetRepoInfo() (*RepoInfo, error) {
	info := &RepoInfo{
		Root:     g.repoPath,
		Branches: []Branch{},
	}
	if root, err := runGitCommand(g.repoPath, "rev-parse", "--show-toplevel"); err == nil && root != "" {
		info.Root = root
	}

	branchOutput, err := runGitCommand(g.repoPath, "branch", "-a", "--no-color")
	if err == nil {
		lines := strings.Split(branchOutput, "\n")
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			isActive := strings.HasPrefix(line, "*")
			name := strings.TrimSpace(strings.TrimPrefix(line, "*"))
			info.Branches = append(info.Branches, Branch{Name: name, IsActive: isActive})
			if isActive {
				info.ActiveBranch = name
			}
		}
	}

	remoteOutput, err := runGitCommand(g.repoPath, "remote")
	if err == nil {
		seen := make(map[string]bool)
		for _, remote := range strings.Split(remoteOutput, "\n") {
			remote = strings.TrimSpace(remote)
			if remote != "" && !seen[remote] {
				info.Remotes = append(info.Remotes, remote)
				seen[remote] = true
			}
		}
	}
	return info, nil
}

func (g *GitAnalyzer) GetCommits(limit int) ([]Commit, error) {
	limit = normalizeLimit(limit)
	output, err := runGitCommand(g.repoPath, "log", "--format="+commitFormat, "-n", strconv.Itoa(limit))
	if err != nil {
		return nil, err
	}
	return parseCommits(output, ""), nil
}

func (g *GitAnalyzer) GetFileHistory(filePath string, limit int) ([]Commit, error) {
	filePath, err := safeRepoPath(filePath)
	if err != nil {
		return nil, err
	}
	limit = normalizeLimit(limit)
	output, err := runGitCommand(g.repoPath, "log", "--follow", "--format="+commitFormat, "-n", strconv.Itoa(limit), "--", filePath)
	if err != nil {
		return nil, err
	}
	return parseCommits(output, filePath), nil
}

func (g *GitAnalyzer) GetChangedFiles(commitHash string) ([]FileChange, error) {
	resolved, err := g.resolveCommit(commitHash)
	if err != nil {
		return nil, err
	}
	parents, err := runGitCommand(g.repoPath, "rev-list", "--parents", "-n", "1", resolved)
	if err != nil {
		return nil, err
	}
	var output string
	if len(strings.Fields(parents)) > 2 {
		// Merge commit: report what it brought in relative to its first parent.
		output, err = runGitCommand(g.repoPath, "diff", "--name-status", "-z", "--no-renames", resolved+"^1", resolved, "--")
	} else {
		output, err = runGitCommand(g.repoPath, "diff-tree", "--root", "--no-commit-id", "--name-status", "-r", "-z", resolved, "--")
	}
	if err != nil {
		return nil, err
	}
	return parseNameStatus(output), nil
}

// WorkingTree is the special "to" value that diffs against uncommitted files.
const WorkingTree = "WORKTREE"

// GetDiff returns a unified diff. With no refs it shows the last commit. A
// "to" of WORKTREE (or "working") diffs "from" (default HEAD) against the
// working tree, including staged and unstaged changes. Paths limit the diff
// to files or directories relative to the project.
func (g *GitAnalyzer) GetDiff(from, to string, paths ...string) (string, error) {
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	pathArgs := make([]string, 0, len(paths)+1)
	pathArgs = append(pathArgs, "--")
	for _, p := range paths {
		safe, err := safeRepoPath(p)
		if err != nil {
			return "", err
		}
		pathArgs = append(pathArgs, safe)
	}
	diffArgs := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color"}

	if strings.EqualFold(to, WorkingTree) || strings.EqualFold(to, "working") {
		if from == "" {
			from = "HEAD"
		}
		resolvedFrom, err := g.resolveCommit(from)
		if err != nil {
			return "", err
		}
		return runGitCommand(g.repoPath, append(append(diffArgs, resolvedFrom), pathArgs...)...)
	}

	if from == "" && to == "" {
		to = "HEAD"
	}
	if to == "" {
		to = "HEAD"
	}
	resolvedTo, err := g.resolveCommit(to)
	if err != nil {
		return "", err
	}
	if from == "" {
		parent, parentErr := g.resolveCommit(resolvedTo + "^")
		if parentErr != nil {
			// Root commit: show it against the empty tree.
			args := append([]string{"show", "--format=", "--patch", "--no-ext-diff", "--no-color", resolvedTo}, pathArgs...)
			return runGitCommand(g.repoPath, args...)
		}
		from = parent
	}
	resolvedFrom, err := g.resolveCommit(from)
	if err != nil {
		return "", err
	}
	return runGitCommand(g.repoPath, append(append(diffArgs, resolvedFrom, resolvedTo), pathArgs...)...)
}

func (g *GitAnalyzer) GetCurrentChanges() (string, error) {
	return runGitCommand(g.repoPath, "status", "--short")
}

func (g *GitAnalyzer) GetStagedChanges() (string, error) {
	return runGitCommand(g.repoPath, "diff", "--cached", "--stat")
}

func (g *GitAnalyzer) GetBlame(filePath string) (string, error) {
	filePath, err := safeRepoPath(filePath)
	if err != nil {
		return "", err
	}
	return runGitCommand(g.repoPath, "blame", "--line-porcelain", "--", filePath)
}

func (g *GitAnalyzer) GetContributors() (map[string]int, error) {
	output, err := runGitCommand(g.repoPath, "log", "--format=%an%x1f%ae")
	if err != nil {
		return nil, err
	}
	contributors := make(map[string]int)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\x1f", 2)
		name := strings.TrimSpace(parts[0])
		if name == "" {
			continue
		}
		contributors[name]++
	}
	return contributors, nil
}

func (g *GitAnalyzer) SearchCommits(query string, limit int) ([]Commit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("search query is required")
	}
	limit = normalizeLimit(limit)
	output, err := runGitCommand(g.repoPath, "log", "--all", "-i", "--grep="+query, "--format="+commitFormat, "-n", strconv.Itoa(limit))
	if err != nil {
		return nil, err
	}
	return parseCommits(output, ""), nil
}

func (g *GitAnalyzer) GetRecentChanges(days int) ([]Commit, error) {
	if days <= 0 {
		days = 7
	}
	if days > 3650 {
		days = 3650
	}
	since := fmt.Sprintf("--since=%d.days.ago", days)
	output, err := runGitCommand(g.repoPath, "log", "--format="+commitFormat, since)
	if err != nil {
		return nil, err
	}
	return parseCommits(output, ""), nil
}

func (g *GitAnalyzer) resolveCommit(revision string) (string, error) {
	revision = strings.TrimSpace(revision)
	if revision == "" {
		return "", fmt.Errorf("commit reference is required")
	}
	if !validRevision(revision) {
		return "", fmt.Errorf("invalid commit reference: %s", revision)
	}
	output, err := runGitCommand(g.repoPath, "rev-parse", "--verify", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("cannot resolve commit %q: %w", revision, err)
	}
	hash := strings.TrimSpace(output)
	if hash == "" {
		return "", fmt.Errorf("cannot resolve commit %q", revision)
	}
	return hash, nil
}

func parseCommits(output, filePath string) []Commit {
	commits := make([]Commit, 0)
	for _, record := range strings.Split(output, "\x1e") {
		record = strings.Trim(record, "\r\n")
		if strings.TrimSpace(record) == "" {
			continue
		}
		parts := strings.Split(record, "\x1f")
		if len(parts) < 5 {
			continue
		}
		timestamp, err := strconv.ParseInt(strings.TrimSpace(parts[3]), 10, 64)
		if err != nil {
			continue
		}
		commit := Commit{
			Hash:    strings.TrimSpace(parts[0]),
			Author:  strings.TrimSpace(parts[1]),
			Email:   strings.TrimSpace(parts[2]),
			Date:    time.Unix(timestamp, 0),
			Message: strings.Join(parts[4:], "\x1f"),
		}
		if filePath != "" {
			commit.Files = []string{filePath}
		}
		commits = append(commits, commit)
	}
	return commits
}

func parseNameStatus(output string) []FileChange {
	tokens := strings.Split(output, "\x00")
	changes := make([]FileChange, 0)
	for index := 0; index < len(tokens); {
		status := strings.TrimSpace(tokens[index])
		index++
		if status == "" {
			continue
		}
		if index >= len(tokens) {
			break
		}
		changeType := "modified"
		filePath := tokens[index]
		index++
		switch status[0] {
		case 'A':
			changeType = "added"
		case 'D':
			changeType = "deleted"
		case 'R':
			changeType = "renamed"
			if index < len(tokens) {
				filePath = tokens[index]
				index++
			}
		case 'C':
			changeType = "copied"
			if index < len(tokens) {
				filePath = tokens[index]
				index++
			}
		case 'T':
			changeType = "type_changed"
		}
		if filePath != "" {
			changes = append(changes, FileChange{File: filePath, Type: changeType})
		}
	}
	return changes
}

func validRevision(revision string) bool {
	if revision == "" || strings.HasPrefix(revision, "-") {
		return false
	}
	for _, r := range revision {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' || r == '"' || strings.ContainsRune("'`$;&|<>", r) {
			return false
		}
	}
	return true
}

func safeRepoPath(filePath string) (string, error) {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return "", fmt.Errorf("file path is required")
	}
	// Reject rooted paths on every OS ("/etc" is not absolute on Windows).
	if filepath.IsAbs(filePath) || strings.HasPrefix(filePath, "/") || strings.HasPrefix(filePath, `\`) || filepath.VolumeName(filePath) != "" {
		return "", fmt.Errorf("file path must be relative to the repository")
	}
	if strings.HasPrefix(filePath, "-") {
		return "", fmt.Errorf("file path must not start with '-'")
	}
	cleaned := filepath.Clean(filePath)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("file path must stay within the repository")
	}
	return filepath.ToSlash(cleaned), nil
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return 10
	}
	if limit > 200 {
		return 200
	}
	return limit
}

func runGitCommand(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("git command timed out after %s", gitTimeout)
	}
	if err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			return "", err
		}
		return "", fmt.Errorf("git command failed: %s", message)
	}
	return strings.TrimSpace(string(output)), nil
}
