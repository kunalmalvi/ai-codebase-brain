// Package project keeps a small history of the projects this server has
// worked on. It lives in a user-level directory shared by every server
// process, so one project's server can list the others.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	fileVersion = 1
	lockTimeout = 3 * time.Second
	// staleLock: a lock file older than this was left by a crashed process.
	staleLock = 15 * time.Second
)

type Project struct {
	Path         string    `json:"path"`
	Name         string    `json:"name"`
	Language     string    `json:"language"`
	LastWork     string    `json:"last_work,omitempty"`
	SessionCount int       `json:"session_count"`
	LastSession  time.Time `json:"last_session,omitempty"`
	LastIndexed  time.Time `json:"last_indexed,omitempty"`
	IndexedFiles int       `json:"indexed_files,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Index is safe for concurrent use within a process and across processes:
// every write re-reads the file under a lock and replaces it atomically.
type Index struct {
	mu       sync.Mutex
	filePath string
	lockPath string
}

type diskIndex struct {
	Version  int        `json:"version"`
	Projects []*Project `json:"projects"`
}

// DefaultDir returns the user-level history directory.
func DefaultDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return "", fmt.Errorf("cannot determine a history directory: %v", err)
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "ai-codebase-brain"), nil
}

func NewIndex(storageDir string) (*Index, error) {
	if err := os.MkdirAll(storageDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create project history directory: %w", err)
	}
	index := &Index{
		filePath: filepath.Join(storageDir, "projects.json"),
		lockPath: filepath.Join(storageDir, "projects.lock"),
	}
	if _, err := index.read(); err != nil {
		return nil, err
	}
	return index, nil
}

// RegisterProject records a project and, optionally, a note about recent work.
func (i *Index) RegisterProject(projectPath, language, lastWork string) error {
	return i.update(projectPath, func(project *Project) {
		if language != "" {
			project.Language = language
		}
		if lastWork != "" {
			project.LastWork = truncate(lastWork, 500)
		}
	})
}

// RecordIndex records a completed index of the project.
func (i *Index) RecordIndex(projectPath, language string, files int) error {
	return i.update(projectPath, func(project *Project) {
		if language != "" {
			project.Language = language
		}
		project.LastIndexed = time.Now().UTC()
		project.IndexedFiles = files
	})
}

// RecordSession increments the project's session count.
func (i *Index) RecordSession(projectPath, language string) error {
	return i.update(projectPath, func(project *Project) {
		if language != "" {
			project.Language = language
		}
		project.SessionCount++
		project.LastSession = time.Now().UTC()
	})
}

func (i *Index) GetRecentProjects(limit int) []Project {
	projects, err := i.read()
	if err != nil || limit <= 0 {
		return []Project{}
	}
	list := values(projects)
	sortProjects(list)
	if len(list) > limit {
		list = list[:limit]
	}
	return list
}

func (i *Index) SearchProjects(query string) []Project {
	query = strings.ToLower(strings.TrimSpace(query))
	projects, err := i.read()
	if query == "" || err != nil {
		return []Project{}
	}
	matches := make([]Project, 0)
	for _, project := range values(projects) {
		haystack := strings.ToLower(strings.Join([]string{project.Name, project.Path, project.Language, project.LastWork}, " "))
		if strings.Contains(haystack, query) {
			matches = append(matches, project)
		}
	}
	sortProjects(matches)
	return matches
}

func (i *Index) GetProject(projectPath string) (Project, bool) {
	normalized, err := normalizePath(projectPath)
	if err != nil {
		return Project{}, false
	}
	projects, err := i.read()
	if err != nil {
		return Project{}, false
	}
	project, ok := projects[normalized]
	if !ok {
		return Project{}, false
	}
	return *project, true
}

func (i *Index) update(projectPath string, change func(*Project)) error {
	normalized, err := normalizePath(projectPath)
	if err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	unlock, err := i.lock()
	if err != nil {
		return err
	}
	defer unlock()

	projects, err := i.read()
	if err != nil {
		return err
	}
	project, ok := projects[normalized]
	if !ok {
		project = &Project{Path: normalized, Name: projectName(normalized)}
		projects[normalized] = project
	}
	change(project)
	project.UpdatedAt = time.Now().UTC()
	return i.write(projects)
}

// lock takes a cross-process lock using an exclusively created file.
func (i *Index) lock() (func(), error) {
	deadline := time.Now().Add(lockTimeout)
	for {
		file, err := os.OpenFile(i.lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
			_ = file.Close()
			return func() { _ = os.Remove(i.lockPath) }, nil
		}
		// On Windows, creating a file that another process is deleting fails
		// with "Access is denied" rather than "file exists"; both mean the
		// lock is busy.
		busy := errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrPermission)
		if !busy {
			return nil, fmt.Errorf("failed to lock project history: %w", err)
		}
		if info, statErr := os.Stat(i.lockPath); statErr == nil && time.Since(info.ModTime()) > staleLock {
			_ = os.Remove(i.lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for the project history lock %s: %w", i.lockPath, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (i *Index) read() (map[string]*Project, error) {
	projects := make(map[string]*Project)
	data, err := os.ReadFile(i.filePath)
	if errors.Is(err, os.ErrNotExist) {
		return projects, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read project history: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return projects, nil
	}
	var disk diskIndex
	if err := json.Unmarshal(data, &disk); err != nil {
		return nil, fmt.Errorf("failed to decode project history %s: %w", i.filePath, err)
	}
	if disk.Version != fileVersion {
		return nil, fmt.Errorf("unsupported project history version %d", disk.Version)
	}
	for _, project := range disk.Projects {
		if project != nil && project.Path != "" {
			copy := *project
			projects[copy.Path] = &copy
		}
	}
	return projects, nil
}

func (i *Index) write(projects map[string]*Project) error {
	list := make([]*Project, 0, len(projects))
	for _, project := range projects {
		list = append(list, project)
	}
	sort.Slice(list, func(a, b int) bool { return list[a].Path < list[b].Path })
	data, err := json.MarshalIndent(diskIndex{Version: fileVersion, Projects: list}, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(i.filePath), ".projects-*.tmp")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tempName, 0o600); err != nil {
		return err
	}
	return renameWithRetry(tempName, i.filePath)
}

// renameWithRetry replaces dst atomically. Windows refuses to replace a file
// that another process has open, so transient failures are retried briefly.
func renameWithRetry(src, dst string) error {
	var err error
	for attempt := 0; attempt < 40; attempt++ {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return err
}

func values(projects map[string]*Project) []Project {
	list := make([]Project, 0, len(projects))
	for _, project := range projects {
		list = append(list, *project)
	}
	return list
}

func normalizePath(projectPath string) (string, error) {
	if strings.TrimSpace(projectPath) == "" {
		return "", fmt.Errorf("project path is required")
	}
	absolute, err := filepath.Abs(projectPath)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

func projectName(projectPath string) string {
	name := filepath.Base(filepath.Clean(projectPath))
	if name == "." || name == string(filepath.Separator) || name == "" {
		return projectPath
	}
	return name
}

func lastActivity(project Project) time.Time {
	latest := project.UpdatedAt
	for _, candidate := range []time.Time{project.LastSession, project.LastIndexed} {
		if candidate.After(latest) {
			latest = candidate
		}
	}
	return latest
}

func sortProjects(projects []Project) {
	sort.Slice(projects, func(a, b int) bool {
		left, right := lastActivity(projects[a]), lastActivity(projects[b])
		if !left.Equal(right) {
			return left.After(right)
		}
		return projects[a].Path < projects[b].Path
	})
}

func truncate(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}
