# `wx-todo-studio` Operations & Packaging (`ops/`, `scripts/`)

## 1. macOS `launchd` LaunchAgent (`ops/launchd/`)

`com.wxtodostudio.core` runs `core-daemon` as a **per-user** LaunchAgent
(never root) with `RunAtLoad`, `KeepAlive`, `ProcessType=Standard` (normal
scheduling and I/O priority for low-latency local desktop RPC; no
`LowPriorityIO`), and logs under
`~/Library/Application Support/wx-todo-studio/logs/`.

```sh
# Build first (from repo root)
make build-core

# Preview without writing anything or calling launchctl
ops/launchd/install_agent.sh --dry-run

# Install / update (idempotent; boots out old job first)
ops/launchd/install_agent.sh

# Inspect
ops/launchd/status_agent.sh

# Unload + remove plist (user data is always preserved; idempotent)
ops/launchd/uninstall_agent.sh
```

Common flags: `--binary PATH` (default `<repo>/core/bin/core-daemon`),
`--home PATH` (default `$WX_TODO_HOME` or
`~/Library/Application Support/wx-todo-studio`), `--plist-dir DIR`
(default `~/Library/LaunchAgents`), `--log-dir DIR` (default `<home>/logs`),
`--dry-run`, `--help`.

Details:

- `com.wxtodostudio.core.plist.tmpl` uses `{{LABEL}}`, `{{BINARY_PATH}}`,
  `{{HOME}}`, `{{WX_TODO_HOME}}`, `{{LOG_DIR}}` placeholders.
- Paths are XML-escaped (`&`, `<`, `>`, `"`, `'`) and substituted literally,
  so spaces and shell metacharacters in paths are safe.
- Real install renders to a temp file, validates with `plutil -lint`, writes
  atomically (`0644`), then runs `launchctl bootout` (if loaded) /
  `launchctl bootstrap gui/$(id -u)` / `launchctl enable`.
- Scripts are POSIX `sh` (also valid in bash/zsh), refuse to run the real
  install/uninstall as root, and never touch live `launchctl` under
  `--dry-run`.

## 2. MCP Client Registration (`ops/mcp/setup_mcp_clients.py`)

Safely and idempotently registers `wx-todo-studio` with:

| Client | Config file | Format |
| :--- | :--- | :--- |
| Claude Code | `~/.claude.json` | JSON `mcpServers.<name>` (`type: "stdio"`) |
| Codex | `~/.codex/config.toml` | TOML `[mcp_servers.<name>]` (+ `.env` table) |
| Antigravity | `~/.gemini/config/mcp_config.json` | JSON `mcpServers.<name>` |

```sh
make build-mcp
python3 ops/mcp/setup_mcp_clients.py --dry-run   # preview diffs, no writes
python3 ops/mcp/setup_mcp_clients.py             # register all three
python3 ops/mcp/setup_mcp_clients.py --clients claude,codex
python3 ops/mcp/setup_mcp_clients.py --remove    # remove only our entries
```

Options: `--dry-run`, `--remove`, `--clients LIST`, `--user-home DIR`,
`--command PATH`, `--server-name NAME`, `--env KEY=VALUE` (repeatable),
`--help`.

Safety properties:

- Backs up any existing config to `<file>.bak-<UTC timestamp>` (preserving
  permissions) before writing; writes atomically (`0600` for new files).
- Preserves unrelated keys, TOML sections, and comments.
- No-op when already up to date (no rewrite, no extra backup).
- Malformed JSON/TOML or conflicting inline/dotted `mcp_servers` definitions
  are reported as errors for that client without clobbering the file.
- `--dry-run` never creates directories, backups, or files.

## 3. Build, Test & E2E Scripts

- `scripts/test_ops.sh` — hermetic tests for all launchd scripts (dry-run +
  fake `launchctl`) and the MCP registration helper (temp user homes, backups,
  idempotency, removal, malformed inputs). Never modifies real user config.
- `scripts/e2e_verify.sh` — hermetic end-to-end smoke test using a temp
  `WX_TODO_HOME`: starts `core-daemon`, asserts the socket is `0600`, calls
  `/v1/health`, drives `wx-todo-mcp` over stdio JSON-RPC (initialize,
  `tools/list`, `todo_add`, `todo_list`, `todo_complete`, `core_health`,
  `wechat_status`, `todo_sync_now`), verifies SSE `hello`/`task.changed`,
  sends `SIGTERM`, and asserts graceful exit with zero leftover `.sock` or
  snapshot files. Run with `make verify-e2e` (or
  `WX_TODO_CORE_BIN=/path/to/core-daemon WX_TODO_MCP_BIN=/path/to/wx-todo-mcp bash scripts/e2e_verify.sh`).
