package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/config"
	"github.com/kunalmalvi/ai-codebase-brain/internal/git"
	"github.com/kunalmalvi/ai-codebase-brain/internal/indexer"
	"github.com/kunalmalvi/ai-codebase-brain/internal/logger"
	"github.com/kunalmalvi/ai-codebase-brain/internal/monorepo"
	"github.com/kunalmalvi/ai-codebase-brain/internal/project"
	"github.com/kunalmalvi/ai-codebase-brain/internal/session"
	"github.com/kunalmalvi/ai-codebase-brain/internal/smartsearch"
	"github.com/kunalmalvi/ai-codebase-brain/internal/token"
)

const maxToolFileBytes = 5 << 20

var (
	runtimeMu        sync.RWMutex
	runtimeReady     bool
	idx              *indexer.Indexer
	sessMgr          *session.SessionManager
	codeCompressor   *token.CodeCompressor
	monorepoDetector *monorepo.MonorepoDetector
	gitAnalyzer      *git.GitAnalyzer
	cfg              *config.Config
	semanticSearch   *smartsearch.SemanticSearch
	codeSummarizer   *smartsearch.Summarizer
	patternDetector  *smartsearch.PatternDetector
	refactorDetector *smartsearch.RefactoringDetector
	projectIndex     *project.Index
)

// Initialize builds the process-wide tool runtime from the loaded config. It is
// safe to call more than once; the first successful initialization wins.
func Initialize(cfgInput *config.Config) error {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	if runtimeReady {
		return nil
	}
	if cfgInput == nil {
		cfgInput = config.Default()
	}
	cfgCopy := *cfgInput
	if err := cfgCopy.Normalize(); err != nil {
		return err
	}
	info, err := os.Stat(cfgCopy.ProjectPath)
	if err != nil {
		return fmt.Errorf("cannot access PROJECT_PATH %s: %w", cfgCopy.ProjectPath, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("PROJECT_PATH must be a directory: %s", cfgCopy.ProjectPath)
	}
	if resolved, err := filepath.EvalSymlinks(cfgCopy.ProjectPath); err == nil {
		cfgCopy.ProjectPath = resolved
	}
	if cfgCopy.Verbose {
		logger.SetLevel(logger.DebugLevel)
	} else {
		logger.SetLevel(logger.InfoLevel)
	}

	newIndexer, err := indexer.NewIndexer(&cfgCopy)
	if err != nil {
		return fmt.Errorf("failed to initialize indexer: %w", err)
	}
	newSessions, err := session.NewSessionManager(cfgCopy.ProjectPath)
	if err != nil {
		_ = newIndexer.Close()
		return fmt.Errorf("failed to initialize sessions: %w", err)
	}

	historyDir := cfgCopy.HistoryDir
	if historyDir == "" {
		if historyDir, err = project.DefaultDir(); err != nil {
			logger.Warn("project history is unavailable: %v", err)
		}
	}
	var newProjectIndex *project.Index
	if historyDir != "" {
		if newProjectIndex, err = project.NewIndex(historyDir); err != nil {
			logger.Warn("project history is unavailable: %v", err)
			newProjectIndex = nil
		}
	}

	newGitAnalyzer, gitErr := git.NewGitAnalyzer(cfgCopy.ProjectPath)
	if gitErr != nil {
		logger.Info("git tools disabled: %v", gitErr)
		newGitAnalyzer = nil
	}

	cfg = &cfgCopy
	idx = newIndexer
	sessMgr = newSessions
	projectIndex = newProjectIndex
	gitAnalyzer = newGitAnalyzer
	codeCompressor = token.NewCodeCompressor()
	monorepoDetector = monorepo.NewMonorepoDetector()
	semanticSearch = smartsearch.NewSemanticSearch()
	codeSummarizer = smartsearch.NewSummarizer()
	patternDetector = smartsearch.NewPatternDetector()
	refactorDetector = smartsearch.NewRefactoringDetector()
	runtimeReady = true
	logger.Info("runtime initialized for %s", cfgCopy.ProjectPath)
	return nil
}

// WarmUp scans the project in the background so the first query is fast. It
// is optional: every query refreshes the index on demand.
func WarmUp() {
	index := getIndexer()
	if index == nil {
		return
	}
	go func() {
		started := time.Now()
		if err := index.EnsureFresh(-1); err != nil {
			logger.Warn("initial scan failed: %v", err)
			return
		}
		logger.Info("index ready: %d files (%s)", index.NodeCount(), time.Since(started).Round(time.Millisecond))
		recordIndex(index)
	}()
}

func Indexer() *indexer.Indexer {
	return getIndexer()
}

func CurrentConfig() config.Config {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	if cfg == nil {
		return *config.Default()
	}
	return *cfg
}

func Close() error {
	runtimeMu.Lock()
	defer runtimeMu.Unlock()
	if !runtimeReady {
		return nil
	}
	var err error
	if idx != nil {
		err = idx.Close()
	}
	idx = nil
	sessMgr = nil
	gitAnalyzer = nil
	projectIndex = nil
	cfg = nil
	runtimeReady = false
	return err
}

// freshIndexer returns the indexer after bringing it up to date with the
// files on disk, subject to the configured refresh interval.
func freshIndexer() (*indexer.Indexer, error) {
	index := getIndexer()
	if index == nil {
		return nil, fmt.Errorf("indexer not initialized")
	}
	if err := index.EnsureFresh(CurrentConfig().RefreshInterval); err != nil {
		return nil, fmt.Errorf("failed to refresh the index: %w", err)
	}
	return index, nil
}

func recordIndex(index *indexer.Indexer) {
	projects := getProjectIndex()
	if projects == nil || index == nil {
		return
	}
	if err := projects.RecordIndex(index.Root(), detectLanguage(index.Root()), index.NodeCount()); err != nil {
		logger.Debug("failed to update project history: %v", err)
	}
}

// resolveProjectPath turns user input into an absolute path inside the
// project and its project-relative form. With mustExist, symlinks are
// resolved and must also stay inside the project.
func resolveProjectPath(input string, mustExist bool) (string, string, error) {
	base := CurrentConfig().ProjectPath
	if !isInitialized() {
		return "", "", fmt.Errorf("runtime is not initialized")
	}
	candidate := strings.TrimSpace(input)
	if candidate == "" {
		candidate = base
	} else if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(base, filepath.FromSlash(candidate))
	}
	candidate = filepath.Clean(candidate)
	rel, err := filepath.Rel(base, candidate)
	if err != nil {
		return "", "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("path must stay within the project: %s", input)
	}
	if mustExist {
		resolvedBase, err := filepath.EvalSymlinks(base)
		if err != nil {
			return "", "", err
		}
		resolvedCandidate, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			if os.IsNotExist(err) {
				return "", "", fmt.Errorf("no such file or directory: %s", input)
			}
			return "", "", err
		}
		resolvedRel, err := filepath.Rel(resolvedBase, resolvedCandidate)
		if err != nil {
			return "", "", err
		}
		if resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) {
			return "", "", fmt.Errorf("path resolves outside the project: %s", input)
		}
		candidate = resolvedCandidate
	}
	return candidate, filepath.ToSlash(rel), nil
}

func readProjectFile(filePath string) (string, string, string, error) {
	absolute, relative, err := resolveProjectPath(filePath, true)
	if err != nil {
		return "", "", "", err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", "", fmt.Errorf("not a regular file: %s", filePath)
	}
	if info.Size() > maxToolFileBytes {
		return "", "", "", fmt.Errorf("file exceeds the %d byte analysis limit", maxToolFileBytes)
	}
	data, err := os.ReadFile(absolute)
	if err != nil {
		return "", "", "", err
	}
	return absolute, relative, string(data), nil
}

func isInitialized() bool {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	return runtimeReady
}

func detectLanguage(projectPath string) string {
	indicators := []struct {
		pattern  string
		language string
	}{
		{"go.mod", "Go"},
		{"Cargo.toml", "Rust"},
		{"pyproject.toml", "Python"},
		{"requirements.txt", "Python"},
		{"setup.py", "Python"},
		{"tsconfig.json", "TypeScript"},
		{"package.json", "JavaScript"},
		{"pom.xml", "Java"},
		{"build.gradle", "Java"},
		{"Gemfile", "Ruby"},
		{"*.csproj", "C#"},
	}
	for _, indicator := range indicators {
		if strings.Contains(indicator.pattern, "*") {
			if matches, _ := filepath.Glob(filepath.Join(projectPath, indicator.pattern)); len(matches) > 0 {
				return indicator.language
			}
			continue
		}
		if info, err := os.Stat(filepath.Join(projectPath, indicator.pattern)); err == nil && !info.IsDir() {
			return indicator.language
		}
	}
	return "Unknown"
}

func getIndexer() *indexer.Indexer {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	return idx
}

func getSessions() *session.SessionManager {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	return sessMgr
}

func getGitAnalyzer() *git.GitAnalyzer {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	return gitAnalyzer
}

func getProjectIndex() *project.Index {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	return projectIndex
}

func getCompressor() *token.CodeCompressor {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	if codeCompressor == nil {
		return token.NewCodeCompressor()
	}
	return codeCompressor
}

func getMonorepoDetector() *monorepo.MonorepoDetector {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	if monorepoDetector == nil {
		return monorepo.NewMonorepoDetector()
	}
	return monorepoDetector
}

func getSmartSearch() (*smartsearch.SemanticSearch, *smartsearch.Summarizer, *smartsearch.PatternDetector, *smartsearch.RefactoringDetector) {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	semantic := semanticSearch
	if semantic == nil {
		semantic = smartsearch.NewSemanticSearch()
	}
	summarizer := codeSummarizer
	if summarizer == nil {
		summarizer = smartsearch.NewSummarizer()
	}
	patterns := patternDetector
	if patterns == nil {
		patterns = smartsearch.NewPatternDetector()
	}
	refactoring := refactorDetector
	if refactoring == nil {
		refactoring = smartsearch.NewRefactoringDetector()
	}
	return semantic, summarizer, patterns, refactoring
}
