# AGENTS.md — `wx-todo-studio` Engineering Runbook

## 1. Architecture & Workflow Contract

`wx-todo-studio` is a production-grade macOS local read-only WeChat 4.x todo studio built with:
- **Core (`core/`)**: Go 1.24+ Core daemon (`core-daemon`) + standalone `key-helper` CLI — pure-Go AES-NI SQLCipher 4 read-only decryptor, SQLite WAL store, deterministic noise filter, LLM orchestrator, macOS Keychain secret adapter, UDS HTTP+SSE API, and built-in MCP Server.
- **MCP Server (`mcp-server/`)**: Standalone 11-tool Go MCP stdio server over the `0600` UDS (`todo_list`, `todo_add`, `todo_complete`, `todo_sync_now`, `wechat_status`, `core_health`, `todo_context`, `todo_digest`, `chat_search`, `chat_history`, `contact_query`).
- **Desktop Host (`app/`)**: Tauri 2 (thin Rust shell) + React 19/TypeScript (Vite SPA) Retro QQ 2007 desktop host with three synchronized windows (`Main`, `Floating`, `EdgePill`) and a Token + Slot theme architecture (v1 ships the complete `qq-2007` theme).
- **Ops (`ops/`)**: macOS `launchd` LaunchAgent and MCP client setup scripts.

Mandatory development workflow & role boundaries (end-to-end closed loop):
1. **Architect — Diagnosis, Acceptance Criteria & Proposal Drafting**:
   - Owns problem troubleshooting & root-cause diagnosis, drafting technical proposals & cross-module interface contracts, orchestration dispatch, final real-machine verification, and merge/release decisions. **Architect does NOT directly edit implementation code.**
   - **Pre-Dev Acceptance Criteria (AC) Freeze**: Every non-trivial proposal MUST start with 3–5 concrete, verifiable acceptance criteria ("given input/scenario X -> expected output/UI behavior Y, forbidden behavior Z") used uniformly by the plan reviewer, Claude Code tests, and final real-machine check.
2. **Second-Model Plan Review (Mandatory Gate — Default: Codex)**:
   - After a technical proposal/plan is drafted and **before** handing off to Claude Code for implementation, it **MUST** be independently reviewed read-only by a second model (**default: Codex**, e.g. `auto/gpt-6.3-astra`; if Codex is unavailable or blocked by provider policy, fall back to another distinct high-reasoning model and note the reason).
   - The second model audits business logic, edge cases, state/data consistency, security invariants, and potential better approaches.
   - **Architect MUST read and evaluate the second model's review report**, absorb valid findings or resolve disagreements into the frozen spec, and only dispatch implementation to Claude Code after confirming the revised plan has no unresolved blockers.
   - *(Only trivial 1–2 line typo/copy fixes with zero behavioral change may skip this gate.)*
3. **Claude Code** (single worker or multi-worker Swarm): Owns **all** code implementation, unit/integration tests, self-review, and fixing findings from independent code review, strictly following the post-review frozen spec.
4. **Independent Code Reviewer (Default: Grok; Fallback: Gemini Helium High)**: Independently audits every feature branch commit read-only against the frozen spec, security invariants, `docs/FEATURE_MAP.md`, and Section 4 frontend rules, runs verification suites read-only, and reports P0/P1/P2/P3 findings. When Grok quota approaches its limit or is unavailable, automatically fall back to **Gemini Helium (High)** read-only review.
5. **Fix, Cross-Module Integration & Pre-Push Privacy Gate**:
   - Confirmed P0–P2 findings are dispatched back to Claude Code to fix with regression tests.
   - **Post-Merge Integration Gate**: After merging parallel worker branches onto `main`, Architect MUST run the merged cross-module master gates (`make build-core && make build-mcp && make test-all && make verify-e2e && make test-ui-visual`) against real compiled binaries (never rely solely on isolated per-branch mocks).
   - **AI Extraction Eval Gate**: Whenever `core/internal/llm/` prompts or `core/internal/pipeline/` extraction/filtering logic changes, verify against anonymized regression fixtures covering both false-positive traps (e.g. group `@other`, pure error screenshots) and false-negative cases (e.g. screenshot blocker + main goal, pure-image 1-on-1 notices).
   - **Pre-Push Public-Repo Privacy Gate**: Before pushing `main` or any release tag, scan tracked files and unpushed commit history to ensure zero personal paths/usernames, real client/contact names, private emails, non-mock `wxid_` IDs, or secrets enter the public repository.
6. **Release Closeout, Safe Local Deployment & Knowledge Feedback**:
   - Update `docs/FEATURE_MAP.md` (and `README.md` if public capabilities/CLI changed) after multi-worker merges before tagging.
   - Back up local production `app.db` / `config.json` before replacing LaunchAgent & `/Applications/wx-todo-studio.app`; after restart, run a real-machine smoke check (`/v1/health` version, `0600` socket, `PRI`/CPU sanity, live `/context` latency).
   - Every production bug caught in real use MUST leave behind at least one automated regression test (and, where systemic, a durable rule in `AGENTS.md`).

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
2. **During independent code review (Grok, or Gemini Helium High fallback)**:
   - Audit both the new diff AND verify against `docs/FEATURE_MAP.md` that no existing feature invariant (read-only WeChat boundary, 0600 UDS, Keychain stdin, watermark safety, IME guard, secret redaction, UI overflow/clipping) was regressed.
3. **Final sign-off (Architect)**:
   - Re-verify confirmed findings, run cross-module contract checks, and confirm all `FEATURE_MAP.md` master gates pass before merging to `main`.

## 4. Frontend UI/UX & Copywriting Rules (MUST FOLLOW)

**前端开发领域**：
- 不要在页面上写业务规则约束，不要写对于用户体验而言没有用的废话文案。
- 页面只呈现能帮助用户完成当前任务、理解当前数据或决定下一步操作的信息；业务规则应通过控件限制（如 `maxLength`、禁用态、互斥切换）、字段级校验、提交前确认和失败反馈体现，不得以常驻说明文字堆在页面、面板、表单或弹窗中。
- 重复标题、重复按钮含义、实现细节、接口约束和对当前操作没有帮助的解释一律删除。
- Claude Code 开发前端页面/表单/弹窗与独立代码复核（Grok 或 Gemini Helium High）审查前端改动时，必须将本节作为必检项执行。
