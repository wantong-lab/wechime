# wx-todo-studio · Desktop Host (`app/`)

Tauri 2 thin Rust shell + React 19 / TypeScript / Vite SPA / Zustand, styled with the **Retro QQ 2007** theme.
The app is an unprivileged, strictly **read-only** WeChat 4.x todo studio: it talks to the Go core daemon
only over the `0600` Unix domain socket, never opens a TCP port, and never sends messages or mutates WeChat.

## Quick Commands

> **Build the sidecars first (from the repo root):** `tauri.conf.json` declares two
> `externalBin` sidecars (`core-daemon` and `wx-todo-mcp`) that `tauri-build`
> validates at compile time. Run `make build` (`make build-core` + `make build-mcp`)
> before a bare `cargo check`, `cargo test`, or `pnpm tauri dev` from `app/`.

Run from `app/`:

| Gate | Command |
| :--- | :--- |
| Install | `pnpm install` |
| Typecheck (strict TS) | `pnpm typecheck` |
| Unit + integration tests (Vitest + jsdom) | `pnpm test` |
| Production bundle | `pnpm build` |
| Rust compile check | `cd src-tauri && cargo check` |
| Rust unit tests | `cd src-tauri && cargo test` |
| Desktop dev (needs `make build` sidecars or mock mode) | `pnpm tauri dev` |
| Package `.app` / `.dmg` | `pnpm tauri build` |

Browser preview (no Rust needed): `pnpm dev` → `http://127.0.0.1:1420/#/main`, `#/float`, `#/pill`.
Outside Tauri the built-in **Mock Core Adapter** is enabled automatically.

### Environment Variables

| Variable | Effect |
| :--- | :--- |
| `VITE_MOCK_CORE=1` | Force the built-in Mock adapter even inside Tauri (preview toggle is hidden). |
| `WX_TODO_HOME` | Override data dir (default `~/Library/Application Support/wx-todo-studio`); `core.sock` lives here. |
| `WX_TODO_CORE_BIN` | Explicit path to a `core-daemon` binary (otherwise the shell looks beside the executable, in the `.app`, in the repo `core/bin/`, and disables autostart if missing). |
| `WX_TODO_MCP_BIN` | Explicit path to `wx-todo-mcp` used for the Settings AI setup prompt (otherwise the shell looks beside the executable, in the `.app`, and, in dev builds, in `mcp-server/bin/` / `src-tauri/binaries/`). An invalid explicit path is reported as unavailable rather than falling back. |
| `WX_TODO_NO_SIDECAR=1` | Never autostart `core-daemon`; only attach if a socket is already live. |

In dev builds the sidebar/banner exposes a **preview toggle** to switch between the live UDS core and Mock data.
When the live core is unavailable the UI stays fully usable with an offline banner and auto-reconnecting SSE bridge.

## Directory Layout

```text
app/
├── index.html
├── package.json / pnpm-lock.yaml
├── vite.config.ts / vitest.config.ts / tsconfig.json
├── src/
│   ├── main.tsx / App.tsx          # hash-route switch: #/main, #/float, #/pill
│   ├── api/
│   │   ├── types.ts                # frozen REST/SSE contract (camelCase frontend models)
│   │   ├── normalize.ts            # tolerant snake_case/camelCase/alias → Task/Config/...
│   │   ├── client.ts               # CoreClient, TauriCoreClient, CoreApiError
│   │   ├── mock.ts                 # MockCoreClient (seeded tasks, simulated sync/SSE, localStorage)
│   │   ├── events.ts               # Tauri `core:*` global event listeners
│   │   └── runtime.ts              # provider selection (live vs mock, preview preference)
│   ├── stores/appStore.ts          # Zustand store: data, filters, sync, windows, toasts
│   ├── themes/
│   │   ├── types.ts / ThemeContext.tsx / registry.ts
│   │   └── qq-2007/
│   │       ├── tokens.css          # Layer 1: design tokens
│   │       ├── skin.css            # Layer 2: component skin
│   │       ├── theme.json          # Layer 3: shell chrome slot manifest
│   │       ├── icons.tsx           # custom glossy SVG icons + 「待办小蓝」 mascot
│   │       ├── components/         # TitleBar, Toolbar, Sidebar, BuddyPanel, StatusBar, FloatChrome, Pill
│   │       └── index.tsx           # binds manifest + tokens/skin + slot components
│   ├── components/
│   │   ├── common/                 # ConnectionBanner, ToastStack, useClock
│   │   ├── workspace/              # TaskWorkspace, KpiBar, TaskCard, QuickAddComposer, SettingsTab
│   │   ├── float/FloatWindow.tsx   # 380×600 QQ 2007 friend-list panel
│   │   └── pill/PillWindow.tsx     # 148×42 edge capsule
│   ├── views/MainWindow.tsx        # 3-column main workspace (composes theme slots)
│   ├── views/selectors.ts          # pure view-model builders (quick views, buddy bubble, sync text)
│   ├── utils/                      # format.ts (deadline/countdown/masking), tasks.ts (filter/sort/urgency)
│   └── test/setup.ts
└── src-tauri/
    ├── Cargo.toml / Cargo.lock / build.rs / tauri.conf.json
    ├── capabilities/default.json   # ACL: core:default + drag region permissions
    ├── icons/                      # generated app icon set (png / icns / ico)
    └── src/
        ├── main.rs / lib.rs        # app setup, 3 windows, close-to-hide, Reopen handling
        ├── uds.rs                  # validated HTTP/1.1 client over Unix socket + tests
        ├── sse.rs                  # incremental SSE parser + event mapping + backoff + tests
        ├── sse_bridge.rs           # long-lived /v1/events subscriber, emits `core:*` to all windows
        ├── sidecar.rs              # optional core-daemon spawn / state machine
        ├── commands.rs             # core_request, core_status, window_* commands
        ├── windows.rs              # shared window show/hide/pin/maximize helpers
        └── tray.rs                 # macOS MenuBar tray + quick actions
```

## Window & Route Matrix

| Window | Route | Size / Behavior | Content |
| :--- | :--- | :--- | :--- |
| `main` | `#/main` | 1160×740 (min 980×640), frameless glossy XP titlebar, close hides to MenuBar | Sidebar (quick views / sources / settings) · Paper workspace (KPI, tasks, QQ composer, Settings & Sync) · Buddy panel 「待办小蓝」 (auto-hides below 1040px) · Status bar |
| `float` | `#/float` | 380×600 (min 320×440), always-on-top, transparent, QQ 2007 friend panel | Pin toggle, opacity 85–100%, zoom 85–125%, quick add, status/source chips, search, open main, collapse to pill |
| `pill` | `#/pill` | 148×42, always-on-top, transparent, non-resizable | Glossy blue glass capsule: mascot grip (drag), online dot, live pending badge, click → float, home → main |

MenuBar tray actions: 打开主工作台 · 显示/隐藏置顶浮窗 · 切换边缘悬浮球 · 立即同步微信 · 退出.
All windows subscribe to the same `core:*` events (`core:task:changed`, `core:sync:progress`, `core:sync:completed`,
`core:config:changed`, `core:connection`, `core:wechat:status`, plus `core:window:visibility` for pin/collapse state
fan-out). Tauri 2 rejects event names containing `.`, so every emitted/listened global event name uses only
`[a-zA-Z0-9-/:_]` (the Go Core SSE stream itself still sends `task.changed`, `sync.progress`, …).

### Tauri Commands (Rust thin shell)

- `core_request(method, path, body)` — allow-listed `GET/POST/PUT/PATCH/DELETE /v1/*` over `core.sock`; maps errors to `HTTP <status>: <body>` or `CORE_UNAVAILABLE: …` / `CORE_TIMEOUT: …`.
- `core_status()` — `{ socketPath, socketReachable, sidecarState, appVersion, coreVersion, home, sidecarError? }`.
- `window_show(label)`, `window_hide(label)`, `window_toggle_pin(label, pinned)`, `window_minimize(label)`, `window_toggle_maximize(label)`, `window_close_or_hide(label)` — labels limited to `main | float | pill`.

## REST + SSE Contract Consumed

`GET /v1/health`, `GET/POST /v1/tasks`, `PATCH/DELETE /v1/tasks/{id}`, `POST /v1/tasks/clear-done`,
`POST /v1/sync`, `GET /v1/sync/runs`, `GET /v1/wechat/status`, `POST /v1/wechat/decrypt`,
`POST /v1/wechat/keys/import-legacy`, `POST /v1/wechat/keys`, `GET/PUT /v1/config`, `POST /v1/llm/test`,
and the `GET /v1/events` SSE stream (`hello`, `task.changed`, `sync.progress`, `sync.completed`, `config.changed`,
`wechat.status`, `: ping` heartbeats).

`normalize.ts` tolerates the frozen snake_case wire schema plus common camelCase/alias variants so the UI never
crashes on minor backend field differences. `GET /v1/config` secrets are never stored in Zustand; the API-key
input lives in component-local state, is sent once via `PUT /v1/config`, and is cleared after save — only the
masked preview (`api_key_masked`) is ever rendered or kept.

## Theme Architecture (3 Layers — zero business-logic edits for new themes)

1. **`tokens.css`** — every color, gradient, radius, shadow, metric and timing variable under `:root[data-theme='qq-2007']`. No component selectors.
2. **`skin.css`** — all component styling (chrome, sidebar groups, task cards, composer, settings cards, buddy panel, float panel, capsule, toasts) expressed purely through tokens via stable semantic class names.
3. **`theme.json` + chrome slots** — `theme.json` declares manifest metadata and shell slot bindings (`titleBar`, `toolbar`, `sidebar`, `workspace`, `buddy`, `statusBar`, `float`, `pill`). `themes/qq-2007/index.tsx` maps those slots to React components (`TitleBar`, `Toolbar`, `Sidebar`, `BuddyPanel`, `StatusBar`, `FloatChrome`, `Pill`, `Mascot`, `Emblem`).

`themes/registry.ts` registers themes; `applyTheme(id)` sets `data-theme` on `<html>` and `ThemeProvider` injects the
slot map via context. `MainWindow` / `FloatWindow` / `PillWindow` only render `<slots.X {...props} />` and semantic
skin classes, so a future theme is added by creating `themes/<id>/{tokens.css,skin.css,theme.json,index.tsx}`,
importing them in its `index.tsx`, and adding one entry to `THEMES` in `registry.ts` — no business-logic changes.

### QQ 2007 visual fidelity checklist

- Glossy XP Luna titlebar (`#4A95EA → #2875D6 → #1D66C6 → #3B8AE5`), icy top highlight, text shadow, emblem badge, glossy min/max + coral close buttons.
- Aero glass toolbar (`#F3F9FF → #E1EFFE → #CBE2FB`, `#8BB4E3` bottom) with 7 crisp SVG icon+label actions and aqua/warm-gold glassy hover bevels.
- Left collapsible group drawer (`快捷视图` / `来源分组` / `系统设置`), active `#7DA9DB` blue bevel rows, presence card, rounded search box.
- White paper workspace inside `#8BB4E3` frame: `#EBF4FF → #D5E7FC` sub-header, KPI strip + mini progress ring, QQ chat-style composer with glossy blue 「添加(S)」, task cards with warm sticky-note advance (`#FFF9E6` / `#E0B44C`), expired (`#FFF1F3` / `#E08A9B`) and done variants.
- Right buddy panel: custom vector 「待办小蓝」 fuzzy blue robot with dark visor `>—` eyes in a pastel starry sky, `LV 07` gold badge, live speech bubble, quick actions, status radar + completion gauge.
- 26px icy status bar: green shield 「安全只读」 + UDS state + sync summary on the left; live `HH:MM` clock + version on the right.
- Typography: `"PingFang SC", "Hiragino Sans GB", "Helvetica Neue", sans-serif`, dense 11–13px UI, high-contrast ink (`#0d2748` — `#17365f`), reduced-motion support.

## Security Notes

- Strictly read-only: no WeChat send APIs, protocol logins or binary patching; only local DB snapshots decrypted by the Go core.
- IPC only over `~/Library/Application Support/wx-todo-studio/core.sock` (0600); Rust rejects non-`/v1/*` paths, CRLF/`..`/whitespace injection and unknown methods before touching the socket.
- Request bodies (may contain an API key) are never logged; SSE parser errors and connection banners only expose sanitized reasons.
- Account `wxid` and key previews are always masked in the UI (`wxid_ab****yz`, `9f3a****71c2`); API keys render only as `sk-****1234`.
- Tauri CSP is locked to `'self'` scripts in production; capability ACL is scoped to `main | float | pill` with `core:default` + drag-region permissions only.
