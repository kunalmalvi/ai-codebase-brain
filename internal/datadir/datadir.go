// Package datadir owns the per-project data directory (.ai-coder-context).
package datadir

import (
	"errors"
	"os"
	"path/filepath"
)

// Name is the directory created inside each indexed project.
const Name = ".ai-coder-context"

const gitignoreContent = "# Created by ai-codebase-brain. Holds the local index and session\n" +
	"# history, which include copies of source code and conversation text.\n*\n"

// Path returns the data directory for a project without creating it.
func Path(projectPath string) string {
	return filepath.Join(projectPath, Name)
}

// Ensure creates the data directory (and an optional subdirectory) with
// owner-only permissions. It also writes a .gitignore that ignores the whole
// directory so index data and conversations are never committed by accident.
func Ensure(projectPath string, sub ...string) (string, error) {
	root := Path(projectPath)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	ignoreFile := filepath.Join(root, ".gitignore")
	if _, err := os.Stat(ignoreFile); errors.Is(err, os.ErrNotExist) {
		// Best effort: a read-only checkout must not prevent the server from
		// starting.
		_ = os.WriteFile(ignoreFile, []byte(gitignoreContent), 0o600)
	}
	if len(sub) == 0 {
		return root, nil
	}
	dir := filepath.Join(append([]string{root}, sub...)...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}
