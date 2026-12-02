package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/codebase-brain/internal/config"
	"github.com/codebase-brain/internal/git"
	"github.com/codebase-brain/internal/indexer"
	"github.com/codebase-brain/internal/logger"
	"github.com/codebase-brain/internal/monorepo"
	"github.com/codebase-brain/internal/project"
	"github.com/codebase-brain/internal/session"
	"github.com/codebase-brain/internal/smartsearch"
	"github.com/codebase-brain/internal/token"
)

const maxToolFileBytes = 5 << 20

var (
	runtimeMu        sync.RWMutex
	runtimeReady     bool
	idx              *indexer.Indexer
	sessMgr          *session.SessionManager
	tokenOptimizer   *token.TokenOptimizer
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
	newProjectIndex, projectErr := project.NewIndex(filepath.Join(cfgCopy.ProjectPath, ".ai-coder-context"))
	if projectErr != nil {
		logger.Warn("project history is unavailable: %v", projectErr)
	}
	newGitAnalyzer, gitErr := git.NewGitAnalyzer(cfgCopy.ProjectPath)
	if gitErr != nil {
		logger.Info("git integration disabled: %v", gitErr)
		newGitAnalyzer = nil
	}

	cfg = &cfgCopy
	idx = newIndexer
	sessMgr = newSessions
	projectIndex = newProjectIndex
	gitAnalyzer = newGitAnalyzer
	tokenOptimizer = token.NewTokenOptimizer(true)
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

func Indexer() *indexer.Indexer {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	return idx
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
	runtimeReady = false
	return err
}

func resolveProjectPath(input string, mustExist bool) (string, string, error) {
	runtimeMu.RLock()
	base := ""
	if cfg != nil {
		base = cfg.ProjectPath
	}
	runtimeMu.RUnlock()
	if base == "" {
		return "", "", fmt.Errorf("runtime is not initialized")
	}

	candidate := strings.TrimSpace(input)
	if candidate == "" {
		candidate = base
	} else if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(base, candidate)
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

func requireIndexer() error {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	if !runtimeReady || idx == nil {
		return fmt.Errorf("indexer not initialized")
	}
	return nil
}

func requireSessions() error {
	runtimeMu.RLock()
	defer runtimeMu.RUnlock()
	if !runtimeReady || sessMgr == nil {
		return fmt.Errorf("session manager not initialized")
	}
	return nil
}

func detectLanguage(projectPath string) string {
	indicators := []struct {
		pattern  string
		language string
	}{
		{"go.mod", "Go"},
		{"package.json", "JavaScript/TypeScript"},
		{"Cargo.toml", "Rust"},
		{"pyproject.toml", "Python"},
		{"requirements.txt", "Python"},
		{"pom.xml", "Java"},
		{"Gemfile", "Ruby"},
		{"*.csproj", "C#"},
	}
	for _, indicator := range indicators {
		if strings.Contains(indicator.pattern, "*") {
			matches, _ := filepath.Glob(filepath.Join(projectPath, indicator.pattern))
			if len(matches) > 0 {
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
