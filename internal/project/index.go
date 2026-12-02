// Package project maintains a small persistent index of repositories the
// assistant has worked on. It enables cross-project history without putting
// project metadata in the code graph itself.
package project

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Project struct {
	Path         string    `json:"path"`
	Name         string    `json:"name"`
	Language     string    `json:"language"`
	LastWork     string    `json:"last_work,omitempty"`
	SessionCount int       `json:"session_count"`
	LastSession  time.Time `json:"last_session,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Index struct {
	mu       sync.RWMutex
	filePath string
	projects map[string]*Project
}

type diskIndex struct {
	Version  int        `json:"version"`
	Projects []*Project `json:"projects"`
}

func NewIndex(storageDir string) (*Index, error) {
	if err := os.MkdirAll(storageDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create project index directory: %w", err)
	}
	index := &Index{
		filePath: filepath.Join(storageDir, "projects.json"),
		projects: make(map[string]*Project),
	}
	if err := index.load(); err != nil {
		return nil, err
	}
	return index, nil
}

func (i *Index) RegisterProject(projectPath, language, lastWork string) error {
	normalized, err := normalizePath(projectPath)
	if err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()

	project, exists := i.projects[normalized]
	if !exists {
		project = &Project{Path: normalized, Name: projectName(normalized)}
		i.projects[normalized] = project
	}
	if language != "" {
		project.Language = language
	}
	if lastWork != "" {
		project.LastWork = lastWork
	}
	project.UpdatedAt = time.Now().UTC()
	return i.saveLocked()
}

func (i *Index) RecordSession(projectPath, language string) error {
	normalized, err := normalizePath(projectPath)
	if err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()

	project, exists := i.projects[normalized]
	if !exists {
		project = &Project{Path: normalized, Name: projectName(normalized)}
		i.projects[normalized] = project
	}
	if language != "" {
		project.Language = language
	}
	now := time.Now().UTC()
	project.SessionCount++
	project.LastSession = now
	project.UpdatedAt = now
	return i.saveLocked()
}

func (i *Index) GetRecentProjects(limit int) []Project {
	i.mu.RLock()
	defer i.mu.RUnlock()
	projects := make([]Project, 0, len(i.projects))
	for _, project := range i.projects {
		projects = append(projects, *project)
	}
	sortProjects(projects)
	if limit <= 0 {
		return []Project{}
	}
	if len(projects) > limit {
		projects = projects[:limit]
	}
	return projects
}

func (i *Index) SearchProjects(query string) []Project {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return []Project{}
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	projects := make([]Project, 0)
	for _, project := range i.projects {
		if strings.Contains(strings.ToLower(project.Name), query) ||
			strings.Contains(strings.ToLower(project.Path), query) ||
			strings.Contains(strings.ToLower(project.Language), query) ||
			strings.Contains(strings.ToLower(project.LastWork), query) {
			projects = append(projects, *project)
		}
	}
	sortProjects(projects)
	return projects
}

func (i *Index) GetProject(projectPath string) (Project, bool) {
	normalized, err := normalizePath(projectPath)
	if err != nil {
		return Project{}, false
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	project, ok := i.projects[normalized]
	if !ok {
		return Project{}, false
	}
	return *project, true
}

func (i *Index) load() error {
	data, err := os.ReadFile(i.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read project index: %w", err)
	}
	var disk diskIndex
	if err := json.Unmarshal(data, &disk); err != nil {
		return fmt.Errorf("failed to decode project index: %w", err)
	}
	if disk.Version != 1 {
		return fmt.Errorf("unsupported project index version %d", disk.Version)
	}
	for _, project := range disk.Projects {
		if project == nil || project.Path == "" {
			continue
		}
		copy := *project
		i.projects[copy.Path] = &copy
	}
	return nil
}

func (i *Index) saveLocked() error {
	projects := make([]*Project, 0, len(i.projects))
	for _, project := range i.projects {
		copy := *project
		projects = append(projects, &copy)
	}
	sort.Slice(projects, func(a, b int) bool { return projects[a].Path < projects[b].Path })
	data, err := json.MarshalIndent(diskIndex{Version: 1, Projects: projects}, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(i.filePath), ".projects-*.tmp")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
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
	return os.Rename(tempName, i.filePath)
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

func sortProjects(projects []Project) {
	sort.Slice(projects, func(i, j int) bool {
		left := projects[i].LastSession
		if left.IsZero() {
			left = projects[i].UpdatedAt
		}
		right := projects[j].LastSession
		if right.IsZero() {
			right = projects[j].UpdatedAt
		}
		if !left.Equal(right) {
			return left.After(right)
		}
		return projects[i].Path < projects[j].Path
	})
}
