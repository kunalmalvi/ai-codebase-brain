# Architecture

This document explains how AI Codebase Brain is built, for contributors and for anyone who wants to know why it behaves the way it does.

## Overview

The server is a single Go process that speaks the [Model Context Protocol](https://modelcontextprotocol.io) over stdin/stdout using [mcp-go](https://github.com/mark3labs/mcp-go). It indexes one project per process. Logs go to stderr because stdout carries the protocol.

```
cmd/ai-codebase-brain        flags -> config -> runtime -> stdio server
        |
internal/mcp                 tool specs, handlers, runtime singletons
   |         |         |          |           |            |
indexer  contextpack  session   project      git     smartsearch, token, monorepo
   |
parser -> graph -> storage (BadgerDB, or memory)
   |
watcher (optional)
```

## Startup

`cmd/ai-codebase-brain/main.go`:

1. Parses flags, then resolves configuration: defaults, then the YAML file (`--config` or `CONFIG_PATH`), then environment variables, then flags. Invalid values stop startup with an error.
2. `mcp.RegisterTools` calls `mcp.Initialize`, which builds the runtime: the indexer, session manager, cross-project history, and Git analyzer. A missing Git repository disables only the Git tools; an unavailable history directory disables only the history tools.
3. If `--watch` is set, starts the file watcher. If watching fails (for example, the OS watch limit), the server logs a warning and continues.
4. `mcp.WarmUp` starts the first scan in the background, so the first query is usually fast.
5. `server.ServeStdio` handles requests until stdin closes or the process receives SIGINT/SIGTERM. Deferred cleanup then saves the index and releases the database lock.

`main` calls `os.Exit` only after `run` returns, so deferred cleanup always runs.

## Indexer (`internal/indexer`)

The indexer owns an in-memory `graph.Graph` and keeps it consistent with the files on disk.

### Discovery (`discover.go`)

- In a Git work tree: `git ls-files -z --cached --others --exclude-standard`, so `.gitignore`, `.git/info/exclude`, and global excludes apply exactly.
- Otherwise: a directory walk that skips hidden directories and common build or dependency directories.
- Hidden directories, `node_modules`, `vendor`, and `__pycache__` are always skipped. Only supported extensions are kept, and the list is capped at 50,000 files.
- File-watcher updates go through `git check-ignore`, so a watched change in an ignored directory is not indexed.

### Incremental scans (`indexer.go`)

`scanLocked` builds the next graph from the previous one. For each file:

1. **Stat fast path.** If size and modification time match the previous scan, and the file was not modified within the last 2 seconds, the previous entry is reused without reading the file. The 2-second window guards against coarse timestamps hiding a second write.
2. **Read and verify.** Otherwise the file is read, and stat is repeated to make sure it did not change during the read (retrying twice). Binary and minified files, and files over 1 MiB, are skipped.
3. **Hash reuse.** If the SHA-256 of the content matches the previous entry, the parsed structure is reused and only the metadata is updated.
4. **Parse.** Otherwise the file is parsed. A parse error keeps the file in the index with its content but no structure, so a file being edited stays searchable.

Files in the scanned directory that were not seen are removed; files outside it are kept. After the scan, imports are resolved for the whole file set and the new graph replaces the old one under a write lock. Readers never see a half-built graph.

### Freshness

`EnsureFresh(maxAge)` rescans only when the last full scan is older than `maxAge` (the refresh interval, default 2 seconds). Every handler that reads the index calls it first. Concurrent callers share one scan through `indexMu`, and the check is repeated after taking the lock.

### Persistence

Changes mark the index dirty. A background loop saves dirty state every 10 seconds; `Index` (the `index_project` tool) and `Close` save immediately. Saving is skipped when nothing changed.

### Import resolution (`resolver.go`)

| Language | Resolution |
|----------|-----------|
| Go | Imports under the module path from `go.mod` map to the non-test `.go` files in that directory |
| JS/TS | Relative imports try the exact path, then known extensions, then `index.*`; `@/` maps to `src/` |
| Python | Relative imports climb directories by dot count; dotted imports map to `a/b.py` or `a/b/` |
| Rust | `crate::`, `self::`, `super::`, and `mod` declarations map to `.rs` files and `mod.rs` |

Unresolvable imports (external packages) stay in the file's import list but create no edge.

### Ranking (`search.go`)

`Search(SearchOptions)` scores every file in scope:

1. **Terms.** The query is split into words, with stop words removed. Plain words are lightly stemmed, and identifiers add their camelCase or snake_case parts at half weight. Callers can add extra terms, such as concept keywords from `semantic_search`, at lower weight.
2. **Per-term evidence.** Each term is scored in the file path (file-name matches score highest), in symbol names (exact, then word-part prefix, then word part, then substring), and in the content (BM25 term frequency with length normalization). Symbol scores are damped in files with thousands of symbols, such as generated bindings.
3. **Weighting.** Each term is weighted by BM25 inverse document frequency, so rare terms count more.
4. **Coverage and phrases.** The score is scaled by the fraction of query weight matched. A bonus applies when the query phrase appears in the content or when adjacent query words appear together in an identifier or file name.
5. **Adjustments.** Test files score 0.8x unless the query mentions tests. Files with a generated-code marker score 0.15x.
6. **Output.** Results are sorted, and those below 12% of the best score are dropped. Each result gets its best matching definition and up to three matching lines.

Scoring runs in parallel across CPUs. Globs (`*.go`, `src/**/x.ts`) bypass scoring and match paths.

## Context packing (`internal/contextpack`)

`Build` asks the indexer for up to three times `max_files` candidates. If an anchor file is given, the anchor gets the top score, and its direct imports and importers are boosted. Candidates are then packed into the budget in order:

- the whole file if it fits;
- otherwise excerpts: windows of about 25 lines around the file's best matching lines, merged when they overlap, using at most 40% of the total budget;
- otherwise an outline of symbols and line numbers.

`Render` produces Markdown: a summary, a ranked list with reasons, and one fenced code block per file.

## Graph and storage

`internal/graph` stores one node per file (path, language, imports, exports, symbols, content, hash, size, mtime) and the resolved dependency edges. All accessors take a read lock and return copies.

`internal/storage` persists the graph in BadgerDB under `<project>/.ai-codebase-brain/index`, with small memtables and caches to keep memory low. Each save writes every file as a compressed value under a new generation prefix, then switches a manifest key to that generation in one transaction, then deletes old generations. A crash mid-save leaves the previous generation readable. `storage.Open` returns in-memory storage, plus the error, when Badger cannot be opened; the usual cause is another process holding the lock.

## Sessions and history

`internal/session` keeps sessions in memory and writes each change to `<project>/.ai-codebase-brain/sessions/<id>.json` through a temporary file, `fsync`, and rename. IDs are a timestamp plus 96 random bits. Files whose names do not match their IDs, and files that fail to decode, are skipped at load time.

`internal/project` stores cross-project history in `projects.json` in the user config directory. Each update takes a lock file (created with `O_EXCL`; locks older than 15 seconds are treated as abandoned), re-reads the file, applies the change, and replaces the file atomically. Several server processes can therefore update it without losing writes.

## Git (`internal/git`)

All Git access goes through `runGitCommand`: a 30-second timeout, stdin from the null device, and stderr captured for error messages. References are validated (no leading `-`, whitespace, or shell metacharacters) and resolved with `git rev-parse --verify <ref>^{commit}` before use. Paths are passed after `--`. Log output uses ASCII unit and record separators instead of a printable delimiter, so commit subjects containing `|` parse correctly.

## MCP layer (`internal/mcp`)

- `tools.go` declares the 31 tools as data: name, description, parameters, and handler. `RegisterTools` wraps every handler with `safe`, which turns a panic into an error result. `Instructions` is sent to clients at initialization.
- `handlers.go` validates arguments, confines paths to the project with `resolveProjectPath` (which also follows symlinks), calls the domain packages, and formats text responses capped at about 100,000 characters.
- `runtime.go` holds the process-wide runtime behind a read-write lock and provides `freshIndexer()`.

## Concurrency

- Scans, incremental updates, and saves are serialized by `indexMu`. Searches only take the graph's read lock, so they run while a scan builds the next graph.
- The session manager and the graph guard their maps with read-write locks and return copies.
- The race detector runs on the whole test suite in CI.

## Testing

| Package | What the tests cover |
|---------|----------------------|
| `indexer` | Ranking, globs, scopes, incremental rescans, deletions, `.gitignore`, binary and large files, persistence across restart, lock fallback, concurrent searches during updates |
| `contextpack` | Budget limits, anchors, excerpts for large files |
| `mcp` | Every tool group through its handler, path confinement, panic recovery, output caps, and a JSON-RPC test over pipes |
| `git` | Real repositories: pipes in messages, short hashes, merges, worktree and path-limited diffs, option-injection rejection |
| `session`, `project` | Restart persistence, validation, concurrency, corrupt files, cross-process updates, stale locks |
| `watcher` | Real file events for new directories and deletions |
| `parser`, `smartsearch`, `token`, `config`, `storage`, `cmd` | Language parsing, issue detection, budgets, config precedence, generations, CLI flags |

## Adding a tool

1. Add a `toolSpec` to `toolSpecs()` in `internal/mcp/tools.go`, with a description that tells an assistant when to use it.
2. Implement the handler in `internal/mcp/handlers.go`. Use `freshIndexer()` if it reads the index, `resolveProjectPath` for paths, `errorResult` for user errors, and `textResult` for output.
3. Update the expected count in `TestToolSurface` and in the CI smoke test, and document the tool in `API.md` and the README.
