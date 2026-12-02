package mcp

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/codebase-brain/internal/errors"
	"github.com/codebase-brain/internal/logger"
	"github.com/codebase-brain/internal/monorepo"
	"github.com/codebase-brain/internal/smartsearch"
	"github.com/mark3labs/mcp-go/mcp"
)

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
	if value, ok := args[key].(string); ok && value != "" {
		return value
	}
	return defaultValue
}

func getIntArg(args map[string]interface{}, key string, defaultValue int) int {
	if value, ok := args[key].(float64); ok {
		return int(value)
	}
	return defaultValue
}

func getBoolArg(args map[string]interface{}, key string, defaultValue bool) bool {
	if value, ok := args[key].(bool); ok {
		return value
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

func handleSearch(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	query := getStringArg(args, "query", "")
	limit := boundedInt(getIntArg(args, "limit", 10), 10, 1, 100)
	if err := requireIndexer(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	scope := ""
	scopeArg := getStringArg(args, "scope", "")
	if scopeArg != "" && scopeArg != "." {
		absolute, _, err := resolveProjectPath(scopeArg, true)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Invalid scope: %v", err)), nil
		}
		scope = absolute
	}

	index := getIndexer()
	if index.NodeCount() == 0 {
		return mcp.NewToolResultText("No indexed files. Run index_project first."), nil
	}
	results := index.SearchScoped(query, scope, limit)
	if len(results) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No results found for: %s", query)), nil
	}
	output := fmt.Sprintf("Found %d results for %q:\n\n", len(results), query)
	for index, result := range results {
		location := result.FilePath
		if result.Line > 0 {
			location = fmt.Sprintf("%s:%d", location, result.Line)
		}
		match := strings.TrimSpace(result.Match)
		if match == "" {
			match = "match"
		}
		output += fmt.Sprintf("%d. %s\n   %s\n", index+1, location, match)
	}
	return mcp.NewToolResultText(output), nil
}

func handleGetRelated(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	filePath := getStringArg(args, "file_path", "")
	depth := boundedInt(getIntArg(args, "depth", 2), 2, 1, 8)
	if err := requireIndexer(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	absolute, _, err := resolveProjectPath(filePath, false)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid file path: %v", err)), nil
	}

	related := getIndexer().GetRelated(absolute, depth)
	if len(related) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No related files found for: %s", filePath)), nil
	}
	output := fmt.Sprintf("Related files to %s (depth %d):\n\n", filePath, depth)
	for index, result := range related {
		output += fmt.Sprintf("%d. %s (type: %s, distance: %d)\n", index+1, result.FilePath, result.Type, result.Distance)
	}
	return mcp.NewToolResultText(output), nil
}

func handleGetProjectGraph(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	limit := boundedInt(getIntArg(req.Params.Arguments, "limit", 100), 100, 1, 1000)
	if err := requireIndexer(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	nodes := getIndexer().GetGraphOverview(limit)
	if len(nodes) == 0 {
		return mcp.NewToolResultText("Project graph is empty. Run index_project first."), nil
	}
	output := fmt.Sprintf("Project graph (%d nodes):\n\n", len(nodes))
	for _, node := range nodes {
		language, _ := node.Metadata["language"].(string)
		if language == "" {
			language = "unknown"
		}
		output += fmt.Sprintf("- %s (%s, %s)\n", node.Name, node.Type, language)
	}
	return mcp.NewToolResultText(output), nil
}

func handleIndexProject(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := requireIndexer(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	path := getStringArg(req.Params.Arguments, "path", CurrentConfig().ProjectPath)
	absolute, _, err := resolveProjectPath(path, true)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid project path: %v", err)), nil
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid project path: %v", err)), nil
	}
	if !info.IsDir() {
		return mcp.NewToolResultError("Project path must be a directory"), nil
	}

	count, err := getIndexer().Index(absolute)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Indexing failed: %v", err)), nil
	}
	if projects := getProjectIndex(); projects != nil {
		if err := projects.RegisterProject(absolute, detectLanguage(absolute), "Indexed project"); err != nil {
			loggerWarn("failed to update project history: %v", err)
		}
	}
	return mcp.NewToolResultText(fmt.Sprintf("Successfully indexed %d files in %s", count, absolute)), nil
}

func handleGetFileContext(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	filePath := getStringArg(args, "file_path", "")
	contextType := getStringArg(args, "context_type", "all")
	switch contextType {
	case "all", "imports", "exports", "dependencies":
	default:
		return mcp.NewToolResultError("context_type must be one of: all, imports, exports, dependencies"), nil
	}
	if err := requireIndexer(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	absolute, _, err := resolveProjectPath(filePath, false)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid file path: %v", err)), nil
	}
	return mcp.NewToolResultText(getIndexer().GetFileContext(absolute, contextType)), nil
}

func handleCreateSession(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessions := getSessions()
	if sessions == nil {
		return mcp.NewToolResultError("Session manager not initialized"), nil
	}
	projectID := getStringArg(req.Params.Arguments, "project_id", CurrentConfig().ProjectPath)
	created, err := sessions.CreateSession(projectID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to create session: %v", err)), nil
	}
	if projects := getProjectIndex(); projects != nil {
		projectPath := CurrentConfig().ProjectPath
		if err := projects.RecordSession(projectPath, detectLanguage(projectPath)); err != nil {
			loggerWarn("failed to record session in project history: %v", err)
		}
	}
	return mcp.NewToolResultText(fmt.Sprintf(
		"Created session: %s\nProject: %s\nCreated at: %s",
		created.ID, created.ProjectID, created.CreatedAt.Format("2006-01-02 15:04:05"),
	)), nil
}

func handleGetSession(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "session_id"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	sessions := getSessions()
	if sessions == nil {
		return mcp.NewToolResultError("Session manager not initialized"), nil
	}
	sessionID := getStringArg(args, "session_id", "")
	found, ok := sessions.GetSession(sessionID)
	if !ok {
		return mcp.NewToolResultText(fmt.Sprintf("Session not found: %s", sessionID)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf(
		"Session: %s\nProject: %s\nMessages: %d\nCreated: %s\nUpdated: %s",
		found.ID, found.ProjectID, len(found.Messages),
		found.CreatedAt.Format("2006-01-02 15:04:05"), found.UpdatedAt.Format("2006-01-02 15:04:05"),
	)), nil
}

func handleListSessions(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessions := getSessions()
	if sessions == nil {
		return mcp.NewToolResultError("Session manager not initialized"), nil
	}
	all := sessions.ListSessions()
	if len(all) == 0 {
		return mcp.NewToolResultText("No sessions found"), nil
	}
	output := fmt.Sprintf("Found %d sessions:\n\n", len(all))
	for _, item := range all {
		output += fmt.Sprintf("- %s (project: %s, messages: %d, updated: %s)\n",
			item.ID, item.ProjectID, len(item.Messages), item.UpdatedAt.Format("2006-01-02 15:04:05"))
	}
	return mcp.NewToolResultText(output), nil
}

func handleAddMessage(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "session_id", "role", "content"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	sessionID := getStringArg(args, "session_id", "")
	role := getStringArg(args, "role", "")
	content := getStringArg(args, "content", "")
	if role != "user" && role != "assistant" {
		return mcp.NewToolResultError("role must be 'user' or 'assistant'"), nil
	}
	sessions := getSessions()
	if sessions == nil {
		return mcp.NewToolResultError("Session manager not initialized"), nil
	}
	if err := sessions.AddMessage(sessionID, role, content); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to add message: %v", err)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Added %s message to session %s", role, sessionID)), nil
}

func handleGetConversationHistory(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "session_id"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	sessions := getSessions()
	if sessions == nil {
		return mcp.NewToolResultError("Session manager not initialized"), nil
	}
	sessionID := getStringArg(args, "session_id", "")
	if _, ok := sessions.GetSession(sessionID); !ok {
		return mcp.NewToolResultText(fmt.Sprintf("Session not found: %s", sessionID)), nil
	}
	messages := sessions.GetMessages(sessionID)
	if len(messages) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No messages in session %s", sessionID)), nil
	}
	output := fmt.Sprintf("Conversation history for session %s:\n\n", sessionID)
	for _, message := range messages {
		output += fmt.Sprintf("[%s] %s: %s\n", message.Time.Format("2006-01-02 15:04"), message.Role, message.Content)
	}
	return mcp.NewToolResultText(output), nil
}

func handleEstimateTokens(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "text"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	text := getStringArg(args, "text", "")
	count := getCompressor().EstimateTokens(text)
	return mcp.NewToolResultText(fmt.Sprintf("Estimated tokens: %d (characters: %d)", count, len([]rune(text)))), nil
}

func handleOptimizeContext(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "text"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	text := getStringArg(args, "text", "")
	maxTokens := boundedInt(getIntArg(args, "max_tokens", 32000), 32000, 1, 200000)
	compressor := getCompressor()
	optimized := compressor.OptimizeText(text, maxTokens, "medium")
	originalTokens := compressor.EstimateTokens(text)
	optimizedTokens := compressor.EstimateTokens(optimized)
	savings := float64(0)
	if originalTokens > 0 {
		savings = float64(originalTokens-optimizedTokens) / float64(originalTokens) * 100
	}
	output := fmt.Sprintf(
		"Original: ~%d tokens\nOptimized: ~%d tokens\nMax budget: %d tokens\nSavings: %.1f%%\n\n%s",
		originalTokens, optimizedTokens, maxTokens, savings, optimized,
	)
	return mcp.NewToolResultText(output), nil
}

func handleGetTokenStats(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := requireIndexer(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	stats := getIndexer().Stats()
	return mcp.NewToolResultText(fmt.Sprintf(
		"Token Statistics:\n- Indexed files: %d\n- Indexed source bytes: %d\n- Estimated total tokens: ~%d",
		stats.Files, stats.TotalBytes, stats.TotalTokens,
	)), nil
}

func handleDetectMonorepo(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path := getStringArg(req.Params.Arguments, "path", CurrentConfig().ProjectPath)
	absolute, _, err := resolveProjectPath(path, true)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid path: %v", err)), nil
	}
	projects, err := getMonorepoDetector().Detect(absolute)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to detect monorepo: %v", err)), nil
	}
	if len(projects) == 0 {
		return mcp.NewToolResultText("No project markers found at: " + absolute), nil
	}
	if len(projects) == 1 {
		return mcp.NewToolResultText(fmt.Sprintf(
			"Single project detected:\n\n- Name: %s\n- Type: %s\n- Language: %s\n- Path: %s",
			projects[0].Name, projects[0].Type, projects[0].Language, projects[0].Path,
		)), nil
	}
	output := fmt.Sprintf("Monorepo detected with %d projects:\n\n", len(projects))
	for index, item := range projects {
		output += fmt.Sprintf("%d. %s (%s)\n   Path: %s\n", index+1, item.Name, item.Language, item.Path)
		if len(item.Modules) > 0 {
			output += fmt.Sprintf("   Modules: %d\n", len(item.Modules))
		}
	}
	output += fmt.Sprintf("\nMonorepo type: %s", monorepo.DetectMonorepoType(absolute))
	return mcp.NewToolResultText(output), nil
}

func handleGetProjectInfo(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "path"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	absolute, _, err := resolveProjectPath(getStringArg(args, "path", ""), true)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid path: %v", err)), nil
	}
	indicators := []string{"package.json", "go.mod", "Cargo.toml", "pyproject.toml", "requirements.txt", "Pipfile"}
	found := getMonorepoDetector().DetectProject(absolute, indicators)
	if found == nil {
		return mcp.NewToolResultText(fmt.Sprintf("No project found at: %s", absolute)), nil
	}
	output := fmt.Sprintf("Project: %s\nType: %s\nLanguage: %s\nPath: %s\n", found.Name, found.Type, found.Language, found.Path)
	if len(found.Modules) > 0 {
		output += "\nModules:\n"
		for _, module := range found.Modules {
			output += "  - " + module + "\n"
		}
	}
	return mcp.NewToolResultText(output), nil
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

func handleAnalyzeCode(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	absolute, relative, content, err := readProjectFile(getStringArg(args, "file_path", ""))
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to read file: %v", err)), nil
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
		matches := patterns.AnalyzeFile(content)
		output += formatPatternMatches(matches)
		output += "\n" + refactoring.GenerateReport(refactoring.AnalyzeFile(content))
	}
	return mcp.NewToolResultText(output), nil
}

func handleSemanticSearch(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	query := getStringArg(args, "query", "")
	filePath := getStringArg(args, "file_path", "")
	if err := requireIndexer(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	absolute := ""
	if filePath != "" {
		resolved, _, err := resolveProjectPath(filePath, true)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("Invalid file path: %v", err)), nil
		}
		absolute = resolved
	}

	semantic, _, _, _ := getSmartSearch()
	concepts := semantic.SearchByConcept(query)
	terms := strings.Fields(strings.ToLower(query))
	for _, concept := range concepts {
		terms = append(terms, semantic.GetKeywords(concept)...)
	}
	results := getIndexer().SearchTerms(terms, absolute, 10)
	if len(results) == 0 {
		results = getIndexer().SearchScoped(query, absolute, 10)
	}

	output := fmt.Sprintf("Semantic search for: %q\n\n", query)
	if len(concepts) > 0 {
		output += "Matched concepts: " + strings.Join(concepts, ", ") + "\n\n"
	}
	if len(results) == 0 {
		output += "No indexed files matched. Run index_project first or try a different concept."
		return mcp.NewToolResultText(output), nil
	}
	output += fmt.Sprintf("Found %d matching files:\n", len(results))
	for index, result := range results {
		location := result.FilePath
		if result.Line > 0 {
			location = fmt.Sprintf("%s:%d", location, result.Line)
		}
		output += fmt.Sprintf("%d. %s\n   %s\n", index+1, location, result.Match)
	}
	return mcp.NewToolResultText(output), nil
}

func handleGetCodeSummary(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	absolute, relative, content, err := readProjectFile(getStringArg(args, "file_path", ""))
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to read file: %v", err)), nil
	}
	_, summarizer, _, _ := getSmartSearch()
	imports, exports := indexedMetadata(absolute)
	summary := summarizer.SummarizeFile(relative, content, imports, exports)
	return mcp.NewToolResultText(summarizer.GenerateQuickSummary(summary)), nil
}

func handleDetectPatterns(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	_, relative, content, err := readProjectFile(getStringArg(args, "file_path", ""))
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to read file: %v", err)), nil
	}
	category := getStringArg(args, "category", "all")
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
		return mcp.NewToolResultText(fmt.Sprintf("No patterns detected in %s", relative)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Pattern Detection Results for: %s\n\n%s", relative, formatPatternMatches(matches))), nil
}

func handleGetGitInfo(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return mcp.NewToolResultText("Git analyzer not initialized. Project may not be a git repository."), nil
	}
	info, err := analyzer.GetRepoInfo()
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to get git info: %v", err)), nil
	}
	output := fmt.Sprintf("Git Repository: %s\n\n", info.Root)
	output += fmt.Sprintf("Active branch: %s\n\n", info.ActiveBranch)
	if len(info.Branches) > 0 {
		output += "Branches:\n"
		for _, branch := range info.Branches {
			marker := " "
			if branch.IsActive {
				marker = "*"
			}
			output += fmt.Sprintf("  %s %s\n", marker, branch.Name)
		}
		output += "\n"
	}
	if len(info.Remotes) > 0 {
		output += fmt.Sprintf("Remotes: %s\n", strings.Join(info.Remotes, ", "))
	}
	return mcp.NewToolResultText(output), nil
}

func handleGetCommits(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return mcp.NewToolResultText("Git analyzer not initialized. Project may not be a git repository."), nil
	}
	limit := boundedInt(getIntArg(req.Params.Arguments, "limit", 10), 10, 1, 200)
	commits, err := analyzer.GetCommits(limit)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to get commits: %v", err)), nil
	}
	if len(commits) == 0 {
		return mcp.NewToolResultText("No commits found"), nil
	}
	output := fmt.Sprintf("Recent %d commits:\n\n", len(commits))
	for _, commit := range commits {
		output += fmt.Sprintf("%s | %s | %s\n  %s\n\n", shortHash(commit.Hash), commit.Author, commit.Date.Format("2006-01-02"), commit.Message)
	}
	return mcp.NewToolResultText(output), nil
}

func handleGetFileHistory(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "file_path"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return mcp.NewToolResultText("Git analyzer not initialized. Project may not be a git repository."), nil
	}
	filePath := getStringArg(args, "file_path", "")
	limit := boundedInt(getIntArg(args, "limit", 10), 10, 1, 200)
	commits, err := analyzer.GetFileHistory(filePath, limit)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to get file history: %v", err)), nil
	}
	if len(commits) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No history found for: %s", filePath)), nil
	}
	output := fmt.Sprintf("History for %s (%d commits):\n\n", filePath, len(commits))
	for _, commit := range commits {
		output += fmt.Sprintf("%s | %s | %s\n  %s\n\n", shortHash(commit.Hash), commit.Author, commit.Date.Format("2006-01-02"), commit.Message)
	}
	return mcp.NewToolResultText(output), nil
}

func handleSearchCommits(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return mcp.NewToolResultText("Git analyzer not initialized. Project may not be a git repository."), nil
	}
	query := getStringArg(args, "query", "")
	limit := boundedInt(getIntArg(args, "limit", 10), 10, 1, 200)
	commits, err := analyzer.SearchCommits(query, limit)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to search commits: %v", err)), nil
	}
	if len(commits) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No commits matching: %s", query)), nil
	}
	output := fmt.Sprintf("Commits matching %q (%d):\n\n", query, len(commits))
	for _, commit := range commits {
		output += fmt.Sprintf("%s | %s | %s\n  %s\n\n", shortHash(commit.Hash), commit.Author, commit.Date.Format("2006-01-02"), commit.Message)
	}
	return mcp.NewToolResultText(output), nil
}

func handleGetContributors(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return mcp.NewToolResultText("Git analyzer not initialized. Project may not be a git repository."), nil
	}
	contributors, err := analyzer.GetContributors()
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to get contributors: %v", err)), nil
	}
	if len(contributors) == 0 {
		return mcp.NewToolResultText("No contributors found"), nil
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
	output := fmt.Sprintf("Contributors (%d):\n\n", len(ordered))
	for _, item := range ordered {
		output += fmt.Sprintf("  %s: %d commits\n", item.name, item.count)
	}
	return mcp.NewToolResultText(output), nil
}

func handleGetDiff(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return mcp.NewToolResultText("Git analyzer not initialized. Project may not be a git repository."), nil
	}
	from := getStringArg(req.Params.Arguments, "from", "")
	to := getStringArg(req.Params.Arguments, "to", "")
	diff, err := analyzer.GetDiff(from, to)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to get diff: %v", err)), nil
	}
	if strings.TrimSpace(diff) == "" {
		return mcp.NewToolResultText("No diff available"), nil
	}
	return mcp.NewToolResultText(diff), nil
}

func handleGetChangedFiles(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "commit_hash"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	analyzer := getGitAnalyzer()
	if analyzer == nil {
		return mcp.NewToolResultText("Git analyzer not initialized. Project may not be a git repository."), nil
	}
	commitHash := getStringArg(args, "commit_hash", "")
	changes, err := analyzer.GetChangedFiles(commitHash)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to get changed files: %v", err)), nil
	}
	if len(changes) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No files changed in commit: %s", commitHash)), nil
	}
	output := fmt.Sprintf("Files changed in %s:\n\n", shortHash(commitHash))
	for _, change := range changes {
		output += fmt.Sprintf("  %s: %s\n", change.Type, change.File)
	}
	return mcp.NewToolResultText(output), nil
}

func handleListProjects(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	projects := getProjectIndex()
	if projects == nil {
		return mcp.NewToolResultError("Project index not initialized"), nil
	}
	limit := boundedInt(getIntArg(req.Params.Arguments, "limit", 10), 10, 1, 100)
	recent := projects.GetRecentProjects(limit)
	if len(recent) == 0 {
		return mcp.NewToolResultText("No projects found. Index a project or create a session first."), nil
	}
	output := fmt.Sprintf("Recent projects (%d):\n\n", len(recent))
	for _, item := range recent {
		output += fmt.Sprintf("- %s\n  Path: %s\n  Language: %s\n", item.Name, item.Path, item.Language)
		if !item.LastSession.IsZero() {
			output += fmt.Sprintf("  Last session: %s\n", item.LastSession.Format("2006-01-02 15:04"))
		}
		output += fmt.Sprintf("  Sessions: %d\n", item.SessionCount)
		if item.LastWork != "" {
			output += fmt.Sprintf("  Last work: %s\n", item.LastWork)
		}
		output += "\n"
	}
	return mcp.NewToolResultText(output), nil
}

func handleSearchProjects(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.Params.Arguments
	if err := validateRequired(args, "query"); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	projects := getProjectIndex()
	if projects == nil {
		return mcp.NewToolResultError("Project index not initialized"), nil
	}
	query := getStringArg(args, "query", "")
	matches := projects.SearchProjects(query)
	if len(matches) == 0 {
		return mcp.NewToolResultText(fmt.Sprintf("No projects matching: %s", query)), nil
	}
	output := fmt.Sprintf("Projects matching %q (%d):\n\n", query, len(matches))
	for _, item := range matches {
		output += fmt.Sprintf("- %s\n  Path: %s\n  Language: %s\n", item.Name, item.Path, item.Language)
		if item.LastWork != "" {
			output += fmt.Sprintf("  Last work: %s\n", item.LastWork)
		}
		output += "\n"
	}
	return mcp.NewToolResultText(output), nil
}

func handleRegisterProject(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	projects := getProjectIndex()
	if projects == nil {
		return mcp.NewToolResultError("Project index not initialized"), nil
	}
	path := getStringArg(req.Params.Arguments, "path", CurrentConfig().ProjectPath)
	absolute, _, err := resolveProjectPath(path, true)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid project path: %v", err)), nil
	}
	language := getStringArg(req.Params.Arguments, "language", "")
	if language == "" {
		language = detectLanguage(absolute)
	}
	lastWork := getStringArg(req.Params.Arguments, "last_work", "")
	if err := projects.RegisterProject(absolute, language, lastWork); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Failed to register project: %v", err)), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Registered project: %s\nLanguage: %s", absolute, language)), nil
}

func handleGetProjectActivity(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	projects := getProjectIndex()
	if projects == nil {
		return mcp.NewToolResultError("Project index not initialized"), nil
	}
	path := getStringArg(req.Params.Arguments, "path", CurrentConfig().ProjectPath)
	absolute, _, err := resolveProjectPath(path, true)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("Invalid project path: %v", err)), nil
	}
	item, ok := projects.GetProject(absolute)
	if !ok {
		return mcp.NewToolResultText(fmt.Sprintf("Project not in index: %s", absolute)), nil
	}
	output := fmt.Sprintf("Activity for %s:\n\n", item.Name)
	output += fmt.Sprintf("Language: %s\n", item.Language)
	output += fmt.Sprintf("Total sessions: %d\n", item.SessionCount)
	if !item.LastSession.IsZero() {
		output += fmt.Sprintf("Last session: %s\n", item.LastSession.Format("2006-01-02 15:04"))
	}
	if item.LastWork != "" {
		output += fmt.Sprintf("Last work: %s\n", item.LastWork)
	}
	if sessions := getSessions(); sessions != nil {
		matching := make([]*sessionView, 0)
		for _, session := range sessions.ListSessions() {
			if session.ProjectID == item.Path || session.ProjectID == item.Name {
				matching = append(matching, &sessionView{ID: session.ID, Messages: len(session.Messages)})
			}
		}
		if len(matching) > 0 {
			output += "\nRecent sessions:\n"
			for _, session := range matching {
				output += fmt.Sprintf("- %s (%d messages)\n", session.ID, session.Messages)
			}
		}
	}
	return mcp.NewToolResultText(output), nil
}

type sessionView struct {
	ID       string
	Messages int
}

func indexedMetadata(absolutePath string) ([]string, []string) {
	index := getIndexer()
	if index == nil {
		return []string{}, []string{}
	}
	file, ok := index.GetFileInfo(absolutePath)
	if !ok {
		return []string{}, []string{}
	}
	return file.Imports, file.Exports
}

func formatPatternMatches(matches []smartsearch.PatternMatch) string {
	if len(matches) == 0 {
		return "No obvious patterns detected"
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
	output := ""
	for _, category := range categories {
		items := byCategory[category]
		output += fmt.Sprintf("=== %s (%d) ===\n", category, len(items))
		for _, match := range items {
			output += fmt.Sprintf("  [%s] Line %d: %s\n", match.Severity, match.Line, match.Content)
		}
		output += "\n"
	}
	return output
}

func shortHash(hash string) string {
	if len(hash) <= 7 {
		return hash
	}
	return hash[:7]
}

func loggerWarn(format string, args ...interface{}) {
	logger.Warn(format, args...)
}
