package storage

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/codebase-brain/internal/graph"
	"github.com/dgraph-io/badger/v4"
)

const snapshotVersion = 1

// BadgerStorage persists a complete graph snapshot per project. Writes replace
// the previous snapshot atomically, so deleted files cannot linger in the index.
type BadgerStorage struct {
	db        *badger.DB
	mu        sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

type storedSnapshot struct {
	Version int                  `json:"version"`
	Files   []graph.FileSnapshot `json:"files"`
}

func NewBadgerStorage(projectPath string) (*BadgerStorage, error) {
	dir := filepath.Join(projectPath, ".ai-coder-context", "index")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create storage dir: %w", err)
	}

	opts := badger.DefaultOptions(dir).WithLogger(nil)
	db, err := badger.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("failed to open index database: %w", err)
	}

	return &BadgerStorage{db: db}, nil
}

func snapshotKey(projectID string) []byte {
	return []byte("graph:" + projectID)
}

func (s *BadgerStorage) SaveGraph(projectID string, g *graph.Graph) error {
	if g == nil {
		return fmt.Errorf("cannot save a nil graph")
	}

	snapshot := g.Snapshot()
	payload, err := json.Marshal(storedSnapshot{Version: snapshotVersion, Files: snapshot.Files})
	if err != nil {
		return fmt.Errorf("failed to encode graph: %w", err)
	}

	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	if _, err := zw.Write(payload); err != nil {
		return fmt.Errorf("failed to compress graph: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("failed to finish graph compression: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.Update(func(txn *badger.Txn) error {
		return txn.Set(snapshotKey(projectID), compressed.Bytes())
	}); err != nil {
		return fmt.Errorf("failed to persist graph: %w", err)
	}
	return nil
}

func (s *BadgerStorage) LoadGraph(projectID string) (*graph.Graph, error) {
	g := graph.NewGraph()
	key := snapshotKey(projectID)

	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.db.View(func(txn *badger.Txn) error {
		item, err := txn.Get(key)
		if err == badger.ErrKeyNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		return item.Value(func(value []byte) error {
			zr, err := gzip.NewReader(bytes.NewReader(value))
			if err != nil {
				return fmt.Errorf("failed to decompress graph: %w", err)
			}
			defer zr.Close()

			decoded, err := io.ReadAll(zr)
			if err != nil {
				return fmt.Errorf("failed to read graph: %w", err)
			}
			var snapshot storedSnapshot
			if err := json.Unmarshal(decoded, &snapshot); err != nil {
				return fmt.Errorf("failed to decode graph: %w", err)
			}
			if snapshot.Version != snapshotVersion {
				return fmt.Errorf("unsupported graph snapshot version %d", snapshot.Version)
			}
			g.Restore(graph.Snapshot{Version: snapshot.Version, Files: snapshot.Files})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return g, nil
}

func (s *BadgerStorage) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = s.db.Close()
	})
	return s.closeErr
}

func (s *BadgerStorage) CleanupLegacySnapshots(projectID string) error {
	prefix := []byte("node:" + projectID + ":")
	s.mu.Lock()
	defer s.mu.Unlock()

	var keys [][]byte
	err := s.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
			keys = append(keys, it.Item().KeyCopy(nil))
		}
		return nil
	})
	if err != nil || len(keys) == 0 {
		return err
	}

	wb := s.db.NewWriteBatch()
	defer wb.Cancel()
	for _, key := range keys {
		if err := wb.Delete(key); err != nil {
			return err
		}
	}
	return wb.Flush()
}
