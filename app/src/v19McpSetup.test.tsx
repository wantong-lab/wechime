import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { App } from './App';
import { MOCK_MCP_BINARY_PATH, MockCoreClient } from './api/mock';
import { setActiveProvider, type ApiProvider } from './api/runtime';
import type { CoreHostStatus } from './api/types';
import { resetAppStore, useAppStore } from './stores/appStore';
import { buildMcpJsonConfig, buildMcpSetupPrompt } from './utils/mcpPrompt';

let clipboardWrites: string[] = [];
let originalClipboardDescriptor: PropertyDescriptor | undefined;

function installFastMock(): MockCoreClient {
  const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
  const provider: ApiProvider = {
    mode: 'mock',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  };
  setActiveProvider(provider);
  return client;
}

async function bootMock(): Promise<MockCoreClient> {
  const client = installFastMock();
  useAppStore.getState().setRoute('main');
  await act(async () => {
    await useAppStore.getState().bootstrap();
  });
  return client;
}

function liveHostStatus(overrides: Partial<CoreHostStatus> = {}): CoreHostStatus {
  return {
    socketPath: '/tmp/home/core.sock',
    socketReachable: true,
    sidecarState: 'running',
    appVersion: '1.9.0',
    coreVersion: '1.9.0',
    home: '/tmp/home',
    mcpBinaryPath: null,
    mcpBinaryAvailable: false,
    mcpSocketArg: null,
    ...overrides,
  };
}

async function renderSystemTab(): Promise<HTMLElement> {
  const { container } = render(<App />);
  await waitFor(() => expect(container.querySelectorAll('.qq-task-card').length).toBeGreaterThanOrEqual(1));
  fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
  await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
  fireEvent.click(container.querySelector('[data-settings-tab="system"]') as HTMLButtonElement);
  await waitFor(() => expect(container.querySelector('[data-testid="mcp-setup-card"]')).toBeTruthy());
  return container;
}

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
  clipboardWrites = [];
  originalClipboardDescriptor = Object.getOwnPropertyDescriptor(navigator, 'clipboard');
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: {
      writeText: async (text: string) => {
        clipboardWrites.push(text);
      },
    },
  });
});

afterEach(() => {
  if (originalClipboardDescriptor) Object.defineProperty(navigator, 'clipboard', originalClipboardDescriptor);
  else delete (navigator as unknown as Record<string, unknown>).clipboard;
});

describe('v1.9 Settings AI MCP setup prompt', () => {
  it('renders ready state, truncated path, copy actions and a collapsed prompt preview in mock mode', async () => {
    await bootMock();
    const container = await renderSystemTab();
    const card = container.querySelector('[data-testid="mcp-setup-card"]') as HTMLElement;
    expect(card).toBeTruthy();

    expect(within(card).getByRole('heading', { name: 'AI 工具接入（MCP）' })).toBeTruthy();
    expect(card.textContent).toContain('已就绪');
    expect(card.textContent).toContain('wx-todo-studio');

    const pathCode = card.querySelector('.qq-mcp-path') as HTMLElement;
    expect(pathCode.textContent).toBe(MOCK_MCP_BINARY_PATH);
    expect(pathCode.getAttribute('title')).toBe(MOCK_MCP_BINARY_PATH);

    const expectedPrompt = buildMcpSetupPrompt(MOCK_MCP_BINARY_PATH, null);
    const details = card.querySelector('details.qq-mcp-details') as HTMLDetailsElement;
    expect(details).toBeTruthy();
    expect(details.open).toBe(false);
    expect(details.querySelector('summary')?.textContent).toBe('查看提示词内容');
    expect(details.querySelector('pre.qq-mcp-preview')?.textContent).toBe(expectedPrompt);

    const promptButton = within(card).getByRole('button', { name: '复制 AI 配置提示词' }) as HTMLButtonElement;
    const jsonButton = within(card).getByRole('button', { name: '复制 JSON 配置' }) as HTMLButtonElement;
    expect(promptButton.disabled).toBe(false);
    expect(jsonButton.disabled).toBe(false);

    fireEvent.click(promptButton);
    await waitFor(() => expect(clipboardWrites).toHaveLength(1));
    expect(clipboardWrites[0]).toBe(expectedPrompt);
    await waitFor(() =>
      expect(useAppStore.getState().toasts.at(-1)).toMatchObject({
        kind: 'success',
        text: '已复制 AI 配置提示词，发送给你的 AI 即可配置',
      }),
    );
    expect(within(card).getByRole('button', { name: '已复制提示词' })).toBeTruthy();

    fireEvent.click(jsonButton);
    await waitFor(() => expect(clipboardWrites).toHaveLength(2));
    expect(clipboardWrites[1]).toBe(buildMcpJsonConfig(MOCK_MCP_BINARY_PATH, null));
    await waitFor(() =>
      expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'success', text: '已复制 MCP JSON 配置' }),
    );
    expect(within(card).getByRole('button', { name: '已复制 JSON' })).toBeTruthy();

    // AGENTS.md Section 4: no rule walls / textareas in the system tab.
    expect(container.querySelectorAll('textarea')).toHaveLength(0);
  });

  it('shows unavailable state and disables copy actions when the live host has no MCP binary', async () => {
    await bootMock();
    await act(async () => {
      useAppStore.setState({
        providerMode: 'live',
        hostStatus: liveHostStatus({ mcpBinaryPath: null, mcpBinaryAvailable: false, mcpSocketArg: null }),
      });
    });
    const container = await renderSystemTab();
    const card = container.querySelector('[data-testid="mcp-setup-card"]') as HTMLElement;

    expect(card.textContent).toContain('未检测到程序');
    expect(card.textContent).not.toContain('已就绪');
    const pathCode = card.querySelector('.qq-mcp-path') as HTMLElement;
    expect(pathCode.textContent).toBe('未检测到 wx-todo-mcp');
    expect(pathCode.getAttribute('title')).toBe('');

    const promptButton = within(card).getByRole('button', { name: '复制 AI 配置提示词' }) as HTMLButtonElement;
    const jsonButton = within(card).getByRole('button', { name: '复制 JSON 配置' }) as HTMLButtonElement;
    expect(promptButton.disabled).toBe(true);
    expect(jsonButton.disabled).toBe(true);
    expect(card.querySelector('details.qq-mcp-details')).toBeNull();
  });

  it('passes the pinned socket arg from live host status into the copied prompt', async () => {
    await bootMock();
    const binary = '/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp';
    const socketArg = '/tmp/custom home/core.sock';
    await act(async () => {
      useAppStore.setState({
        providerMode: 'live',
        hostStatus: liveHostStatus({
          mcpBinaryPath: binary,
          mcpBinaryAvailable: true,
          mcpSocketArg: socketArg,
        }),
      });
    });
    const container = await renderSystemTab();
    const card = container.querySelector('[data-testid="mcp-setup-card"]') as HTMLElement;
    expect(card.textContent).toContain('已就绪');
    const expectedPrompt = buildMcpSetupPrompt(binary, socketArg);
    expect(card.querySelector('pre.qq-mcp-preview')?.textContent).toBe(expectedPrompt);
    expect(expectedPrompt).toContain('--socket');
    expect(expectedPrompt).toContain(socketArg);

    fireEvent.click(within(card).getByRole('button', { name: '复制 AI 配置提示词' }));
    await waitFor(() => expect(clipboardWrites).toHaveLength(1));
    expect(clipboardWrites[0]).toBe(expectedPrompt);
  });
});
