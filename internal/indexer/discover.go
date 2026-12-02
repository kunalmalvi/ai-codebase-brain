package indexer

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const gitListTimeout = 30 * time.Second

// alwaysSkipped directories are never indexed, even when committed.
var alwaysSkipped = map[string]bool{
	"node_modules": true,
	"vendor":       true,
	"__pycache__":  true,
}

// fallbackSkipped directories are skipped only when the project is not a git
// repository. Inside a repository, .gitignore decides; a committed package
// named "build" is real source code.
var fallbackSkipped = map[string]bool{
	"dist":     true,
	"build":    true,
	"target":   true,
	"coverage": true,
	"venv":     true,
	"env":      true,
	"out":      true,
}

// discoverFiles lists indexable files under dir as slash-separated paths
// relative to root. Inside a git repository it asks git, which applies
// .gitignore exactly; otherwise it walks the tree.
func discoverFiles(root, dir string) ([]string, bool, error) {
	files, ok := gitListFiles(root, dir)
	if !ok {
		var err error
		files, err = walkFiles(root, dir)
		if err != nil {
			return nil, false, err
		}
	}
	sort.Strings(files)
	truncated := false
	if len(files) > MaxFiles {
		files = files[:MaxFiles]
		truncated = true
	}
	return files, truncated, nil
}

func gitListFiles(root, dir string) ([]string, bool) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitListTimeout)
	defer cancel()
	scope, err := filepath.Rel(root, dir)
	if err != nil {
		return nil, false
	}
	args := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", filepath.ToSlash(scope)}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	seen := make(map[string]bool)
	files := make([]string, 0)
	for _, entry := range strings.Split(string(output), "\x00") {
		entry = strings.TrimSpace(entry)
		if entry == "" || seen[entry] {
			continue
		}
		seen[entry] = true
		if skipPath(entry) || detectLanguage(entry) == "" {
			continue
		}
		files = append(files, entry)
	}
	return files, true
}

// isGitWorkTree reports whether root is inside a git work tree.
func isGitWorkTree(root string) bool {
	if _, err := exec.LookPath("git"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--is-inside-work-tree")
	cmd.Dir = root
	output, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(output)) == "true"
}

// excluded filters paths the full scan would not list, so incremental updates
// from the file watcher agree with it.
func excluded(root string, gitRepo bool, rels []string) map[string]bool {
	result := make(map[string]bool)
	pending := make([]string, 0, len(rels))
	for _, rel := range rels {
		if skipPath(rel) || detectLanguage(rel) == "" {
			result[rel] = true
			continue
		}
		if !gitRepo {
			parts := strings.Split(rel, "/")
			for _, part := range parts[:len(parts)-1] {
				if fallbackSkipped[part] {
					result[rel] = true
					break
				}
			}
			continue
		}
		pending = append(pending, rel)
	}
	if len(pending) == 0 {
		return result
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitListTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "check-ignore", "-z", "--stdin")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(strings.Join(pending, "\x00") + "\x00")
	output, err := cmd.Output()
	if err != nil {
		// Exit status 1 means "nothing is ignored"; any other failure keeps
		// the files, and the next full scan corrects the index if needed.
		return result
	}
	for _, entry := range strings.Split(string(output), "\x00") {
		if entry != "" {
			result[entry] = true
		}
	}
	return result
}

func walkFiles(root, dir string) ([]string, error) {
	files := make([]string, 0)
	err := filepath.WalkDir(dir, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if filePath == dir {
				return walkErr
			}
			// Unreadable subdirectories are skipped rather than failing the scan.
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if filePath != dir && (isHidden(name) || alwaysSkipped[name] || fallbackSkipped[name]) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		if detectLanguage(filePath) == "" {
			return nil
		}
		rel, err := filepath.Rel(root, filePath)
		if err != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

// skipPath reports whether a project-relative path is inside an excluded
// directory.
func skipPath(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		if isHidden(part) || alwaysSkipped[part] {
			return true
		}
	}
	return false
}

func isHidden(name string) bool {
	return strings.HasPrefix(name, ".") && name != "." && name != ".."
}
