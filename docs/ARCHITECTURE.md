# wx-todo-studio — Formal Architecture & ADR

## 1. Architectural Decision Summary

| Layer | Technology | Rationale |
| :--- | :--- | :--- |
| Desktop Host | **Tauri 2** (Rust thin shell, macOS `WKWebView`) | Mature multi-window support (Main + always-on-top frameless Floating Widget + transparent Edge Pill), native MenuBar Tray, low memory footprint (~40–80MB), Ed25519 signed updater, single `.app` distribution. |
| Frontend UI | **React 19 + TypeScript + Vite SPA + Zustand** | Full CSS expressiveness (multi-stop gradients, inset/drop shadows, SVG sprites) for authentic retro QQ 2007 styling; zero Next.js server runtime overhead; clean 3-layer Token + Skin + Chrome-Slot theme architecture. |
| Core Engine | **Go 1.24+ Daemon (`core-daemon`)** | Native AES-NI / ARMv8 Crypto hardware-accelerated SQLCipher 4 decryption (pure Go, zero CGo), concurrent LLM orchestration, single-writer SQLite WAL store, `launchd` background persistence, and native MCP Server. |
| Local IPC | **HTTP/1.1 + SSE over Unix Domain Socket (`chmod 0600`)** | Eliminates localhost TCP scanning, browser CSRF, and DNS rebinding at the OS permission boundary. |
| Secret Storage | **macOS Keychain** (`Security.framework` / `security` CLI fallback behind clean `SecretStore` interface) | Keeps DB keys and LLM API keys out of plaintext JSON files; supports one-time read-only migration from legacy `~/.wechat-agent-bridge/macos_wechat_keys.json`. |

## 2. System Topology

```text
Tauri 2 App (WKWebView x3: #/main, #/float, #/pill + Tray + Global Hotkey)
   │  Tauri invoke() + global event fan-out
   ▼
Rust Thin Proxy (src-tauri)
   │  HTTP/1.1 + SSE over Unix Domain Socket (0600)
   │  ~/Library/Application Support/wx-todo-studio/core.sock
   ▼
Go Core Daemon (core-daemon)
   ├── api/       REST + SSE Hub (task.changed, sync.progress, sync.completed, config.changed)
   ├── wechat/    WeChat 4.x discovery, snapshot copy, pure-Go SQLCipher 4 decryptor, zstd, Session/Msg reader
   ├── pipeline/  Deterministic noise filter, per-session watermarks, deadline lead-time rules, dedup, LLM orchestration
   ├── llm/       Unified provider client (Ollama / DeepSeek / OpenAI-compatible, concurrent worker pool)
   ├── store/     SQLite WAL store (single-writer serialized queue + concurrent readers + embedded SQL migrations)
   ├── secrets/   Keychain-backed SecretStore + legacy key importer
   └── mcp/       Built-in MCP Server (Phase 3)
```

## 3. Verified macOS WeChat 4.x Read-Only Protocol Specification

The following parameters have been empirically verified against macOS WeChat 4.1.13 on Apple Silicon (`darwin/arm64`):

### 3.1 File Discovery
- Container path: `~/Library/Containers/com.tencent.xinWeChat/Data/Documents/xwechat_files/<wxid>_<4hex>/db_storage`
- Strip trailing `_[0-9a-fA-F]{4}` from folder name to derive `<wxid>`.
- **Core databases only** (skip `*_fts.db`, `media_*.db`, `biz_message_*.db`, `message_resource.db`, and any `*.factory` directories):
  - `contact/contact.db`
  - `session/session.db`
  - `message/message_<N>.db` (regex: `^message_\d+\.db$`)
- **Per-database keys**: Unlike Windows WeChat 4.x, macOS WeChat 4.x derives an **independent 32-byte raw key per database file**.

### 3.2 SQLCipher 4 Raw-Key Decryption Format
- `PAGE_SIZE = 4096`
- `SALT_SIZE = 16` (`page1[0:16]`)
- `IV_SIZE = 16`
- `HMAC_SIZE = 64` (HMAC-SHA512)
- `RESERVE_SIZE = 80` (`IV_SIZE + HMAC_SIZE`), `USABLE_SIZE = PAGE_SIZE - RESERVE_SIZE = 4016`
- **Key derivation (raw 32-byte key)**:
  - `encKey = rawKeyBytes` (32 bytes, NO 256,000-round passphrase KDF)
  - `macSalt[i] = salt[i] ^ 0x3a` (16 bytes)
  - `macKey = PBKDF2-HMAC-SHA512(encKey, macSalt, iter=2, dkLen=32)`
- **Page 1 verification & decryption (`pgno = 1`)**:
  - `iv = page1[4016:4032]`
  - `storedMAC = page1[4032:4096]`
  - `calcMAC = HMAC-SHA512(macKey, page1[16:4032] || uint32_le(1))`
  - Must match via constant-time compare (`hmac.Equal`)
  - Decrypt `page1[16:4016]` with AES-256-CBC(`encKey`, `iv`), then prepend `"SQLite format 3\x00"` (16 bytes) + `plain[0:4000]` + 80 zero bytes (total 4096 bytes).
  - Sanity check on decrypted page 1 header tail (`plain[0:4]`): `bigEndianUint16(plain[0:2])` in valid SQLite page sizes (`512..65536`) and `plain[2]`, `plain[3]` in `{1, 2}`.
- **Page N (`pgno >= 2`)**:
  - `iv = page[4016:4032]`
  - `storedMAC = page[4032:4096]`
  - `calcMAC = HMAC-SHA512(macKey, page[0:4032] || uint32_le(pgno))`
  - Decrypt `page[0:4016]` with AES-256-CBC(`encKey`, `iv`) + 80 zero bytes.
- **Parallelism**: Pages are completely independent after `macKey` derivation. Use a bounded worker pool (`runtime.NumCPU()`) to decrypt chunks concurrently.

### 3.3 Plaintext Schema Queries
- **`contact/contact.db`**: table `contact` — query `(username, remark, nick_name)` with fallback `(user_name, remark, nick_name)` and `(username, remark, nickname)`. Display name = `firstNonEmpty(remark, nick_name, username)`.
- **`session/session.db`**: table `SessionTable` — columns `username, unread_count, is_hidden, last_timestamp, sort_timestamp`. Sort descending by `COALESCE(NULLIF(last_timestamp, 0), sort_timestamp, 0)`.
- **`message/message_<N>.db`**:
  - `Name2Id(user_name)` maps talkers; per-talker message table is `"Msg_" + md5_hex_lower(talker_id)`.
  - Columns: `sort_seq, create_time, local_type, message_content, compress_content, status, source`.
  - `localType = int(local_type) & 0xFFFF`; `isSelf = (status == 2)`.
  - Content decoding: try `message_content`, fallback to `compress_content`. If raw bytes start with zstd magic `\x28\xb5\x2f\xfd`, decompress using `github.com/klauspost/compress/zstd`.
  - Group chats (`strings.HasSuffix(talker_id, "@chatroom")`): if content has `":\n"` within first 60 bytes, split into `sender` and `content`; otherwise check `source` prefix `"wxid_"`.

### 3.4 Legacy Key Migration Compatibility
Users migrating from `wechat-agent-bridge` already have `~/.wechat-agent-bridge/macos_wechat_keys.json` in format:
```json
{
  "<wxid>": {
    "key_hex": "...",
    "keys": {
      "contact/contact.db": { "key_hex": "<64-hex>" },
      "session/session.db": { "key_hex": "<64-hex>" },
      "message/message_4.db": { "key_hex": "<64-hex>" }
    }
  }
}
```
The Go Core must support a one-click / CLI read-only import from this JSON into the `SecretStore` (verifying every key against real page 1 before accepting).

## 4. Runtime Data Directory Layout

Base directory: `~/Library/Application Support/wx-todo-studio/` (overridable via `WX_TODO_HOME` for tests):
- `core.sock` — Unix Domain Socket (`0600`)
- `app.db` (+ `-wal`, `-shm`) — Application SQLite database
- `config.json` — Non-secret user settings (LLM backend/model/URL, sync interval, quiet hours, watch allowlist, theme ID)
- `decrypted/<wxid>/...` — Read-only decrypted copies of WeChat core DBs
- `snapshots/` — Ephemeral encrypted copies during active decryption (always cleaned up)
- `logs/core.log` — Rotating structured logs (never contains secrets or chat bodies)

## 5. Phased Delivery Roadmap

- **Phase 1 — Go Core Daemon (`core/`)**: Complete production Go engine (SQLCipher 4 decryptor, WeChat reader, SQLite WAL store, noise filter, deadline/lead-time rules, LLM orchestrator, Keychain secrets + legacy JSON import, UDS REST + SSE API, standalone `key-helper`).
- **Phase 2 — Tauri 2 + React/TS Desktop Host (`app/`)**: Thin Rust shell (UDS proxy, SSE bridge, Sidecar lifecycle, Main/Floating/EdgePill 3 windows, MenuBar Tray) + React/TS frontend with authentic **Retro QQ 2007** theme (`qq-2007`, Token + Skin + Chrome Slots).
- **Phase 3 — Production Packaging & Ecosystem**: Built-in MCP Server, `launchd` LaunchAgent auto-start, `.app`/`.dmg` build pipeline, and end-to-end verification.
