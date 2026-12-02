package graph

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

type NodeID string
type NodeType string

const (
	NodeTypeFile     NodeType = "file"
	NodeTypeFunction NodeType = "function"
	NodeTypeClass    NodeType = "class"
	NodeTypeVariable NodeType = "variable"
	NodeTypeImport   NodeType = "import"
)

type Location struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndLine   int    `json:"end_line"`
	EndColumn int    `json:"end_column"`
}

type Node struct {
	ID       NodeID                 `json:"id"`
	Type     NodeType               `json:"type"`
	Name     string                 `json:"name"`
	Location Location               `json:"location"`
	Metadata map[string]interface{} `json:"metadata"`
}

type Edge struct {
	From   NodeID  `json:"from"`
	To     NodeID  `json:"to"`
	Type   string  `json:"type"`
	Weight float64 `json:"weight"`
}

type Symbol struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Location Location `json:"location"`
}

// FileSnapshot is the stable, typed representation persisted to disk.
type FileSnapshot struct {
	Path     string   `json:"path"`
	Language string   `json:"language"`
	Imports  []string `json:"imports"`
	Exports  []string `json:"exports"`
	Symbols  []Symbol `json:"symbols"`
	Content  string   `json:"content"`
	Hash     string   `json:"hash"`
	Size     int64    `json:"size"`
	ModTime  int64    `json:"mod_time"`
	Resolved []string `json:"resolved_imports,omitempty"`
	// RelationshipsResolved distinguishes a file with no local dependencies
	// from a file whose imports have not been resolved yet.
	RelationshipsResolved bool `json:"relationships_resolved,omitempty"`
}

type Snapshot struct {
	Version int            `json:"version"`
	Files   []FileSnapshot `json:"files"`
}

type Graph struct {
	mu            sync.RWMutex
	nodes         map[NodeID]*Node
	edges         map[NodeID][]NodeID
	adjacency     map[string][]string
	resolved      map[string][]string
	relationships map[string]bool
	fileNodes     map[string]*Node
}

func NewGraph() *Graph {
	return &Graph{
		nodes:         make(map[NodeID]*Node),
		edges:         make(map[NodeID][]NodeID),
		adjacency:     make(map[string][]string),
		resolved:      make(map[string][]string),
		relationships: make(map[string]bool),
		fileNodes:     make(map[string]*Node),
	}
}

func (g *Graph) AddFileNode(path, language string, imports, exports []string, symbols []Symbol) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.addFileNodeLocked(FileSnapshot{
		Path:     path,
		Language: language,
		Imports:  append([]string(nil), imports...),
		Exports:  append([]string(nil), exports...),
		Symbols:  append([]Symbol(nil), symbols...),
	})
}

// UpsertFile inserts or replaces all data for a file.
func (g *Graph) UpsertFile(file FileSnapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.addFileNodeLocked(file)
}

func (g *Graph) addFileNodeLocked(file FileSnapshot) {
	nodeID := NodeID(file.Path)
	imports := append([]string(nil), file.Imports...)
	exports := append([]string(nil), file.Exports...)
	symbols := append([]Symbol(nil), file.Symbols...)
	resolved := append([]string(nil), file.Resolved...)

	node := &Node{
		ID:   nodeID,
		Type: NodeTypeFile,
		Name: file.Path,
		Location: Location{
			File: file.Path,
		},
		Metadata: map[string]interface{}{
			"language": file.Language,
			"imports":  imports,
			"exports":  exports,
			"symbols":  symbols,
			"content":  file.Content,
			"hash":     file.Hash,
			"size":     file.Size,
			"mod_time": file.ModTime,
		},
	}
	g.nodes[nodeID] = node
	g.fileNodes[file.Path] = node
	g.adjacency[file.Path] = append([]string(nil), imports...)
	if file.RelationshipsResolved || file.Resolved != nil {
		g.resolved[file.Path] = append([]string(nil), resolved...)
		g.relationships[file.Path] = true
	} else {
		delete(g.resolved, file.Path)
		delete(g.relationships, file.Path)
	}
	g.edges[nodeID] = g.edges[nodeID][:0]
	for _, dep := range g.resolved[file.Path] {
		g.edges[nodeID] = append(g.edges[nodeID], NodeID(dep))
	}
}

func (g *Graph) AddNode(node *Node) {
	if node == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	clone := cloneNode(node)
	g.nodes[clone.ID] = clone
	if clone.Type == NodeTypeFile {
		g.fileNodes[clone.Name] = clone
	}
}

func (g *Graph) AddEdge(from, to NodeID, edgeType string, weight float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.edges[from] = append(g.edges[from], to)
	_ = edgeType
	_ = weight
}

func (g *Graph) GetNode(id string) *Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return cloneNode(g.fileNodes[id])
}

func (g *Graph) GetFileSnapshot(path string) (FileSnapshot, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	node, ok := g.fileNodes[path]
	if !ok {
		return FileSnapshot{}, false
	}
	return fileSnapshotFromNode(node, g.resolved[path], g.relationships[path]), true
}

func (g *Graph) GetNodes() []*Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	result := make([]*Node, 0, len(g.fileNodes))
	for _, node := range g.fileNodes {
		result = append(result, cloneNode(node))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

func (g *Graph) GetNodesLimited(limit int) []*Node {
	if limit <= 0 {
		return []*Node{}
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	names := make([]string, 0, len(g.fileNodes))
	for name := range g.fileNodes {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > limit {
		names = names[:limit]
	}
	result := make([]*Node, 0, len(names))
	for _, name := range names {
		result = append(result, cloneNode(g.fileNodes[name]))
	}
	return result
}

func (g *Graph) NodeCount() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return len(g.fileNodes)
}

func (g *Graph) GetRelated(filePath string) []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.relationships[filePath] {
		return append([]string(nil), g.resolved[filePath]...)
	}
	return append([]string(nil), g.adjacency[filePath]...)
}

func (g *Graph) GetImports(filePath string) []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if node, ok := g.fileNodes[filePath]; ok {
		if imports, ok := node.Metadata["imports"].([]string); ok {
			return append([]string(nil), imports...)
		}
	}
	return []string{}
}

func (g *Graph) GetExports(filePath string) []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if node, ok := g.fileNodes[filePath]; ok {
		if exports, ok := node.Metadata["exports"].([]string); ok {
			return append([]string(nil), exports...)
		}
	}
	return []string{}
}

// Search matches file paths and symbol names case-insensitively.
func (g *Graph) Search(query string) []*Node {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return []*Node{}
	}

	g.mu.RLock()
	defer g.mu.RUnlock()
	results := make([]*Node, 0)
	for _, node := range g.fileNodes {
		matched := strings.Contains(strings.ToLower(node.Name), query)
		if !matched {
			if symbols, ok := node.Metadata["symbols"].([]Symbol); ok {
				for _, symbol := range symbols {
					if strings.Contains(strings.ToLower(symbol.Name), query) {
						matched = true
						break
					}
				}
			}
		}
		if matched {
			results = append(results, cloneNode(node))
		}
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	return results
}

func (g *Graph) RemoveFile(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := NodeID(path)
	delete(g.nodes, id)
	delete(g.fileNodes, path)
	delete(g.adjacency, path)
	delete(g.resolved, path)
	delete(g.relationships, path)
	delete(g.edges, id)
}

// SetResolvedDependencies replaces local file relationships and keeps graph
// edges in sync. Raw import strings remain available as metadata.
func (g *Graph) SetResolvedDependencies(dependencies map[string][]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for path := range g.fileNodes {
		resolved := append([]string(nil), dependencies[path]...)
		g.resolved[path] = resolved
		g.relationships[path] = true
		id := NodeID(path)
		g.edges[id] = g.edges[id][:0]
		for _, dep := range resolved {
			g.edges[id] = append(g.edges[id], NodeID(dep))
		}
	}
}

func (g *Graph) Snapshot() Snapshot {
	g.mu.RLock()
	defer g.mu.RUnlock()
	files := make([]FileSnapshot, 0, len(g.fileNodes))
	for _, node := range g.fileNodes {
		files = append(files, fileSnapshotFromNode(node, g.resolved[node.Name], g.relationships[node.Name]))
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return Snapshot{Version: 1, Files: files}
}

func (g *Graph) Restore(snapshot Snapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nodes = make(map[NodeID]*Node)
	g.edges = make(map[NodeID][]NodeID)
	g.adjacency = make(map[string][]string)
	g.resolved = make(map[string][]string)
	g.relationships = make(map[string]bool)
	g.fileNodes = make(map[string]*Node)
	for _, file := range snapshot.Files {
		g.addFileNodeLocked(file)
	}
}

func (g *Graph) String() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return fmt.Sprintf("Graph{nodes: %d}", len(g.nodes))
}

func fileSnapshotFromNode(node *Node, resolved []string, relationshipsResolved bool) FileSnapshot {
	file := FileSnapshot{
		Path:                  node.Name,
		Resolved:              append([]string(nil), resolved...),
		RelationshipsResolved: relationshipsResolved,
	}
	if node.Metadata == nil {
		return file
	}
	file.Language, _ = node.Metadata["language"].(string)
	file.Imports, _ = node.Metadata["imports"].([]string)
	file.Exports, _ = node.Metadata["exports"].([]string)
	file.Symbols, _ = node.Metadata["symbols"].([]Symbol)
	file.Content, _ = node.Metadata["content"].(string)
	file.Hash, _ = node.Metadata["hash"].(string)
	file.Size, _ = node.Metadata["size"].(int64)
	file.ModTime, _ = node.Metadata["mod_time"].(int64)
	return file
}

func cloneNode(node *Node) *Node {
	if node == nil {
		return nil
	}
	clone := *node
	clone.Metadata = make(map[string]interface{}, len(node.Metadata))
	for key, value := range node.Metadata {
		switch typed := value.(type) {
		case []string:
			clone.Metadata[key] = append([]string(nil), typed...)
		case []Symbol:
			clone.Metadata[key] = append([]Symbol(nil), typed...)
		default:
			clone.Metadata[key] = value
		}
	}
	return &clone
}

func contains(s, substr string) bool {
	return strings.Contains(s, substr)
}

func containsAt(s, substr string) bool {
	return strings.Contains(s, substr)
}
