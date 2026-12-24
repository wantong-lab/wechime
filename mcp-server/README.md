# `wx-todo-mcp` — Standalone MCP Server

Zero-CGo, stdlib-only Go MCP (Model Context Protocol) server that exposes
`wx-todo-studio`'s local todo tools over **stdio JSON-RPC 2.0** (newline-delimited).
It talks to `core-daemon` exclusively through the `0600` Unix domain socket
(`$WX_TODO_HOME/core.sock`) — never TCP, never WeChat databases, and never raw
secrets.

## Build & Test

```sh
cd mcp-server
go vet ./... && go test -race -count=1 ./...
# or from repo root:
make build-mcp      # -> mcp-server/bin/wx-todo-mcp
```

## Run

```sh
WX_TODO_HOME="$HOME/Library/Application Support/wx-todo-studio" \
  mcp-server/bin/wx-todo-mcp
```

Flags: `--socket PATH` (explicit socket override), `--version`, `--help`.

Socket resolution precedence:

1. `--socket` flag
2. `$WX_TODO_SOCKET`
3. `$WX_TODO_HOME/core.sock`
4. `~/Library/Application Support/wx-todo-studio/core.sock`

Before every request the client verifies the socket path is a Unix domain
socket owned by the current user with no group/other permission bits; insecure
sockets are refused without dialing.

## Protocol Support

- Lifecycle: `initialize`, `notifications/initialized`, `ping`
- Discovery: `tools/list`
- Execution: `tools/call` (returns `content`, `structuredContent`, and
  `isError: true` for backend/tool execution failures)
- Protocol errors: JSON-RPC `-32700` (parse), `-32600` (invalid request),
  `-32601` (method not found), `-32602` (invalid params / unknown tool)
- Protocol versions: `2025-06-18` (default), `2025-03-26`, `2024-11-05`
- Stdout carries only JSON-RPC responses; diagnostics go to stderr.
- When `core-daemon` is offline, initialize/ping still succeed and every tool
  call returns a fast, clear `isError` result (no hangs, no crash).

## Tools

| Tool | Core API | Purpose |
| :--- | :--- | :--- |
| `todo_list` | `GET /v1/tasks?status&priority&platform&source_type&q&sort&limit&offset` | List/filter local tasks (`status`: `todo`/`done`/`all`; `source_type`: `wechat`/`manual`; optional `sort`, `limit` 1–1000, `offset` >= 0; read-only). |
| `todo_add` | `POST /v1/tasks` | Create a manual task (`title` required, <=120 chars and <=500 UTF-8 bytes; optional `detail`, `priority`, `deadline_raw`). |
| `todo_complete` | `PATCH /v1/tasks/{id}` | Set task status: `done` (complete, default) or `todo` (reopen). |
| `todo_sync_now` | `POST /v1/sync` | Trigger `incremental` or `rescan` sync with optional `lookback_hours` (0–720). |
| `wechat_status` | `GET /v1/wechat/status` | Masked WeChat DB readiness, key counts/previews, last sync. |
| `core_health` | `GET /v1/health` | UDS connectivity and daemon version. |
| `todo_context` | `GET /v1/tasks/{id}/context?before&after` | Read-only surrounding WeChat messages for a WeChat-derived task (`before`/`after` 0–20, defaults 5/3); secrets scrubbed. |
| `todo_digest` | `GET /v1/tasks/digest` | Categorized Markdown digest of overdue/today/upcoming/later/done-today tasks; secrets scrubbed. |

## Secret Handling

- Every successful tool payload (including `todo_context` message content)
  is deep-sanitized again inside the MCP server: raw key/secret/token/password
  fields become `[REDACTED]`, long hex runs / `sk-` keys / Bearer tokens are
  scrubbed, while `*_masked` previews, counts, and `*_set` flags are preserved.
- Error messages from `core-daemon` and tool failures are scrubbed of long hex
  keys and `sk-...` API tokens before being returned to the client.
- No request contents or secrets are logged.
