// Package storage persists the code graph between server runs.
package storage

import (
	"sync"

	"github.com/kunalmalvi/ai-codebase-brain/internal/graph"
)

type Storage interface {
	SaveGraph(projectID string, g *graph.Graph) error
	LoadGraph(projectID string) (*graph.Graph, error)
	Close() error
	// Persistent reports whether saved graphs survive a restart.
	Persistent() bool
}

// Open returns Badger-backed storage for the project. If the database cannot
// be opened (most often because another server process already holds its
// lock), it returns in-memory storage together with the open error so the
// caller can log it and keep serving requests.
func Open(projectPath string) (Storage, error) {
	store, err := NewBadgerStorage(projectPath)
	if err != nil {
		return NewMemoryStorage(), err
	}
	return store, nil
}

// MemoryStorage keeps the last saved graph in memory. It is used when the
// on-disk index is unavailable and in tests.
type MemoryStorage struct {
	mu     sync.Mutex
	graphs map[string]graph.Snapshot
}

func NewMemoryStorage() *MemoryStorage {
	return &MemoryStorage{graphs: make(map[string]graph.Snapshot)}
}

func (m *MemoryStorage) SaveGraph(projectID string, g *graph.Graph) error {
	snapshot := g.Snapshot()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.graphs[projectID] = snapshot
	return nil
}

func (m *MemoryStorage) LoadGraph(projectID string) (*graph.Graph, error) {
	m.mu.Lock()
	snapshot, ok := m.graphs[projectID]
	m.mu.Unlock()
	g := graph.NewGraph()
	if ok {
		g.Restore(snapshot)
	}
	return g, nil
}

func (m *MemoryStorage) Close() error { return nil }

func (m *MemoryStorage) Persistent() bool { return false }
