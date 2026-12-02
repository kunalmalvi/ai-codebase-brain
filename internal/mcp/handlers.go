package mcp

import (
	"context"
	"fmt"
	"path"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/contextpack"
	"github.com/kunalmalvi/ai-codebase-brain/internal/errors"
	"github.com/kunalmalvi/ai-codebase-brain/internal/git"
	"github.com/kunalmalvi/ai-codebase-brain/internal/graph"
	"github.com/kunalmalvi/ai-codebase-brain/internal/indexer"
	"github.com/kunalmalvi/ai-codebase-brain/internal/logger"
	"github.com/kunalmalvi/ai-codebase-brain/internal/monorepo"
	"github.com/kunalmalvi/ai-codebase-brain/internal/session"
	"github.com/kunalmalvi/ai-codebase-brain/internal/smartsearch"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const (
	// maxOutputRunes keeps any single response to roughly 25k tokens.
	maxOutputRunes = 100000
	// maxDiffRunes is tighter because diffs are rarely read in full.
	maxDiffRunes = 60000
)

// safe converts a panic in a handler into a tool error instead of crashing
// the server or returning a protocol-level failure.
func safe(name string, handler server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.Error("panic in %s: %v\n%s", name, recovered, debug.Stack())
				result = mcp.NewToolResultError(fmt.Sprintf("internal error in %s: %v", name, recovered))
				err = nil
			}
		}()
		return handler(ctx, req)
	}
}

func textResult(text string) *mcp.CallToolResult {
	return mcp.NewToolResultText(capOutput(text, maxOutputRunes, ""))
}

func errorResult(format string, args ...interface{}) *mcp.CallToolResult {
	return mcp.NewToolResultError(fmt.Sprintf(format, args...))
}

func capOutput(text string, limit int, hint string) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	notice := fmt.Sprintf("\n\n[output truncated: showing %d of %d characters", limit, len(runes))
	if hint != "" {
		notice += "; " + hint
	}
	return string(runes[:limit]) + notice + "]"
}

func validateRequired(args map[string]interface{}, fields ...string) error {
	for _, field := range fields {
		value, exists := args[field]
		if !exists {
			return errors.InvalidInput(field, "is required")
		}
		text, isString := value.(string)
		if !isString || strings.TrimSpace(text) == "" {
			return errors.InvalidInput(field, "is required")
		}
	}
	return nil
}

func getStringArg(args map[string]interface{}, key, defaultValue string) string {
	if value, ok := args[key].(string); ok && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	return defaultValue
}

func getIntArg(args map[string]interface{}, key string, defaultValue int) int {
	switch value := args[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case string:
		var parsed int
		if _, err := fmt.Sscanf(value, "%d", &parsed); err == nil {
			return parsed
		}
	}
	return defaultValue
}

func getBoolArg(args map[string]interface{}, key string, defaultValue bool) bool {
	switch value := args[key].(type) {
	case bool:
		return value
	case string:
		switch strings.ToLower(value) {
		case "true", "1", "yes":
			return true
		case "false", "0", "no":
			return false
		}
	}
	return defaultValue
}

func boundedInt(value, defaultValue, min, max int) int {
	if value == 0 {
		value = defaultValue
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func emptyIndexMessage(index *indexer.Indexer) string {
	return fmt.Sprintf("The index for %s has no supported source files (Go, JavaScript, TypeScript, Python, Rust).", index.Root())
}

// ---- Project intelligence ----

func handleSearch(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return errorResult("%v", err), nil
	}
	index, err := freshIndexer()
	if err != nil {
		return errorResult("%v", err), nil
	}
	if index.NodeCount() == 0 {
		return textResult(emptyIndexMessage(index)), nil
	}
	query := getStringArg(args, "query", "")
	scope := getStringArg(args, "scope", "")
	if scope != "" {
		if _, _, err := resolveProjectPath(scope, true); err != nil {
			return errorResult("Invalid scope: %v", err), nil
		}
	}
	limit := boundedInt(getIntArg(args, "limit", 10), 10, 1, 100)
	results := index.Search(indexer.SearchOptions{Query: query, Scope: scope, Limit: limit})
	if len(results) == 0 {
		return textResult(fmt.Sprintf("No results for %q. Try fewer or different words, or semantic_search for concepts.", query)), nil
	}
	return textResult(formatSearchResults(fmt.Sprintf("Found %d results for %q", len(results), query), results)), nil
}

func formatSearchResults(title string, results []indexer.SearchResult) string {
	var out strings.Builder
	out.WriteString(title + ":\n")
	for index, result := range results {
		fmt.Fprintf(&out, "\n%d. %s", index+1, result.FilePath)
		if result.Symbol != "" {
			fmt.Fprintf(&out, " (%s, line %d)", result.Match, result.Line)
		}
		out.WriteString("\n")
		if len(result.Lines) == 0 {
			fmt.Fprintf(&out, "   %s\n", result.Match)
		}
		for _, line := range result.Lines {
			fmt.Fprintf(&out, "   %d: %s\n", line.Line, line.Text)
		}
	}
	return out.String()
}

func handleGetRelated(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return errorResult("%v", err), nil
	}
	index, err := freshIndexer()
	if err != nil {
		return errorResult("%v", err), nil
	}
	filePath := getStringArg(args, "file_path", "")
	depth := boundedInt(getIntArg(args, "depth", 2), 2, 1, 8)
	direction := getStringArg(args, "direction", "both")
	switch direction {
	case "both", "dependencies", "dependents":
	default:
		return errorResult("direction must be one of: both, dependencies, dependents"), nil
	}
	if _, _, err := resolveProjectPath(filePath, false); err != nil {
		return errorResult("Invalid file path: %v", err), nil
	}
	if _, ok := index.GetFileInfo(filePath); !ok {
		return errorResult("File not found in index: %s", filePath), nil
	}
	related := index.GetRelated(filePath, depth, direction)
	if len(related) == 0 {
		return textResult(fmt.Sprintf("No local files import or are imported by %s (searched depth %d).", filePath, depth)), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Files related to %s (depth %d):\n", filePath, depth)
	for _, kind := range []string{"dependency", "dependent"} {
		title := "\nDepends on:\n"
		if kind == "dependent" {
			title = "\nUsed by:\n"
		}
		wrote := false
		for _, item := range related {
			if item.Type != kind {
				continue
			}
			if !wrote {
				out.WriteString(title)
				wrote = true
			}
			fmt.Fprintf(&out, "  - %s (distance %d)\n", item.FilePath, item.Distance)
		}
	}
	return textResult(out.String()), nil
}

func handleGetProjectGraph(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	index, err := freshIndexer()
	if err != nil {
		return errorResult("%v", err), nil
	}
	if index.NodeCount() == 0 {
		return textResult(emptyIndexMessage(index)), nil
	}
	limit := boundedInt(getIntArg(args, "limit", 100), 100, 1, 2000)
	scope := getStringArg(args, "scope", "")
	scopeRel := ""
	if scope != "" {
		_, rel, err := resolveProjectPath(scope, true)
		if err != nil {
			return errorResult("Invalid scope: %v", err), nil
		}
		if rel != "." {
			scopeRel = rel
		}
	}

	files := index.Files(0)
	dependents := make(map[string]int)
	for _, file := range files {
		for _, dep := range file.Resolved {
			dependents[dep]++
		}
	}
	shown := 0
	total := 0
	byDir := make(map[string]int)
	var out strings.Builder
	for _, file := range files {
		if scopeRel != "" && file.Path != scopeRel && !strings.HasPrefix(file.Path, scopeRel+"/") {
			continue
		}
		total++
		byDir[path.Dir(file.Path)]++
		if shown >= limit {
			continue
		}
		shown++
		fmt.Fprintf(&out, "- %s [%s] %d symbols, imports %d local, used by %d\n",
			file.Path, indexer.LanguageName(file.Language), len(file.Symbols), len(file.Resolved), dependents[file.Path])
	}
	header := fmt.Sprintf("Project graph for %s: %d files", index.Root(), total)
	if shown < total {
		header += fmt.Sprintf(" (showing %d; raise limit or set scope)", shown)
	}
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	var summary strings.Builder
	summary.WriteString("\nDirectories:\n")
	for _, dir := range dirs {
		fmt.Fprintf(&summary, "  %s/ (%d files)\n", dir, byDir[dir])
	}
	return textResult(header + "\n" + summary.String() + "\nFiles:\n" + out.String()), nil
}

func handleIndexProject(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	index := getIndexer()
	if index == nil {
		return errorResult("indexer not initialized"), nil
	}
	target := getStringArg(req.Params.Arguments, "path", "")
	if target != "" {
		if _, _, err := resolveProjectPath(target, true); err != nil {
			return errorResult("Invalid path: %v", err), nil
		}
	}
	result, err := index.Index(target)
	if err != nil {
		return errorResult("Indexing failed: %v", err), nil
	}
	recordIndex(index)
	status := index.Status()
	scope := index.Root()
	if target != "" {
		scope = target
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Indexed %s in %s\n\n", scope, result.Duration.Round(time.Millisecond))
	fmt.Fprintf(&out, "Files in index: %d\n", status.Files)
	fmt.Fprintf(&out, "Added: %d | Updated: %d | Removed: %d | Unchanged: %d\n", result.Added, result.Updated, result.Removed, result.Unchanged)
	if result.Skipped > 0 {
		fmt.Fprintf(&out, "Skipped: %d (binary, minified, or larger than %d KiB)\n", result.Skipped, indexer.MaxFileSize>>10)
	}
	if result.Failed > 0 {
		fmt.Fprintf(&out, "Unreadable: %d (run with VERBOSE=true for details)\n", result.Failed)
	}
	if result.Truncated {
		fmt.Fprintf(&out, "Warning: the project has more than %d source files; only the first %d are indexed.\n", indexer.MaxFiles, indexer.MaxFiles)
	}
	if !status.Persistent {
		fmt.Fprintf(&out, "Note: the on-disk index is unavailable (%s), so this index lasts for this session only.\n", status.PersistReason)
	}
	return textResult(out.String()), nil
}

func handleGetFileContext(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return errorResult("%v", err), nil
	}
	contextType := getStringArg(args, "context_type", "all")
	switch contextType {
	case "all", "imports", "exports", "dependencies":
	default:
		return errorResult("context_type must be one of: all, imports, exports, dependencies"), nil
	}
	index, err := freshIndexer()
	if err != nil {
		return errorResult("%v", err), nil
	}
	filePath := getStringArg(args, "file_path", "")
	if _, _, err := resolveProjectPath(filePath, false); err != nil {
		return errorResult("Invalid file path: %v", err), nil
	}
	if _, ok := index.GetFileInfo(filePath); !ok {
		return errorResult("File not found in index: %s", filePath), nil
	}
	output := index.GetFileContext(filePath, contextType)
	if analyzer := getGitAnalyzer(); analyzer != nil && contextType == "all" {
		if rel, err := index.ResolvePath(filePath); err == nil {
			if commits, err := analyzer.GetFileHistory(rel, 3); err == nil && len(commits) > 0 {
				output += "\nRecent commits:\n"
				for _, commit := range commits {
					output += fmt.Sprintf("  - %s %s (%s, %s)\n", shortHash(commit.Hash), commit.Message, commit.Author, commit.Date.Format("2006-01-02"))
				}
			}
		}
	}
	return textResult(output), nil
}

func handleGetTaskContext(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	task := getStringArg(args, "task", "")
	anchor := getStringArg(args, "file_path", "")
	if task == "" && anchor == "" {
		return errorResult("provide a task description, a file_path, or both"), nil
	}
	index, err := freshIndexer()
	if err != nil {
		return errorResult("%v", err), nil
	}
	if index.NodeCount() == 0 {
		return textResult(emptyIndexMessage(index)), nil
	}
	if anchor != "" {
		if _, _, err := resolveProjectPath(anchor, false); err != nil {
			return errorResult("Invalid file path: %v", err), nil
		}
	}
	budget := boundedInt(getIntArg(args, "max_tokens", contextpack.DefaultBudget), contextpack.DefaultBudget, 500, contextpack.MaxBudget)
	maxFiles := boundedInt(getIntArg(args, "max_files", contextpack.DefaultMaxFiles), contextpack.DefaultMaxFiles, 1, 50)
	// No concept expansion here: a task description already carries enough
	// specific words, and expanding "session" into auth terms adds noise.
	result, err := contextpack.Build(index, contextpack.Request{
		Task:     task,
		Anchor:   anchor,
		Budget:   budget,
		MaxFiles: maxFiles,
	})
	if err != nil {
		return errorResult("%v", err), nil
	}
	if task == "" {
		result.Task = anchor
	}
	// The budget already bounds the size; only cap pathological cases.
	return mcp.NewToolResultText(capOutput(contextpack.Render(result), contextpack.MaxBudget*5, "")), nil
}

// conceptTerms expands a natural-language query into weighted concept
// keywords ("auth" -> login, jwt, token, ...).
func conceptTerms(semantic *smartsearch.SemanticSearch, query string) []indexer.WeightedTerm {
	terms := make([]indexer.WeightedTerm, 0)
	concepts := semantic.SearchByConcept(query)
	if len(concepts) > 2 {
		concepts = concepts[:2]
	}
	for _, concept := range concepts {
		for _, keyword := range semantic.GetKeywords(concept) {
			terms = append(terms, indexer.WeightedTerm{Text: keyword, Weight: 0.35})
		}
	}
	return terms
}

// ---- Sessions ----

func handleCreateSession(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessions := getSessions()
	if sessions == nil {
		return errorResult("session manager not initialized"), nil
	}
	projectPath := CurrentConfig().ProjectPath
	projectID := getStringArg(req.Params.Arguments, "project_id", projectPath)
	created, err := sessions.CreateSession(projectID)
	if err != nil {
		return errorResult("Failed to create session: %v", err), nil
	}
	if projects := getProjectIndex(); projects != nil {
		if err := projects.RecordSession(projectPath, detectLanguage(projectPath)); err != nil {
			logger.Debug("failed to record session in project history: %v", err)
		}
	}
	return textResult(fmt.Sprintf("Created session: %s\nProject: %s\nCreated at: %s",
		created.ID, created.ProjectID, created.CreatedAt.Format(time.RFC3339))), nil
}

func handleGetSession(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "session_id"); err != nil {
		return errorResult("%v", err), nil
	}
	sessions := getSessions()
	if sessions == nil {
		return errorResult("session manager not initialized"), nil
	}
	sessionID := getStringArg(args, "session_id", "")
	found, ok := sessions.GetSession(sessionID)
	if !ok {
		return errorResult("Session not found: %s", sessionID), nil
	}
	output := fmt.Sprintf("Session: %s\nProject: %s\nMessages: %d\nCreated: %s\nUpdated: %s",
		found.ID, found.ProjectID, len(found.Messages),
		found.CreatedAt.Format(time.RFC3339), found.UpdatedAt.Format(time.RFC3339))
	if len(found.Messages) > 0 {
		last := found.Messages[len(found.Messages)-1]
		output += fmt.Sprintf("\nLast message (%s): %s", last.Role, truncate(last.Content, 300))
	}
	return textResult(output), nil
}

func handleListSessions(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessions := getSessions()
	if sessions == nil {
		return errorResult("session manager not initialized"), nil
	}
	limit := boundedInt(getIntArg(req.Params.Arguments, "limit", 20), 20, 1, 500)
	all := sessions.ListSessions()
	if len(all) == 0 {
		return textResult("No sessions yet. Use create_session to start one."), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%d sessions (most recent first):\n\n", len(all))
	for index, item := range all {
		if index >= limit {
			fmt.Fprintf(&out, "... %d more (raise limit to see them)\n", len(all)-limit)
			break
		}
		fmt.Fprintf(&out, "- %s | %d messages | updated %s\n", item.ID, len(item.Messages), item.UpdatedAt.Format("2006-01-02 15:04"))
		if len(item.Messages) > 0 {
			last := item.Messages[len(item.Messages)-1]
			fmt.Fprintf(&out, "  last %s: %s\n", last.Role, truncate(strings.ReplaceAll(last.Content, "\n", " "), 120))
		}
	}
	return textResult(out.String()), nil
}

func handleAddMessage(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "session_id", "role", "content"); err != nil {
		return errorResult("%v", err), nil
	}
	sessions := getSessions()
	if sessions == nil {
		return errorResult("session manager not initialized"), nil
	}
	sessionID := getStringArg(args, "session_id", "")
	role := strings.ToLower(getStringArg(args, "role", ""))
	content, _ := args["content"].(string)
	if err := sessions.AddMessage(sessionID, role, content); err != nil {
		return errorResult("Failed to add message: %v", err), nil
	}
	return textResult(fmt.Sprintf("Added %s message to session %s", role, sessionID)), nil
}

func handleGetConversationHistory(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "session_id"); err != nil {
		return errorResult("%v", err), nil
	}
	sessions := getSessions()
	if sessions == nil {
		return errorResult("session manager not initialized"), nil
	}
	sessionID := getStringArg(args, "session_id", "")
	if _, ok := sessions.GetSession(sessionID); !ok {
		return errorResult("Session not found: %s", sessionID), nil
	}
	messages := sessions.GetMessages(sessionID)
	if len(messages) == 0 {
		return textResult(fmt.Sprintf("No messages in session %s", sessionID)), nil
	}
	limit := getIntArg(args, "limit", 0)
	start := 0
	if limit > 0 && len(messages) > limit {
		start = len(messages) - limit
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Conversation history for session %s", sessionID)
	if start > 0 {
		fmt.Fprintf(&out, " (last %d of %d messages)", len(messages)-start, len(messages))
	}
	out.WriteString(":\n\n")
	for _, message := range messages[start:] {
		fmt.Fprintf(&out, "[%s] %s: %s\n", message.Time.Format("2006-01-02 15:04"), message.Role, message.Content)
	}
	return textResult(out.String()), nil
}

// ---- Tokens ----

func handleEstimateTokens(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "text"); err != nil {
		return errorResult("%v", err), nil
	}
	text, _ := args["text"].(string)
	count := getCompressor().EstimateTokens(text)
	return textResult(fmt.Sprintf("Estimated tokens: %d (characters: %d). Estimate uses ~4 characters per token.", count, len([]rune(text)))), nil
}

func handleOptimizeContext(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "text"); err != nil {
		return errorResult("%v", err), nil
	}
	text, _ := args["text"].(string)
	maxTokens := boundedInt(getIntArg(args, "max_tokens", 32000), 32000, 1, 200000)
	level := getStringArg(args, "level", "medium")
	switch level {
	case "low", "medium", "high":
	default:
		return errorResult("level must be one of: low, medium, high"), nil
	}
	compressor := getCompressor()
	optimized := compressor.OptimizeText(text, maxTokens, level)
	originalTokens := compressor.EstimateTokens(text)
	optimizedTokens := compressor.EstimateTokens(optimized)
	savings := 0.0
	if originalTokens > 0 {
		savings = float64(originalTokens-optimizedTokens) / float64(originalTokens) * 100
	}
	truncatedNote := ""
	if compressor.EstimateTokens(compressor.Compress(text, level)) > maxTokens {
		truncatedNote = " (truncated to fit the budget)"
	}
	return mcp.NewToolResultText(fmt.Sprintf(
		"Original: ~%d tokens\nOptimized: ~%d tokens%s\nBudget: %d tokens\nSavings: %.1f%%\n\n%s",
		originalTokens, optimizedTokens, truncatedNote, maxTokens, savings, optimized)), nil
}

func handleGetTokenStats(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	index, err := freshIndexer()
	if err != nil {
		return errorResult("%v", err), nil
	}
	stats := index.Stats()
	status := index.Status()
	var out strings.Builder
	fmt.Fprintf(&out, "Index for %s\n\n", status.Root)
	fmt.Fprintf(&out, "Indexed files: %d\nSource size: %d KiB\nEstimated tokens (all files): ~%d\n", stats.Files, stats.TotalBytes>>10, stats.TotalTokens)
	if len(stats.Languages) > 0 {
		languages := make([]string, 0, len(stats.Languages))
		for language, count := range stats.Languages {
			languages = append(languages, fmt.Sprintf("%s %d", language, count))
		}
		sort.Strings(languages)
		fmt.Fprintf(&out, "Languages: %s\n", strings.Join(languages, ", "))
	}
	if len(stats.Largest) > 0 {
		out.WriteString("\nLargest files:\n")
		for _, file := range stats.Largest {
			fmt.Fprintf(&out, "  - %s (~%d tokens)\n", file.Path, file.Tokens)
		}
	}
	if !status.LastScan.IsZero() {
		fmt.Fprintf(&out, "\nLast full scan: %s\n", status.LastScan.Format(time.RFC3339))
	}
	persistence := "on disk"
	if !status.Persistent {
		persistence = "memory only (" + status.PersistReason + ")"
	}
	fmt.Fprintf(&out, "Persistence: %s\n", persistence)
	return textResult(out.String()), nil
}

// ---- Monorepo ----

func handleDetectMonorepo(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	target := getStringArg(req.Params.Arguments, "path", "")
	absolute, _, err := resolveProjectPath(target, true)
	if err != nil {
		return errorResult("Invalid path: %v", err), nil
	}
	projects, err := getMonorepoDetector().Detect(absolute)
	if err != nil {
		return errorResult("Failed to detect monorepo: %v", err), nil
	}
	if len(projects) == 0 {
		return textResult("No project markers (go.mod, package.json, Cargo.toml, pyproject.toml, ...) found at: " + absolute), nil
	}
	if len(projects) == 1 {
		return textResult(fmt.Sprintf("Single project detected:\n\n- Name: %s\n- Type: %s\n- Language: %s\n- Path: %s",
			projects[0].Name, projects[0].Type, projects[0].Language, projects[0].Path)), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Monorepo detected with %d projects:\n\n", len(projects))
	for index, item := range projects {
		fmt.Fprintf(&out, "%d. %s (%s)\n   Path: %s\n", index+1, item.Name, item.Language, item.Path)
		if len(item.Modules) > 0 {
			fmt.Fprintf(&out, "   Workspaces: %d\n", len(item.Modules))
		}
	}
	if kind := monorepo.DetectMonorepoType(absolute); kind != "" {
		fmt.Fprintf(&out, "\nMonorepo type: %s", kind)
	}
	return textResult(out.String()), nil
}

func handleGetProjectInfo(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "path"); err != nil {
		return errorResult("%v", err), nil
	}
	absolute, _, err := resolveProjectPath(getStringArg(args, "path", ""), true)
	if err != nil {
		return errorResult("Invalid path: %v", err), nil
	}
	indicators := []string{"package.json", "go.mod", "Cargo.toml", "pyproject.toml", "requirements.txt", "Pipfile"}
	found := getMonorepoDetector().DetectProject(absolute, indicators)
	if found == nil {
		return textResult(fmt.Sprintf("No project found at: %s", absolute)), nil
	}
	output := fmt.Sprintf("Project: %s\nType: %s\nLanguage: %s\nPath: %s\n", found.Name, found.Type, found.Language, found.Path)
	if len(found.Modules) > 0 {
		output += "\nWorkspaces:\n"
		for _, module := range found.Modules {
			output += "  - " + module + "\n"
		}
	}
	return textResult(output), nil
}

func truncate(value string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= maxLen {
		return value
	}
	return string(runes[:maxLen]) + "..."
}

// ---- Analysis ----

func handleAnalyzeCode(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return errorResult("%v", err), nil
	}
	absolute, relative, content, err := readProjectFile(getStringArg(args, "file_path", ""))
	if err != nil {
		return errorResult("Failed to read file: %v", err), nil
	}
	includePatterns := getBoolArg(args, "include_patterns", true)
	includeSummary := getBoolArg(args, "include_summary", true)
	_, summarizer, patterns, refactoring := getSmartSearch()
	imports, exports := indexedMetadata(absolute)

	output := fmt.Sprintf("Analysis for: %s\n\n", relative)
	if includeSummary {
		summary := summarizer.SummarizeFile(relative, content, imports, exports)
		output += summarizer.GenerateQuickSummary(summary) + "\n"
	}
	if includePatterns {
		output += formatPatternMatches(patterns.AnalyzeFile(content))
		output += "\n" + refactoring.GenerateReport(refactoring.AnalyzeFile(content))
	}
	return textResult(output), nil
}

func handleSemanticSearch(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return errorResult("%v", err), nil
	}
	index, err := freshIndexer()
	if err != nil {
		return errorResult("%v", err), nil
	}
	if index.NodeCount() == 0 {
		return textResult(emptyIndexMessage(index)), nil
	}
	query := getStringArg(args, "query", "")
	scope := getStringArg(args, "file_path", getStringArg(args, "scope", ""))
	if scope != "" {
		if _, _, err := resolveProjectPath(scope, true); err != nil {
			return errorResult("Invalid file path: %v", err), nil
		}
	}
	limit := boundedInt(getIntArg(args, "limit", 10), 10, 1, 50)
	semantic, _, _, _ := getSmartSearch()
	concepts := semantic.SearchByConcept(query)
	results := index.Search(indexer.SearchOptions{
		Query:      query,
		Scope:      scope,
		Limit:      limit,
		ExtraTerms: conceptTerms(semantic, query),
	})

	title := fmt.Sprintf("Semantic search for %q", query)
	if len(concepts) > 0 {
		shown := concepts
		if len(shown) > 2 {
			shown = shown[:2]
		}
		title += " (concepts: " + strings.Join(shown, ", ") + ")"
	}
	if len(results) == 0 {
		return textResult(title + ":\n\nNo matching files. Try other words or search_codebase for exact identifiers."), nil
	}
	return textResult(formatSearchResults(title, results)), nil
}

func handleGetCodeSummary(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return errorResult("%v", err), nil
	}
	absolute, relative, content, err := readProjectFile(getStringArg(args, "file_path", ""))
	if err != nil {
		return errorResult("Failed to read file: %v", err), nil
	}
	_, summarizer, _, _ := getSmartSearch()
	imports, exports := indexedMetadata(absolute)
	summary := summarizer.SummarizeFile(relative, content, imports, exports)
	output := summarizer.GenerateQuickSummary(summary)
	if file, ok := indexedFile(absolute); ok && len(file.Symbols) > 0 {
		output += "\nTop-level symbols:\n"
		for index, symbol := range file.Symbols {
			if index >= 40 {
				output += fmt.Sprintf("  ... %d more\n", len(file.Symbols)-40)
				break
			}
			output += fmt.Sprintf("  - %s %s (line %d)\n", symbol.Type, symbol.Name, symbol.Location.Line)
		}
	}
	return textResult(output), nil
}

func handleDetectPatterns(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return errorResult("%v", err), nil
	}
	_, relative, content, err := readProjectFile(getStringArg(args, "file_path", ""))
	if err != nil {
		return errorResult("Failed to read file: %v", err), nil
	}
	category := getStringArg(args, "category", "all")
	switch category {
	case "all", "security", "quality", "style", "maintainability":
	default:
		return errorResult("category must be one of: all, security, quality, style, maintainability"), nil
	}
	_, _, detector, _ := getSmartSearch()
	matches := detector.AnalyzeFile(content)
	if category != "all" {
		filtered := make([]smartsearch.PatternMatch, 0)
		for _, match := range matches {
			if match.Category == category {
				filtered = append(filtered, match)
			}
		}
		matches = filtered
	}
	if len(matches) == 0 {
		return textResult(fmt.Sprintf("No patterns detected in %s", relative)), nil
	}
	return textResult(fmt.Sprintf("Pattern detection for %s:\n\n%s", relative, formatPatternMatches(matches))), nil
}

// ---- Git ----

func gitUnavailable() *mcp.CallToolResult {
	return errorResult("Git tools are unavailable: %s is not inside a git repository, or git is not installed.", CurrentConfig().ProjectPath)
}

// repoRelative converts a user path to the project-relative form git expects.
func repoRelative(filePath string) (string, error) {
	_, rel, err := resolveProjectPath(filePath, false)
	if err != nil {
		return "", err
	}
	return rel, nil
}

func handleGetGitInfo(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return gitUnavailable(), nil
	}
	info, err := analyzer.GetRepoInfo()
	if err != nil {
		return errorResult("Failed to get git info: %v", err), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Git repository: %s\nActive branch: %s\n", info.Root, info.ActiveBranch)
	if len(info.Remotes) > 0 {
		fmt.Fprintf(&out, "Remotes: %s\n", strings.Join(info.Remotes, ", "))
	}
	if len(info.Branches) > 0 {
		out.WriteString("\nBranches:\n")
		for index, branch := range info.Branches {
			if index >= 50 {
				fmt.Fprintf(&out, "  ... %d more\n", len(info.Branches)-50)
				break
			}
			marker := " "
			if branch.IsActive {
				marker = "*"
			}
			fmt.Fprintf(&out, "  %s %s\n", marker, branch.Name)
		}
	}
	if status, err := analyzer.GetCurrentChanges(); err == nil {
		if strings.TrimSpace(status) == "" {
			out.WriteString("\nWorking tree: clean\n")
		} else {
			lines := strings.Split(status, "\n")
			fmt.Fprintf(&out, "\nUncommitted changes (%d files):\n", len(lines))
			for index, line := range lines {
				if index >= 50 {
					fmt.Fprintf(&out, "  ... %d more\n", len(lines)-50)
					break
				}
				fmt.Fprintf(&out, "  %s\n", line)
			}
		}
	}
	return textResult(out.String()), nil
}

func formatCommits(title string, commits []git.Commit) string {
	var out strings.Builder
	out.WriteString(title + ":\n\n")
	for _, commit := range commits {
		fmt.Fprintf(&out, "%s | %s | %s\n  %s\n\n", shortHash(commit.Hash), commit.Author, commit.Date.Format("2006-01-02 15:04"), commit.Message)
	}
	return out.String()
}

func handleGetCommits(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return gitUnavailable(), nil
	}
	limit := boundedInt(getIntArg(req.Params.Arguments, "limit", 10), 10, 1, 200)
	commits, err := analyzer.GetCommits(limit)
	if err != nil {
		return errorResult("Failed to get commits: %v", err), nil
	}
	if len(commits) == 0 {
		return textResult("No commits yet"), nil
	}
	return textResult(formatCommits(fmt.Sprintf("Recent %d commits", len(commits)), commits)), nil
}

func handleGetFileHistory(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return errorResult("%v", err), nil
	}
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return gitUnavailable(), nil
	}
	filePath, err := repoRelative(getStringArg(args, "file_path", ""))
	if err != nil {
		return errorResult("Invalid file path: %v", err), nil
	}
	limit := boundedInt(getIntArg(args, "limit", 10), 10, 1, 200)
	commits, err := analyzer.GetFileHistory(filePath, limit)
	if err != nil {
		return errorResult("Failed to get file history: %v", err), nil
	}
	if len(commits) == 0 {
		return textResult(fmt.Sprintf("No commits touch %s (it may be untracked).", filePath)), nil
	}
	return textResult(formatCommits(fmt.Sprintf("History for %s (%d commits, follows renames)", filePath, len(commits)), commits)), nil
}

func handleSearchCommits(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return errorResult("%v", err), nil
	}
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return gitUnavailable(), nil
	}
	query := getStringArg(args, "query", "")
	limit := boundedInt(getIntArg(args, "limit", 10), 10, 1, 200)
	commits, err := analyzer.SearchCommits(query, limit)
	if err != nil {
		return errorResult("Failed to search commits: %v", err), nil
	}
	if len(commits) == 0 {
		return textResult(fmt.Sprintf("No commit messages match %q", query)), nil
	}
	return textResult(formatCommits(fmt.Sprintf("Commits matching %q (%d)", query, len(commits)), commits)), nil
}

func handleGetContributors(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return gitUnavailable(), nil
	}
	contributors, err := analyzer.GetContributors()
	if err != nil {
		return errorResult("Failed to get contributors: %v", err), nil
	}
	if len(contributors) == 0 {
		return textResult("No contributors found"), nil
	}
	type contributor struct {
		name  string
		count int
	}
	ordered := make([]contributor, 0, len(contributors))
	for name, count := range contributors {
		ordered = append(ordered, contributor{name: name, count: count})
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].count != ordered[j].count {
			return ordered[i].count > ordered[j].count
		}
		return ordered[i].name < ordered[j].name
	})
	var out strings.Builder
	fmt.Fprintf(&out, "Contributors (%d):\n\n", len(ordered))
	for index, item := range ordered {
		if index >= 100 {
			fmt.Fprintf(&out, "  ... %d more\n", len(ordered)-100)
			break
		}
		fmt.Fprintf(&out, "  %s: %d commits\n", item.name, item.count)
	}
	return textResult(out.String()), nil
}

func handleGetDiff(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return gitUnavailable(), nil
	}
	args := req.Params.Arguments
	from := getStringArg(args, "from", "")
	to := getStringArg(args, "to", "")
	paths := []string{}
	if filePath := getStringArg(args, "file_path", ""); filePath != "" {
		rel, err := repoRelative(filePath)
		if err != nil {
			return errorResult("Invalid file path: %v", err), nil
		}
		paths = append(paths, rel)
	}
	diff, err := analyzer.GetDiff(from, to, paths...)
	if err != nil {
		return errorResult("Failed to get diff: %v", err), nil
	}
	if strings.TrimSpace(diff) == "" {
		return textResult("No differences."), nil
	}
	return mcp.NewToolResultText(capOutput(diff, maxDiffRunes, "pass file_path or a narrower from/to range")), nil
}

func handleGetChangedFiles(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "commit_hash"); err != nil {
		return errorResult("%v", err), nil
	}
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return gitUnavailable(), nil
	}
	commitHash := getStringArg(args, "commit_hash", "")
	changes, err := analyzer.GetChangedFiles(commitHash)
	if err != nil {
		return errorResult("Failed to get changed files: %v", err), nil
	}
	if len(changes) == 0 {
		return textResult(fmt.Sprintf("Commit %s changes no files.", commitHash)), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Files changed in %s (%d):\n\n", shortHash(commitHash), len(changes))
	for _, change := range changes {
		fmt.Fprintf(&out, "  %s: %s\n", change.Type, change.File)
	}
	return textResult(out.String()), nil
}

// ---- Cross-project history ----

func handleListProjects(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	projects := getProjectIndex()
	if projects == nil {
		return errorResult("project history is unavailable (see server logs)"), nil
	}
	limit := boundedInt(getIntArg(req.Params.Arguments, "limit", 10), 10, 1, 100)
	recent := projects.GetRecentProjects(limit)
	if len(recent) == 0 {
		return textResult("No projects recorded yet. Projects are recorded when they are indexed or a session is created."), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Recent projects (%d):\n\n", len(recent))
	for _, item := range recent {
		fmt.Fprintf(&out, "- %s\n  Path: %s\n  Language: %s\n", item.Name, item.Path, item.Language)
		if !item.LastIndexed.IsZero() {
			fmt.Fprintf(&out, "  Last indexed: %s (%d files)\n", item.LastIndexed.Format("2006-01-02 15:04"), item.IndexedFiles)
		}
		if item.SessionCount > 0 {
			fmt.Fprintf(&out, "  Sessions: %d (last %s)\n", item.SessionCount, item.LastSession.Format("2006-01-02 15:04"))
		}
		if item.LastWork != "" {
			fmt.Fprintf(&out, "  Last work: %s\n", item.LastWork)
		}
		out.WriteString("\n")
	}
	return textResult(out.String()), nil
}

func handleSearchProjects(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return errorResult("%v", err), nil
	}
	projects := getProjectIndex()
	if projects == nil {
		return errorResult("project history is unavailable (see server logs)"), nil
	}
	query := getStringArg(args, "query", "")
	matches := projects.SearchProjects(query)
	if len(matches) == 0 {
		return textResult(fmt.Sprintf("No projects match %q", query)), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Projects matching %q (%d):\n\n", query, len(matches))
	for _, item := range matches {
		fmt.Fprintf(&out, "- %s\n  Path: %s\n  Language: %s\n", item.Name, item.Path, item.Language)
		if item.LastWork != "" {
			fmt.Fprintf(&out, "  Last work: %s\n", item.LastWork)
		}
		out.WriteString("\n")
	}
	return textResult(out.String()), nil
}

func handleRegisterProject(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	projects := getProjectIndex()
	if projects == nil {
		return errorResult("project history is unavailable (see server logs)"), nil
	}
	args := req.Params.Arguments
	absolute, _, err := resolveProjectPath(getStringArg(args, "path", ""), true)
	if err != nil {
		return errorResult("Invalid project path: %v", err), nil
	}
	language := getStringArg(args, "language", detectLanguage(absolute))
	lastWork := getStringArg(args, "last_work", "")
	if err := projects.RegisterProject(absolute, language, lastWork); err != nil {
		return errorResult("Failed to register project: %v", err), nil
	}
	output := fmt.Sprintf("Registered project: %s\nLanguage: %s", absolute, language)
	if lastWork != "" {
		output += "\nLast work: " + lastWork
	}
	return textResult(output), nil
}

func handleGetProjectActivity(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	projects := getProjectIndex()
	if projects == nil {
		return errorResult("project history is unavailable (see server logs)"), nil
	}
	absolute, _, err := resolveProjectPath(getStringArg(req.Params.Arguments, "path", ""), true)
	if err != nil {
		return errorResult("Invalid project path: %v", err), nil
	}
	item, ok := projects.GetProject(absolute)
	if !ok {
		return textResult(fmt.Sprintf("Project not recorded yet: %s. Index it or create a session first.", absolute)), nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Activity for %s (%s)\n\nLanguage: %s\nSessions: %d\n", item.Name, item.Path, item.Language, item.SessionCount)
	if !item.LastSession.IsZero() {
		fmt.Fprintf(&out, "Last session: %s\n", item.LastSession.Format("2006-01-02 15:04"))
	}
	if !item.LastIndexed.IsZero() {
		fmt.Fprintf(&out, "Last indexed: %s (%d files)\n", item.LastIndexed.Format("2006-01-02 15:04"), item.IndexedFiles)
	}
	if item.LastWork != "" {
		fmt.Fprintf(&out, "Last work: %s\n", item.LastWork)
	}
	if sessions := getSessions(); sessions != nil {
		matching := make([]*session.Session, 0)
		for _, candidate := range sessions.ListSessions() {
			if candidate.ProjectID == item.Path || candidate.ProjectID == item.Name {
				matching = append(matching, candidate)
			}
		}
		if len(matching) > 0 {
			out.WriteString("\nRecent sessions:\n")
			for index, candidate := range matching {
				if index >= 10 {
					break
				}
				fmt.Fprintf(&out, "- %s (%d messages, updated %s)\n", candidate.ID, len(candidate.Messages), candidate.UpdatedAt.Format("2006-01-02 15:04"))
			}
		}
	}
	return textResult(out.String()), nil
}

// ---- helpers ----

func indexedFile(absolutePath string) (graph.FileSnapshot, bool) {
	index := getIndexer()
	if index == nil {
		return graph.FileSnapshot{}, false
	}
	return index.GetFileInfo(absolutePath)
}

func indexedMetadata(absolutePath string) ([]string, []string) {
	file, ok := indexedFile(absolutePath)
	if !ok {
		return []string{}, []string{}
	}
	return file.Imports, file.Exports
}

func formatPatternMatches(matches []smartsearch.PatternMatch) string {
	if len(matches) == 0 {
		return "No obvious issues detected.\n"
	}
	byCategory := make(map[string][]smartsearch.PatternMatch)
	for _, match := range matches {
		byCategory[match.Category] = append(byCategory[match.Category], match)
	}
	categories := make([]string, 0, len(byCategory))
	for category := range byCategory {
		categories = append(categories, category)
	}
	sort.Strings(categories)
	var out strings.Builder
	for _, category := range categories {
		items := byCategory[category]
		fmt.Fprintf(&out, "=== %s (%d) ===\n", category, len(items))
		for index, match := range items {
			if index >= 50 {
				fmt.Fprintf(&out, "  ... %d more\n", len(items)-50)
				break
			}
			fmt.Fprintf(&out, "  [%s] line %d %s: %s\n", match.Severity, match.Line, match.Pattern, truncate(match.Content, 160))
		}
		out.WriteString("\n")
	}
	return out.String()
}

func shortHash(hash string) string {
	if len(hash) <= 7 {
		return hash
	}
	return hash[:7]
}
