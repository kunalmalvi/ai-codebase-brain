package storage

import (
	"testing"

	"github.com/kunalmalvi/ai-codebase-brain/internal/graph"
)

func TestBadgerReplacesGenerations(t *testing.T) {
	dir := t.TempDir()
	store, err := NewBadgerStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := graph.NewGraph()
	first.UpsertFile(graph.FileSnapshot{Path: "a.go", Language: "go", Content: "package a", RelationshipsResolved: true})
	first.UpsertFile(graph.FileSnapshot{Path: "b.go", Language: "go", Content: "package b", RelationshipsResolved: true})
	if err := store.SaveGraph(dir, first); err != nil {
		t.Fatal(err)
	}
	second := graph.NewGraph()
	second.UpsertFile(graph.FileSnapshot{Path: "c.go", Language: "go", Content: "package c", RelationshipsResolved: true})
	if err := store.SaveGraph(dir, second); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewBadgerStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	loaded, err := reopened.LoadGraph(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NodeCount() != 1 {
		t.Fatalf("expected only the latest generation, got %d files", loaded.NodeCount())
	}
	file, ok := loaded.GetFileSnapshot("c.go")
	if !ok || file.Content != "package c" {
		t.Fatalf("content not restored: %+v", file)
	}
}

func TestOpenFallsBackWhenLocked(t *testing.T) {
	dir := t.TempDir()
	holder, err := NewBadgerStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	store, err := Open(dir)
	if err == nil {
		t.Fatal("expected a lock error")
	}
	if store == nil || store.Persistent() {
		t.Fatal("expected in-memory fallback storage")
	}
}
