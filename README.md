# AI Codebase Brain

[![CI](https://github.com/kunalmalvi/ai-codebase-brain/actions/workflows/ci.yml/badge.svg)](https://github.com/kunalmalvi/ai-codebase-brain/actions/workflows/ci.yml)

AI Codebase Brain is a [Model Context Protocol (MCP)](https://modelcontextprotocol.io) server that gives AI coding assistants a searchable, always-current index of your codebase. Claude Code, Cursor, VS Code, Windsurf, Zed, Codex, and any other MCP client can use it to find the right code, follow imports, pack relevant files into a token budget, read Git history, and keep notes across sessions.

It is a single Go binary with no runtime dependencies. It runs locally, talks to your editor over stdin/stdout, and never sends your code anywhere.

## Contents

- [Why use it](#why-use-it)
- [How it works](#how-it-works)
- [Install](#install)
- [Connect your AI client](#connect-your-ai-client)
- [Using it](#using-it)
- [Tools](#tools)
- [Configuration](#configuration)
- [Data, privacy, and security](#data-privacy-and-security)
- [Language support](#language-support)
- [Performance](#performance)
- [Limitations](#limitations)
- [Troubleshooting](#troubleshooting)
- [Development](#development)
- [Project layout](#project-layout)

## Why use it

An assistant working in a large repository spends much of its context window, and many tool calls, finding where things are. This server answers those questions directly:

- **"What code matters for this task?"** `get_task_context` ranks the project against a task description and returns the most relevant files packed into a token budget: whole files while they fit, focused excerpts of large files, and symbol outlines after that.
- **"Where is X?"** `search_codebase` ranks files by how well their paths, symbol definitions, and contents match, and shows the matching lines with line numbers. `semantic_search` expands topics such as "authentication" or "caching" into related terms.
- **"What uses this file?"** Imports are resolved to real files, so `get_related_files` and `get_file_context` show both what a file depends on and what depends on it.
- **"What changed?"** `get_diff` with `to: "WORKTREE"` shows uncommitted work; `get_file_history` follows renames.
- **"Where did we leave off?"** Sessions store conversation notes on disk, and project history is shared across every project on the machine.

You never have to tell it to re-index. Before answering a query it checks the files on disk and picks up edits, new files, and deletions.

## How it works

```
AI client (Claude Code, Cursor, VS Code, ...)
        |  MCP over stdio (JSON-RPC)
        v
+---------------------- ai-codebase-brain -----------------------+
|  31 tools                                                      |
|    search / task context / related files / analysis / git ... |
|                                                                |
|  Indexer                                                       |
|    file list: git ls-files (respects .gitignore), or a walk    |
|    parsers:  Go (go/ast), JS/TS, Python, Rust                  |
|    graph:    files, symbols, imports resolved to local files   |
|    ranking:  BM25-style scoring over paths, symbols, content   |
|                                                                |
|  Storage (inside the project, git-ignored)                     |
|    .ai-codebase-brain/index      persisted graph (BadgerDB)     |
|    .ai-codebase-brain/sessions   one JSON file per session      |
+----------------------------------------------------------------+
```

**Freshness.** Every query first makes sure the index is no older than the refresh interval (2 seconds by default). A rescan is cheap: a file whose size and modification time are unchanged is reused without being read, and a file whose content hash is unchanged is not re-parsed. On a 2,500-file project an unchanged rescan takes about 16 ms. With `--watch`, file-system events also update the index between queries.

**Persistence.** Index changes are saved to disk within 10 seconds, immediately after `index_project`, and on shutdown, so the next start loads the index instead of re-parsing everything. If a second server opens the same project (for example, two editors), it cannot take the database lock; it logs a warning and keeps a memory-only index instead of failing.

**Ranking.** A query is split into terms. Identifiers such as `handleIndexProject` or `index_project` also contribute their parts, and plain English words are lightly stemmed ("sessions" matches "session"). Each term is scored in the file path, in symbol names, and in the content, with rare terms weighted higher. Files that match more of the query, and adjacent query words that appear together in an identifier, rank higher. Test files rank slightly lower unless the query mentions tests, and generated files rank much lower.

## Install

Requires [Go](https://go.dev/dl/) 1.23 or later. Git is optional; it improves file discovery (`.gitignore` support) and enables the Git tools.

**With `go install`:**

```bash
go install github.com/kunalmalvi/ai-codebase-brain/cmd/ai-codebase-brain@latest
```

The binary is placed in `$(go env GOPATH)/bin` (usually `~/go/bin`). Make sure that directory is on your `PATH`, or use the full path in your client configuration.

**From source:**

```bash
git clone https://github.com/kunalmalvi/ai-codebase-brain.git
cd ai-codebase-brain
make build            # or: go build -o ai-codebase-brain ./cmd/ai-codebase-brain
./ai-codebase-brain --version
```

To build for every platform, run `./build.sh` (macOS/Linux) or `.\build.ps1` (Windows). Binaries are written to `dist/`. See [BUILD.md](BUILD.md).

**Check the install:**

```bash
ai-codebase-brain --version      # prints the version
ai-codebase-brain --list-tools   # prints the 31 tool names
```

Running `ai-codebase-brain` with no flags starts the server and waits for MCP messages on stdin. That is expected; your AI client starts and talks to it.

## Connect your AI client

Every client needs the same two things: the path to the binary and the project to index. Pass the project with `--project` (or the `PROJECT_PATH` environment variable). If you leave it out, the server indexes its working directory, which some clients set to your workspace and others (such as Claude Desktop) do not.

Replace `/path/to/ai-codebase-brain` with the binary's absolute path (`which ai-codebase-brain`, or `where ai-codebase-brain` on Windows) and `/path/to/project` with your repository.

### Claude Code

```bash
claude mcp add --transport stdio codebase-brain -- /path/to/ai-codebase-brain --project /path/to/project
```

Add `--scope project` to store the entry in the repository's `.mcp.json` so your team shares it. Run `/mcp` inside Claude Code to confirm the server is connected.

### Claude Desktop

Edit `claude_desktop_config.json` (macOS: `~/Library/Application Support/Claude/`, Windows: `%APPDATA%\Claude\`), then restart Claude Desktop:

```json
{
  "mcpServers": {
    "codebase-brain": {
      "command": "/path/to/ai-codebase-brain",
      "args": ["--project", "/path/to/project"]
    }
  }
}
```

### Cursor

Create `.cursor/mcp.json` in the project (or `~/.cursor/mcp.json` for all projects):

```json
{
  "mcpServers": {
    "codebase-brain": {
      "command": "/path/to/ai-codebase-brain",
      "args": ["--project", "/path/to/project"]
    }
  }
}
```

### VS Code (GitHub Copilot agent mode)

Create `.vscode/mcp.json` in the workspace. VS Code fills in `${workspaceFolder}`:

```json
{
  "servers": {
    "codebase-brain": {
      "type": "stdio",
      "command": "/path/to/ai-codebase-brain",
      "args": ["--project", "${workspaceFolder}"]
    }
  }
}
```

### Windsurf

Edit `~/.codeium/windsurf/mcp_config.json`:

```json
{
  "mcpServers": {
    "codebase-brain": {
      "command": "/path/to/ai-codebase-brain",
      "args": ["--project", "/path/to/project"]
    }
  }
}
```

### Zed

Add to `settings.json` (Zed calls MCP servers "context servers"):

```json
{
  "context_servers": {
    "codebase-brain": {
      "source": "custom",
      "command": "/path/to/ai-codebase-brain",
      "args": ["--project", "/path/to/project"]
    }
  }
}
```

Older Zed releases nest the command as `"command": { "path": "...", "args": [...] }`.

### OpenAI Codex CLI

```bash
codex mcp add codebase-brain -- /path/to/ai-codebase-brain --project /path/to/project
```

Or add it to `~/.codex/config.toml`:

```toml
[mcp_servers.codebase-brain]
command = "/path/to/ai-codebase-brain"
args = ["--project", "/path/to/project"]
```

### Other clients

Any MCP client that can launch a stdio server works: set the command to the binary and the arguments to `--project /path/to/project`. Environment variables (see [Configuration](#configuration)) work as an alternative to flags. [SETUP.md](SETUP.md) has more clients and a step-by-step verification guide.

## Using it

The server sends usage instructions to the client when it connects, so assistants learn the workflow on their own. You can also ask for things directly:

| Ask your assistant | Tool it will use |
|--------------------|------------------|
| "Gather the code I need to add rate limiting to the API client" | `get_task_context` |
| "Where is the session timeout handled?" | `search_codebase` |
| "Find the code related to caching" | `semantic_search` |
| "What uses `internal/store/store.go`?" | `get_related_files` |
| "Summarize `src/auth/login.ts` and flag any problems" | `analyze_code` |
| "Show me my uncommitted changes" | `get_diff` with `to: "WORKTREE"` |
| "Why did `config.go` change recently?" | `get_file_history` |
| "Remember that I'm halfway through the login refactor" | `create_session`, `add_message` |

Example `search_codebase` result (from this repository):

```
Found 3 results for "session persistence":

1. internal/session/session.go (struct Session, line 25)
   25: type Session struct {
   34: type SessionManager struct {
   44: func NewSessionManager(projectPath string) (*SessionManager, error) {

2. internal/mcp/handlers.go (function handleGetSession, line 448)
   428: func handleCreateSession(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
   ...
```

Example `get_task_context` header (the full response continues with the code itself in fenced blocks):

```
# Context for: add a max session count

~2967 of 3000 tokens used: 1 full, 1 excerpts, 0 outlines; 14 more candidates omitted.

1. internal/session/session.go (full, ~1840 tokens) - matches max, session
2. internal/mcp/handlers.go (excerpt, ~1077 tokens) - matches max, session, count
```

## Tools

All 31 tools, grouped by purpose. Paths can be absolute or relative to the project root and must stay inside the project. [API.md](API.md) documents every parameter and response.

### Code search and structure

| Tool | What it does | Key parameters |
|------|--------------|----------------|
| `get_task_context` | Packs the code most relevant to a task into a token budget | `task`, `file_path` (anchor), `max_tokens` (default 8000), `max_files` (default 12) |
| `search_codebase` | Ranked search over paths, symbols, and contents; also accepts globs such as `*.test.ts` or `src/**/*.go` | `query`, `scope`, `limit` |
| `semantic_search` | Concept search: expands a topic into related terms, then ranks files | `query`, `file_path` (scope), `limit` |
| `get_related_files` | Files a file imports and files that import it | `file_path`, `depth`, `direction` (`both`, `dependencies`, `dependents`) |
| `get_file_context` | Imports, exports, dependencies, dependents, symbols with line numbers, and recent commits | `file_path`, `context_type` |
| `get_project_graph` | Files by directory with language, symbol counts, and import counts | `limit`, `scope` |
| `index_project` | Forces a rescan and reports what changed (normally not needed) | `path` |

### Analysis

| Tool | What it does | Key parameters |
|------|--------------|----------------|
| `analyze_code` | Summary plus likely issues and refactoring hints | `file_path`, `include_patterns`, `include_summary` |
| `get_code_summary` | Purpose, size, concepts, and top-level symbols of a file | `file_path` |
| `detect_patterns` | Issue detection: hardcoded secrets, SQL built by concatenation, swallowed errors, unclosed resources, long functions | `file_path`, `category` |

### Git

| Tool | What it does | Key parameters |
|------|--------------|----------------|
| `get_git_info` | Branch, remotes, branches, and uncommitted changes | |
| `get_commits` | Recent commits | `limit` |
| `get_file_history` | Commits that touched a file, following renames | `file_path`, `limit` |
| `search_commits` | Commits whose message contains text (all branches, case-insensitive) | `query`, `limit` |
| `get_contributors` | Commit counts per author | |
| `get_diff` | Last commit by default; `to: "WORKTREE"` for uncommitted changes | `from`, `to`, `file_path` |
| `get_changed_files` | Files changed by a commit; merges compare with their first parent | `commit_hash` |

### Sessions

| Tool | What it does | Key parameters |
|------|--------------|----------------|
| `create_session` | Starts a session; it is saved to disk immediately | `project_id` |
| `add_message` | Appends a `user` or `assistant` message (up to 256 KiB) | `session_id`, `role`, `content` |
| `get_conversation_history` | Reads a session's messages | `session_id`, `limit` |
| `get_session` | Session metadata and its latest message | `session_id` |
| `list_sessions` | Sessions, most recent first, with a preview | `limit` |

### Cross-project history

| Tool | What it does | Key parameters |
|------|--------------|----------------|
| `list_projects` | Projects this machine has indexed or held sessions for | `limit` |
| `search_projects` | Searches project names, paths, languages, and notes | `query` |
| `register_project` | Records a project with a note about recent work | `path`, `language`, `last_work` |
| `get_project_activity` | Sessions, indexing, and notes for one project | `path` |

### Tokens and monorepos

| Tool | What it does | Key parameters |
|------|--------------|----------------|
| `estimate_tokens` | Estimates tokens (about 4 characters per token) | `text` |
| `optimize_context` | Removes decorative comments and extra blank lines, then cuts text to a budget | `text`, `max_tokens`, `level` |
| `get_token_stats` | Indexed size in tokens, by language, with the largest files and index status | |
| `detect_monorepo` | Finds sub-projects (`go.mod`, `package.json`, `Cargo.toml`, ...) and the workspace tool | `path` |
| `get_project_info` | Type, language, and workspaces of one sub-project | `path` |

## Configuration

Settings are resolved in this order, later sources winning: built-in defaults, the YAML file, environment variables, command-line flags.

| Flag | Environment | YAML key | Default | Meaning |
|------|-------------|----------|---------|---------|
| `--project` | `PROJECT_PATH` | `project_path` | working directory | Project to index |
| `--config` | `CONFIG_PATH` | | none | YAML config file |
| `--watch` | `WATCH` | `watch` | `false` | Also update the index from file-system events |
| `--refresh-interval` | `REFRESH_INTERVAL` | `refresh_interval` | `2s` | Maximum index age before a query rescans. `0` rescans before every query; `off` scans once per process (use with `--watch` on very large repositories) |
| `--verbose` | `VERBOSE` | `verbose` | `false` | Debug logging to stderr |
| | `WORKERS` | `workers` | `4` | Parallel parsers (1-64) |
| | `HISTORY_DIR` | `history_dir` | user config directory | Where cross-project history is stored |

Booleans accept `true/false`, `1/0`, `yes/no`, and `on/off`. Invalid values stop the server with an error instead of being ignored. `PORT` and `port` are accepted for compatibility with older configurations but unused, because the server only speaks stdio.

Example `config.yaml`:

```yaml
project_path: /home/me/src/my-app
watch: true
refresh_interval: 5s
workers: 8
```

```bash
ai-codebase-brain --config /home/me/src/my-app/config.yaml
```

Other flags: `--version`, `--list-tools`, and `--help`.

## Data, privacy, and security

**What is stored, and where:**

| Location | Contents |
|----------|----------|
| `<project>/.ai-codebase-brain/index/` | The persisted index, which includes a copy of each indexed source file |
| `<project>/.ai-codebase-brain/sessions/` | One JSON file per session, containing the messages you stored |
| `<project>/.ai-codebase-brain/.gitignore` | Created automatically; ignores the whole directory so it is never committed |
| User config directory, `ai-codebase-brain/projects.json` | Cross-project history: project paths, languages, session counts, and notes. Linux: `~/.config/ai-codebase-brain`; macOS: `~/Library/Application Support/ai-codebase-brain`; Windows: `%AppData%\ai-codebase-brain` |

Directories are created with owner-only permissions. Delete `.ai-codebase-brain` at any time; the index is rebuilt on the next start.

Versions before 1.2 used a folder named `.ai-coder-context`. On startup, the server renames it to `.ai-codebase-brain`, so the existing index and sessions carry over. If an older server is still running on the same project, the folder is used where it is and renamed on a later start, so the older server keeps working.

**Safety measures:**

- The server makes no network connections. It reads files and runs `git` locally.
- Every path argument is resolved and must stay inside the project, including after following symlinks.
- Git references and paths that look like command-line options (for example `--output=...`) are rejected before `git` runs, and every `git` command has a 30-second timeout.
- Responses are capped (about 100,000 characters, diffs at 60,000; `get_task_context` is bounded by its token budget) so one call cannot flood the assistant's context.
- A crash inside one tool is reported as an error for that call; the server keeps running.

The index contains your source code, and sessions contain whatever you store in them. Treat `.ai-codebase-brain` like the repository itself.

## Language support

| Language | Extensions | Structure extracted | Imports resolved to local files |
|----------|------------|--------------------|---------------------------------|
| Go | `.go` | Functions, methods, structs, interfaces, types, exported constants and variables (standard library parser) | Module imports, using the module path in `go.mod` |
| TypeScript / JavaScript | `.ts` `.tsx` `.mts` `.cts` `.js` `.jsx` `.mjs` `.cjs` | Functions, arrow-function constants, classes, methods, interfaces, types, enums, exports (ES modules and CommonJS) | Relative imports (with `index` files and extension inference) and the `@/` alias for `src/` |
| Python | `.py` | Classes, functions, methods, module-level constants | Absolute (dotted) and relative imports |
| Rust | `.rs` | Structs, enums, traits, functions, constants, `pub` exports | `crate::`, `self::`, `super::`, and `mod` declarations |

All other files are ignored. Files are also skipped if they are larger than 1 MiB, binary, or minified. Hidden directories, `node_modules`, `vendor`, and `__pycache__` are always skipped. Inside a Git repository the file list comes from `git ls-files`, so `.gitignore` applies exactly. Outside Git, the server also skips `dist`, `build`, `target`, `coverage`, `venv`, `env`, and `out`. A file with a syntax error stays searchable by content.

## Performance

Measured on an 8-core Linux machine against 2,518 Go files (42 MB of source):

| Operation | Time |
|-----------|------|
| First scan, with nothing persisted | about 2.2 s |
| Rescan with no changes | 16 ms |
| `search_codebase` | about 150 ms |
| `get_task_context` (4,000-token budget) | about 0.5 s |
| Peak memory | about 300 MB |

Typical application repositories are much smaller, and queries there take a few milliseconds. The index keeps up to 50,000 files.

## Limitations

- Search is lexical: weighted words, identifiers, and concept keywords, not embeddings. It finds code by the words it uses, so a query should use the project's vocabulary.
- Go uses the standard library parser. JavaScript, TypeScript, Python, and Rust use line-based pattern matching, which covers common code but can miss unusual formatting.
- Only the five languages above are indexed.
- Token counts are estimates (about 4 characters per token); real tokenizers differ by model.
- Git submodules are not indexed. Git tools need `git` on `PATH`.
- Analysis tools (`analyze_code`, `detect_patterns`) use heuristics. Treat their findings as hints to review, not verdicts.

## Troubleshooting

| Symptom | Fix |
|---------|-----|
| The client shows the server as failed or disconnected | Use the binary's absolute path. Run it in a terminal with `--project /path/to/project --verbose` to see startup errors, then press Ctrl+C. |
| Results come from the wrong directory | Pass `--project` explicitly. Some clients do not start servers in your workspace. |
| "no supported source files" | The project has no Go, JavaScript, TypeScript, Python, or Rust files the server can index, or they are all git-ignored. |
| Log says "persistent index unavailable" | Another server process has the same project open. This one works normally but keeps its index in memory. |
| "Git tools are unavailable" | The project is not inside a Git repository, or `git` is not installed. |
| Log says "not watching some directories" | The OS limit on file watches was reached. Queries still rescan, so results stay correct. On Linux you can raise `fs.inotify.max_user_watches`. |
| Slow queries on a very large repository | Use `--watch --refresh-interval off`, so file events keep the index current and queries skip the rescan. |

To check the server by hand, send it an MCP `initialize` request:

```bash
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"cli","version":"1"}}}' \
  | ai-codebase-brain --project .
```

A JSON response that includes `"serverInfo":{"name":"AI Codebase Brain",...}` means the server works. Logs go to stderr; stdout is reserved for the protocol.

## Development

```bash
make build    # build ./ai-codebase-brain
make test     # go test ./...
make race     # tests with the race detector
make check    # vet + tests + race detector
```

The suite has 91 tests. They include a protocol test that drives the server over JSON-RPC, tests that run real `git` repositories (merges, renames, worktree diffs), and concurrency tests run under the race detector. CI runs on Linux, macOS, and Windows for every push and pull request.

To add a tool, append a `toolSpec` in `internal/mcp/tools.go` and implement its handler in `internal/mcp/handlers.go`. Handlers return `errorResult(...)` for user errors; panics are recovered automatically. `TestToolSurface` checks the tool count and that every tool has a description. See [ARCHITECTURE.md](ARCHITECTURE.md) for the design.

## Project layout

```
cmd/ai-codebase-brain/   entry point: flags, config, stdio server
internal/
  mcp/                   tool definitions, handlers, runtime wiring
  indexer/               scanning, freshness, ranking, import resolution
  contextpack/           token-budgeted context assembly (get_task_context)
  parser/                Go, JS/TS, Python, and Rust parsers
  graph/                 in-memory file and dependency graph
  storage/               BadgerDB persistence with in-memory fallback
  session/               session persistence
  project/               cross-project history shared between processes
  git/                   safe git command wrappers
  smartsearch/           concepts, summaries, issue detection
  token/                 token estimation and text compression
  watcher/               optional file-system watching
  config/, datadir/, logger/, errors/, monorepo/
```

## Documentation

- [SETUP.md](SETUP.md): client setup in detail, verification, troubleshooting
- [API.md](API.md): every tool's parameters and responses
- [ARCHITECTURE.md](ARCHITECTURE.md): design and data flow
- [BUILD.md](BUILD.md): building, cross-compiling, and Docker
- [DEMO.md](DEMO.md): example sessions

## License

[MIT](LICENSE)
