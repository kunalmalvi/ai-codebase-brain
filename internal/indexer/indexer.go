package indexer

import (
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/codebase-brain/internal/config"
	"github.com/codebase-brain/internal/errors"
	"github.com/codebase-brain/internal/graph"
	"github.com/codebase-brain/internal/logger"
	"github.com/codebase-brain/internal/parser"
	"github.com/codebase-brain/internal/storage"
)

const (
	maxIndexedFileSize = 5 << 20 // 5 MiB
	maxSearchResults   = 200
	maxRelatedResults  = 500
)

type SearchResult struct {
	FilePath string
	Match    string
	Line     int
	Score    int
	Language string
}

type RelatedResult struct {
	FilePath string
	Type     string
	Distance int
}

type IndexStats struct {
	Files       int
	TotalBytes  int64
	TotalTokens int
}

type cacheEntry struct {
	result  *parser.ParseResult
	content string
	hash    string
	size    int64
	modTime int64
}

type processedFile struct {
	absolutePath string
	relativePath string
	language     string
	result       *parser.ParseResult
	content      string
	hash         string
	size         int64
	modTime      int64
	err          error
}

type Indexer struct {
	cfg     *config.Config
	parsers map[string]parser.Parser
	storage storage.Storage

	mu        sync.RWMutex
	projGraph *graph.Graph
	cache     map[string]*cacheEntry
	root      string
	baseDir   string
	closed    bool

	indexMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error
	workers   int
}

func NewIndexer(cfg *config.Config) (*Indexer, error) {
	if cfg == nil {
		cfg = config.Default()
	}
	cfgCopy := *cfg
	root, err := filepath.Abs(cfgCopy.ProjectPath)
	if err != nil {
		return nil, errors.Wrap(errors.ErrCodeIndexError, "failed to resolve project path", err)
	}
	cfgCopy.ProjectPath = filepath.Clean(root)
	workers := cfgCopy.Workers
	if workers <= 0 {
		workers = 4
	}
	cfgCopy.Workers = workers

	parsers := map[string]parser.Parser{
		"go": parser.NewGoParser(),
		"js": parser.NewJSParser(),
		"ts": parser.NewJSParser(),
		"py": parser.NewPythonParser(),
		"rs": parser.NewRustParser(),
	}

	store, err := storage.NewBadgerStorage(cfgCopy.ProjectPath)
	if err != nil {
		return nil, errors.Wrap(errors.ErrCodeStorageError, "failed to create storage", err)
	}

	idx := &Indexer{
		cfg:       &cfgCopy,
		parsers:   parsers,
		storage:   store,
		projGraph: graph.NewGraph(),
		cache:     make(map[string]*cacheEntry),
		root:      cfgCopy.ProjectPath,
		baseDir:   cfgCopy.ProjectPath,
		workers:   workers,
	}

	loaded, err := store.LoadGraph(cfgCopy.ProjectPath)
	if err != nil {
		logger.Warn("failed to load persisted index for %s: %v", cfgCopy.ProjectPath, err)
	} else {
		idx.projGraph = loaded
		logger.Info("loaded %d files from persisted index", loaded.NodeCount())
	}
	return idx, nil
}

func (i *Indexer) Index(root string) (int, error) {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()

	if i.isClosed() {
		return 0, fmt.Errorf("indexer is closed")
	}
	resolvedRoot, err := i.resolveRoot(root)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(resolvedRoot)
	if err != nil {
		return 0, errors.Wrap(errors.ErrCodeIndexError, "cannot access project path", err)
	}
	if !info.IsDir() {
		return 0, errors.New(errors.ErrCodeIndexError, "project path must be a directory")
	}

	logger.Info("starting indexing of %s", resolvedRoot)
	files, err := i.discoverFiles(resolvedRoot)
	if err != nil {
		return 0, errors.Wrap(errors.ErrCodeIndexError, "failed to discover files", err)
	}
	logger.Info("discovered %d indexable files", len(files))

	processed := i.processFiles(resolvedRoot, files)
	newGraph := graph.NewGraph()
	newCache := make(map[string]*cacheEntry)
	snapshots := make([]graph.FileSnapshot, 0, len(processed))
	indexedCount := 0
	failedCount := 0

	for _, item := range processed {
		if item.err != nil {
			failedCount++
			logger.Warn("failed to index %s: %v", item.absolutePath, item.err)
			continue
		}
		indexedCount++
		newCache[item.absolutePath] = &cacheEntry{
			result:  item.result,
			content: item.content,
			hash:    item.hash,
			size:    item.size,
			modTime: item.modTime,
		}
		snapshots = append(snapshots, graph.FileSnapshot{
			Path:     item.relativePath,
			Language: item.language,
			Imports:  append([]string(nil), item.result.Imports...),
			Exports:  append([]string(nil), item.result.Exports...),
			Symbols:  convertSymbols(item.result.Symbols),
			Content:  item.content,
			Hash:     item.hash,
			Size:     item.size,
			ModTime:  item.modTime,
		})
	}

	resolver := newImportResolver(resolvedRoot, snapshots)
	for idx := range snapshots {
		snapshots[idx].Resolved = resolver.resolve(
			snapshots[idx].Path,
			snapshots[idx].Language,
			snapshots[idx].Imports,
		)
		snapshots[idx].RelationshipsResolved = true
		newGraph.UpsertFile(snapshots[idx])
	}

	i.mu.Lock()
	i.projGraph = newGraph
	i.cache = newCache
	i.root = resolvedRoot
	i.mu.Unlock()

	if err := i.storage.SaveGraph(resolvedRoot, newGraph); err != nil {
		return indexedCount, fmt.Errorf("indexed %d files in memory but failed to persist index: %w", indexedCount, err)
	}

	logger.Info("indexing complete: %d files indexed, %d failed", indexedCount, failedCount)
	return indexedCount, nil
}

func (i *Indexer) processFiles(root string, files []string) []processedFile {
	workerCount := i.workers
	if workerCount > len(files) {
		workerCount = len(files)
	}
	if workerCount == 0 {
		return []processedFile{}
	}

	jobs := make(chan string)
	results := make(chan processedFile, workerCount)
	var wg sync.WaitGroup

	for worker := 0; worker < workerCount; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range jobs {
				results <- i.processFile(root, file)
			}
		}()
	}

	go func() {
		for _, file := range files {
			jobs <- file
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	processed := make([]processedFile, 0, len(files))
	for result := range results {
		processed = append(processed, result)
	}
	sort.Slice(processed, func(a, b int) bool {
		return processed[a].absolutePath < processed[b].absolutePath
	})
	return processed
}

func (i *Indexer) processFile(root, file string) processedFile {
	item := processedFile{absolutePath: file}
	language := detectLanguage(file)
	p, ok := i.parsers[language]
	if !ok {
		item.err = fmt.Errorf("no parser for %s", file)
		return item
	}

	before, err := os.Stat(file)
	if err != nil {
		item.err = err
		return item
	}
	if !before.Mode().IsRegular() {
		item.err = fmt.Errorf("not a regular file")
		return item
	}
	if before.Size() > maxIndexedFileSize {
		item.err = fmt.Errorf("file exceeds %d byte indexing limit", maxIndexedFileSize)
		return item
	}

	contentBytes, err := os.ReadFile(file)
	if err != nil {
		item.err = err
		return item
	}
	after, err := os.Stat(file)
	if err != nil {
		item.err = err
		return item
	}
	if before.Size() != after.Size() || before.ModTime() != after.ModTime() {
		item.err = fmt.Errorf("file changed while being read")
		return item
	}

	content := string(contentBytes)
	digest := sha256.Sum256(contentBytes)
	hash := hex.EncodeToString(digest[:])
	relativePath, err := filepath.Rel(root, file)
	if err != nil {
		item.err = err
		return item
	}
	relativePath = filepath.ToSlash(relativePath)

	i.mu.RLock()
	cached := i.cache[file]
	i.mu.RUnlock()

	var parseResult *parser.ParseResult
	if cached != nil && cached.hash == hash {
		parseResult = cached.result
	} else {
		parseResult, err = p.ParseFile(file)
		if err != nil {
			item.err = err
			return item
		}
	}

	item.relativePath = relativePath
	item.language = language
	item.result = parseResult
	item.content = content
	item.hash = hash
	item.size = after.Size()
	item.modTime = after.ModTime().UnixNano()
	return item
}

func (i *Indexer) Search(query string, limit int) []SearchResult {
	return i.SearchScoped(query, "", limit)
}

func (i *Indexer) SearchScoped(query, scope string, limit int) []SearchResult {
	query = strings.TrimSpace(query)
	if query == "" {
		return []SearchResult{}
	}
	limit = normalizeSearchLimit(limit)
	scopePath, ok := i.scopePath(scope)
	if !ok {
		return []SearchResult{}
	}

	root, snapshot := i.graphSnapshot()
	_ = root
	lowerQuery := strings.ToLower(query)
	terms := strings.Fields(lowerQuery)
	wildcard := strings.ContainsAny(query, "*?[")

	results := make([]SearchResult, 0)
	for _, node := range snapshot.Files {
		if scopePath != "" && node.Path != scopePath && !strings.HasPrefix(node.Path, scopePath+"/") {
			continue
		}
		if result, matched := scoreFile(node, lowerQuery, terms, wildcard); matched {
			results = append(results, result)
		}
	}

	sortSearchResults(results)
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

// SearchTerms returns files that match any of the supplied semantic terms.
func (i *Indexer) SearchTerms(terms []string, filePath string, limit int) []SearchResult {
	limit = normalizeSearchLimit(limit)
	cleanTerms := make([]string, 0, len(terms))
	seen := make(map[string]bool)
	for _, term := range terms {
		term = strings.ToLower(strings.TrimSpace(term))
		if len(term) < 2 || seen[term] {
			continue
		}
		seen[term] = true
		cleanTerms = append(cleanTerms, term)
	}
	if len(cleanTerms) == 0 {
		return []SearchResult{}
	}

	filterPath := ""
	if strings.TrimSpace(filePath) != "" {
		resolved, err := i.ResolvePath(filePath)
		if err != nil {
			return []SearchResult{}
		}
		filterPath = resolved
	}

	_, snapshot := i.graphSnapshot()
	results := make([]SearchResult, 0)
	for _, file := range snapshot.Files {
		if filterPath != "" && file.Path != filterPath {
			continue
		}
		score := 0
		firstLine := 0
		match := ""
		for _, term := range cleanTerms {
			termScore := 0
			if containsTerm(file.Path, term) {
				termScore += 20
			}
			for _, symbol := range file.Symbols {
				if containsTerm(symbol.Name, term) {
					termScore += 30
					if firstLine == 0 {
						firstLine = symbol.Location.Line
						match = "symbol: " + symbol.Name
					}
				}
			}
			if index := indexTerm(file.Content, term); index >= 0 {
				termScore += 10
				if firstLine == 0 {
					line, snippet := lineAtOffset(file.Content, index)
					firstLine = line
					match = snippet
				}
			}
			score += termScore
		}
		if score > 0 {
			if match == "" {
				match = "semantic concept match"
			}
			results = append(results, SearchResult{
				FilePath: file.Path,
				Match:    match,
				Line:     firstLine,
				Score:    score,
				Language: file.Language,
			})
		}
	}
	sortSearchResults(results)
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

func (i *Indexer) GetRelated(filePath string, depth int) []RelatedResult {
	results := []RelatedResult{}
	if depth <= 0 {
		return results
	}
	resolved, err := i.ResolvePath(filePath)
	if err != nil {
		return results
	}
	_, snapshot := i.graphSnapshot()
	files := make(map[string]graph.FileSnapshot, len(snapshot.Files))
	for _, file := range snapshot.Files {
		files[file.Path] = file
	}
	if _, ok := files[resolved]; !ok {
		return results
	}

	visited := map[string]bool{resolved: true}
	currentLevel := []string{resolved}
	for distance := 1; distance <= depth && len(currentLevel) > 0; distance++ {
		nextSet := make(map[string]bool)
		for _, current := range currentLevel {
			for _, dep := range files[current].Resolved {
				if !visited[dep] {
					if _, exists := files[dep]; exists {
						nextSet[dep] = true
					}
				}
			}
		}
		next := make([]string, 0, len(nextSet))
		for dep := range nextSet {
			next = append(next, dep)
			visited[dep] = true
		}
		sort.Strings(next)
		for _, dep := range next {
			results = append(results, RelatedResult{FilePath: dep, Type: "dependency", Distance: distance})
			if len(results) >= maxRelatedResults {
				return results
			}
		}
		currentLevel = next
	}
	return results
}

func (i *Indexer) NodeCount() int {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.projGraph.NodeCount()
}

func (i *Indexer) GetGraphOverview(limit int) []*graph.Node {
	if limit <= 0 {
		return []*graph.Node{}
	}
	i.mu.RLock()
	nodes := i.projGraph.GetNodesLimited(limit)
	i.mu.RUnlock()
	return nodes
}

func (i *Indexer) GetFileContext(filePath, contextType string) string {
	resolved, err := i.ResolvePath(filePath)
	if err != nil {
		return "File not found in index"
	}
	i.mu.RLock()
	file, ok := i.projGraph.GetFileSnapshot(resolved)
	i.mu.RUnlock()
	if !ok {
		return "File not found in index"
	}

	output := "File: " + file.Path + "\n"
	output += "Language: " + file.Language + "\n"
	if contextType == "all" || contextType == "imports" {
		if len(file.Imports) > 0 {
			output += "\nImports:\n"
			for _, imp := range file.Imports {
				output += "  - " + imp + "\n"
			}
		}
	}
	if contextType == "all" || contextType == "exports" {
		if len(file.Exports) > 0 {
			output += "\nExports:\n"
			for _, exp := range file.Exports {
				output += "  - " + exp + "\n"
			}
		}
	}
	if contextType == "all" || contextType == "dependencies" {
		if len(file.Resolved) > 0 {
			output += "\nDependencies:\n"
			for _, dep := range file.Resolved {
				output += "  - " + dep + "\n"
			}
		}
	}
	if contextType == "all" && len(file.Symbols) > 0 {
		output += "\nSymbols:\n"
		for _, symbol := range file.Symbols {
			output += fmt.Sprintf("  - %s %s (line %d)\n", symbol.Type, symbol.Name, symbol.Location.Line)
		}
	}
	return output
}

func (i *Indexer) GetFileInfo(filePath string) (graph.FileSnapshot, bool) {
	resolved, err := i.ResolvePath(filePath)
	if err != nil {
		return graph.FileSnapshot{}, false
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.projGraph.GetFileSnapshot(resolved)
}

func (i *Indexer) Stats() IndexStats {
	_, snapshot := i.graphSnapshot()
	stats := IndexStats{Files: len(snapshot.Files)}
	for _, file := range snapshot.Files {
		stats.TotalBytes += int64(len(file.Content))
		stats.TotalTokens += estimateTokens(file.Content)
	}
	return stats
}

func (i *Indexer) Root() string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.root
}

func (i *Indexer) ResolvePath(filePath string) (string, error) {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return "", fmt.Errorf("file path is required")
	}
	root := i.Root()
	candidate := filePath
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	candidate = filepath.Clean(candidate)
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path is outside the indexed project")
	}
	return filepath.ToSlash(rel), nil
}

func (i *Indexer) UpdateFiles(paths []string) error {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	if i.isClosed() {
		return fmt.Errorf("indexer is closed")
	}

	root := i.Root()
	var errs []error
	for _, filePath := range paths {
		absolute, err := i.absolutePath(filePath)
		if err != nil {
			continue
		}
		info, err := os.Stat(absolute)
		if err != nil {
			if os.IsNotExist(err) {
				i.removeFileLocked(absolute)
				continue
			}
			errs = append(errs, err)
			continue
		}
		if info.IsDir() {
			continue
		}
		item := i.processFile(root, absolute)
		if item.err != nil {
			errs = append(errs, item.err)
			continue
		}
		file := graph.FileSnapshot{
			Path:     item.relativePath,
			Language: item.language,
			Imports:  append([]string(nil), item.result.Imports...),
			Exports:  append([]string(nil), item.result.Exports...),
			Symbols:  convertSymbols(item.result.Symbols),
			Content:  item.content,
			Hash:     item.hash,
			Size:     item.size,
			ModTime:  item.modTime,
		}
		i.mu.Lock()
		i.cache[absolute] = &cacheEntry{
			result: item.result, content: item.content, hash: item.hash,
			size: item.size, modTime: item.modTime,
		}
		i.projGraph.UpsertFile(file)
		i.mu.Unlock()
	}

	i.reResolveAll(root)
	if err := i.saveCurrentGraph(); err != nil {
		errs = append(errs, err)
	}
	return stderrors.Join(errs...)
}

func (i *Indexer) RemoveFiles(paths []string) error {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	if i.isClosed() {
		return fmt.Errorf("indexer is closed")
	}
	for _, filePath := range paths {
		absolute, err := i.absolutePath(filePath)
		if err != nil {
			continue
		}
		i.removeFileLocked(absolute)
	}
	i.reResolveAll(i.Root())
	return i.saveCurrentGraph()
}

// RemovePrefix removes a file or every indexed file below a deleted directory.
func (i *Indexer) RemovePrefix(filePath string) error {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	if i.isClosed() {
		return fmt.Errorf("indexer is closed")
	}
	absolute, err := i.absolutePath(filePath)
	if err != nil {
		return nil
	}
	root := i.Root()
	rel, err := filepath.Rel(root, absolute)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	matchAll := rel == "."
	prefix := strings.TrimSuffix(rel, "/") + "/"
	if matchAll {
		prefix = ""
	}

	i.mu.Lock()
	snapshot := i.projGraph.Snapshot()
	removed := false
	for _, file := range snapshot.Files {
		if matchAll || file.Path == rel || strings.HasPrefix(file.Path, prefix) {
			i.projGraph.RemoveFile(file.Path)
			removed = true
		}
	}
	for cachedPath := range i.cache {
		cachedRel, err := filepath.Rel(root, cachedPath)
		if err == nil {
			cachedRel = filepath.ToSlash(cachedRel)
			if matchAll || cachedRel == rel || strings.HasPrefix(cachedRel, prefix) {
				delete(i.cache, cachedPath)
			}
		}
	}
	i.mu.Unlock()
	if !removed {
		return nil
	}
	i.reResolveAll(root)
	return i.saveCurrentGraph()
}

func (i *Indexer) removeFileLocked(absolute string) {
	root := i.Root()
	rel, err := filepath.Rel(root, absolute)
	if err != nil {
		return
	}
	rel = filepath.ToSlash(rel)
	i.mu.Lock()
	delete(i.cache, absolute)
	i.projGraph.RemoveFile(rel)
	i.mu.Unlock()
}

func (i *Indexer) reResolveAll(root string) {
	i.mu.RLock()
	snapshot := i.projGraph.Snapshot()
	i.mu.RUnlock()
	resolver := newImportResolver(root, snapshot.Files)
	dependencies := make(map[string][]string, len(snapshot.Files))
	for _, file := range snapshot.Files {
		dependencies[file.Path] = resolver.resolve(file.Path, file.Language, file.Imports)
	}
	i.mu.Lock()
	i.projGraph.SetResolvedDependencies(dependencies)
	i.mu.Unlock()
}

func (i *Indexer) saveCurrentGraph() error {
	i.mu.RLock()
	root := i.root
	snapshotGraph := i.projGraph
	i.mu.RUnlock()
	return i.storage.SaveGraph(root, snapshotGraph)
}

func (i *Indexer) graphSnapshot() (string, graph.Snapshot) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.root, i.projGraph.Snapshot()
}

func (i *Indexer) discoverFiles(root string) ([]string, error) {
	files := make([]string, 0)
	err := filepath.WalkDir(root, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := entry.Name()
		if entry.IsDir() {
			if filePath != root && shouldSkipDir(name) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !entry.Type().IsRegular() || detectLanguage(filePath) == "" {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxIndexedFileSize {
			logger.Debug("skipping large file %s (%d bytes)", filePath, info.Size())
			return nil
		}
		files = append(files, filePath)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func (i *Indexer) resolveRoot(root string) (string, error) {
	root = strings.TrimSpace(root)
	base := i.baseDir
	if root == "" {
		root = base
	}
	candidate := root
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(base, candidate)
	}
	candidate = filepath.Clean(candidate)
	rel, err := filepath.Rel(base, candidate)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New(errors.ErrCodeInvalidInput, "project path must stay within the configured project")
	}
	return candidate, nil
}

func (i *Indexer) absolutePath(filePath string) (string, error) {
	root := i.Root()
	candidate := filePath
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	candidate = filepath.Clean(candidate)
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path is outside the indexed project")
	}
	return candidate, nil
}

func (i *Indexer) scopePath(scope string) (string, bool) {
	scope = strings.TrimSpace(scope)
	if scope == "" || scope == "." {
		return "", true
	}
	resolved, err := i.ResolvePath(scope)
	if err != nil {
		return "", false
	}
	if resolved == "." {
		return "", true
	}
	return strings.TrimSuffix(resolved, "/"), true
}

func (i *Indexer) isClosed() bool {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.closed
}

func (i *Indexer) ClearCache() {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	i.mu.Lock()
	i.cache = make(map[string]*cacheEntry)
	i.mu.Unlock()
}

func (i *Indexer) Close() error {
	i.closeOnce.Do(func() {
		i.indexMu.Lock()
		defer i.indexMu.Unlock()
		i.mu.Lock()
		i.closed = true
		i.mu.Unlock()
		if i.storage != nil {
			i.closeErr = i.storage.Close()
		}
	})
	return i.closeErr
}

func scoreFile(file graph.FileSnapshot, query string, terms []string, wildcard bool) (SearchResult, bool) {
	result := SearchResult{FilePath: file.Path, Language: file.Language}
	lowerPath := strings.ToLower(file.Path)
	base := path.Base(lowerPath)

	if wildcard {
		matched, _ := path.Match(strings.ToLower(query), base)
		if !matched {
			matched, _ = path.Match(strings.ToLower(query), lowerPath)
		}
		if matched {
			result.Score = 100
			result.Match = "file pattern match"
			return result, true
		}
		return result, false
	}

	score := 0
	switch {
	case base == query:
		score = 200
		result.Match = "file name match"
	case strings.Contains(base, query):
		score = 140
		result.Match = "file name match"
	case strings.Contains(lowerPath, query):
		score = 100
		result.Match = "file path match"
	}

	for _, symbol := range file.Symbols {
		lowerName := strings.ToLower(symbol.Name)
		symbolScore := 0
		switch {
		case lowerName == query:
			symbolScore = 180
		case strings.HasPrefix(lowerName, query):
			symbolScore = 130
		case strings.Contains(lowerName, query):
			symbolScore = 90
		}
		if symbolScore > score {
			score = symbolScore
			result.Line = symbol.Location.Line
			result.Match = fmt.Sprintf("symbol: %s (%s)", symbol.Name, symbol.Type)
		}
	}

	for _, exported := range file.Exports {
		if strings.Contains(strings.ToLower(exported), query) && score < 80 {
			score = 80
			result.Match = "export: " + exported
		}
	}
	for _, imported := range file.Imports {
		if strings.Contains(strings.ToLower(imported), query) && score < 60 {
			score = 60
			result.Match = "import: " + imported
		}
	}

	for lineNumber, line := range strings.Split(file.Content, "\n") {
		lowerLine := strings.ToLower(line)
		matched := strings.Contains(lowerLine, query)
		if !matched && len(terms) > 1 {
			matched = true
			for _, term := range terms {
				if !strings.Contains(lowerLine, term) {
					matched = false
					break
				}
			}
		}
		if matched {
			contentScore := 50
			if strings.Contains(lowerLine, query) {
				contentScore += 10
			}
			if contentScore >= score {
				score = contentScore
				result.Line = lineNumber + 1
				result.Match = strings.TrimSpace(line)
			}
			break
		}
	}

	if len(result.Match) > 240 {
		result.Match = string([]rune(result.Match)[:240]) + "..."
	}
	if score == 0 {
		return SearchResult{}, false
	}
	result.Score = score
	return result, true
}

func sortSearchResults(results []SearchResult) {
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		if results[i].FilePath != results[j].FilePath {
			return results[i].FilePath < results[j].FilePath
		}
		return results[i].Line < results[j].Line
	})
}

func containsTerm(text, term string) bool {
	return indexTerm(text, term) >= 0
}

// indexTerm finds a term on a word boundary. It also recognizes camelCase
// boundaries, so "auth" matches authMiddleware but not author.
func indexTerm(text, term string) int {
	if term == "" || text == "" {
		return -1
	}
	if !isSimpleTerm(term) {
		return strings.Index(strings.ToLower(text), strings.ToLower(term))
	}
	lowerText := strings.ToLower(text)
	lowerTerm := strings.ToLower(term)
	for offset := 0; offset <= len(lowerText)-len(lowerTerm); {
		index := strings.Index(lowerText[offset:], lowerTerm)
		if index < 0 {
			return -1
		}
		start := offset + index
		end := start + len(lowerTerm)
		beforeOK := start == 0 || !isAlphaNumeric(text[start-1])
		afterOK := end == len(text) || !isAlphaNumeric(text[end])
		if start > 0 && isUpper(text[start]) && isUpper(text[start-1]) {
			beforeOK = true
		}
		if end < len(text) && isUpper(text[end]) && (start == 0 || !isAlphaNumeric(text[start-1])) {
			afterOK = true
		}
		if beforeOK && afterOK {
			return start
		}
		offset = start + 1
	}
	return -1
}

func isSimpleTerm(term string) bool {
	for index := 0; index < len(term); index++ {
		if !isAlphaNumeric(term[index]) {
			return false
		}
	}
	return true
}

func isAlphaNumeric(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9'
}

func isUpper(char byte) bool {
	return char >= 'A' && char <= 'Z'
}

func lineAtOffset(content string, offset int) (int, string) {
	if offset < 0 || offset > len(content) {
		return 0, ""
	}
	line := 1 + strings.Count(content[:offset], "\n")
	start := strings.LastIndex(content[:offset], "\n") + 1
	end := strings.Index(content[offset:], "\n")
	if end < 0 {
		end = len(content)
	} else {
		end += offset
	}
	return line, strings.TrimSpace(content[start:end])
}

func convertSymbols(symbols []parser.Symbol) []graph.Symbol {
	converted := make([]graph.Symbol, len(symbols))
	for idx, symbol := range symbols {
		converted[idx] = graph.Symbol{
			Name: symbol.Name,
			Type: symbol.Type,
			Location: graph.Location{
				File:      symbol.Location.File,
				Line:      symbol.Location.Line,
				Column:    symbol.Location.Column,
				EndLine:   symbol.Location.EndLine,
				EndColumn: symbol.Location.EndColumn,
			},
		}
	}
	return converted
}

func normalizeSearchLimit(limit int) int {
	if limit <= 0 {
		return 10
	}
	if limit > maxSearchResults {
		return maxSearchResults
	}
	return limit
}

func estimateTokens(content string) int {
	if content == "" {
		return 0
	}
	return (len([]rune(content)) + 3) / 4
}

func shouldSkipDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "vendor", "__pycache__", "venv", "target", "dist", "build", "coverage":
		return true
	default:
		return false
	}
}

func detectLanguage(filePath string) string {
	langMap := map[string]string{
		".go":  "go",
		".js":  "js",
		".jsx": "js",
		".ts":  "ts",
		".tsx": "ts",
		".mjs": "js",
		".cjs": "js",
		".py":  "py",
		".rs":  "rs",
	}
	return langMap[strings.ToLower(filepath.Ext(filePath))]
}

type importResolver struct {
	root       string
	modulePath string
	files      map[string]struct{}
	dirs       map[string][]string
}

func newImportResolver(root string, files []graph.FileSnapshot) *importResolver {
	resolver := &importResolver{
		root:  root,
		files: make(map[string]struct{}, len(files)),
		dirs:  make(map[string][]string),
	}
	for _, file := range files {
		resolver.files[file.Path] = struct{}{}
		dir := path.Dir(file.Path)
		resolver.dirs[dir] = append(resolver.dirs[dir], file.Path)
	}
	for dir := range resolver.dirs {
		sort.Strings(resolver.dirs[dir])
	}
	if data, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "module" {
				resolver.modulePath = fields[1]
				break
			}
		}
	}
	return resolver
}

func (r *importResolver) resolve(from, language string, imports []string) []string {
	resolved := make(map[string]bool)
	for _, imported := range imports {
		for _, candidate := range r.resolveOne(from, language, imported) {
			if candidate != from {
				resolved[candidate] = true
			}
		}
	}
	result := make([]string, 0, len(resolved))
	for candidate := range resolved {
		result = append(result, candidate)
	}
	sort.Strings(result)
	return result
}

func (r *importResolver) resolveOne(from, language, imported string) []string {
	imported = strings.TrimSpace(imported)
	if imported == "" {
		return nil
	}
	switch language {
	case "go":
		if r.modulePath != "" && (imported == r.modulePath || strings.HasPrefix(imported, r.modulePath+"/")) {
			dir := strings.TrimPrefix(strings.TrimPrefix(imported, r.modulePath), "/")
			return r.filesInDir(dir, ".go")
		}
	case "js", "ts":
		if strings.HasPrefix(imported, ".") {
			return r.candidates(path.Join(path.Dir(from), imported))
		}
		if strings.HasPrefix(imported, "@/") {
			return r.candidates(path.Join("src", strings.TrimPrefix(imported, "@/")))
		}
	case "py":
		if strings.HasPrefix(imported, ".") {
			level := len(imported) - len(strings.TrimLeft(imported, "."))
			baseDir := path.Dir(from)
			for level > 1 {
				baseDir = path.Dir(baseDir)
				level--
			}
			remainder := strings.TrimLeft(imported, ".")
			remainder = strings.ReplaceAll(remainder, ".", "/")
			if remainder == "" {
				return nil
			}
			return r.candidates(path.Join(baseDir, remainder))
		}
		return r.candidates(strings.ReplaceAll(imported, ".", "/"))
	case "rs":
		switch {
		case strings.HasPrefix(imported, "crate::"):
			remainder := strings.ReplaceAll(strings.TrimPrefix(imported, "crate::"), "::", "/")
			parts := strings.Split(remainder, "/")
			candidates := make([]string, 0)
			for length := len(parts); length > 0; length-- {
				base := path.Join("src", strings.Join(parts[:length], "/"))
				candidates = append(candidates, r.candidates(base)...)
				candidates = append(candidates, r.candidates(path.Join(base, "mod"))...)
			}
			return candidates
		case strings.HasPrefix(imported, "self::"):
			remainder := strings.ReplaceAll(strings.TrimPrefix(imported, "self::"), "::", "/")
			return r.candidates(path.Join(path.Dir(from), remainder))
		case strings.HasPrefix(imported, "super::"):
			remainder := strings.ReplaceAll(strings.TrimPrefix(imported, "super::"), "::", "/")
			return r.candidates(path.Join(path.Dir(path.Dir(from)), remainder))
		case strings.HasPrefix(imported, "mod:"):
			name := strings.TrimPrefix(imported, "mod:")
			base := path.Join(path.Dir(from), name)
			return append(r.candidates(base), r.candidates(path.Join(base, "mod"))...)
		}
	}
	return nil
}

func (r *importResolver) candidates(base string) []string {
	base = path.Clean(strings.TrimPrefix(base, "/"))
	if base == "." || strings.HasPrefix(base, "../") {
		return nil
	}
	if _, ok := r.files[base]; ok {
		return []string{base}
	}
	extensions := []string{".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".py", ".rs"}
	for _, ext := range extensions {
		candidate := base + ext
		if _, ok := r.files[candidate]; ok {
			return []string{candidate}
		}
	}
	for _, ext := range extensions {
		candidate := path.Join(base, "index"+ext)
		if _, ok := r.files[candidate]; ok {
			return []string{candidate}
		}
	}
	return r.filesInDir(base, "")
}

func (r *importResolver) filesInDir(dir, extension string) []string {
	files := r.dirs[path.Clean(dir)]
	if extension == "" {
		return append([]string(nil), files...)
	}
	result := make([]string, 0)
	for _, file := range files {
		if strings.HasSuffix(file, extension) {
			result = append(result, file)
		}
	}
	return result
}
