# API Reference

AI Codebase Brain exposes 31 MCP tools. This page lists every parameter, its default, and what the tool returns.

Conventions:

- **Paths** may be absolute or relative to the project root. A path that resolves outside the project (including through a symlink) is rejected.
- **Numbers** are clamped to the stated range. Passing `0` means "use the default".
- **Errors** are returned as normal tool results with `isError: true` and a plain-language message, for example `Invalid file path: path must stay within the project: ../x`. The server does not fail the JSON-RPC call for user errors, and a panic inside a handler becomes an error result.
- **Freshness**: every tool that reads the index first rescans changed files if the index is older than the refresh interval (default 2 seconds). You do not need to call `index_project` first.
- **Output size**: responses are capped at about 100,000 characters (diffs at 60,000) with a note saying what was cut.

## Contents

- [Code search and structure](#code-search-and-structure): `get_task_context`, `search_codebase`, `semantic_search`, `get_related_files`, `get_file_context`, `get_project_graph`, `index_project`
- [Analysis](#analysis): `analyze_code`, `get_code_summary`, `detect_patterns`
- [Git](#git): `get_git_info`, `get_commits`, `get_file_history`, `search_commits`, `get_contributors`, `get_diff`, `get_changed_files`
- [Sessions](#sessions): `create_session`, `add_message`, `get_conversation_history`, `get_session`, `list_sessions`
- [Cross-project history](#cross-project-history): `list_projects`, `search_projects`, `register_project`, `get_project_activity`
- [Tokens](#tokens): `estimate_tokens`, `optimize_context`, `get_token_stats`
- [Monorepos](#monorepos): `detect_monorepo`, `get_project_info`

---

## Code search and structure

### get_task_context

Finds the code most relevant to a task and returns it packed into a token budget. This is the recommended first call for a new task.

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `task` | string | one of `task` or `file_path` | | What you are trying to do |
| `file_path` | string | one of `task` or `file_path` | | Anchor file. It is included first, and the files it imports or that import it are boosted |
| `max_tokens` | number | no | 8000 | Budget for the returned code (500 to 100,000) |
| `max_files` | number | no | 12 | Maximum files to include (1 to 50) |

How files are packed, in ranked order:

1. **full**: the whole file, while it fits in the remaining budget.
2. **excerpt**: windows of about 25 lines around the matching lines, for files too large to include whole. One file's excerpts use at most 40% of the budget.
3. **outline**: the file's symbols with line numbers, when an excerpt does not fit.

Response (abridged):

````
# Context for: add a max session count

~2967 of 3000 tokens used: 1 full, 1 excerpts, 0 outlines; 14 more candidates omitted.

1. internal/session/session.go (full, ~1840 tokens) - matches max, session
2. internal/mcp/handlers.go (excerpt, ~1077 tokens) - matches max, session, count

Also relevant (not included): internal/indexer/indexer.go, ...

## internal/session/session.go

```go
package session
...
```
````

### search_codebase

Ranked search over file paths, symbol definitions, and file contents.

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `query` | string | yes | | Words, an identifier, or a glob |
| `scope` | string | no | whole project | Directory or file to search within |
| `limit` | number | no | 10 | Maximum files (1 to 100) |

Query forms:

- **Identifiers and words**: `handleSearch`, `session timeout`, `index_project`. Identifiers also match their parts (`handleIndexProject` matches "index" and "project").
- **Globs**: `*.test.ts`, `internal/**/*.go`. A query containing `*`, `?`, or `[` and no spaces is treated as a path pattern.

Each result shows the best matching definition (if any) and up to three matching lines in file order. Results scoring below 12% of the best result are dropped.

```
Found 3 results for "session persistence":

1. internal/session/session.go (struct Session, line 25)
   25: type Session struct {
   34: type SessionManager struct {
   44: func NewSessionManager(projectPath string) (*SessionManager, error) {
```

### semantic_search

Concept search. The query is matched against built-in concepts (database, API, authentication, testing, configuration, error handling, async, CRUD, validation, logging, cache, message queue). The matching concepts' keywords are added as lower-weight search terms.

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `query` | string | yes | | A concept or a natural-language description |
| `file_path` | string | no | whole project | Directory or file to search within (`scope` is accepted as an alias) |
| `limit` | number | no | 10 | Maximum files (1 to 50) |

```
Semantic search for "how is the cache evicted" (concepts: cache):

1. ristretto/cache.go (struct Cache, line 46)
   ...
```

### get_related_files

Files connected to a file through resolved local imports.

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `file_path` | string | yes | | File to start from |
| `depth` | number | no | 2 | Import hops to follow (1 to 8) |
| `direction` | string | no | `both` | `both`, `dependencies` (files it imports), or `dependents` (files that import it) |

```
Files related to internal/session/session.go (depth 2):

Depends on:
  - internal/datadir/datadir.go (distance 1)
  - internal/logger/logger.go (distance 1)

Used by:
  - internal/mcp/handlers.go (distance 1)
  - cmd/ai-codebase-brain/main.go (distance 2)
```

### get_file_context

Structure of one file.

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `file_path` | string | yes | | File to describe |
| `context_type` | string | no | `all` | `all`, `imports`, `exports`, or `dependencies` |

With `all`, the response contains language, line count, size and token estimate, imports, exports, local dependencies, files that use it, symbols with line numbers, and the three most recent commits that touched it (in a Git repository).

### get_project_graph

Overview of indexed files grouped by directory.

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `limit` | number | no | 100 | Maximum files to list (1 to 2000) |
| `scope` | string | no | whole project | Directory to restrict the overview to |

Each file line shows language, symbol count, local imports, and how many files use it:

```
- internal/session/session.go [Go] 18 symbols, imports 2 local, used by 2
```

### index_project

Forces a rescan and reports what changed. Normally unnecessary.

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `path` | string | no | project root | Directory inside the project to rescan. Files outside it are left as they are |

```
Indexed /home/me/my-app in 16ms

Files in index: 2518
Added: 0 | Updated: 0 | Removed: 0 | Unchanged: 2518
Skipped: 3 (binary, minified, or larger than 1024 KiB)
```

If the on-disk index is locked by another process, the response says the index lasts for this session only.

---

## Analysis

These tools read the file from disk, so they also work on files that are not indexed (for example, unsupported languages).

### analyze_code

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `file_path` | string | yes | | File to analyze (up to 5 MiB) |
| `include_patterns` | boolean | no | true | Include issue detection and refactoring hints |
| `include_summary` | boolean | no | true | Include the summary |

Returns the summary from `get_code_summary`, the findings from `detect_patterns`, and refactoring hints (long parameter lists, unreachable code after `return`, high branch density, explicit `null` checks in languages that have `null`).

### get_code_summary

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `file_path` | string | yes | | File to summarize |

Returns language, line count, complexity (simple, moderate, complex), likely purpose, detected concepts (strongest first), features, and up to 40 top-level symbols.

### detect_patterns

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `file_path` | string | yes | | File to analyze |
| `category` | string | no | `all` | `all`, `security`, `quality`, `style`, or `maintainability` |

Detects: hardcoded secrets, SQL built by string concatenation, TODO/FIXME markers, debug print statements, empty catch blocks, errors assigned but not checked nearby, files opened without a nearby `Close`, functions longer than 100 lines, lines longer than 200 characters, and magic numbers. Findings are heuristics.

```
=== security (1) ===
  [warning] line 8 HardcodedSecret: var apiKey = "sk-1234567890abcdefghijklmnop"
```

---

## Git

Git tools run `git` in the project directory and need it on `PATH`. Outside a repository they return an error explaining why. Every command has a 30-second timeout, and references or paths that start with `-` are rejected.

### get_git_info

No parameters. Returns the repository root, active branch, remotes, up to 50 branches, and uncommitted changes (`git status --short`).

### get_commits

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `limit` | number | no | 10 | Maximum commits (1 to 200) |

```
Recent 2 commits:

5d8fa31 | Kiro Agent | 2026-12-02 19:41
  ci: verify real build and refine semantic search
```

### get_file_history

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `file_path` | string | yes | | File path |
| `limit` | number | no | 10 | Maximum commits (1 to 200) |

Follows renames (`git log --follow`).

### search_commits

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `query` | string | yes | | Text to find in commit messages |
| `limit` | number | no | 10 | Maximum commits (1 to 200) |

Searches all branches, case-insensitively.

### get_contributors

No parameters. Returns commit counts per author name, highest first (up to 100 authors).

### get_diff

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `from` | string | no | parent of `to` | Base commit or ref |
| `to` | string | no | `HEAD` | Target commit or ref, or `WORKTREE` (also `working`) for uncommitted changes |
| `file_path` | string | no | | Limit the diff to one file or directory |

| Call | Shows |
|------|-------|
| `get_diff()` | The last commit |
| `get_diff(to: "WORKTREE")` | All uncommitted changes, staged and unstaged, against `HEAD` |
| `get_diff(from: "main", to: "WORKTREE")` | Everything that differs from `main`, including uncommitted work |
| `get_diff(from: "HEAD~5", to: "HEAD", file_path: "src/api")` | Recent changes under `src/api` |

Output is capped at 60,000 characters; the note suggests narrowing with `file_path` or a smaller range.

### get_changed_files

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `commit_hash` | string | yes | | Full or short hash, or a ref such as `HEAD~1` |

Lists each file as `added`, `modified`, `deleted`, `renamed`, `copied`, or `type_changed`. A merge commit is compared with its first parent, so it lists what the merge brought in.

---

## Sessions

Sessions are stored in `<project>/.ai-codebase-brain/sessions/`, one JSON file each, written atomically. A session exists on disk as soon as `create_session` returns, and each message is on disk before `add_message` returns.

### create_session

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `project_id` | string | no | project path | Label stored with the session |

```
Created session: 1796241234-6f1c2a9b0d3e4f5a6b7c8d9e
Project: /home/me/my-app
Created at: 2026-12-02T19:30:00Z
```

### add_message

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `session_id` | string | yes | | Session ID |
| `role` | string | yes | | `user` or `assistant` |
| `content` | string | yes | | Message text, up to 256 KiB |

### get_conversation_history

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `session_id` | string | yes | | Session ID |
| `limit` | number | no | all | Return only the most recent N messages |

### get_session

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `session_id` | string | yes | | Session ID |

Returns the project, message count, created and updated times, and the latest message (first 300 characters).

### list_sessions

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `limit` | number | no | 20 | Maximum sessions (1 to 500) |

Most recently updated first, each with a one-line preview of its last message.

---

## Cross-project history

History is shared by every server process on the machine. It is stored in `ai-codebase-brain/projects.json` under the user config directory (override with `HISTORY_DIR`). Writes take a cross-process lock and replace the file atomically. A project is recorded automatically when it is indexed or a session is created.

### list_projects

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `limit` | number | no | 10 | Maximum projects (1 to 100) |

Most recently active first, with path, language, last index time and file count, session count, and the last-work note.

### search_projects

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `query` | string | yes | | Text to find in names, paths, languages, or notes |

### register_project

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `path` | string | no | project root | Project directory |
| `language` | string | no | detected | Primary language |
| `last_work` | string | no | | Note about recent work (up to 500 characters) |

### get_project_activity

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `path` | string | no | project root | Project directory |

Returns language, session count, last session and index times, the last-work note, and up to 10 recent sessions.

---

## Tokens

Token counts are estimates at about 4 characters per token. Real tokenizers vary by model.

### estimate_tokens

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `text` | string | yes | | Text to measure |

```
Estimated tokens: 11 (characters: 41). Estimate uses ~4 characters per token.
```

### optimize_context

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `text` | string | yes | | Text to shrink |
| `max_tokens` | number | no | 32000 | Budget (1 to 200,000) |
| `level` | string | no | `medium` | `low` trims trailing spaces and collapses blank lines; `medium` also drops decorative comment lines (`// =====`); `high` also drops ordinary comment lines |

Shebangs and directives such as `//go:build` and `#[derive]` are always kept. If the result is still over budget it is cut, at a line boundary when one is near, and the response says it was truncated.

### get_token_stats

No parameters. Returns indexed file count, source size, total token estimate, files per language, the five largest files, the last full scan time, and whether the index is persisted on disk or held in memory.

---

## Monorepos

### detect_monorepo

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `path` | string | no | project root | Directory to inspect |

Finds directories containing `go.mod`, `package.json`, `Cargo.toml`, `pyproject.toml`, `Pipfile`, `lerna.json`, `nx.json`, `rush.json`, `pnpm-workspace.yaml`, or `workspace.toml`, and reports the workspace tool (pnpm, Lerna, Nx, Rush, Turborepo, npm/yarn workspaces, Go modules, Rust workspace, Python, or Bazel).

### get_project_info

| Parameter | Type | Required | Default | Description |
|-----------|------|----------|---------|-------------|
| `path` | string | yes | | Sub-project directory |

Returns name, type, language, path, and workspace directories (`packages/*`, `apps/*`, `src/*`, `modules/*`).
