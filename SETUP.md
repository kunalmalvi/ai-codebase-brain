# Setup Guide

This guide connects AI Codebase Brain to an AI client and checks that it works. If you have not installed the binary yet, see [Install](README.md#install) in the README.

## 1. Find the binary path

Clients start the server themselves, so they need its absolute path:

```bash
which ai-codebase-brain           # macOS / Linux
where ai-codebase-brain           # Windows
```

If you used `go install`, the binary is in `$(go env GOPATH)/bin`, usually `~/go/bin/ai-codebase-brain`.

Check it runs:

```bash
/path/to/ai-codebase-brain --version
```

## 2. Decide how the server finds your project

The server indexes one project per process. Choose one:

- `--project /path/to/project` in the client's `args` (most reliable)
- `PROJECT_PATH=/path/to/project` in the client's `env`
- nothing, in which case the server indexes its working directory. Editors that start servers in the workspace folder (VS Code, Cursor with project config, Claude Code) work this way; Claude Desktop does not.

For one config shared across projects, use the client's workspace variable when it has one (VS Code: `${workspaceFolder}`).

## 3. Add the server to your client

In each example, replace `/path/to/ai-codebase-brain` and `/path/to/project`.

### Claude Code

```bash
claude mcp add --transport stdio codebase-brain -- /path/to/ai-codebase-brain --project /path/to/project
```

- `--scope project` stores the entry in `.mcp.json` in the repository, for the whole team.
- `--scope user` makes it available in every project.
- Check with `claude mcp list`, or `/mcp` inside a session.

### Claude Desktop

Edit `claude_desktop_config.json`, then fully quit and restart Claude Desktop:

- macOS: `~/Library/Application Support/Claude/claude_desktop_config.json`
- Windows: `%APPDATA%\Claude\claude_desktop_config.json`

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

On Windows, escape backslashes in JSON: `"C:\\Users\\me\\go\\bin\\ai-codebase-brain.exe"`.

### Cursor

Project config `.cursor/mcp.json`, or global `~/.cursor/mcp.json`:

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

Enable the server in Cursor's MCP settings and check its status there.

### VS Code (GitHub Copilot agent mode)

Workspace config `.vscode/mcp.json`:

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

Run **MCP: List Servers** from the Command Palette to start it and view its output.

### Windsurf

`~/.codeium/windsurf/mcp_config.json` (Windows: `%USERPROFILE%\.codeium\windsurf\mcp_config.json`):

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

In `settings.json`:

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

Older Zed releases use `"command": { "path": "/path/to/ai-codebase-brain", "args": [...] }`.

### OpenAI Codex CLI

```bash
codex mcp add codebase-brain -- /path/to/ai-codebase-brain --project /path/to/project
```

Or in `~/.codex/config.toml`:

```toml
[mcp_servers.codebase-brain]
command = "/path/to/ai-codebase-brain"
args = ["--project", "/path/to/project"]
```

### JetBrains IDEs, Continue, Cline, and other clients

Any client that launches stdio MCP servers works. Configure:

- **command**: `/path/to/ai-codebase-brain`
- **args**: `["--project", "/path/to/project"]`
- optional **env**: `{"WATCH": "true"}` or any variable from [Configuration](README.md#configuration)

## 4. Optional settings

Add these to `args` (or the equivalent environment variables to `env`):

| Setting | When to use it |
|---------|----------------|
| `--watch` | Keep the index updated from file events between queries |
| `--refresh-interval off` with `--watch` | Very large repositories where a rescan before each query is too slow |
| `--verbose` | Debug logging (to stderr; most clients show it in the server log) |
| `--config /path/config.yaml` | Keep settings in a file |

## 5. Verify

Ask the assistant something only the server can answer:

- "Use get_token_stats to tell me how many files are indexed."
- "Use get_task_context to gather the code for <a real task in your project>."
- "Search the codebase for <a function name you know>."

To test without a client:

```bash
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"cli","version":"1"}}}' \
  | /path/to/ai-codebase-brain --project /path/to/project
```

You should see one JSON line containing `"serverInfo":{"name":"AI Codebase Brain"`. Startup logs appear on stderr.

## Troubleshooting

| Problem | What to check |
|---------|---------------|
| Server never connects | Use the absolute binary path. Run the command from your config in a terminal with `--verbose` to see the error. On macOS, a downloaded binary may need `xattr -d com.apple.quarantine /path/to/ai-codebase-brain`. |
| `cannot access PROJECT_PATH` | The project path does not exist or is not a directory. Use an absolute path. |
| Wrong files in results | The server is indexing a different directory. Set `--project` explicitly. |
| "no supported source files" | Only Go, JavaScript, TypeScript, Python, and Rust are indexed, and git-ignored files are excluded. |
| "persistent index unavailable" in the log | Another server process has this project open. Results are still correct; this process keeps its index in memory. |
| "Git tools are unavailable" | The project is not in a Git repository, or `git` is not on the `PATH` the client passes to the server. |
| "not watching some directories" | The OS file-watch limit was reached. Results stay correct because queries rescan. On Linux, raise `fs.inotify.max_user_watches`. |
| Stale results with `--refresh-interval off` | That setting relies on `--watch`. Turn watching on, or use a positive interval. |

To reset everything for a project, stop the server and delete `<project>/.ai-codebase-brain`. Sessions are stored there too, so back them up first if you need them.
