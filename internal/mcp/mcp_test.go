package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/config"
	mcpapi "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func writeProjectFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setupProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeProjectFile(t, root, "go.mod", "module example.com/app\n\ngo 1.23\n")
	writeProjectFile(t, root, "main.go", "package main\n\nimport \"example.com/app/store\"\n\nfunc main() { store.Save(\"x\") }\n")
	writeProjectFile(t, root, "store/store.go", "package store\n\n// Save persists a record to the database.\nfunc Save(record string) error { return nil }\n")
	cfg := &config.Config{ProjectPath: root, Workers: 2, HistoryDir: filepath.Join(t.TempDir(), "history")}
	if err := Initialize(cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return root
}

func call(t *testing.T, handler server.ToolHandlerFunc, args map[string]interface{}) (string, bool) {
	t.Helper()
	var req mcpapi.CallToolRequest
	req.Params.Arguments = args
	result, err := handler(context.Background(), req)
	if err != nil {
		t.Fatalf("handler returned a protocol error: %v", err)
	}
	var text strings.Builder
	for _, content := range result.Content {
		if item, ok := content.(mcpapi.TextContent); ok {
			text.WriteString(item.Text)
		}
	}
	return text.String(), result.IsError
}

func TestToolSurface(t *testing.T) {
	names := ToolNames()
	if len(names) != 31 {
		t.Fatalf("expected 31 tools, got %d: %v", len(names), names)
	}
	seen := make(map[string]bool)
	for _, name := range names {
		if seen[name] {
			t.Fatalf("duplicate tool %s", name)
		}
		seen[name] = true
	}
	for _, spec := range toolSpecs() {
		if spec.handler == nil || spec.tool.Description == "" {
			t.Fatalf("tool %s is missing a handler or description", spec.tool.Name)
		}
	}
}

func TestQueriesSeeFileChangesWithoutReindexing(t *testing.T) {
	root := setupProject(t)
	text, isErr := call(t, handleSearch, map[string]interface{}{"query": "Save"})
	if isErr || !strings.Contains(text, "store/store.go") {
		t.Fatalf("initial search: %s", text)
	}
	writeProjectFile(t, root, "store/cache.go", "package store\n\nfunc WarmCache() {}\n")
	text, isErr = call(t, handleSearch, map[string]interface{}{"query": "WarmCache"})
	if isErr || !strings.Contains(text, "store/cache.go") {
		t.Fatalf("a new file must be found without index_project: %s", text)
	}
	if err := os.Remove(filepath.Join(root, "store/cache.go")); err != nil {
		t.Fatal(err)
	}
	text, _ = call(t, handleSearch, map[string]interface{}{"query": "WarmCache"})
	if strings.Contains(text, "store/cache.go") {
		t.Fatalf("a deleted file must disappear: %s", text)
	}
}

func TestPathsOutsideTheProjectAreRejected(t *testing.T) {
	setupProject(t)
	outside := filepath.Join(t.TempDir(), "secret.go")
	writeProjectFile(t, filepath.Dir(outside), "secret.go", "package secret\n")
	for name, handler := range map[string]server.ToolHandlerFunc{
		"get_code_summary": handleGetCodeSummary,
		"analyze_code":     handleAnalyzeCode,
		"detect_patterns":  handleDetectPatterns,
		"get_file_context": handleGetFileContext,
	} {
		for _, path := range []string{"../escape.go", outside} {
			if text, isErr := call(t, handler, map[string]interface{}{"file_path": path}); !isErr {
				t.Fatalf("%s accepted %s: %s", name, path, text)
			}
		}
	}
	if text, isErr := call(t, handleSearch, map[string]interface{}{"query": "x", "scope": "../"}); !isErr {
		t.Fatalf("search accepted an outside scope: %s", text)
	}
}

func TestSessionFlow(t *testing.T) {
	setupProject(t)
	text, isErr := call(t, handleCreateSession, nil)
	if isErr {
		t.Fatal(text)
	}
	id := strings.TrimSpace(strings.TrimPrefix(strings.SplitN(text, "\n", 2)[0], "Created session:"))
	if _, isErr := call(t, handleAddMessage, map[string]interface{}{"session_id": id, "role": "user", "content": "working on Save"}); isErr {
		t.Fatal("add_message failed")
	}
	if text, isErr := call(t, handleAddMessage, map[string]interface{}{"session_id": id, "role": "robot", "content": "x"}); !isErr {
		t.Fatalf("invalid role accepted: %s", text)
	}
	history, _ := call(t, handleGetConversationHistory, map[string]interface{}{"session_id": id})
	if !strings.Contains(history, "working on Save") {
		t.Fatalf("history: %s", history)
	}
	listed, _ := call(t, handleListSessions, nil)
	if !strings.Contains(listed, id) || !strings.Contains(listed, "working on Save") {
		t.Fatalf("list_sessions: %s", listed)
	}
	if text, isErr := call(t, handleGetSession, map[string]interface{}{"session_id": "missing"}); !isErr {
		t.Fatalf("missing session: %s", text)
	}
	projects, _ := call(t, handleListProjects, nil)
	if !strings.Contains(projects, "Sessions: 1") {
		t.Fatalf("project history did not record the session: %s", projects)
	}
}

func TestTaskContextAndRelatedFiles(t *testing.T) {
	setupProject(t)
	text, isErr := call(t, handleGetTaskContext, map[string]interface{}{"task": "persist records to the database", "max_tokens": 2000})
	if isErr || !strings.Contains(text, "## store/store.go") || !strings.Contains(text, "func Save") {
		t.Fatalf("task context: %s", text)
	}
	text, isErr = call(t, handleGetTaskContext, map[string]interface{}{"file_path": "main.go"})
	if isErr || !strings.Contains(text, "1. main.go") || !strings.Contains(text, "store/store.go") {
		t.Fatalf("anchored task context: %s", text)
	}
	if _, isErr := call(t, handleGetTaskContext, map[string]interface{}{}); !isErr {
		t.Fatal("task context with no input must fail")
	}
	related, isErr := call(t, handleGetRelated, map[string]interface{}{"file_path": "store/store.go"})
	if isErr || !strings.Contains(related, "Used by:") || !strings.Contains(related, "main.go") {
		t.Fatalf("related files: %s", related)
	}
}

func TestOtherToolsRespond(t *testing.T) {
	setupProject(t)
	checks := []struct {
		name    string
		handler server.ToolHandlerFunc
		args    map[string]interface{}
		want    string
	}{
		{"index_project", handleIndexProject, nil, "Files in index: 2"},
		{"get_project_graph", handleGetProjectGraph, nil, "store/store.go"},
		{"get_file_context", handleGetFileContext, map[string]interface{}{"file_path": "store/store.go"}, "Used by"},
		{"semantic_search", handleSemanticSearch, map[string]interface{}{"query": "database"}, "store/store.go"},
		{"get_code_summary", handleGetCodeSummary, map[string]interface{}{"file_path": "store/store.go"}, "Save"},
		{"analyze_code", handleAnalyzeCode, map[string]interface{}{"file_path": "main.go"}, "Analysis for: main.go"},
		{"get_token_stats", handleGetTokenStats, nil, "Indexed files: 2"},
		{"estimate_tokens", handleEstimateTokens, map[string]interface{}{"text": "abcdefgh"}, "Estimated tokens: 2"},
		{"optimize_context", handleOptimizeContext, map[string]interface{}{"text": strings.Repeat("word ", 400), "max_tokens": 10}, "truncated to fit"},
		{"detect_monorepo", handleDetectMonorepo, nil, "Single project"},
	}
	for _, check := range checks {
		text, isErr := call(t, check.handler, check.args)
		if isErr || !strings.Contains(text, check.want) {
			t.Fatalf("%s: want %q, got error=%v:\n%s", check.name, check.want, isErr, text)
		}
	}
	if _, isErr := call(t, handleGetCommits, nil); !isErr {
		t.Fatal("git tools must report an error outside a repository")
	}
}

func TestPanicsBecomeToolErrors(t *testing.T) {
	handler := safe("boom", func(context.Context, mcpapi.CallToolRequest) (*mcpapi.CallToolResult, error) {
		panic("unexpected")
	})
	text, isErr := call(t, handler, nil)
	if !isErr || !strings.Contains(text, "unexpected") {
		t.Fatalf("panic not converted: %v %s", isErr, text)
	}
}

func TestOutputIsCapped(t *testing.T) {
	capped := capOutput(strings.Repeat("x", 500), 100, "narrow it")
	if !strings.HasPrefix(capped, strings.Repeat("x", 100)) || !strings.Contains(capped, "truncated") || !strings.Contains(capped, "narrow it") {
		t.Fatalf("unexpected capped output: %q", capped)
	}
	if capOutput("short", 100, "") != "short" {
		t.Fatal("short output must be unchanged")
	}
}

// TestStdioProtocol drives the server exactly as an MCP client does: JSON-RPC
// messages over a byte stream.
func TestStdioProtocol(t *testing.T) {
	setupProject(t)
	mcpServer := server.NewMCPServer("test", "0", server.WithToolCapabilities(false), server.WithInstructions(Instructions))
	if err := RegisterTools(mcpServer, nil); err != nil {
		t.Fatal(err)
	}
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- server.NewStdioServer(mcpServer).Listen(ctx, serverIn, serverOut)
	}()
	responses := bufio.NewScanner(clientIn)
	responses.Buffer(make([]byte, 1<<20), 1<<22)

	send := func(message map[string]interface{}) {
		data, _ := json.Marshal(message)
		if _, err := fmt.Fprintf(clientOut, "%s\n", data); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(id int) map[string]interface{} {
		for responses.Scan() {
			var message map[string]interface{}
			if err := json.Unmarshal(responses.Bytes(), &message); err != nil {
				t.Fatal(err)
			}
			if got, ok := message["id"].(float64); ok && int(got) == id {
				return message
			}
		}
		t.Fatalf("no response for request %d: %v", id, responses.Err())
		return nil
	}

	send(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]interface{}{
		"protocolVersion": "2024-11-05", "capabilities": map[string]interface{}{},
		"clientInfo": map[string]interface{}{"name": "test", "version": "1"}}})
	initResult := receive(1)["result"].(map[string]interface{})
	if instructions, _ := initResult["instructions"].(string); !strings.Contains(instructions, "get_task_context") {
		t.Fatalf("initialize must include instructions: %v", initResult)
	}
	send(map[string]interface{}{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(map[string]interface{}{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	tools := receive(2)["result"].(map[string]interface{})["tools"].([]interface{})
	if len(tools) != 31 {
		t.Fatalf("tools/list returned %d tools", len(tools))
	}
	send(map[string]interface{}{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]interface{}{
		"name": "search_codebase", "arguments": map[string]interface{}{"query": "Save"}}})
	result := receive(3)["result"].(map[string]interface{})
	content := result["content"].([]interface{})[0].(map[string]interface{})["text"].(string)
	if !strings.Contains(content, "store/store.go") {
		t.Fatalf("search over stdio: %s", content)
	}

	cancel()
	_ = clientOut.Close()
	_ = clientIn.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stdio server did not stop")
	}
}
