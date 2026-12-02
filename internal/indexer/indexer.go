// Package indexer maintains the in-memory code graph for one project and keeps
// it in sync with the files on disk.
//
// Scans are incremental: a file whose size and modification time match the
// previous scan is reused without being read, and a file whose content hash is
// unchanged is not re-parsed. That makes a rescan of an unchanged project cost
// little more than a directory listing, so queries can refresh the index on
// demand instead of trusting a stale snapshot.
package indexer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/config"
	"github.com/kunalmalvi/ai-codebase-brain/internal/graph"
	"github.com/kunalmalvi/ai-codebase-brain/internal/logger"
	"github.com/kunalmalvi/ai-codebase-brain/internal/parser"
	"github.com/kunalmalvi/ai-codebase-brain/internal/storage"
)

const (
	// MaxFileSize is the largest source file that is indexed. Larger files are
	// almost always generated or vendored.
	MaxFileSize = 1 << 20
	// MaxFiles caps the number of indexed files to bound memory use.
	MaxFiles = 50000

	maxRelatedResults = 500
	// racyWindow: a file modified this recently is re-read even when its size
	// and mtime match, because coarse timestamps can hide a second write.
	racyWindow = 2 * time.Second
	// persistInterval bounds how often background changes are written to disk.
	persistInterval = 10 * time.Second
)

var ErrClosed = stderrors.New("indexer is closed")

// IndexResult describes what a scan changed.
type IndexResult struct {
	Files     int
	Added     int
	Updated   int
	Removed   int
	Unchanged int
	Skipped   int
	Failed    int
	Truncated bool
	Duration  time.Duration
}

// Changed reports whether the scan added, updated, or removed any file.
func (r IndexResult) Changed() bool {
	return r.Added+r.Updated+r.Removed > 0
}

// Status describes the current state of the index.
type Status struct {
	Root          string
	Files         int
	Scanned       bool
	LastScan      time.Time
	Persistent    bool
	PersistReason string
}

type RelatedResult struct {
	FilePath string
	Type     string // "dependency" (imported by the file) or "dependent" (imports the file)
	Distance int
}

type IndexStats struct {
	Files       int
	TotalBytes  int64
	TotalTokens int
	Languages   map[string]int
	Largest     []FileTokens
}

type FileTokens struct {
	Path   string
	Tokens int
}

type Indexer struct {
	root    string
	gitRepo bool
	workers int
	parsers map[string]parser.Parser
	storage storage.Storage
	// storageErr explains why persistence is unavailable, if it is.
	storageErr error

	graphMu sync.RWMutex
	graph   *graph.Graph

	// indexMu serializes scans, incremental updates, and persistence.
	indexMu sync.Mutex

	stateMu  sync.Mutex
	scanned  bool
	lastScan time.Time
	dirty    bool

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
	stop      chan struct{}
	done      chan struct{}
}

// NewIndexer creates an indexer for cfg.ProjectPath backed by the on-disk
// index. If the on-disk index cannot be opened (for example because another
// server process holds its lock), the indexer falls back to memory and keeps
// working; Status reports the reason.
func NewIndexer(cfg *config.Config) (*Indexer, error) {
	if cfg == nil {
		cfg = config.Default()
	}
	root, err := filepath.Abs(cfg.ProjectPath)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve project path: %w", err)
	}
	root = filepath.Clean(root)
	store, openErr := storage.Open(root)
	idx := New(root, cfg.Workers, store)
	if openErr != nil {
		idx.storageErr = openErr
		logger.Warn("persistent index unavailable, using memory for this session: %v", openErr)
	}
	return idx, nil
}

// New creates an indexer with explicit storage. A nil store means memory only.
func New(root string, workers int, store storage.Storage) *Indexer {
	if workers <= 0 {
		workers = 4
	}
	if store == nil {
		store = storage.NewMemoryStorage()
	}
	idx := &Indexer{
		root:    filepath.Clean(root),
		gitRepo: isGitWorkTree(root),
		workers: workers,
		parsers: map[string]parser.Parser{
			"go": parser.NewGoParser(),
			"js": parser.NewJSParser(),
			"ts": parser.NewJSParser(),
			"py": parser.NewPythonParser(),
			"rs": parser.NewRustParser(),
		},
		storage: store,
		graph:   graph.NewGraph(),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	if loaded, err := store.LoadGraph(idx.root); err != nil {
		logger.Warn("ignoring unreadable persisted index: %v", err)
	} else if loaded.NodeCount() > 0 {
		idx.graph = loaded
		logger.Info("loaded %d files from the persisted index", loaded.NodeCount())
	}
	go idx.flushLoop()
	return idx
}

// Index scans the project, or one directory inside it, and persists any
// changes immediately. An empty target means the whole project.
func (i *Indexer) Index(target string) (IndexResult, error) {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	result, err := i.scanLocked(target)
	if err != nil {
		return result, err
	}
	if err := i.persistLocked(); err != nil {
		return result, fmt.Errorf("index updated in memory but could not be saved: %w", err)
	}
	return result, nil
}

// EnsureFresh rescans the project when the last full scan is older than
// maxAge. maxAge 0 always rescans; a negative maxAge scans only once per
// process. Concurrent callers share one scan.
func (i *Indexer) EnsureFresh(maxAge time.Duration) error {
	if i.isFresh(maxAge) {
		return nil
	}
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	if maxAge != 0 && i.isFresh(maxAge) {
		return nil
	}
	_, err := i.scanLocked("")
	return err
}

func (i *Indexer) isFresh(maxAge time.Duration) bool {
	i.stateMu.Lock()
	defer i.stateMu.Unlock()
	if !i.scanned {
		return false
	}
	if maxAge < 0 {
		return true
	}
	return maxAge > 0 && time.Since(i.lastScan) < maxAge
}

type fileStatus int

const (
	statusUnchanged fileStatus = iota
	statusTouched              // same content, new size/mtime metadata
	statusAdded
	statusUpdated
	statusSkipped
	statusMissing
	statusFailed
)

type outcome struct {
	rel    string
	status fileStatus
	file   graph.FileSnapshot
	err    error
}

func (i *Indexer) scanLocked(target string) (IndexResult, error) {
	if i.closed.Load() {
		return IndexResult{}, ErrClosed
	}
	started := time.Now()
	dir, relPrefix, err := i.resolveDir(target)
	if err != nil {
		return IndexResult{}, err
	}

	files, truncated, err := discoverFiles(i.root, dir)
	if err != nil {
		return IndexResult{}, fmt.Errorf("failed to list project files: %w", err)
	}
	previous := i.snapshotMap()
	outcomes := i.processAll(files, previous)

	result := IndexResult{Truncated: truncated}
	next := make([]graph.FileSnapshot, 0, len(previous)+len(files))
	seen := make(map[string]bool, len(outcomes))
	touched := false
	for _, item := range outcomes {
		switch item.status {
		case statusUnchanged:
			result.Unchanged++
		case statusTouched:
			result.Unchanged++
			touched = true
		case statusAdded:
			result.Added++
		case statusUpdated:
			result.Updated++
		case statusSkipped:
			result.Skipped++
			continue
		case statusMissing:
			continue
		case statusFailed:
			result.Failed++
			logger.Debug("failed to index %s: %v", item.rel, item.err)
			continue
		}
		seen[item.rel] = true
		next = append(next, item.file)
	}
	for rel, old := range previous {
		if !inScope(rel, relPrefix) {
			next = append(next, old)
			continue
		}
		if !seen[rel] {
			result.Removed++
		}
	}
	result.Files = len(next)

	if result.Changed() || touched {
		i.installLocked(next)
	}
	if relPrefix == "" {
		i.stateMu.Lock()
		i.scanned = true
		i.lastScan = started
		i.stateMu.Unlock()
	}
	if truncated {
		logger.Warn("project has more than %d indexable files; only the first %d are indexed", MaxFiles, MaxFiles)
	}
	result.Duration = time.Since(started)
	if result.Changed() {
		logger.Info("index updated in %s: %d added, %d updated, %d removed (%d files)",
			result.Duration.Round(time.Millisecond), result.Added, result.Updated, result.Removed, result.Files)
	}
	return result, nil
}

func (i *Indexer) processAll(files []string, previous map[string]graph.FileSnapshot) []outcome {
	workers := i.workers
	if workers > len(files) {
		workers = len(files)
	}
	if workers == 0 {
		return nil
	}
	jobs := make(chan string)
	results := make(chan outcome, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rel := range jobs {
				old, has := previous[rel]
				results <- i.processFile(rel, old, has)
			}
		}()
	}
	go func() {
		for _, rel := range files {
			jobs <- rel
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()
	outcomes := make([]outcome, 0, len(files))
	for item := range results {
		outcomes = append(outcomes, item)
	}
	return outcomes
}

func (i *Indexer) processFile(rel string, previous graph.FileSnapshot, hasPrevious bool) outcome {
	item := outcome{rel: rel}
	language := detectLanguage(rel)
	p, ok := i.parsers[language]
	if !ok {
		item.status = statusSkipped
		return item
	}
	abs := filepath.Join(i.root, filepath.FromSlash(rel))

	var content []byte
	var size, modTime int64
	for attempt := 0; ; attempt++ {
		before, err := os.Stat(abs)
		if err != nil {
			if stderrors.Is(err, os.ErrNotExist) {
				item.status = statusMissing
			} else {
				item.status, item.err = statusFailed, err
			}
			return item
		}
		if !before.Mode().IsRegular() || before.Size() > MaxFileSize {
			item.status = statusSkipped
			return item
		}
		size, modTime = before.Size(), before.ModTime().UnixNano()
		if hasPrevious && previous.Size == size && previous.ModTime == modTime &&
			time.Since(before.ModTime()) > racyWindow {
			item.status, item.file = statusUnchanged, previous
			return item
		}
		content, err = os.ReadFile(abs)
		if err != nil {
			if stderrors.Is(err, os.ErrNotExist) {
				item.status = statusMissing
			} else {
				item.status, item.err = statusFailed, err
			}
			return item
		}
		after, err := os.Stat(abs)
		stable := err == nil && after.Size() == before.Size() && after.ModTime().Equal(before.ModTime())
		if stable {
			break
		}
		if attempt >= 2 {
			// The file keeps changing (an editor or generator is writing it).
			// Index what was read and force a re-read on the next scan.
			size, modTime = int64(len(content)), 0
			break
		}
	}

	if isBinary(content) || looksMinified(content) {
		item.status = statusSkipped
		return item
	}
	digest := sha256.Sum256(content)
	hash := hex.EncodeToString(digest[:])
	if hasPrevious && previous.Hash == hash {
		updated := previous
		updated.Size, updated.ModTime = size, modTime
		item.file = updated
		item.status = statusTouched
		if previous.Size == size && previous.ModTime == modTime {
			item.status = statusUnchanged
		}
		return item
	}

	file := graph.FileSnapshot{
		Path:     rel,
		Language: language,
		Content:  string(content),
		Hash:     hash,
		Size:     size,
		ModTime:  modTime,
		Imports:  []string{},
		Exports:  []string{},
		Symbols:  []graph.Symbol{},
	}
	// A parse failure keeps the file searchable by content; it only loses
	// structure until it parses again.
	if parsed, err := p.ParseSource(abs, content); err == nil && parsed != nil {
		file.Imports = append([]string(nil), parsed.Imports...)
		file.Exports = append([]string(nil), parsed.Exports...)
		file.Symbols = convertSymbols(rel, parsed.Symbols)
	} else if err != nil {
		logger.Debug("indexing %s without structure: %v", rel, err)
	}
	item.file = file
	item.status = statusAdded
	if hasPrevious {
		item.status = statusUpdated
	}
	return item
}

// installLocked resolves imports for the full file set and swaps in a new graph.
func (i *Indexer) installLocked(files []graph.FileSnapshot) {
	resolver := newImportResolver(i.root, files)
	for index := range files {
		files[index].Resolved = resolver.resolve(files[index].Path, files[index].Language, files[index].Imports)
		files[index].RelationshipsResolved = true
	}
	next := graph.NewGraph()
	next.Restore(graph.Snapshot{Version: 1, Files: files})
	i.graphMu.Lock()
	i.graph = next
	i.graphMu.Unlock()
	i.stateMu.Lock()
	i.dirty = true
	i.stateMu.Unlock()
}

// UpdateFiles re-indexes specific files, typically from file watcher events.
// Missing files are removed from the index.
func (i *Indexer) UpdateFiles(paths []string) error {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	if i.closed.Load() {
		return ErrClosed
	}
	current := i.snapshotMap()
	changed := false
	var errs []error
	rels := make([]string, 0, len(paths))
	for _, candidate := range paths {
		if rel, err := i.ResolvePath(candidate); err == nil && rel != "." {
			rels = append(rels, rel)
		}
	}
	skip := excluded(i.root, i.gitRepo, rels)
	for _, rel := range rels {
		if skip[rel] {
			if _, has := current[rel]; has {
				delete(current, rel)
				changed = true
			}
			continue
		}
		old, has := current[rel]
		item := i.processFile(rel, old, has)
		switch item.status {
		case statusAdded, statusUpdated, statusTouched:
			current[rel] = item.file
			changed = true
		case statusMissing, statusSkipped:
			if has {
				delete(current, rel)
				changed = true
			}
		case statusFailed:
			errs = append(errs, fmt.Errorf("%s: %w", rel, item.err))
		}
	}
	if changed {
		i.installLocked(mapValues(current))
	}
	return stderrors.Join(errs...)
}

// RemovePrefix removes a file, or every file below a directory, from the index.
func (i *Indexer) RemovePrefix(target string) error {
	return i.RemoveFiles([]string{target})
}

// RemoveFiles removes files or directory trees from the index.
func (i *Indexer) RemoveFiles(paths []string) error {
	i.indexMu.Lock()
	defer i.indexMu.Unlock()
	if i.closed.Load() {
		return ErrClosed
	}
	current := i.snapshotMap()
	changed := false
	for _, candidate := range paths {
		rel, err := i.ResolvePath(candidate)
		if err != nil {
			continue
		}
		for existing := range current {
			if rel == "." || existing == rel || strings.HasPrefix(existing, rel+"/") {
				delete(current, existing)
				changed = true
			}
		}
	}
	if changed {
		i.installLocked(mapValues(current))
	}
	return nil
}

func (i *Indexer) persistLocked() error {
	i.stateMu.Lock()
	dirty := i.dirty
	i.stateMu.Unlock()
	if !dirty {
		return nil
	}
	if !i.storage.Persistent() {
		i.stateMu.Lock()
		i.dirty = false
		i.stateMu.Unlock()
		return nil
	}
	if err := i.storage.SaveGraph(i.root, i.currentGraph()); err != nil {
		return err
	}
	i.stateMu.Lock()
	i.dirty = false
	i.stateMu.Unlock()
	return nil
}

func (i *Indexer) flushLoop() {
	defer close(i.done)
	ticker := time.NewTicker(persistInterval)
	defer ticker.Stop()
	for {
		select {
		case <-i.stop:
			return
		case <-ticker.C:
			i.indexMu.Lock()
			if !i.closed.Load() {
				if err := i.persistLocked(); err != nil {
					logger.Warn("failed to save index: %v", err)
				}
			}
			i.indexMu.Unlock()
		}
	}
}

// Close saves pending changes and releases the on-disk index.
func (i *Indexer) Close() error {
	i.closeOnce.Do(func() {
		close(i.stop)
		<-i.done
		i.indexMu.Lock()
		defer i.indexMu.Unlock()
		saveErr := i.persistLocked()
		i.closed.Store(true)
		i.closeErr = stderrors.Join(saveErr, i.storage.Close())
	})
	return i.closeErr
}

func (i *Indexer) currentGraph() *graph.Graph {
	i.graphMu.RLock()
	defer i.graphMu.RUnlock()
	return i.graph
}

func (i *Indexer) snapshotFiles() []graph.FileSnapshot {
	return i.currentGraph().Snapshot().Files
}

func (i *Indexer) snapshotMap() map[string]graph.FileSnapshot {
	files := i.snapshotFiles()
	result := make(map[string]graph.FileSnapshot, len(files))
	for _, file := range files {
		result[file.Path] = file
	}
	return result
}

// Root returns the absolute project root.
func (i *Indexer) Root() string {
	return i.root
}

// Status reports index size, freshness, and persistence.
func (i *Indexer) Status() Status {
	i.stateMu.Lock()
	status := Status{Root: i.root, Scanned: i.scanned, LastScan: i.lastScan}
	i.stateMu.Unlock()
	status.Files = i.NodeCount()
	status.Persistent = i.storage.Persistent()
	if i.storageErr != nil {
		status.PersistReason = i.storageErr.Error()
	}
	return status
}

func (i *Indexer) NodeCount() int {
	return i.currentGraph().NodeCount()
}

// ResolvePath converts an absolute or project-relative path to the
// slash-separated project-relative form used by the index ("." is the root).
func (i *Indexer) ResolvePath(filePath string) (string, error) {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return "", fmt.Errorf("file path is required")
	}
	candidate := filepath.FromSlash(filePath)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(i.root, candidate)
	}
	rel, err := filepath.Rel(i.root, filepath.Clean(candidate))
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path is outside the project: %s", filePath)
	}
	return filepath.ToSlash(rel), nil
}

func (i *Indexer) resolveDir(target string) (string, string, error) {
	if strings.TrimSpace(target) == "" {
		target = i.root
	}
	rel, err := i.ResolvePath(target)
	if err != nil {
		return "", "", err
	}
	dir := filepath.Join(i.root, filepath.FromSlash(rel))
	info, err := os.Stat(dir)
	if err != nil {
		return "", "", fmt.Errorf("cannot access %s: %w", target, err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("not a directory: %s", target)
	}
	if rel == "." {
		rel = ""
	}
	return dir, rel, nil
}

func inScope(rel, prefix string) bool {
	return prefix == "" || rel == prefix || strings.HasPrefix(rel, prefix+"/")
}

// GetFileInfo returns the indexed data for a file.
func (i *Indexer) GetFileInfo(filePath string) (graph.FileSnapshot, bool) {
	rel, err := i.ResolvePath(filePath)
	if err != nil {
		return graph.FileSnapshot{}, false
	}
	return i.currentGraph().GetFileSnapshot(rel)
}

// Files returns up to limit indexed files in path order.
func (i *Indexer) Files(limit int) []graph.FileSnapshot {
	files := i.snapshotFiles()
	if limit > 0 && len(files) > limit {
		files = files[:limit]
	}
	return files
}

// GetGraphOverview returns up to limit file nodes in path order.
func (i *Indexer) GetGraphOverview(limit int) []*graph.Node {
	if limit <= 0 {
		return []*graph.Node{}
	}
	return i.currentGraph().GetNodesLimited(limit)
}

// GetRelated walks resolved imports breadth-first. direction is "both"
// (default), "dependencies" (files this file imports), or "dependents" (files
// that import this file).
func (i *Indexer) GetRelated(filePath string, depth int, direction string) []RelatedResult {
	results := []RelatedResult{}
	if depth <= 0 {
		return results
	}
	rel, err := i.ResolvePath(filePath)
	if err != nil {
		return results
	}
	files := i.snapshotMap()
	if _, ok := files[rel]; !ok {
		return results
	}
	dependents := make(map[string][]string)
	for _, file := range files {
		for _, dep := range file.Resolved {
			dependents[dep] = append(dependents[dep], file.Path)
		}
	}

	walk := func(kind string, next func(string) []string) {
		visited := map[string]bool{rel: true}
		level := []string{rel}
		for distance := 1; distance <= depth && len(level) > 0; distance++ {
			found := make(map[string]bool)
			for _, current := range level {
				for _, candidate := range next(current) {
					if _, exists := files[candidate]; exists && !visited[candidate] {
						found[candidate] = true
					}
				}
			}
			level = make([]string, 0, len(found))
			for candidate := range found {
				visited[candidate] = true
				level = append(level, candidate)
			}
			sort.Strings(level)
			for _, candidate := range level {
				if len(results) >= maxRelatedResults {
					return
				}
				results = append(results, RelatedResult{FilePath: candidate, Type: kind, Distance: distance})
			}
		}
	}
	if direction != "dependents" {
		walk("dependency", func(current string) []string { return files[current].Resolved })
	}
	if direction != "dependencies" {
		walk("dependent", func(current string) []string { return dependents[current] })
	}
	return results
}

// GetFileContext renders imports, exports, dependencies, dependents, and
// symbols for one file.
func (i *Indexer) GetFileContext(filePath, contextType string) string {
	file, ok := i.GetFileInfo(filePath)
	if !ok {
		return "File not found in index: " + filePath
	}
	var out strings.Builder
	fmt.Fprintf(&out, "File: %s\nLanguage: %s\nLines: %d | Size: %d bytes | ~%d tokens\n",
		file.Path, LanguageName(file.Language), lineCount(file.Content), len(file.Content), EstimateTokens(file.Content))

	section := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&out, "\n%s:\n", title)
		for _, item := range items {
			fmt.Fprintf(&out, "  - %s\n", item)
		}
	}
	if contextType == "all" || contextType == "imports" {
		section("Imports", file.Imports)
	}
	if contextType == "all" || contextType == "exports" {
		section("Exports", file.Exports)
	}
	if contextType == "all" || contextType == "dependencies" {
		section("Depends on (local files)", file.Resolved)
		dependents := []string{}
		for _, related := range i.GetRelated(file.Path, 1, "dependents") {
			dependents = append(dependents, related.FilePath)
		}
		section("Used by", dependents)
	}
	if contextType == "all" && len(file.Symbols) > 0 {
		out.WriteString("\nSymbols:\n")
		for _, symbol := range file.Symbols {
			fmt.Fprintf(&out, "  - %s %s (line %d)\n", symbol.Type, symbol.Name, symbol.Location.Line)
		}
	}
	return out.String()
}

// Stats summarizes the indexed content.
func (i *Indexer) Stats() IndexStats {
	files := i.snapshotFiles()
	stats := IndexStats{Files: len(files), Languages: make(map[string]int)}
	all := make([]FileTokens, 0, len(files))
	for _, file := range files {
		tokens := EstimateTokens(file.Content)
		stats.TotalBytes += int64(len(file.Content))
		stats.TotalTokens += tokens
		stats.Languages[LanguageName(file.Language)]++
		all = append(all, FileTokens{Path: file.Path, Tokens: tokens})
	}
	sort.Slice(all, func(a, b int) bool {
		if all[a].Tokens != all[b].Tokens {
			return all[a].Tokens > all[b].Tokens
		}
		return all[a].Path < all[b].Path
	})
	if len(all) > 5 {
		all = all[:5]
	}
	stats.Largest = all
	return stats
}

// EstimateTokens approximates model tokens as one per four characters.
func EstimateTokens(content string) int {
	if content == "" {
		return 0
	}
	return (len([]rune(content)) + 3) / 4
}

// LanguageName converts an index language key to a display name.
func LanguageName(key string) string {
	switch key {
	case "go":
		return "Go"
	case "js":
		return "JavaScript"
	case "ts":
		return "TypeScript"
	case "py":
		return "Python"
	case "rs":
		return "Rust"
	case "":
		return "Unknown"
	default:
		return key
	}
}

func detectLanguage(filePath string) string {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".go":
		return "go"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "js"
	case ".ts", ".tsx", ".mts", ".cts":
		return "ts"
	case ".py":
		return "py"
	case ".rs":
		return "rs"
	default:
		return ""
	}
}

func convertSymbols(rel string, symbols []parser.Symbol) []graph.Symbol {
	converted := make([]graph.Symbol, len(symbols))
	for index, symbol := range symbols {
		converted[index] = graph.Symbol{
			Name: symbol.Name,
			Type: symbol.Type,
			Location: graph.Location{
				File:      rel,
				Line:      symbol.Location.Line,
				Column:    symbol.Location.Column,
				EndLine:   symbol.Location.EndLine,
				EndColumn: symbol.Location.EndColumn,
			},
		}
	}
	return converted
}

func isBinary(content []byte) bool {
	sample := content
	if len(sample) > 8000 {
		sample = sample[:8000]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

// looksMinified flags bundled or minified sources: large files whose average
// line is far longer than hand-written code.
func looksMinified(content []byte) bool {
	if len(content) < 20000 {
		return false
	}
	lines := bytes.Count(content, []byte{'\n'}) + 1
	return len(content)/lines > 500
}

func lineCount(content string) int {
	if content == "" {
		return 0
	}
	return strings.Count(content, "\n") + 1
}

func mapValues(files map[string]graph.FileSnapshot) []graph.FileSnapshot {
	values := make([]graph.FileSnapshot, 0, len(files))
	for _, file := range files {
		values = append(values, file)
	}
	return values
}
