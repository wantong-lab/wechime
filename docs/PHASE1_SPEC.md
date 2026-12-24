# Phase 1 Specification — Go Core Daemon (`core/`)

> **Goal**: Deliver a production-grade, race-free, zero-CGo Go backend engine under `<repo-root>/core` that cleanly passes all unit/integration/benchmark tests and reads real macOS WeChat 4.x databases at native speed.

---

## 1. Scope & Non-Goals

### In Scope (Phase 1)
1. Go module `wx-todo-studio/core` (`go 1.24`, pure Go — prefer `modernc.org/sqlite` + `github.com/klauspost/compress/zstd` + `golang.org/x/crypto/pbkdf2` so `CGO_ENABLED=0` works cleanly on `darwin/arm64` & `darwin/amd64`).
2. **`internal/wechat`**:
   - Account auto-discovery in `~/Library/Containers/com.tencent.xinWeChat/Data/Documents/xwechat_files` (with custom root override for tests).
   - Pure-Go parallel SQLCipher 4 raw-key verifier & decryptor (`VerifyPage1`, `DecryptFile`, `DecryptAccount`) using `runtime.NumCPU()` worker pool.
   - Core DB filter (`contact/contact.db`, `session/session.db`, `message/message_<N>.db` only; skip `*_fts.db`, `media_*.db`, `biz_message_*.db`, `*.factory`).
   - Safe snapshot copy & guaranteed cleanup (`.db`, `-wal`, `-shm`) via `defer`.
   - Incremental decryption caching in SQLite `db_decrypt_state` (tracks both `.db` and `-wal` `size` + `mtime_ns` so uncheckpointed WAL activity is noticed, plus retry on transient mid-write page1 HMAC failure).
   - `Reader`: `ListSessions` (via `session/session.db` `SessionTable` + batch-loaded `contact.db`, with fallback to `Name2Id` across `message_<N>.db`) and `GetMessages` (zstd decompression, chatroom sender splitting, `start_time`/`end_time`/`after_seq` filtering).
3. **`internal/secrets`**:
   - Clean `Store` interface (`GetWeChatKeys`, `SaveWeChatKeys`, `GetLLMAPIKey`, `SaveLLMAPIKey`, `MaskKey`).
   - Default macOS implementation backed by macOS Keychain (`security find-generic-password` / `add-generic-password` with service `com.wxtodostudio.core`, or equivalent reliable macOS Keychain wrapper) + in-memory `MemoryStore` for tests + optional encrypted/0600 file fallback only if explicitly configured for headless CI.
   - `ImportLegacyKeysFile(path string)` to import & page1-verify keys from `~/.wechat-agent-bridge/macos_wechat_keys.json` without exposing raw keys in logs or HTTP responses.
4. **`internal/store`**:
   - SQLite WAL store (`app.db`) with embedded schema migrations (`embed.FS`), `PRAGMA journal_mode=WAL`, `PRAGMA busy_timeout=5000`, `PRAGMA foreign_keys=ON`.
   - Serialized writer / transaction helpers to prevent `SQLITE_BUSY` under concurrent sync + API writes.
   - Full CRUD & query methods for:
     - `tasks` (ULID IDs, status/priority/platform/search filtering, lead-time/deadline sorting, active `dedup_hash` uniqueness)
     - `session_watermarks` (per-account, per-talker independent watermarks)
     - `db_decrypt_state`
     - `sync_runs`
5. **`internal/pipeline` + `internal/llm`**:
   - **Deterministic noise filter**: drop non-text/empty/system noise, single-word acknowledgements (`收到`, `好的`, `嗯`, `ok`, `谢谢`, `👍`, `[动画表情]`, etc.), and official/service accounts (`gh_*`, `weixin`, `filehelper` configurable).
   - **Deadline & lead-time parser**: parse Chinese/ISO date expressions (`今天`, `明天`, `本周五 18:00`, `MM-DD`, `YYYY-MM-DD`, etc.) and compute `lead_days` (7 days for 竞赛/项目/报告/论文/答辩, 3 days for 考试/评审/报名/截止/会议, else 0) plus urgency bucket (`expired`, `advance_pin`, `normal`).
   - **LLM Provider (`internal/llm`)**: unified HTTP client supporting `ollama` (`/api/chat`, configurable `keep_alive`), `deepseek`, and `openai_compatible` (`/v1/chat/completions`), automatic `<think>...</think>` stripping, strict JSON array extraction with defensive repair, bounded concurrency (default 4 for cloud APIs, 1 for local Ollama), timeout & retry with backoff, and `TestConnection(ctx)`.
   - **Sync Orchestrator (`internal/pipeline`)**:
     - Incremental & `rescan` (e.g. lookback 3h) modes;
     - Single-flight lock (reject or coalesce overlapping syncs);
     - **Critical correctness rule**: Only advance a session's watermark (`session_watermarks`) when that session's LLM extraction succeeded (or had zero actionable messages after filtering). If LLM fails for a session, DO NOT advance its watermark so next cycle retries cleanly.
     - Normalized deduplication (`dedup_hash` + fuzzy title similarity within same chat/deadline window).
6. **`internal/api` + `cmd/core-daemon`**:
   - HTTP/1.1 server bound ONLY to Unix Domain Socket `$WX_TODO_HOME/core.sock` with `chmod 0600`.
   - Stale socket detection on startup: dial existing socket first (if alive → single-instance error and exit; if connection refused → remove stale socket and bind).
   - Graceful shutdown on `SIGINT`/`SIGTERM` (cancel in-flight sync, close SSE clients, unlink socket, close DB).
   - REST endpoints:
     - `GET /v1/health`
     - `GET /v1/tasks`, `POST /v1/tasks`, `PATCH /v1/tasks/{id}`, `DELETE /v1/tasks/{id}`, `POST /v1/tasks/clear-done`
     - `POST /v1/sync` (returns `run_id`, supports `mode: "incremental" | "rescan"`, `lookback_hours`), `GET /v1/sync/runs`
     - `GET /v1/wechat/status`, `POST /v1/wechat/decrypt`, `POST /v1/wechat/keys/import-legacy`, `POST /v1/wechat/keys`
     - `GET /v1/config`, `PUT /v1/config`, `POST /v1/llm/test`
     - `GET /v1/events` (SSE stream emitting `hello`, `task.changed`, `sync.progress`, `sync.completed`, `config.changed`, and 25s heartbeat `: ping`)
   - Background scheduler goroutine inside `core-daemon` respecting `interval_minutes` and `quiet_hours_start`..`quiet_hours_end`.
7. **`cmd/key-helper`**:
   - Standalone macOS CLI tool (only runs when explicitly invoked by user) supporting:
     - `key-helper status`
     - `key-helper import-legacy` (imports `~/.wechat-agent-bridge/macos_wechat_keys.json` into Keychain after verifying against live DB page 1)
     - `key-helper import --key <hex> [--wxid <id>]`
     - `key-helper scan` (root-only `mach_vm_read_overwrite` read-only WCDB XOR-masked memory scan for macOS WeChat 4.x; cleanly reports error if non-root or SIP enabled).

### Out of Scope (Deferred to Phase 2 / Phase 3)
- Tauri 2 / Rust / React frontend (`app/`) — Phase 2.
- Built-in MCP Server & `launchd` plist packaging — Phase 3.

---

## 2. Non-Negotiable Quality & Security Requirements

1. **Zero Secret Leaks**:
   - `GET /v1/config` MUST return `"api_key_set": true/false` and `"api_key_masked": "sk-****1234"`, NEVER raw API keys.
   - `GET /v1/wechat/status` MUST return key counts and masked edge previews only, NEVER raw hex keys.
2. **Data Race Clean**:
   - `go test -race -count=1 ./...` must pass with 0 race warnings.
3. **Real-World Decryption Benchmark & Verification**:
   - Provide an opt-in benchmark/integration test (guarded by env var `WX_REAL_DB_TEST=1` so CI/default `go test` never touches personal WeChat data) that verifies:
     - Decrypting the real `message_4.db` (~286MB) succeeds with 0 bad pages and records wall-clock time;
     - `ListSessions` and `GetMessages` return valid recent sessions and non-empty messages including zstd-compressed records.
4. **Synthetic End-to-End Tests (Always Run in `go test`)**:
   - Generate a synthetic encrypted SQLCipher 4 SQLite database in `t.TempDir()` (encrypting real SQLite pages with AES-256-CBC + PBKDF2-HMAC-SHA512 2-round MAC, including a zstd-compressed `compress_content` row), verify `VerifyPage1` / `DecryptFile` / `Reader` end-to-end without touching real user data!
   - Full UDS HTTP + SSE test: start server on temp socket, verify `0600` file mode, CRUD tasks, assert SSE event delivery, run sync against mocked LLM HTTP server (`httptest.Server`), verify watermark advancement on success and watermark preservation on LLM failure.

---

## 3. Claude Code Execution & Self-Review Checklist

Before handing Phase 1 back to Architect for final verification, Claude Code MUST:
1. Implement all packages cleanly following idiomatic Go structure and error handling.
2. Run `cd core && go vet ./... && go test -race -count=1 ./...` and ensure 100% pass.
3. Run the opt-in real-DB benchmark (`WX_REAL_DB_TEST=1`) once against the local WeChat data (read-only, without printing any private message contents or raw keys) and record decryption timing & session count.
4. Perform an explicit **independent self-review** checking:
   - Any potential race conditions, leaked goroutines, unclosed SQLite connections/rows, or uncleaned snapshot files;
   - Any possibility of secret leakage in logs, errors, or API JSON;
   - Edge cases in SQLCipher decryption, zstd decompression, watermark rollback on failure, and stale UDS recovery;
   - Fix every finding and add regression tests.
5. Make clean, logical git commits on `main` inside `<repo-root>` (never commit secrets or `.db` files) and report exact commands, test results, benchmark numbers, and self-review findings.
