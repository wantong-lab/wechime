/**
 * Pure builders for the Settings → System「AI 工具接入（MCP）」setup prompt.
 *
 * Paths and socket arguments are treated strictly as serialized data inside
 * fenced JSON/TOML blocks — never interpolated into prose — and the Markdown
 * fence is sized dynamically so paths containing backticks cannot break out.
 */

export const MCP_SERVER_NAME = 'wx-todo-studio';

export const MCP_TOOL_NAMES = [
  'todo_list',
  'todo_add',
  'todo_complete',
  'todo_sync_now',
  'todo_context',
  'todo_digest',
  'chat_search',
  'chat_history',
  'contact_query',
  'wechat_status',
  'core_health',
] as const;

const UNSAFE_MCP_PATH_RE = /[\u0000-\u001f\u007f\u2028\u2029]/;

/** Rejects empty/whitespace-only strings and control/line-separator chars. */
export function isSafeMcpPath(value: string | null | undefined): value is string {
  return typeof value === 'string' && value.trim().length > 0 && !UNSAFE_MCP_PATH_RE.test(value);
}

export function buildMcpArgs(socketArg?: string | null): string[] {
  return isSafeMcpPath(socketArg) ? ['--socket', socketArg] : [];
}

export function buildMcpJsonConfig(binaryPath: string, socketArg?: string | null): string {
  if (!isSafeMcpPath(binaryPath)) {
    throw new Error('Invalid MCP binary path');
  }
  const config = {
    mcpServers: {
      [MCP_SERVER_NAME]: {
        type: 'stdio',
        command: binaryPath,
        args: buildMcpArgs(socketArg),
      },
    },
  };
  return JSON.stringify(config, null, 2)
    .replace(/\u2028/g, '\\u2028')
    .replace(/\u2029/g, '\\u2029');
}

/** Escape a TOML basic string (without the surrounding quotes). */
export function escapeTomlBasicString(value: string): string {
  let out = '';
  for (const ch of value) {
    switch (ch) {
      case '\\':
        out += '\\\\';
        break;
      case '"':
        out += '\\"';
        break;
      case '\b':
        out += '\\b';
        break;
      case '\t':
        out += '\\t';
        break;
      case '\n':
        out += '\\n';
        break;
      case '\f':
        out += '\\f';
        break;
      case '\r':
        out += '\\r';
        break;
      default: {
        const code = ch.codePointAt(0) ?? 0;
        if (code <= 0x1f || code === 0x7f || code === 0x2028 || code === 0x2029) {
          out += `\\u${code.toString(16).padStart(4, '0')}`;
        } else {
          out += ch;
        }
      }
    }
  }
  return out;
}

export function buildMcpTomlConfig(binaryPath: string, socketArg?: string | null): string {
  if (!isSafeMcpPath(binaryPath)) {
    throw new Error('Invalid MCP binary path');
  }
  const args = buildMcpArgs(socketArg)
    .map((arg) => `"${escapeTomlBasicString(arg)}"`)
    .join(', ');
  return [
    `[mcp_servers.${MCP_SERVER_NAME}]`,
    `command = "${escapeTomlBasicString(binaryPath)}"`,
    `args = [${args}]`,
  ].join('\n');
}

/** Longest run of consecutive backticks across all blocks, plus one (min 3). */
export function markdownFenceFor(...blocks: string[]): string {
  let longest = 0;
  for (const block of blocks) {
    for (const match of block.matchAll(/`+/g)) {
      if (match[0].length > longest) longest = match[0].length;
    }
  }
  return '`'.repeat(Math.max(3, longest + 1));
}

export function buildMcpSetupPrompt(binaryPath: string, socketArg?: string | null): string {
  const jsonConfig = buildMcpJsonConfig(binaryPath, socketArg);
  const tomlConfig = buildMcpTomlConfig(binaryPath, socketArg);
  const fence = markdownFenceFor(jsonConfig, tomlConfig);
  const toolList = MCP_TOOL_NAMES.join('、');
  return [
    '你需要帮我把 WeChime 的本地 MCP 服务接入当前 AI 客户端（服务名：wx-todo-studio）。请按以下步骤执行：',
    '',
    '1. 确定当前 AI 客户端使用的 MCP 配置文件。JSON 配置例如 Claude Code 的 `~/.claude.json`、Antigravity 的 `~/.gemini/config/mcp_config.json`、Cursor 的 `~/.cursor/mcp.json`、Claude Desktop 的 `claude_desktop_config.json`；TOML 配置例如 Codex 的 `~/.codex/config.toml`。无法判断时先问我使用的是哪个客户端。',
    '2. 修改前先备份原配置文件。只新增或更新名为 `wx-todo-studio` 的条目：替换其中的 `command` 和 `args`；如果该条目自己的 `env` 中残留 `WX_TODO_HOME` 或 `WX_TODO_SOCKET`，删除这两个键。不要修改、输出或回显其他 MCP 服务及其中的密钥。',
    '3. 按客户端配置格式选择下面完全一致的一段合并进去，其他字段保持不变：',
    '',
    'JSON：',
    '',
    `${fence}json`,
    jsonConfig,
    fence,
    '',
    'TOML：',
    '',
    `${fence}toml`,
    tomlConfig,
    fence,
    '',
    '4. 完成后做两步验证：',
    `   - 如客户端需要重载或重启才能生效，先提醒我重启。确认 MCP 握手成功：\`initialize\` → \`notifications/initialized\` → \`tools/list\`，且工具列表包含这 11 个工具：${toolList}。`,
    '   - 调用 `core_health` 确认 WeChime 本地服务在线；如果返回离线或无法连接，提醒我先启动 WeChime。',
  ].join('\n');
}
