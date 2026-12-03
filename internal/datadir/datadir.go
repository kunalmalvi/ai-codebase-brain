// Package datadir owns the per-project data directory (.ai-codebase-brain).
package datadir

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/kunalmalvi/ai-codebase-brain/internal/logger"
)

// Name is the directory created inside each indexed project.
const Name = ".ai-codebase-brain"

// LegacyNames are directory names used by earlier versions. An existing
// legacy directory is renamed to Name the first time the server starts.
var LegacyNames = []string{".ai-coder-context"}

const gitignoreContent = "# Created by ai-codebase-brain. Holds the local index and session\n" +
	"# history, which include copies of source code and conversation text.\n*\n"

// migrateMu serializes migration within one process. Across processes,
// rename is atomic: one process wins and the others see the new directory.
var migrateMu sync.Mutex

// Path returns the data directory for a project without creating it. When
// only a legacy directory exists, Path moves it to the current name. If
// another server is using the legacy directory, or the move fails, Path
// returns the legacy directory so nothing breaks and no data is lost; the
// move happens on a later start.
func Path(projectPath string) string {
	migrateMu.Lock()
	defer migrateMu.Unlock()
	current := filepath.Join(projectPath, Name)
	if isDir(current) {
		return current
	}
	for _, legacyName := range LegacyNames {
		legacy := filepath.Join(projectPath, legacyName)
		if !isDir(legacy) {
			continue
		}
		// Moving the folder while an older server is running would break
		// that server's writes, so wait until it has stopped.
		if indexInUse(filepath.Join(legacy, "index")) {
			logger.Info("%s is in use by another server; using it in place until that server stops", legacy)
			return legacy
		}
		err := os.Rename(legacy, current)
		if err == nil {
			logger.Info("moved %s to %s", legacy, current)
			return current
		}
		// Another process may have moved it first.
		if isDir(current) {
			return current
		}
		logger.Warn("could not move %s to %s (%v); using the old location", legacy, current, err)
		return legacy
	}
	return current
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

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
