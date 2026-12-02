package watcher

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/indexer"
	"github.com/kunalmalvi/ai-codebase-brain/internal/logger"
	"github.com/fsnotify/fsnotify"
)

const debounceInterval = 300 * time.Millisecond

type FileWatcher struct {
	indexer *indexer.Indexer
	watcher *fsnotify.Watcher

	mu        sync.Mutex
	started   bool
	closed    bool
	root      string
	done      chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once
}

func NewFileWatcher(idx *indexer.Indexer) (*FileWatcher, error) {
	if idx == nil {
		return nil, os.ErrInvalid
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &FileWatcher{
		indexer: idx,
		watcher: watcher,
		done:    make(chan struct{}),
	}, nil
}

func (w *FileWatcher) Start(root string) error {
	w.mu.Lock()
	if w.started {
		w.mu.Unlock()
		return nil
	}
	if w.closed {
		w.mu.Unlock()
		return os.ErrClosed
	}
	w.started = true
	w.mu.Unlock()

	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.root = absoluteRoot
	w.mu.Unlock()
	if err := w.addTree(absoluteRoot); err != nil {
		w.mu.Lock()
		w.started = false
		w.mu.Unlock()
		return err
	}
	w.wg.Add(1)
	go w.run()
	logger.Info("file watcher started for %s", absoluteRoot)
	return nil
}

func (w *FileWatcher) OnChange(event fsnotify.Event) {
	w.processBatch(map[string]fsnotify.Op{event.Name: event.Op})
}

func (w *FileWatcher) Close() error {
	var err error
	w.closeOnce.Do(func() {
		w.mu.Lock()
		w.closed = true
		close(w.done)
		w.mu.Unlock()
		err = w.watcher.Close()
		w.wg.Wait()
	})
	return err
}

func (w *FileWatcher) run() {
	defer w.wg.Done()
	pending := make(map[string]fsnotify.Op)
	var timer *time.Timer
	var timerChannel <-chan time.Time

	flush := func() {
		if len(pending) > 0 {
			w.processBatch(pending)
			pending = make(map[string]fsnotify.Op)
		}
		timerChannel = nil
	}

	for {
		select {
		case <-w.done:
			if timer != nil {
				timer.Stop()
			}
			return
		case event, ok := <-w.watcher.Events:
			if !ok {
				return
			}
			if event.Op&fsnotify.Chmod != 0 && event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
				continue
			}
			if w.isIgnored(event.Name) {
				continue
			}
			if event.Has(fsnotify.Create) {
				if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
					if err := w.addTree(event.Name); err != nil {
						logger.Warn("failed to watch new directory %s: %v", event.Name, err)
					}
					_ = filepath.WalkDir(event.Name, func(filePath string, entry fs.DirEntry, err error) error {
						if err == nil && entry != nil && entry.Type().IsRegular() && isIndexable(filePath) {
							pending[filePath] = fsnotify.Create
						}
						return nil
					})
				}
			}
			pending[event.Name] = event.Op
			if timer == nil {
				timer = time.NewTimer(debounceInterval)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(debounceInterval)
			}
			timerChannel = timer.C
		case <-timerChannel:
			flush()
		case err, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
			logger.Warn("file watcher error: %v", err)
		}
	}
}

func (w *FileWatcher) processBatch(batch map[string]fsnotify.Op) {
	changed := make([]string, 0)
	removed := make([]string, 0)

	for filePath, op := range batch {
		if op&(fsnotify.Remove|fsnotify.Rename) != 0 {
			if _, err := os.Stat(filePath); os.IsNotExist(err) {
				removed = append(removed, filePath)
				continue
			}
		}
		if op&(fsnotify.Create|fsnotify.Write) != 0 {
			if info, err := os.Stat(filePath); err == nil && info.Mode().IsRegular() && isIndexable(filePath) {
				changed = append(changed, filePath)
			}
		}
	}

	for _, filePath := range removed {
		if err := w.indexer.RemovePrefix(filePath); err != nil {
			logger.Warn("failed to remove deleted path %s from index: %v", filePath, err)
		}
	}
	if len(changed) > 0 {
		if err := w.indexer.UpdateFiles(changed); err != nil {
			logger.Warn("failed to update index: %v", err)
		}
	}
}

// addTree watches dir and its subdirectories. Failing to watch a
// subdirectory (for example when the OS watch limit is reached) is logged and
// skipped; queries still rescan the project, so the index stays correct.
func (w *FileWatcher) addTree(dir string) error {
	w.mu.Lock()
	root := w.root
	w.mu.Unlock()
	warned := false
	return filepath.WalkDir(dir, func(filePath string, entry fs.DirEntry, err error) error {
		if err != nil {
			if filePath == dir {
				return err
			}
			return filepath.SkipDir
		}
		if !entry.IsDir() {
			return nil
		}
		if shouldIgnore(root, filePath) {
			return filepath.SkipDir
		}
		if err := w.watcher.Add(filePath); err != nil {
			if filePath == root {
				return err
			}
			if !warned {
				logger.Warn("not watching some directories (%v); changes there are picked up on the next query", err)
				warned = true
			}
			return filepath.SkipDir
		}
		return nil
	})
}

func (w *FileWatcher) isIgnored(filePath string) bool {
	w.mu.Lock()
	root := w.root
	w.mu.Unlock()
	return shouldIgnore(root, filePath)
}

func shouldIgnore(root, filePath string) bool {
	rel, err := filepath.Rel(root, filePath)
	if err != nil {
		return true
	}
	if rel == "." {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	for _, part := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		// Hidden directories include .git and the server's own data directory.
		if strings.HasPrefix(part, ".") || part == "node_modules" || part == "vendor" || part == "__pycache__" {
			return true
		}
	}
	return false
}

func isIndexable(filePath string) bool {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".mts", ".cts", ".py", ".rs":
		return true
	default:
		return false
	}
}
