# WeChime

> **Local, read-only macOS WeChat 4.x to-do studio** — a pure-Go (`CGO_ENABLED=0`) SQLCipher 4 core daemon, a Retro QQ 2007 three-window Tauri 2 + React 19 desktop host, and a standalone 8-tool MCP stdio server.

**WeChime** 是一个 macOS 原生本地待办工作台：它只读快照解密本机微信 4.x 数据库，通过确定性噪声过滤与多后端 AI 提取把聊天里的待办事项整理成可追踪的任务，并用复古 QQ 2007 风格的三窗桌面界面与 MCP 工具链交付给你。所有数据与密钥都留在本机，微信数据库永不修改，应用不提供任何发消息或写回能力。

> 仓库地址：<https://github.com/wantong-lab/wechime>

---

## 核心特性

### 1. 纯 Go 只读核心（`core/`）

- **零 CGo 并行 SQLCipher 4 解密器**：纯 Go 实现 AES-256-CBC + HMAC-SHA512 页校验与解密（`CGO_ENABLED=0`），支持 macOS 微信 4.x 的每库独立 32 字节原始密钥以及 PBKDF2-SHA512 passphrase 派生；缺失的新分片自动复用已有账号密钥。
- **快照隔离、只读不变式**：始终先把加密 `.db`（含 `-wal` / `-shm`）复制到私有临时快照目录再解密，明文副本以 `mode=ro` 打开，退出或异常时强制清理全部快照文件，**从不修改线上微信数据库**。
- **微信 4.x 读取与解码**：`contact.db` / `session.db` / `message_<N>.db` 发现与解析、`Name2Id` / `real_sender_id` 发言人归属、群聊拆包、zstd 压缩消息解压，以及 `local_type=49` 结构化 XML（引用、文件、链接/小程序、合并转发卡片；确定性丢弃无意义噪声子类型）。
- **本地 SQLite WAL 存储**：单写者串行队列 + 并发读者、嵌入式迁移、ULID 任务 ID、每会话水位线（watermark）、解密状态缓存与同步运行记录。

### 2. 图片消息与视觉提取

- **纯 Go `.dat` 解码**：支持 plaintext / V1 / V2 / XOR 图片载荷；遇到 `wxgf`（HEVC/AVIF）等不支持的格式时，安全回退到同目录 `_t.dat` JPEG 缩略图，而不是把原始图片 XML（含 CDN `aeskey`）暴露给 UI。
- **零 `sudo` 离线 V2 图片密钥推导**：基于微信本地 `kvcomm` 文件与 `MD5(code+wxid)[:16]` 离线推导 V2 图片密钥，校验真实 V2 样本后仅写入 macOS Keychain；兼容 `key-helper scan-image-key` 的离线优先与可选只读进程内存扫描回退。
- **可选多模态视觉提取**：`vision_enabled` 默认关闭；开启后按 `vision_max_images_per_sync` 预算把聊天图片交给视觉模型，辅助提取图片中的待办信息，且绝不向本地 Ollama 发送云端 API Key。

### 3. AI 提取流水线（`core/internal/pipeline/`, `core/internal/llm/`）

- **多后端统一客户端**：支持 **Ollama**（本地）、**DeepSeek** 与 **OpenAI-compatible** 后端，统一处理并发、超时、重试与 `<think>` 标签剥离。
- **确定性噪声过滤**：先过滤空消息、非文本事件、单字确认（`收到`、`好的`、`嗯`、`ok`、`谢谢` 等）与公众号/系统账号，再交给 LLM 提取。
- **可调提取策略**：`extract_strictness`（`strict` / `balanced` / `relaxed`）与自定义 `noise_keywords`（去重、最多 100 条、每条 ≤ 64 字符）作用于过滤与标题筛选。
- **无损模糊去重**：基于字符多重集的剪枝与标题相似度（`Similarity >= 0.68`）在保留等价信息的前提下合并重复待办。
- **DDL 与提前量规则**：解析中文/ISO 日期（`今天`、`明天`、`本周五 18:00`、`MM-DD`、`YYYY-MM-DD` 等）并计算提前量（竞赛/项目/报告/论文/答辩 7 天，考试/评审/报名/截止/会议 3 天）与紧急分桶。
- **安全水位线**：仅当某会话的提取成功（或过滤后无待办）时才推进该会话水位线；LLM 失败或取消时绝不推进，下轮自动重试。

### 4. Retro QQ 2007 三窗桌面端（`app/`）

- **Tauri 2 薄壳 + React 19 / TypeScript / Vite / Zustand**，三个实时同步窗口：
  - `Main`（1160×740）：三栏主工作台、快捷视图、来源分组、KPI 条、「待办小蓝」伙伴面板与状态栏。
  - `Floating`（380×600）：置顶浮窗，支持固定、透明度、缩放、快速添加与搜索。
  - `EdgePill`（148×42）：可拖拽边缘悬浮球，实时显示待办 badge。
- **Retro QQ 2007 主题架构**：三层 Token + Skin + Chrome Slot 主题体系（`tokens.css` / `skin.css` / `theme.json`），新增主题无需改动业务逻辑。
- **高频交互**：`Cmd+K` 命令面板（IME 组合输入安全）、`Cmd+Shift+T` 全局热键、`Cmd+Z` 批量操作撤销、批量完成/删除、智能时间分桶、任务编辑与稍后提醒、噪声会话忽略、每日 Markdown 简报复制。
- **只读聊天上下文回溯**：每条来自微信的待办可「查看原话」，按精确 `sort_seq` 或 `<= source_time` 定位锚点，向前/向后读取 `0..20` 条上下文消息；严格只读，无回复或发送控件。
- **图片预览与灯箱**：聊天上下文内联图片预览与 Lightbox，MIME 严格白名单（仅 `jpeg/png/webp/gif/bmp`，阻止 SVG/HTML/远程 URL），24 条 / 24 MiB 有界 LRU 缓存；`Esc` 逐层关闭。
- **结构化消息卡片**：引用块、文件、链接/小程序与合并转发卡片只读渲染（无 `<a href>` 外链控件）。
- **四分区设置**：`微信数据` / `AI 引擎` / `同步与提醒` / `系统与环境`，敏感配置（API Key、图片密钥）仅以掩码展示，不落 `localStorage`。

### 5. 本地集成与 MCP 生态

- **可选单向 Apple 提醒事项同步**：`reminders_enabled` 默认关闭；开启后通过固定 AppleScript（`osascript`，10 秒超时）单向同步任务到本机提醒事项，无任何 TCP 端口，幂等映射且不推进或回退微信水位线。
- **独立 8 工具 MCP stdio 服务器（`mcp-server/`）**：`wx-todo-mcp` 仅经 `0600` UDS 访问 Core，支持 `todo_list`、`todo_add`、`todo_complete`、`todo_sync_now`、`wechat_status`、`core_health`、`todo_context`、`todo_digest`；每份工具输出都递归脱敏，适用于 Claude Code、Codex 与 Antigravity。
- **运维脚本（`ops/`）**：每用户 `launchd` LaunchAgent（`com.wxtodostudio.core`，绝不 root）与幂等 MCP 客户端注册脚本。

---

## 安全与合规架构

| 边界 | 设计 |
| :--- | :--- |
| **微信只读** | 仅在临时快照上解密并用 `mode=ro` 读取；从不写入、锁定或修补 `WeChat.app`；无消息发送 API、无第三方协议登录、无 DLL/dylib 注入。 |
| **本地 IPC 隔离** | `core-daemon` 只监听 `0600` Unix Domain Socket：`~/Library/Application Support/wx-todo-studio/core.sock`（数据目录 `0700`），**零 TCP 监听端口**。 |
| **密钥存储** | 微信 DB 密钥与 LLM API Key 存入 macOS Keychain，通过 `/usr/bin/security -i` **stdin** 写入（绝不进入 `argv`）；日志、HTTP 响应与 MCP 输出只出现掩码预览。 |
| **日志与遥测** | 无遥测、无云端中转（仅当你主动配置云端 LLM 后端时，待办提取相关文本才会发送到该后端）；日志不记录密钥与聊天正文；错误信息路径脱敏。 |
| **最小权限** | `core-daemon` 与 Tauri 桌面端始终以普通用户运行；仅 `key-helper scan` 的可选进程内存回退需要显式 `sudo`，离线 `kvcomm` 推导完全免 `sudo`。 |
| **前端收敛** | Tauri capability 仅含 `core:default` 与拖拽区权限；CSP 生产模式仅允许 `'self'` 脚本；Rust UDS 代理只放行 `/v1/*` 并拦截 CRLF/`..` 注入。 |

---

## 快速开始

### 环境要求

- macOS 11+（Apple Silicon 或 Intel）
- Go 1.24+
- Node.js + `pnpm`（仅桌面端需要）
- Rust 工具链与 Tauri 2 CLI（仅打包 `.app` / `.dmg` 需要）

### 构建

```sh
# 构建 Go Core（core-daemon + key-helper，CGO_ENABLED=0）与 Tauri sidecar
make build-core

# 构建独立 MCP stdio 服务器（mcp-server/bin/wx-todo-mcp）
make build-mcp

# 构建桌面端（sidecar + MCP + Tauri .app/.dmg）
make build-app
```

### 测试与验证

```sh
# 全部 Go / 前端 / Rust / 运维脚本测试
make test-all

# 封闭式端到端 Core + MCP + UDS + SSE 冒烟测试
make verify-e2e

# Playwright 10 视图视觉 / 溢出 / 裁切回归审计
make test-ui-visual
```

可选的真机只读测试：`cd core && WX_REAL_DB_TEST=1 go test -race -count=1 ./internal/wechat`（不会打印私密消息或原始密钥）。

### 首次配置密钥

```sh
# 查看 Keychain 与微信数据库状态
core/bin/key-helper status

# 免 sudo 离线推导 V2 图片密钥并验证写入 Keychain
core/bin/key-helper scan-image-key

# 可选：导入旧版 ~/.wechat-agent-bridge/macos_wechat_keys.json（逐库第 1 页校验）
core/bin/key-helper import-legacy
```

运行期数据目录默认为 `~/Library/Application Support/wx-todo-studio/`，可用 `WX_TODO_HOME` 覆盖。

### 后台常驻与 MCP 注册

```sh
# 安装 / 更新每用户 launchd LaunchAgent（先预览可加 --dry-run）
ops/launchd/install_agent.sh

# 注册 MCP 客户端（Claude Code / Codex / Antigravity；先预览可加 --dry-run）
python3 ops/mcp/setup_mcp_clients.py
```

桌面开发模式：`cd app && pnpm install && pnpm tauri dev`（无 Rust 时可 `pnpm dev` 使用内置 Mock Core 预览 `http://127.0.0.1:1420/#/main`）。

---

## 项目结构

```text
.
├── core/                  # Go Core daemon + key-helper（CGO_ENABLED=0）
│   ├── cmd/core-daemon/   # UDS HTTP/SSE 守护进程、调度器、单实例锁
│   ├── cmd/key-helper/    # 独立 CLI：status / import / import-legacy / scan / scan-image-key
│   └── internal/          # wechat, secrets, store, pipeline, llm, api, reminders, scan, redact
├── mcp-server/            # 独立 8 工具 MCP stdio 服务器（纯 Go 标准库）
├── app/                   # Tauri 2 + React 19 + TypeScript 桌面端（qq-2007 主题）
│   ├── src/               # 视图、组件、Zustand store、主题、Mock Core
│   └── src-tauri/         # Rust 薄代理：UDS、SSE 桥、sidecar、托盘、热键、通知
├── ops/                   # launchd LaunchAgent 与 MCP 客户端注册脚本
│   ├── launchd/
│   └── mcp/
├── scripts/               # e2e_verify.sh / test_ops.sh / ui_visual_audit.py
├── docs/                  # ARCHITECTURE.md / FEATURE_MAP.md / PHASE1_SPEC.md
├── Makefile               # 构建、测试与验证入口
├── AGENTS.md              # 工程协作与回归门禁规范
└── LICENSE                # MIT
```

---

## 文档

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — 架构决策、拓扑与 macOS 微信 4.x 只读协议规范
- [docs/FEATURE_MAP.md](docs/FEATURE_MAP.md) — 已验证特性清单、不变量与回归命令（单一事实源）
- [docs/PHASE1_SPEC.md](docs/PHASE1_SPEC.md) — Core 引擎规格说明
- [AGENTS.md](AGENTS.md) — 工程协作流程、安全红线与回归门禁
- [app/README.md](app/README.md) — 桌面端架构、主题体系与窗口矩阵
- [mcp-server/README.md](mcp-server/README.md) — MCP 协议、工具表与脱敏策略
- [ops/README.md](ops/README.md) — launchd 与 MCP 客户端注册细节

---

## License

MIT © 2026 wantong-lab. 详见 [LICENSE](LICENSE)。
