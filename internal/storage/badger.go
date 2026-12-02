package storage

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/datadir"
	"github.com/kunalmalvi/ai-codebase-brain/internal/graph"
	"github.com/dgraph-io/badger/v4"
)

const (
	manifestVersion = 2
	legacyVersion   = 1
)

// BadgerStorage persists each file in its own compressed value and publishes a
// new generation with a small manifest transaction. A crash can leave orphaned
// data, but it cannot expose a partially written graph to readers.
type BadgerStorage struct {
	db             *badger.DB
	mu             sync.Mutex
	lastGeneration int64
	closeOnce      sync.Once
	closeErr       error
}

type manifest struct {
	Version    int    `json:"version"`
	Generation string `json:"generation"`
	FileCount  int    `json:"file_count"`
}

type legacySnapshot struct {
	Version int                  `json:"version"`
	Files   []graph.FileSnapshot `json:"files"`
}

func NewBadgerStorage(projectPath string) (*BadgerStorage, error) {
	dir, err := datadir.Ensure(projectPath, "index")
	if err != nil {
		return nil, fmt.Errorf("failed to create storage dir: %w", err)
	}
	// Badger's defaults target large databases (64 MiB memtables x5 and a
	// 256 MiB block cache). A code index is small, so keep the footprint low.
	opts := badger.DefaultOptions(dir).
		WithLogger(nil).
		WithMemTableSize(8 << 20).
		WithNumMemtables(2).
		WithBlockCacheSize(16 << 20).
		WithValueLogFileSize(64 << 20).
		WithNumCompactors(2)
	db, err := badger.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("failed to open index database: %w", err)
	}
	return &BadgerStorage{db: db}, nil
}

func manifestKey(projectID string) []byte {
	return []byte("graph:" + projectID)
}

func dataPrefix(projectID, generation string) []byte {
	return []byte(fmt.Sprintf("graph-data:%s:%s:", projectID, generation))
}

func (s *BadgerStorage) SaveGraph(projectID string, g *graph.Graph) error {
	if g == nil {
		return fmt.Errorf("cannot save a nil graph")
	}
	snapshot := g.Snapshot()
	sort.Slice(snapshot.Files, func(i, j int) bool { return snapshot.Files[i].Path < snapshot.Files[j].Path })

	s.mu.Lock()
	defer s.mu.Unlock()

	generation := s.nextGeneration()
	prefix := dataPrefix(projectID, generation)
	batch := s.db.NewWriteBatch()
	defer batch.Cancel()
	for index, file := range snapshot.Files {
		payload, err := json.Marshal(file)
		if err != nil {
			return fmt.Errorf("failed to encode %s: %w", file.Path, err)
		}
		compressed, err := compress(payload)
		if err != nil {
			return fmt.Errorf("failed to compress %s: %w", file.Path, err)
		}
		key := []byte(fmt.Sprintf("%s%08d", prefix, index))
		if err := batch.Set(key, compressed); err != nil {
			return fmt.Errorf("failed to stage %s: %w", file.Path, err)
		}
	}
	if err := batch.Flush(); err != nil {
		return fmt.Errorf("failed to write graph data: %w", err)
	}

	manifestBytes, err := json.Marshal(manifest{
		Version:    manifestVersion,
		Generation: generation,
		FileCount:  len(snapshot.Files),
	})
	if err != nil {
		return fmt.Errorf("failed to encode graph manifest: %w", err)
	}
	if err := s.db.Update(func(txn *badger.Txn) error {
		return txn.Set(manifestKey(projectID), manifestBytes)
	}); err != nil {
		return fmt.Errorf("failed to publish graph manifest: %w", err)
	}

	if err := s.deleteOldGenerations(projectID, generation); err != nil {
		return fmt.Errorf("graph saved but old generations could not be removed: %w", err)
	}
	return nil
}

func (s *BadgerStorage) LoadGraph(projectID string) (*graph.Graph, error) {
	g := graph.NewGraph()
	s.mu.Lock()
	defer s.mu.Unlock()

	var manifestValue []byte
	err := s.db.View(func(txn *badger.Txn) error {
		item, err := txn.Get(manifestKey(projectID))
		if err == badger.ErrKeyNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		manifestValue, err = item.ValueCopy(nil)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read graph manifest: %w", err)
	}
	if len(manifestValue) == 0 {
		return g, nil
	}

	var current manifest
	if err := json.Unmarshal(manifestValue, &current); err == nil && current.Version == manifestVersion {
		if current.Generation == "" {
			return nil, fmt.Errorf("graph manifest has no generation")
		}
		files, err := s.loadGeneration(projectID, current)
		if err != nil {
			return nil, err
		}
		g.Restore(graph.Snapshot{Version: 1, Files: files})
		return g, nil
	}

	// Backward compatibility with the single-value snapshot written by early
	// versions of this server.
	legacy, err := s.loadLegacySnapshot(manifestValue)
	if err != nil {
		return nil, err
	}
	g.Restore(graph.Snapshot{Version: 1, Files: legacy})
	return g, nil
}

func (s *BadgerStorage) loadGeneration(projectID string, current manifest) ([]graph.FileSnapshot, error) {
	prefix := dataPrefix(projectID, current.Generation)
	files := make([]graph.FileSnapshot, 0, current.FileCount)
	err := s.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		iterator := txn.NewIterator(opts)
		defer iterator.Close()
		for iterator.Seek(prefix); iterator.ValidForPrefix(prefix); iterator.Next() {
			item := iterator.Item()
			value, err := item.ValueCopy(nil)
			if err != nil {
				return err
			}
			decoded, err := decompress(value)
			if err != nil {
				return fmt.Errorf("failed to decompress graph entry: %w", err)
			}
			var file graph.FileSnapshot
			if err := json.Unmarshal(decoded, &file); err != nil {
				return fmt.Errorf("failed to decode graph entry: %w", err)
			}
			files = append(files, file)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to load graph data: %w", err)
	}
	if len(files) != current.FileCount {
		return nil, fmt.Errorf("graph manifest expects %d files but found %d", current.FileCount, len(files))
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func (s *BadgerStorage) loadLegacySnapshot(value []byte) ([]graph.FileSnapshot, error) {
	decoded, err := decompress(value)
	if err != nil {
		return nil, fmt.Errorf("failed to decompress legacy graph: %w", err)
	}
	var snapshot legacySnapshot
	if err := json.Unmarshal(decoded, &snapshot); err != nil {
		return nil, fmt.Errorf("failed to decode legacy graph: %w", err)
	}
	if snapshot.Version != legacyVersion {
		return nil, fmt.Errorf("unsupported graph snapshot version %d", snapshot.Version)
	}
	return snapshot.Files, nil
}

func (s *BadgerStorage) nextGeneration() string {
	now := time.Now().UnixNano()
	if now <= s.lastGeneration {
		now = s.lastGeneration + 1
	}
	s.lastGeneration = now
	return fmt.Sprintf("%d", now)
}

func (s *BadgerStorage) deleteOldGenerations(projectID, keepGeneration string) error {
	prefix := []byte("graph-data:" + projectID + ":")
	keepPrefix := string(dataPrefix(projectID, keepGeneration))
	keys := make([][]byte, 0)
	err := s.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		iterator := txn.NewIterator(opts)
		defer iterator.Close()
		for iterator.Seek(prefix); iterator.ValidForPrefix(prefix); iterator.Next() {
			key := iterator.Item().KeyCopy(nil)
			if !bytes.HasPrefix(key, []byte(keepPrefix)) {
				keys = append(keys, key)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	legacyPrefix := []byte("node:" + projectID + ":")
	err = s.db.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		iterator := txn.NewIterator(opts)
		defer iterator.Close()
		for iterator.Seek(legacyPrefix); iterator.ValidForPrefix(legacyPrefix); iterator.Next() {
			keys = append(keys, iterator.Item().KeyCopy(nil))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}

	batch := s.db.NewWriteBatch()
	defer batch.Cancel()
	for _, key := range keys {
		if err := batch.Delete(key); err != nil {
			return err
		}
	}
	return batch.Flush()
}

func (s *BadgerStorage) CleanupLegacySnapshots(projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteOldGenerations(projectID, "")
}

func (s *BadgerStorage) Persistent() bool { return true }

func (s *BadgerStorage) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closeErr = s.db.Close()
	})
	return s.closeErr
}

func compress(data []byte) ([]byte, error) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(data); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

func decompress(data []byte) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}
