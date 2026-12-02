# Examples

These examples show what an assistant sees when it calls the tools. The output is real, captured from the server running against this repository (search, structure, context) and against a larger Go codebase (performance figures). Long outputs are abridged with `...`.

## Starting a task

> "I need to add a maximum number of sessions. Gather the relevant code."

The assistant calls `get_task_context` with `task: "add a max session count"` and `max_tokens: 3000`:

````
# Context for: add a max session count

~2967 of 3000 tokens used: 1 full, 1 excerpts, 0 outlines; 14 more candidates omitted.

1. internal/session/session.go (full, ~1840 tokens) - matches max, session
2. internal/mcp/handlers.go (excerpt, ~1077 tokens) - matches max, session, count

Also relevant (not included): internal/indexer/indexer.go, internal/project/index.go, ...

## internal/session/session.go

```go
package session
...
```

## internal/mcp/handlers.go

```go
// ... lines 416-440
...
```
````

The whole session manager fits, so it is included in full. The handler file is too large, so only the regions around the matching lines are included.

With an anchor file, the anchor comes first, followed by the files it imports and the files that import it:

```
get_task_context(file_path: "internal/session/session.go")
```

## Finding code

> "Where is session persistence handled?"

`search_codebase` with `query: "session persistence"`:

```
Found 3 results for "session persistence":

1. internal/session/session.go (struct Session, line 25)
   25: type Session struct {
   34: type SessionManager struct {
   44: func NewSessionManager(projectPath string) (*SessionManager, error) {

2. internal/mcp/handlers.go (function handleGetSession, line 448)
   428: func handleCreateSession(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
   448: func handleGetSession(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
   472: func handleListSessions(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
...
```

Globs find files by name:

```
search_codebase(query: "internal/**/*_test.go")
```

For a topic rather than a name, `semantic_search` adds related terms. On a 2,500-file Go codebase, `query: "how is the cache evicted"` returned:

```
Semantic search for "how is the cache evicted" (concepts: cache):

1. ristretto/cache.go (struct Cache, line 46)
2. badger/table/table.go (method blockCacheKey, line 639)
3. opencensus/trace/evictedqueue.go (struct evictedQueue, line 17)
...
```

## Following dependencies

> "What depends on the session package?"

`get_related_files` with `file_path: "internal/session/session.go"`:

```
Files related to internal/session/session.go (depth 2):

Depends on:
  - internal/datadir/datadir.go (distance 1)
  - internal/logger/logger.go (distance 1)

Used by:
  - internal/mcp/handlers.go (distance 1)
  - internal/mcp/runtime.go (distance 1)
  - cmd/ai-codebase-brain/main.go (distance 2)
```

## Edits are picked up automatically

The assistant creates `store/cache.go` containing `func WarmCache()`, then searches for it right away. The new file is found without calling `index_project`, because each query first rescans files whose size or modification time changed. After the file is deleted, the same search no longer returns it. (This behavior is covered by `TestQueriesSeeFileChangesWithoutReindexing`.)

## Reviewing changes

> "Show me what I've changed but not committed."

`get_diff` with `to: "WORKTREE"` returns the unified diff of staged and unstaged changes against `HEAD`. Add `file_path` to narrow it:

```
get_diff(to: "WORKTREE", file_path: "internal/session")
```

> "What did the last merge bring in?"

`get_changed_files` with `commit_hash: "HEAD"` compares a merge with its first parent:

```
Files changed in HEAD (24):

  added: .github/workflows/ci.yml
  modified: API.md
  ...
```

## Checking a file for problems

`detect_patterns` on `demo/sample.go` with `category: "security"`:

```
Pattern detection for demo/sample.go:

=== security (1) ===
  [warning] line 8 HardcodedSecret: var apiKey = "sk-1234567890abcdefghijklmnop"
```

The files in `demo/` contain deliberate problems for trying out `analyze_code` and `detect_patterns`.

## Keeping notes across sessions

```
create_session()
  -> Created session: 1796241234-6f1c2a9b0d3e4f5a6b7c8d9e

add_message(session_id: "1796241234-...", role: "user",
            content: "Halfway through the login refactor; tokens still use the old format.")

list_sessions()
  -> - 1796241234-... | 1 messages | updated 2026-12-02 19:30
       last user: Halfway through the login refactor; tokens still use the old format.
```

The session is on disk as soon as each call returns, so it survives restarts and crashes.

## Index status

`index_project` on the 2,500-file codebase, after the initial scan:

```
Indexed /home/me/big in 16ms

Files in index: 2518
Added: 0 | Updated: 0 | Removed: 0 | Unchanged: 2518
Skipped: 3 (binary, minified, or larger than 1024 KiB)
```

`get_token_stats` reports the size of the indexed code and whether the index is persisted:

```
Indexed files: 2518
Source size: 42230 KiB
Estimated tokens (all files): ~10805131
Languages: Go 2516, JavaScript 2
...
Persistence: on disk
```
