# AGENTS.md — `wx-todo-studio` Engineering Runbook

## 1. Architecture & Workflow Contract

`wx-todo-studio` is a production-grade macOS local read-only WeChat 4.x todo studio built with:
- **Core (`core/`)**: Go 1.24+ Core daemon (`core-daemon`) + standalone `key-helper` CLI — pure-Go AES-NI SQLCipher 4 read-only decryptor, SQLite WAL store, deterministic noise filter, LLM orchestrator, macOS Keychain secret adapter, UDS HTTP+SSE API, and built-in MCP Server.
- **MCP Server (`mcp-server/`)**: Standalone 8-tool Go MCP stdio server over the `0600` UDS (`todo_list`, `todo_add`, `todo_complete`, `todo_sync_now`, `wechat_status`, `core_health`, `todo_context`, `todo_digest`).
- **Desktop Host (`app/`)**: Tauri 2 (thin Rust shell) + React 19/TypeScript (Vite SPA) Retro QQ 2007 desktop host with three synchronized windows (`Main`, `Floating`, `EdgePill`) and a Token + Slot theme architecture (v1 ships the complete `qq-2007` theme).
- **Ops (`ops/`)**: macOS `launchd` LaunchAgent and MCP client setup scripts.

Mandatory development workflow & role boundaries:
1. **Architect**: Owns problem troubleshooting & root-cause diagnosis, architecture/phase specs & interface contract freezing, orchestration dispatch, final real-machine verification, and merge/release decisions. **Architect does NOT directly edit implementation code.**
2. **Claude Code** (single worker or multi-worker Swarm): Owns **all** code implementation, unit/integration tests, self-review, and fixing findings from Grok review.
3. **Grok** (read-only independent reviewer): Independently audits every feature branch commit against the security invariants and `docs/FEATURE_MAP.md`, runs verification suites read-only, and reports P0/P1/P2/P3 findings.
4. **Fix & Final Sign-off Loop**: Confirmed findings are dispatched back to Claude Code to fix with regression tests; Architect runs final verification before merging to `main` and deploying.

## 2. Hard Security & Compliance Rules (MUST FOLLOW)

1. **Strictly Read-Only on WeChat**: NEVER add message-sending APIs, third-party protocol logins, DLL/dylib injection, or code patching against `WeChat.app`.
2. **Never Mutate Live WeChat Databases**: Always copy encrypted `.db` files into a private temporary snapshot directory before decrypting, open plaintext copies with `mode=ro`, and always clean up snapshot `.db` / `-wal` / `-shm` files on exit/finally.
3. **Never Leak or Commit Secrets**:
   - Store WeChat DB keys and LLM API keys in macOS Keychain (with strict masking on every log / HTTP response / CLI output).
   - Never print full keys or chat contents in logs or test outputs.
   - Never commit `.env`, `*.db`, `*_keys.json`, or personal paths/wxids.
4. **Privilege Separation**:
   - `core-daemon` and the Tauri GUI ALWAYS run unprivileged.
   - `key-helper` runs `scan-image-key` with zero-`sudo` offline `kvcomm` derivation first; only when explicitly falling back to read-only WeChat process memory scanning via `mach_vm_read_overwrite` does it require `sudo`.
5. **Local IPC Isolation**:
   - `core-daemon` listens ONLY on a `0600` Unix Domain Socket (`~/Library/Application Support/wx-todo-studio/core.sock`), NEVER on an unauthenticated TCP port.

## 3. Verification & Anti-Regression Gates (MUST FOLLOW)

`docs/FEATURE_MAP.md` is the authoritative living inventory of every verified feature, its security/functional invariants, and its automated regression tests.

1. **Before reporting any new feature or fix complete (Claude Code)**:
   - Consult `docs/FEATURE_MAP.md` and run all regression gates covering existing features (`make verify-e2e && make test-all`, plus `make test-ui-visual` whenever `app/` is touched).
   - Add automated tests for every new feature/bug fix AND update `docs/FEATURE_MAP.md` with its Feature ID, code anchors, invariants, and test command.
   - Zero leftover temporary snapshots, sockets, or processes after tests.
2. **During independent review (Grok)**:
   - Audit both the new diff AND verify against `docs/FEATURE_MAP.md` that no existing feature invariant (read-only WeChat boundary, 0600 UDS, Keychain stdin, watermark safety, IME guard, secret redaction, UI overflow/clipping) was regressed.
3. **Final sign-off (Architect)**:
   - Re-verify confirmed findings, run cross-module contract checks, and confirm all `FEATURE_MAP.md` master gates pass before merging to `main`.
