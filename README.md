<div align="center">

<img src="app/src-tauri/icons/128x128.png" width="84" alt="WeChime" />

# WeChime

**macOS 本地只读微信 4.x 待办工作台 · 复古 QQ 2007 三窗联动 · Go 纯净核心 · 11 工具 MCP**

*Local, read-only macOS WeChat 4.x to-do studio · Retro QQ 2007 three-window host · Pure-Go core · 11-tool MCP*

[![macOS](https://img.shields.io/badge/macOS-Apple%20Silicon%20%2F%20Intel-1F6FEB?style=flat-square&logo=apple&logoColor=white)](#quick-start)
[![Go](https://img.shields.io/badge/Go-1.24%2B%20%C2%B7%20CGO__ENABLED%3D0-00ADD8?style=flat-square&logo=go&logoColor=white)](#architecture)
[![Tauri 2 + React 19](https://img.shields.io/badge/Desktop-Tauri%202%20%2B%20React%2019-24C8DB?style=flat-square&logo=tauri&logoColor=white)](#capabilities)
[![MCP · 11 Tools](https://img.shields.io/badge/MCP-11%20Tools-8250DF?style=flat-square)](#mcp)
[![Strictly Read-Only](https://img.shields.io/badge/WeChat-Strictly%20Read--Only-1A7F37?style=flat-square)](#security)
[![MIT License](https://img.shields.io/badge/License-MIT-D29922?style=flat-square)](LICENSE)

[界面预览](#preview) · [核心能力](#capabilities) · [架构设计](#architecture) · [安全边界](#security) · [快速开始](#quick-start) · [MCP 接入](#mcp)

<img src="docs/assets/wechime-main.png" alt="WeChime 主工作台" width="100%" />

<sub>Retro QQ 2007 主工作台 · 三栏工作区 · 「待办小蓝」陪伴面板 · 本地只读微信待办</sub>

</div>

---

<a id="preview" name="preview"></a>

## 界面预览

三窗实时联动，只读回溯每一条原话。以下截图均由 Playwright 在本地 **Mock 预览模式**下以 2× DPI 真实渲染捕获（零真实聊天数据）。

<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <img src="docs/assets/wechime-context.png" alt="只读原话回溯" width="100%" />
      <br />
      <sub><b>只读原话回溯</b>（引用 / 文件 / 卡片 / 原图预览与灯箱）</sub>
    </td>
    <td width="50%" align="center" valign="top">
      <img src="docs/assets/wechime-cmdk.png" alt="Cmd+K 复古命令面板" width="100%" />
      <br />
      <sub><b><code>Cmd+K</code> 复古命令面板</b>（全键盘导航 &amp; 快速创建）</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center" valign="top">
      <img src="docs/assets/wechime-settings.png" alt="四页签独立设置中心" width="100%" />
      <br />
      <sub><b>四页签独立设置中心</b>（微信数据 / AI 引擎 / 同步与提醒 / 系统与环境）</sub>
    </td>
    <td width="50%" align="center" valign="top">
      <img src="docs/assets/wechime-float.png" alt="QQ 好友列表置顶浮窗" width="62%" />
      <br />
      <sub><b>QQ 好友列表置顶浮窗</b>（三窗实时联动）</sub>
    </td>
  </tr>
</table>

---

<a id="capabilities" name="capabilities"></a>

## 核心能力

| 能力支柱 | 关键特性 |
| :--- | :--- |
| **🛡️ 本地只读微信 4.x 引擎**<br/>`Go 1.24+` · `CGO_ENABLED=0` | 纯 Go 并行 **SQLCipher 4** 解密（AES-256-CBC + HMAC-SHA512 页校验）；先复制 `.db` / `-wal` / `-shm` 到私有临时快照，再以 `mode=ro` 只读打开并强制清理；`TimeStamp` 分片时间裁剪与水位前置跳过；`zstd` 解压、`Name2Id` / `real_sender_id` 与 `chat_room.ext_buffer` 群昵称还原、`local_type=49` 引用 / 文件 / 链接 / 合并转发卡片解码；纯 Go 有界抽取 DOCX / XLSX / 文本 PDF 附件正文；每会话安全水位线，LLM 失败或取消绝不推进。 |
| **🧠 多后端 AI 提取与智能降噪** | 统一接入 **Ollama**（本地）/ **DeepSeek** / **OpenAI 兼容** 后端；同会话已有未完成待办上下文感知（同事件步骤合并、补充进展自动追加更新而非重复建卡）；确定性噪声过滤、`strict` / `balanced` / `relaxed` 提取严格度与自定义 `noise_keywords`；字符多重集无损去重（`Similarity >= 0.68`）与 DDL 提前量规则（7 天 / 3 天）；离线优先、免 `sudo` 的 V2 图片密钥推导与可选多模态识图（`vision_enabled` 默认关闭）。 |
| **🖥️ 复古 QQ 2007 三窗工作台**<br/>`Tauri 2` · `React 19` · `TypeScript` | `Main`（1160×740）三栏主工作台、`Floating`（380×600）置顶浮窗与 `EdgePill`（148×42）边缘悬浮球实时联动；三层 **Token + Skin + Chrome Slot** 主题架构（完整 `qq-2007` 主题）；粘滞便签任务卡、KPI 条、「待办小蓝」伙伴面板；`Cmd+K` 命令面板（IME 安全）、`Cmd+Shift+T` 全局热键、`Cmd+Z` 批量撤销；只读「查看原话」与跨会话「查聊天」全文检索、图片灯箱与四页签设置中心。 |
| **🔌 AI Agent 生态**<br/>`MCP` · `Apple 提醒事项` | 独立 `wx-todo-mcp` stdio MCP 服务器暴露 **11 个工具**（8 个待办/状态 + 3 个只读微信聊天检索），仅经 `0600` UDS 访问 Core，输出递归脱敏；可选 **Apple 提醒事项**单向同步（`reminders_enabled` 默认关闭，固定 AppleScript，零 TCP 端口）；每用户 `launchd` LaunchAgent 后台常驻（`com.wxtodostudio.core`）。 |

---

<a id="architecture" name="architecture"></a>

## 总体架构

```mermaid
flowchart LR
    WX["微信 4.x 本地数据（只读快照）"]
    CORE["core-daemon（Go · 0600 UDS）"]
    APP["Tauri 2 三窗桌面端（Main · Float · EdgePill）"]
    MCP["wx-todo-mcp（11 工具 stdio）"]
    REM["Apple 提醒事项（可选单向）"]
    KEY["macOS Keychain（密钥与 API Key）"]
    LLM["LLM 后端（Ollama / DeepSeek / OpenAI 兼容）"]

    WX -->|"复制快照 · 只读解密"| CORE
    CORE -->|"HTTP + SSE over UDS"| APP
    CORE -->|"0600 UDS 本地 API（本地待办管理 · 微信只读）"| MCP
    CORE -.->|"固定 AppleScript · 单向同步"| REM
    CORE <-->|"stdin 写入 · 掩码读取"| KEY
    CORE -->|"待办提取（仅显式配置）"| LLM
```

`core-daemon` 只监听 `0600` Unix Domain Socket，不开放任何 TCP 端口；桌面端、MCP 与 `core-daemon` 始终以普通用户运行，所有数据与密钥均留在本机。

---

<a id="security" name="security"></a>

## 安全与隐私边界

| 安全边界 | 实现与保证 |
| :--- | :--- |
| **Strictly Read-Only** | 仅对临时快照只读解密微信 4.x 数据库；无消息发送 API、无第三方协议登录、无 DLL/dylib 注入、不修补 `WeChat.app`，绝不写回线上微信数据库。 |
| **Snapshot Isolation** | 解密前先把加密 `.db`（连同 `-wal` / `-shm`）复制到私有临时快照目录，明文副本以 `mode=ro` 打开；退出或异常时强制清理全部快照文件，零残留。 |
| **Keychain Stdin** | 微信数据库密钥与 LLM API Key 仅存入 macOS Keychain，通过 `/usr/bin/security -i` 的 **stdin** 写入（绝不进入 `argv`）；日志、HTTP 响应、CLI 与 MCP 输出只出现掩码预览。 |
| **0600 UDS Only** | `core-daemon` 只监听 `~/Library/Application Support/wx-todo-studio/core.sock`（目录 `0700`、套接字 `0600`），零 TCP 监听端口；Rust 薄代理仅放行 `/v1/*` 并拦截 CRLF / `..` 注入。 |
| **Zero Telemetry** | 无遥测、无云端中转、无远程资源；仅当你显式配置云端 LLM 后端时，待办提取相关文本才会发送到该后端。仅 `key-helper` 的可选只读内存扫描回退需要显式 root / `sudo`。 |

---

<a id="quick-start" name="quick-start"></a>

## 快速开始

**环境要求**：macOS（Apple Silicon / Intel）· Go 1.24+ · Node.js + `pnpm`（桌面端）· Rust 工具链与 Tauri 2 CLI（仅打包 `.app` / `.dmg` 时需要）

```sh
# 构建 Go Core（core-daemon + key-helper，CGO_ENABLED=0）与独立 MCP 服务器
make build-core && make build-mcp && make build-app

# 仅前端 Mock 预览（无需 Rust / 真实微信数据）
cd app && pnpm install && pnpm dev   # http://127.0.0.1:1420/#/main
```

```sh
# 全量测试：Go（core + mcp-server）、前端 Vitest、Rust、ops 脚本
make test-all

# 封闭式端到端：core-daemon + wx-todo-mcp + UDS + SSE 冒烟
make verify-e2e

# Playwright 视觉 / 溢出 / 裁切回归审计
make test-ui-visual
```

> 运行期数据目录默认为 `~/Library/Application Support/wx-todo-studio/`，可用 `WX_TODO_HOME` 覆盖。可选真机只读验证：`cd core && WX_REAL_DB_TEST=1 go test -race -count=1 ./internal/wechat`（不会打印私密消息或原始密钥）。

<details>
<summary><b>首次配置密钥与 <code>key-helper</code> 离线免 <code>sudo</code> 图片密钥</b></summary>

```sh
# 查看当前账号、已存密钥数与掩码预览
core/bin/key-helper status

# 离线优先推导 V2 图片密钥（免 sudo），通过真实 V2 样本校验后仅写入 Keychain
core/bin/key-helper scan-image-key

# 可选：导入旧版 ~/.wechat-agent-bridge/macos_wechat_keys.json（逐库第 1 页校验）
core/bin/key-helper import-legacy

# 可选：手动导入单把原始数据库密钥（64 位 hex）
core/bin/key-helper import --key <64-hex> [--wxid <id>] [--db <rel>]
```

- `scan-image-key` 先通过微信本地 `kvcomm` 离线推导 V2 图片密钥（无需 root 或进程内存访问）；仅当离线推导未命中时才回退到只读进程内存扫描（需要 root 且 SIP 已关闭）。
- CLI、日志与 API 均只显示掩码预览（如 `0c****91`），原始密钥不会回显。

</details>

<details>
<summary><b><code>launchd</code> 后台常驻（每用户 LaunchAgent · <code>com.wxtodostudio.core</code>）</b></summary>

```sh
make build-core

ops/launchd/install_agent.sh --dry-run   # 预览，不写文件、不调用 launchctl
ops/launchd/install_agent.sh             # 安装 / 更新每用户 LaunchAgent（绝不 root）
ops/launchd/status_agent.sh              # 查看运行状态
ops/launchd/uninstall_agent.sh           # 卸载并移除 plist（保留用户数据）
```

- 以普通用户运行，启用 `RunAtLoad` + `KeepAlive`，日志位于 `~/Library/Application Support/wx-todo-studio/logs/`。

</details>

---

<a id="mcp" name="mcp"></a>

## MCP 接入

`wx-todo-mcp` 是独立、零 CGo、仅用 Go 标准库的 **stdio MCP 服务器**（JSON-RPC 2.0），只经 `0600` UDS 访问 `core-daemon`。每次工具输出都会递归脱敏（原始密钥 / 长 hex / `sk-` / Bearer token 替换为 `[REDACTED]`，保留 `*_masked` 掩码、计数与 `*_set` 标志）。

| 工具 | 用途 |
| :--- | :--- |
| `todo_list` | 列出 / 筛选本地待办（状态、优先级、来源、关键词） |
| `todo_add` | 新建手动待办（`title`，可选 `detail` / `priority` / `deadline_raw`） |
| `todo_complete` | 设置任务状态（默认 `done`，可传其他状态恢复） |
| `todo_sync_now` | 触发 `incremental` 或 `rescan` 同步（可选 `lookback_hours`，1–8760） |
| `wechat_status` | 查看微信数据库只读就绪状态、密钥计数与掩码预览 |
| `core_health` | 检查 UDS 连通性与 `core-daemon` 版本 |
| `todo_context` | 只读回溯待办对应的微信上下文（`before` / `after` 0–20，默认 5 / 3） |
| `todo_digest` | 生成按过期 / 今日 / 临期 / 后续 / 今日完成分组的 Markdown 简报 |
| `chat_search` | 只读跨会话 / 单会话检索本地微信消息（关键词、群/联系人、发送人、时间窗） |
| `chat_history` | 只读按锚点序号（`anchor_seq`）或时间窗拉取指定会话的完整对话上下文 |
| `contact_query` | 只读查询联系人与群聊信息（支持按需返回群成员真实群昵称） |

<details>
<summary><b>MCP 客户端一键接入（Claude Code / Codex / Antigravity）</b></summary>

```sh
make build-mcp

python3 ops/mcp/setup_mcp_clients.py --dry-run   # 预览变更，不写入
python3 ops/mcp/setup_mcp_clients.py             # 幂等注册到三类客户端
python3 ops/mcp/setup_mcp_clients.py --clients claude,codex
python3 ops/mcp/setup_mcp_clients.py --remove    # 仅移除本项目的条目
```

- 默认以 `wx-todo-studio` 注册：Claude Code `~/.claude.json` · Codex `~/.codex/config.toml` · Antigravity `~/.gemini/config/mcp_config.json`。
- 写入前自动备份并保留无关配置；`wx-todo-mcp` 的 socket 解析顺序为 `--socket` → `WX_TODO_SOCKET` → `WX_TODO_HOME/core.sock` → 默认 `~/Library/Application Support/wx-todo-studio/core.sock`。

</details>

---

## 文档与许可

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — 架构决策、拓扑与 macOS 微信 4.x 只读协议规范
- [docs/FEATURE_MAP.md](docs/FEATURE_MAP.md) — 已验证特性清单、安全不变量与自动化回归门禁（单一事实源）
- [AGENTS.md](AGENTS.md) — 工程协作流程、安全红线与回归门禁
- [docs/PHASE1_SPEC.md](docs/PHASE1_SPEC.md) — Core 引擎规格说明
- [app/README.md](app/README.md) — 桌面端架构、主题体系与三窗矩阵
- [mcp-server/README.md](mcp-server/README.md) — MCP 协议、工具表与脱敏策略
- [ops/README.md](ops/README.md) — `launchd` 与 MCP 客户端注册细节

MIT © 2026 wantong-lab. 详见 [LICENSE](LICENSE)。

[github.com/wantong-lab/wechime](https://github.com/wantong-lab/wechime)
