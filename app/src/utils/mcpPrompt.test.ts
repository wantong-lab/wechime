import { describe, expect, it } from 'vitest';
import {
  buildMcpArgs,
  buildMcpJsonConfig,
  buildMcpSetupPrompt,
  buildMcpTomlConfig,
  escapeTomlBasicString,
  isSafeMcpPath,
  markdownFenceFor,
  MCP_SERVER_NAME,
  MCP_TOOL_NAMES,
} from './mcpPrompt';

const FORBIDDEN_COPY: RegExp[] = [
  /PUT \/v1\/config/i,
  /GET \/v1\//i,
  /\/v1\//,
  /0600/,
  /\bUDS\b/,
  /Unix Domain/i,
  /\bTCP\b/,
  /\bHMAC\b/,
  /rescan/i,
  /8\s*MiB/i,
  /1[–—\-~]20/,
  /最多\s*16\s*个/,
  /点击展开/,
  /点击收起/,
  /展开\/收起/,
  /安全只读/,
  /不会向微信发送/,
  /不会发送任何消息/,
  /零发送/,
  /只读记录/,
  /只读模式/,
];

function parseTomlBasicString(raw: string): string {
  let out = '';
  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw[i];
    if (ch !== '\\') {
      out += ch;
      continue;
    }
    const next = raw[(i += 1)];
    switch (next) {
      case 'b':
        out += '\b';
        break;
      case 't':
        out += '\t';
        break;
      case 'n':
        out += '\n';
        break;
      case 'f':
        out += '\f';
        break;
      case 'r':
        out += '\r';
        break;
      case '"':
        out += '"';
        break;
      case '\\':
        out += '\\';
        break;
      case 'u': {
        const hex = raw.slice(i + 1, i + 5);
        expect(hex).toMatch(/^[0-9a-fA-F]{4}$/);
        out += String.fromCharCode(parseInt(hex, 16));
        i += 4;
        break;
      }
      default:
        throw new Error(`unexpected TOML escape \\${String(next)}`);
    }
  }
  return out;
}

/** Minimal parser for the exact TOML shape emitted by `buildMcpTomlConfig`. */
function parseGeneratedToml(text: string): { server: string; command: string; args: string[] } {
  const lines = text.split('\n');
  expect(lines).toHaveLength(3);
  const header = /^\[mcp_servers\.([A-Za-z0-9_-]+)\]$/.exec(lines[0] ?? '');
  expect(header).toBeTruthy();
  const commandMatch = /^command = "(.*)"$/.exec(lines[1] ?? '');
  expect(commandMatch).toBeTruthy();
  const argsMatch = /^args = \[(.*)\]$/.exec(lines[2] ?? '');
  expect(argsMatch).toBeTruthy();

  const argsText = argsMatch?.[1] ?? '';
  const args: string[] = [];
  let i = 0;
  while (i < argsText.length) {
    while (argsText[i] === ' ' || argsText[i] === ',') i += 1;
    if (i >= argsText.length) break;
    expect(argsText[i]).toBe('"');
    i += 1;
    let raw = '';
    while (i < argsText.length) {
      const ch = argsText[i];
      if (ch === '\\') {
        raw += ch + (argsText[i + 1] ?? '');
        i += 2;
        continue;
      }
      if (ch === '"') {
        i += 1;
        break;
      }
      raw += ch;
      i += 1;
    }
    args.push(parseTomlBasicString(raw));
  }
  return { server: header?.[1] ?? '', command: parseTomlBasicString(commandMatch?.[1] ?? ''), args };
}

describe('mcpPrompt constants & path guards', () => {
  it('exposes the server name and the 11 WeChime tools', () => {
    expect(MCP_SERVER_NAME).toBe('wx-todo-studio');
    expect([...MCP_TOOL_NAMES]).toEqual([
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
    ]);
  });

  it('rejects empty, whitespace-only, control-char and line-separator paths', () => {
    expect(isSafeMcpPath('/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp')).toBe(true);
    expect(isSafeMcpPath('/tmp/My Tools/微信/wx-todo-mcp')).toBe(true);
    expect(isSafeMcpPath('/tmp/```/wx-todo-mcp')).toBe(true);
    expect(isSafeMcpPath('')).toBe(false);
    expect(isSafeMcpPath('   ')).toBe(false);
    expect(isSafeMcpPath(null)).toBe(false);
    expect(isSafeMcpPath(undefined)).toBe(false);
    for (const bad of [
      '/tmp/\u0000x',
      '/tmp/\u0001x',
      '/tmp/\u001fx',
      '/tmp/\u007fx',
      '/tmp/\u2028x',
      '/tmp/\u2029x',
      '/tmp/a\nb',
      '/tmp/a\rb',
      '/tmp/a\tb',
    ]) {
      expect(isSafeMcpPath(bad), JSON.stringify(bad)).toBe(false);
    }
  });

  it('builds args only for safe socket arguments', () => {
    expect(buildMcpArgs()).toEqual([]);
    expect(buildMcpArgs(null)).toEqual([]);
    expect(buildMcpArgs('  ')).toEqual([]);
    expect(buildMcpArgs('/tmp/bad\nsock')).toEqual([]);
    expect(buildMcpArgs('/tmp/home/core.sock')).toEqual(['--socket', '/tmp/home/core.sock']);
  });
});

describe('mcpPrompt JSON & TOML builders', () => {
  it('builds a valid JSON config with default empty args and custom socket args', () => {
    const binary = '/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp';
    expect(JSON.parse(buildMcpJsonConfig(binary))).toEqual({
      mcpServers: {
        'wx-todo-studio': {
          type: 'stdio',
          command: binary,
          args: [],
        },
      },
    });

    const withSocket = buildMcpJsonConfig('/tmp/My Tools/微信/wx-todo-mcp', '/tmp/My Home/core.sock');
    expect(JSON.parse(withSocket)).toEqual({
      mcpServers: {
        'wx-todo-studio': {
          type: 'stdio',
          command: '/tmp/My Tools/微信/wx-todo-mcp',
          args: ['--socket', '/tmp/My Home/core.sock'],
        },
      },
    });
  });

  it('round-trips spaces, quotes, backslashes and Unicode through JSON', () => {
    const tricky = '/tmp/My "Tools" \\ 微信/wx-todo-mcp';
    const socket = '/tmp/My "Home" \\ 微信/core.sock';
    const parsed = JSON.parse(buildMcpJsonConfig(tricky, socket));
    expect(parsed.mcpServers['wx-todo-studio'].command).toBe(tricky);
    expect(parsed.mcpServers['wx-todo-studio'].args).toEqual(['--socket', socket]);
  });

  it('round-trips tricky values through the generated TOML block', () => {
    const tricky = '/tmp/My "Tools" \\ 微信/wx-todo-mcp';
    const socket = '/tmp/My "Home" \\ 微信/core.sock';
    const toml = buildMcpTomlConfig(tricky, socket);
    expect(parseGeneratedToml(toml)).toEqual({
      server: 'wx-todo-studio',
      command: tricky,
      args: ['--socket', socket],
    });
    expect(parseGeneratedToml(buildMcpTomlConfig('/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp'))).toEqual({
      server: 'wx-todo-studio',
      command: '/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp',
      args: [],
    });
  });

  it('escapes TOML basic strings including controls, DEL and line separators', () => {
    expect(escapeTomlBasicString('a\\b"c\b\t\n\f\r')).toBe('a\\\\b\\"c\\b\\t\\n\\f\\r');
    expect(escapeTomlBasicString('\u0000\u001f\u007f\u2028\u2029')).toBe('\\u0000\\u001f\\u007f\\u2028\\u2029');
    expect(escapeTomlBasicString('微信/path')).toBe('微信/path');
  });

  it('rejects invalid binary paths in both config builders', () => {
    for (const bad of ['', '   ', '/tmp/a\u0000b', '/tmp/a\u2028b']) {
      expect(() => buildMcpJsonConfig(bad)).toThrow();
      expect(() => buildMcpTomlConfig(bad)).toThrow();
      expect(() => buildMcpSetupPrompt(bad)).toThrow();
    }
  });

  it('computes a fence longer than any backtick run in the blocks', () => {
    expect(markdownFenceFor('plain')).toBe('```');
    expect(markdownFenceFor('', '``')).toBe('```');
    expect(markdownFenceFor('a ``` b')).toBe('````');
    expect(markdownFenceFor('a ``` b', '````')).toBe('`````');
  });
});

describe('buildMcpSetupPrompt', () => {
  const binary = '/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp';

  it('embeds exact JSON and TOML blocks, all 11 tools, and two-step verification', () => {
    const json = buildMcpJsonConfig(binary);
    const toml = buildMcpTomlConfig(binary);
    const prompt = buildMcpSetupPrompt(binary);

    expect(prompt).toContain('```json\n' + json + '\n```');
    expect(prompt).toContain('```toml\n' + toml + '\n```');
    expect(prompt).toContain('initialize');
    expect(prompt).toContain('notifications/initialized');
    expect(prompt).toContain('tools/list');
    expect(prompt).toContain('core_health');
    expect(prompt).toContain('备份');
    expect(prompt).toContain('WX_TODO_HOME');
    expect(prompt).toContain('WX_TODO_SOCKET');
    expect(prompt).toContain('~/.claude.json');
    expect(prompt).toContain('~/.codex/config.toml');
    for (const tool of MCP_TOOL_NAMES) {
      expect(prompt).toContain(tool);
    }
  });

  it('never matches forbidden internal/read-only copy', () => {
    const prompts = [
      buildMcpSetupPrompt(binary),
      buildMcpSetupPrompt(binary, '/tmp/custom home/core.sock'),
      buildMcpSetupPrompt('/tmp/```/wx-todo-mcp'),
    ];
    for (const prompt of prompts) {
      for (const pattern of FORBIDDEN_COPY) {
        expect(prompt, `forbidden copy matched ${pattern}`).not.toMatch(pattern);
      }
    }
  });

  it('uses a dynamic fence when the binary path contains triple backticks', () => {
    const tricky = '/tmp/```/wx-todo-mcp';
    const prompt = buildMcpSetupPrompt(tricky);
    const json = buildMcpJsonConfig(tricky);
    expect(prompt).toContain('````json\n' + json + '\n````');
    expect(prompt).toContain('````toml\n' + buildMcpTomlConfig(tricky) + '\n````');
    expect(JSON.parse(json).mcpServers['wx-todo-studio'].command).toBe(tricky);
  });

  it('includes the socket pin only when it is safe and omits unsafe socket args entirely', () => {
    const socket = '/tmp/custom home/core.sock';
    const withSocket = buildMcpSetupPrompt(binary, socket);
    expect(withSocket).toContain('"--socket"');
    expect(withSocket).toContain(socket);
    expect(JSON.parse(buildMcpJsonConfig(binary, socket)).mcpServers['wx-todo-studio'].args).toEqual(['--socket', socket]);

    const withUnsafe = buildMcpSetupPrompt(binary, '/tmp/UNSAFE_SOCKET_ARG\n/core.sock');
    expect(withUnsafe).not.toContain('UNSAFE_SOCKET_ARG');
    expect(withUnsafe).toContain('"args": []');
    expect(withUnsafe).toContain('args = []');
  });
});
