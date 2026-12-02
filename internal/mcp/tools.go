package mcp

import (
	"github.com/kunalmalvi/ai-codebase-brain/internal/config"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// Instructions is sent to MCP clients during initialization to explain how
// the tools fit together.
const Instructions = `AI Codebase Brain indexes the project's Go, JavaScript, TypeScript, Python, and Rust sources and keeps the index current automatically (no need to call index_project before searching).

Suggested workflow:
- Starting a task: call get_task_context with a short task description (and file_path if one file is central). It returns the most relevant code packed into a token budget.
- Finding code: search_codebase for identifiers or phrases, semantic_search for concepts such as "authentication" or "caching".
- Understanding a file: get_file_context (imports, dependents, symbols, recent commits) and get_related_files.
- History: get_diff with to="WORKTREE" shows uncommitted changes; get_file_history and search_commits explain why code changed.
- Continuity: create_session/add_message/get_conversation_history persist notes across restarts.

Paths may be absolute or relative to the project root and must stay inside the project.`

type toolSpec struct {
	tool    mcp.Tool
	handler server.ToolHandlerFunc
}

// RegisterTools initializes the runtime (if needed) and adds every tool.
func RegisterTools(s *server.MCPServer, cfg *config.Config) error {
	if err := Initialize(cfg); err != nil {
		return err
	}
	for _, spec := range toolSpecs() {
		s.AddTool(spec.tool, safe(spec.tool.Name, spec.handler))
	}
	return nil
}

// ToolNames lists the registered tool names in registration order.
func ToolNames() []string {
	specs := toolSpecs()
	names := make([]string, len(specs))
	for index, spec := range specs {
		names[index] = spec.tool.Name
	}
	return names
}

func toolSpecs() []toolSpec {
	str := func(name, description string, required bool) mcp.ToolOption {
		if required {
			return mcp.WithString(name, mcp.Required(), mcp.Description(description))
		}
		return mcp.WithString(name, mcp.Description(description))
	}
	num := func(name, description string) mcp.ToolOption {
		return mcp.WithNumber(name, mcp.Description(description))
	}
	boolean := func(name, description string) mcp.ToolOption {
		return mcp.WithBoolean(name, mcp.Description(description))
	}
	tool := func(name, description string, options ...mcp.ToolOption) mcp.Tool {
		return mcp.NewTool(name, append([]mcp.ToolOption{mcp.WithDescription(description)}, options...)...)
	}

	return []toolSpec{
		// Project intelligence
		{tool("search_codebase",
			"Ranked search over file paths, symbol definitions, and file contents. Use for identifiers (handleSearch, index_project), phrases, or globs (*.test.ts, internal/**/*.go). Returns files with the best matching lines.",
			str("query", "Identifier, words, or glob pattern", true),
			str("scope", "Directory or file to search within (relative to the project)", false),
			num("limit", "Maximum files to return (default 10, max 100)"),
		), handleSearch},
		{tool("get_task_context",
			"Best first call for a new task. Finds the code most relevant to a task description and returns it packed into a token budget: full files while they fit, focused excerpts for large files, outlines after that.",
			str("task", "What you are trying to do, e.g. 'add retry to the HTTP client'", false),
			str("file_path", "Optional file the task centers on; it and its imports/importers are prioritized", false),
			num("max_tokens", "Token budget for the returned code (default 8000, max 100000)"),
			num("max_files", "Maximum files to include (default 12)"),
		), handleGetTaskContext},
		{tool("get_related_files",
			"Files connected to a file through local imports: what it depends on and what uses it.",
			str("file_path", "File to start from", true),
			num("depth", "How many import hops to follow (default 2, max 8)"),
			str("direction", "both (default), dependencies, or dependents", false),
		), handleGetRelated},
		{tool("get_project_graph",
			"Overview of indexed files grouped by directory, with language, symbol counts, and local import counts.",
			num("limit", "Maximum files to list (default 100)"),
			str("scope", "Directory to restrict the overview to", false),
		), handleGetProjectGraph},
		{tool("index_project",
			"Force a rescan of the project or one directory and report what changed. Normally unnecessary: queries refresh the index automatically.",
			str("path", "Directory inside the project to rescan (default: whole project)", false),
		), handleIndexProject},
		{tool("get_file_context",
			"Structure of one file: imports, exports, local dependencies, files that use it, symbols with line numbers, and recent commits.",
			str("file_path", "File to describe", true),
			str("context_type", "all (default), imports, exports, or dependencies", false),
		), handleGetFileContext},

		// Sessions
		{tool("create_session", "Start a persistent conversation session for this project. Sessions survive server restarts.",
			str("project_id", "Project identifier (defaults to the project path)", false),
		), handleCreateSession},
		{tool("get_session", "Show a session's metadata and its latest message.",
			str("session_id", "Session ID", true),
		), handleGetSession},
		{tool("list_sessions", "List sessions, most recently updated first, with a preview of each last message.",
			num("limit", "Maximum sessions to list (default 20)"),
		), handleListSessions},
		{tool("add_message", "Append a message (up to 256 KiB) to a session. It is written to disk before the call returns.",
			str("session_id", "Session ID", true),
			str("role", "user or assistant", true),
			str("content", "Message text", true),
		), handleAddMessage},
		{tool("get_conversation_history", "Read the messages stored in a session.",
			str("session_id", "Session ID", true),
			num("limit", "Only return the most recent N messages"),
		), handleGetConversationHistory},

		// Tokens
		{tool("estimate_tokens", "Estimate the token count of text (about 4 characters per token).",
			str("text", "Text to measure", true),
		), handleEstimateTokens},
		{tool("optimize_context", "Shrink text: drop decorative comments and extra blank lines, then cut it to a token budget.",
			str("text", "Text to optimize", true),
			num("max_tokens", "Token budget (default 32000)"),
			str("level", "low, medium (default), or high (high also removes ordinary comments)", false),
		), handleOptimizeContext},
		{tool("get_token_stats", "Size of the indexed code in tokens, by language, with the largest files and index status."), handleGetTokenStats},

		// Monorepo
		{tool("detect_monorepo", "Detect sub-projects (go.mod, package.json, Cargo.toml, pyproject.toml, ...) and the monorepo tool in use.",
			str("path", "Directory to inspect (default: project root)", false),
		), handleDetectMonorepo},
		{tool("get_project_info", "Describe one sub-project: type, language, and workspaces.",
			str("path", "Sub-project directory", true),
		), handleGetProjectInfo},

		// Analysis
		{tool("analyze_code", "Static analysis of one file: purpose and complexity summary, likely issues (hardcoded secrets, swallowed errors, unclosed resources, long functions), and refactoring hints.",
			str("file_path", "File to analyze", true),
			boolean("include_patterns", "Include issue detection (default true)"),
			boolean("include_summary", "Include the summary (default true)"),
		), handleAnalyzeCode},
		{tool("semantic_search", "Concept search: expands a topic such as 'authentication', 'database', or 'error handling' into related terms and ranks matching files.",
			str("query", "Concept or natural-language description", true),
			str("file_path", "Directory or file to search within", false),
			num("limit", "Maximum files to return (default 10)"),
		), handleSemanticSearch},
		{tool("get_code_summary", "Short summary of one file: language, size, purpose, detected concepts, and top-level symbols.",
			str("file_path", "File to summarize", true),
		), handleGetCodeSummary},
		{tool("detect_patterns", "Pattern-based issue detection for one file, optionally filtered by category.",
			str("file_path", "File to analyze", true),
			str("category", "all (default), security, quality, style, or maintainability", false),
		), handleDetectPatterns},

		// Git
		{tool("get_git_info", "Repository root, active branch, remotes, branches, and uncommitted changes."), handleGetGitInfo},
		{tool("get_commits", "Recent commits on the current branch.",
			num("limit", "Maximum commits (default 10, max 200)"),
		), handleGetCommits},
		{tool("get_file_history", "Commits that touched a file, following renames.",
			str("file_path", "File path", true),
			num("limit", "Maximum commits (default 10)"),
		), handleGetFileHistory},
		{tool("search_commits", "Find commits whose message contains text (case-insensitive, all branches).",
			str("query", "Text to look for in commit messages", true),
			num("limit", "Maximum commits (default 10)"),
		), handleSearchCommits},
		{tool("get_contributors", "Commit counts per author."), handleGetContributors},
		{tool("get_diff", "Unified diff. No arguments: the last commit. to=WORKTREE: uncommitted changes against from (default HEAD). Output is capped at 60,000 characters.",
			str("from", "Base commit or ref (default: parent of 'to')", false),
			str("to", "Target commit or ref (default HEAD), or WORKTREE for uncommitted changes", false),
			str("file_path", "Limit the diff to one file or directory", false),
		), handleGetDiff},
		{tool("get_changed_files", "Files added, modified, deleted, or renamed by a commit (merges are compared with their first parent).",
			str("commit_hash", "Commit hash or ref such as HEAD~1", true),
		), handleGetChangedFiles},

		// Cross-project history
		{tool("list_projects", "Projects this server has indexed or held sessions for, across all projects on this machine.",
			num("limit", "Maximum projects (default 10)"),
		), handleListProjects},
		{tool("search_projects", "Search project history by name, path, language, or recent-work note.",
			str("query", "Search text", true),
		), handleSearchProjects},
		{tool("register_project", "Record the current project in the shared history with an optional note about recent work.",
			str("path", "Project directory (default: project root)", false),
			str("language", "Primary language (detected when omitted)", false),
			str("last_work", "Short note about what was done, shown in list_projects", false),
		), handleRegisterProject},
		{tool("get_project_activity", "Sessions, indexing, and recent-work notes for a project.",
			str("path", "Project directory (default: project root)", false),
		), handleGetProjectActivity},
	}
}
