import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { App } from './App';
import { TauriCoreClient } from './api/client';
import { MOCK_MCP_BINARY_PATH, MockCoreClient } from './api/mock';
import { setActiveProvider, type ApiProvider } from './api/runtime';
import type { CoreHostStatus, InvokeFn } from './api/types';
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

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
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

describe('v1.9 MCP setup async race & disposal regressions', () => {
  it('drops an in-flight live coreStatus response after switching to mock mode', async () => {
    const liveStatusDeferred = deferred<CoreHostStatus>();
    let coreStatusCalls = 0;
    const invoke: InvokeFn = async <T,>(cmd: string) => {
      if (cmd === 'core_status') {
        coreStatusCalls += 1;
        return (await liveStatusDeferred.promise) as T;
      }
      if (cmd === 'core_request') {
        return null as T;
      }
      return null as T;
    };
    const liveClient = new TauriCoreClient(invoke);
    setActiveProvider({
      mode: 'live',
      client: liveClient,
      subscribe: () => () => undefined,
      dispose: () => undefined,
    });
    useAppStore.setState({
      providerMode: 'live',
      previewEnabled: false,
      previewToggleAllowed: true,
    });

    void useAppStore.getState().bootstrap();
    await waitFor(() => expect(coreStatusCalls).toBe(1), { timeout: 4000 });
    expect(useAppStore.getState().hostStatus).toBeNull();

    // Switch to mock while the live coreStatus() promise is still pending.
    await act(async () => {
      await useAppStore.getState().setPreviewMode(true);
    });
    expect(useAppStore.getState().providerMode).toBe('mock');
    const mockHost = useAppStore.getState().hostStatus;
    expect(mockHost?.mcpBinaryPath).toBe(MOCK_MCP_BINARY_PATH);
    expect(mockHost?.mcpSocketArg).toBeNull();

    // Resolve the stale live request after the switch: it must be dropped.
    await act(async () => {
      liveStatusDeferred.resolve(
        liveHostStatus({
          socketPath: '/tmp/stale-live.sock',
          mcpBinaryPath: '/Applications/StaleLive.app/Contents/MacOS/wx-todo-mcp',
          mcpBinaryAvailable: true,
          mcpSocketArg: '/tmp/stale-live/core.sock',
        }),
      );
      await Promise.resolve();
      await new Promise((resolve) => setTimeout(resolve, 20));
    });

    const after = useAppStore.getState();
    expect(after.providerMode).toBe('mock');
    expect(after.hostStatus?.mcpBinaryPath).toBe(MOCK_MCP_BINARY_PATH);
    expect(after.hostStatus?.mcpSocketArg).toBeNull();
    expect(after.hostStatus?.socketPath).toBe('/mock/core.sock');
  });

  it('settles a pending MockCoreClient coreStatus() promptly when disposed', async () => {
    const client = new MockCoreClient({ latencyMs: 5000, syncDurationMs: 0, persist: false, broadcast: false });
    const pending = client.coreStatus();
    const started = Date.now();
    client.dispose();

    const outcome = await Promise.race([
      pending.then(
        () => ({ kind: 'resolved' as const }),
        (error: unknown) => ({ kind: 'rejected' as const, message: error instanceof Error ? error.message : String(error) }),
      ),
      new Promise<{ kind: 'timeout' }>((resolve) => setTimeout(() => resolve({ kind: 'timeout' }), 300)),
    ]);
    expect(outcome.kind).toBe('rejected');
    if (outcome.kind === 'rejected') {
      expect(outcome.message).toBe('Mock client disposed');
    }
    expect(Date.now() - started).toBeLessThan(300);
  });

  it('keeps sessionsLoading settled across a same-provider offline retry bootstrap()', async () => {
    let sessionCalls = 0;
    const firstSessionsDeferred = deferred<unknown>();
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      if (cmd === 'core_status') {
        throw 'CORE_UNAVAILABLE: offline';
      }
      if (cmd === 'core_request') {
        const path = String(args?.path ?? '');
        if (path.startsWith('/v1/wechat/sessions')) {
          sessionCalls += 1;
          if (sessionCalls === 1) {
            return (await firstSessionsDeferred.promise) as T;
          }
          return { available: true, sessions: [] } as T;
        }
        throw 'CORE_UNAVAILABLE: offline';
      }
      throw 'CORE_UNAVAILABLE: offline';
    };
    const liveClient = new TauriCoreClient(invoke);
    setActiveProvider({
      mode: 'live',
      client: liveClient,
      subscribe: () => () => undefined,
      dispose: () => undefined,
    });
    useAppStore.setState({
      providerMode: 'live',
      previewEnabled: false,
      previewToggleAllowed: true,
    });

    const firstSessions = useAppStore.getState().refreshWechatSessions({ limit: 80 });
    await waitFor(() => expect(sessionCalls).toBe(1), { timeout: 4000 });
    expect(useAppStore.getState().sessionsLoading).toBe(true);

    // Same live provider: offline retry bootstrap must not invalidate the
    // in-flight session fetch or leave sessionsLoading stuck true.
    await act(async () => {
      await useAppStore.getState().bootstrap(true);
    });
    expect(useAppStore.getState().sessionsLoading).toBe(true);

    await act(async () => {
      firstSessionsDeferred.resolve({ available: true, sessions: [] });
      await firstSessions;
    });
    await waitFor(() => expect(useAppStore.getState().sessionsLoading).toBe(false));
    expect(useAppStore.getState().sessionsAvailable).toBe(true);

    await act(async () => {
      await useAppStore.getState().refreshWechatSessions({ limit: 80 });
    });
    expect(sessionCalls).toBe(2);
    expect(useAppStore.getState().sessionsLoading).toBe(false);
  });

  it('drops a pending mock createTask after switching to live without adding it or toasting success', async () => {
    const mock = new MockCoreClient({ latencyMs: 5000, syncDurationMs: 0, persist: false, broadcast: false });
    setActiveProvider({
      mode: 'mock',
      client: mock,
      subscribe: (onEvent) => mock.subscribe(onEvent),
      dispose: () => mock.dispose(),
    });
    useAppStore.setState({
      providerMode: 'mock',
      previewEnabled: true,
      previewToggleAllowed: true,
    });

    const createdTitle = '不应进入实时列表的待办';
    const pendingCreate = useAppStore.getState().createTask({ title: createdTitle });
    await waitFor(() => expect(useAppStore.getState().creatingTask).toBe(true));

    // Switch to the offline live provider while the mock createTask is pending.
    await act(async () => {
      await useAppStore.getState().setPreviewMode(false);
    });
    expect(useAppStore.getState().providerMode).toBe('live');
    expect(useAppStore.getState().creatingTask).toBe(false);

    const outcome = await Promise.race([
      pendingCreate.then((value) => ({ kind: 'settled' as const, value })),
      new Promise<{ kind: 'timeout' }>((resolve) => setTimeout(() => resolve({ kind: 'timeout' }), 500)),
    ]);
    expect(outcome.kind).toBe('settled');
    if (outcome.kind === 'settled') {
      expect(outcome.value).toBe(false);
    }

    const state = useAppStore.getState();
    expect(state.creatingTask).toBe(false);
    expect(state.tasks).toEqual([]);
    expect(state.tasks.some((task) => task.title === createdTitle)).toBe(false);
    expect(state.toasts.some((toast) => toast.kind === 'success')).toBe(false);
    expect(state.toasts.some((toast) => toast.text.includes('已添加待办'))).toBe(false);
    expect(state.toasts.some((toast) => toast.text.includes('添加失败'))).toBe(false);
  });

  it('rejects a zero-latency createTask disposed synchronously without mutating or persisting', async () => {
    const storageKey = 'wx-todo-studio:mock:v2';
    const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    const persistedBefore = localStorage.getItem(storageKey);
    expect(persistedBefore).toBeTruthy();

    const pending = client.createTask({ title: '同步销毁不应写入' });
    client.dispose();

    const outcome = await Promise.race([
      pending.then(
        () => ({ kind: 'resolved' as const }),
        (error: unknown) => ({ kind: 'rejected' as const, message: error instanceof Error ? error.message : String(error) }),
      ),
      new Promise<{ kind: 'timeout' }>((resolve) => setTimeout(() => resolve({ kind: 'timeout' }), 300)),
    ]);
    expect(outcome.kind).toBe('rejected');
    if (outcome.kind === 'rejected') {
      expect(outcome.message).toBe('Mock client disposed');
    }
    expect(localStorage.getItem(storageKey)).toBe(persistedBefore);
    expect(localStorage.getItem(storageKey) ?? '').not.toContain('同步销毁不应写入');
  });

  it('rejects other zero-latency mutators disposed synchronously without persisting', async () => {
    const storageKey = 'wx-todo-studio:mock:v2';
    const mutators: Array<[string, (client: MockCoreClient) => Promise<unknown>]> = [
      ['updateTask', (client) => client.updateTask('tsk_mock_missing', { title: 'x' })],
      ['deleteTask', (client) => client.deleteTask('tsk_mock_missing')],
      ['clearDone', (client) => client.clearDone()],
      ['bulkTasks', (client) => client.bulkTasks(['tsk_mock_missing'], 'done')],
      ['dismissTask', (client) => client.dismissTask('tsk_mock_missing')],
      ['restoreTask', (client) => client.restoreTask({ title: '不应恢复' })],
      ['updateConfig', (client) => client.updateConfig({ enabled: false })],
    ];
    for (const [name, run] of mutators) {
      localStorage.clear();
      const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
      const persistedBefore = localStorage.getItem(storageKey);
      const pending = run(client);
      client.dispose();
      await expect(pending, name).rejects.toThrow('Mock client disposed');
      expect(localStorage.getItem(storageKey), name).toBe(persistedBefore);
    }
  });

  it('drops stale toast and never reloads mock tasks when reset follows setPreviewMode synchronously', async () => {
    await bootMock();
    expect(useAppStore.getState().tasks.length).toBeGreaterThan(0);

    const pending = useAppStore.getState().setPreviewMode(false);
    resetAppStore();
    await pending;
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 250));
    });

    const state = useAppStore.getState();
    expect(state.providerMode).toBe('mock');
    expect(state.toasts).toEqual([]);
    expect(state.tasks).toEqual([]);
    expect(state.bootstrapped).toBe(false);
  });

  it('resets transient busy flags on provider switch', async () => {
    await bootMock();
    useAppStore.setState({
      creatingTask: true,
      loading: true,
      clearingDone: true,
      savingConfig: true,
      syncingReminders: true,
      testingLlm: true,
      wechatBusy: true,
      bulkBusy: true,
      undoing: true,
      sendingTestNotification: true,
      syncing: true,
      sessionsLoading: true,
      hostStatus: liveHostStatus(),
    });

    await act(async () => {
      await useAppStore.getState().setPreviewMode(false);
    });

    const state = useAppStore.getState();
    expect(state.creatingTask).toBe(false);
    expect(state.loading).toBe(false);
    expect(state.clearingDone).toBe(false);
    expect(state.savingConfig).toBe(false);
    expect(state.syncingReminders).toBe(false);
    expect(state.testingLlm).toBe(false);
    expect(state.wechatBusy).toBe(false);
    expect(state.bulkBusy).toBe(false);
    expect(state.undoing).toBe(false);
    expect(state.sendingTestNotification).toBe(false);
    expect(state.syncing).toBe(false);
    expect(state.sessionsLoading).toBe(false);
    expect(state.hostStatus).toBeNull();
  });
});
