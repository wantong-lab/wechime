import { beforeEach, describe, expect, it } from 'vitest';
import { MockCoreClient, type MockOptions } from '../api/mock';
import { setActiveProvider, type ApiProvider } from '../api/runtime';
import { setDesktopNotifier } from '../utils/notifications';
import {
  clampOpacity,
  clampZoom,
  parseRouteHash,
  resetAppStore,
  useAppStore,
} from './appStore';

function installMock(options: MockOptions = {}): MockCoreClient {
  const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false, ...options });
  const provider: ApiProvider = {
    mode: 'mock',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  };
  setActiveProvider(provider);
  return client;
}

async function waitFor(condition: () => boolean, timeoutMs = 2500): Promise<void> {
  const start = Date.now();
  while (!condition()) {
    if (Date.now() - start > timeoutMs) throw new Error('waitFor timed out');
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
}

async function bootMock(options: MockOptions = {}): Promise<MockCoreClient> {
  const client = installMock(options);
  await useAppStore.getState().bootstrap();
  return client;
}

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
});

describe('route parsing and clamping helpers', () => {
  it('parses hash routes', () => {
    expect(parseRouteHash('#/main')).toBe('main');
    expect(parseRouteHash('#/float')).toBe('float');
    expect(parseRouteHash('#/pill')).toBe('pill');
    expect(parseRouteHash('#/pill?x=1')).toBe('pill');
    expect(parseRouteHash('#/unknown')).toBeNull();
    expect(parseRouteHash('')).toBeNull();
  });

  it('clamps float opacity and zoom', () => {
    expect(clampOpacity(0.5)).toBe(0.85);
    expect(clampOpacity(1.5)).toBe(1);
    expect(clampOpacity(0.923)).toBe(0.92);
    expect(clampOpacity(Number.NaN)).toBe(1);
    expect(clampZoom(0.5)).toBe(0.85);
    expect(clampZoom(2)).toBe(1.25);
    expect(clampZoom(1.1)).toBe(1.1);
  });
});

describe('bootstrap in mock mode', () => {
  it('loads health, config, tasks, wechat status and sync runs', async () => {
    await bootMock();
    const state = useAppStore.getState();
    expect(state.providerMode).toBe('mock');
    expect(state.previewEnabled).toBe(true);
    expect(state.connected).toBe(true);
    expect(state.connectionError).toBeNull();
    expect(state.bootstrapped).toBe(true);
    expect(state.loading).toBe(false);
    expect(state.health).toMatchObject({ ok: true, wechatReady: true, keysCount: 6, decryptedDbs: 4 });
    expect(state.config).toMatchObject({ backend: 'ollama', apiKeySet: false, apiKeyMasked: '' });
    expect(state.tasks).toHaveLength(10);
    expect(state.wechat?.keys).toHaveLength(4);
    expect(state.syncRuns).toHaveLength(2);
    expect(state.lastSyncSummary?.runId).toBe('run_mock_002');
    expect(state.previewToggleAllowed).toBe(true);
  });

  it('is idempotent when called twice', async () => {
    const client = await bootMock();
    await useAppStore.getState().bootstrap();
    expect(useAppStore.getState().tasks).toHaveLength(10);
    const created = await client.createTask({ title: '外部创建' });
    expect(created.id).toBeTruthy();
  });
});

describe('filters and view navigation', () => {
  it('updates quick view, platform, chat and search state', async () => {
    await bootMock();
    const store = useAppStore.getState();
    store.setActiveView('settings');
    expect(useAppStore.getState().activeView).toBe('settings');

    store.setQuickView('high');
    let state = useAppStore.getState();
    expect(state.filter.quickView).toBe('high');
    expect(state.activeView).toBe('tasks');
    expect(state.filter.chat).toBeNull();

    store.setPlatform('wechat');
    state = useAppStore.getState();
    expect(state.filter.platform).toBe('wechat');
    expect(state.filter.chat).toBeNull();

    store.setChatFilter('项目交付群');
    expect(useAppStore.getState().filter).toMatchObject({ platform: 'wechat', chat: '项目交付群' });

    store.setSearchQuery('周报');
    expect(useAppStore.getState().filter.q).toBe('周报');

    store.setSort('deadline');
    expect(useAppStore.getState().sort).toBe('deadline');

    store.resetFilter();
    expect(useAppStore.getState().filter).toEqual({ quickView: 'all', platform: 'all', chat: null, q: '' });

    const tick = useAppStore.getState().composerFocusTick;
    store.focusComposer();
    expect(useAppStore.getState().activeView).toBe('tasks');
    expect(useAppStore.getState().composerFocusTick).toBe(tick + 1);
  });
});

describe('task mutations', () => {
  it('creates tasks, rejects empty titles and shows toasts', async () => {
    const client = await bootMock();
    const store = useAppStore.getState();

    expect(await store.createTask({ title: '   ' })).toBe(false);
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'warn' });
    expect(useAppStore.getState().tasks).toHaveLength(10);

    const ok = await store.createTask({ title: '提交周报', priority: 'high', deadlineRaw: '明天 18:00', detail: '含指标' });
    expect(ok).toBe(true);
    const state = useAppStore.getState();
    expect(state.tasks).toHaveLength(11);
    expect(state.tasks[0]).toMatchObject({ title: '提交周报', priority: 'high', platform: 'manual', detail: '含指标' });
    expect(state.tasks[0]?.deadline).not.toBeNull();
    expect(state.toasts.at(-1)).toMatchObject({ kind: 'success', text: '已添加待办' });
    expect(state.creatingTask).toBe(false);
    expect((await client.listTasks()).tasks).toHaveLength(11);
  });

  it('toggles task completion and priority', async () => {
    await bootMock();
    const store = useAppStore.getState();
    const target = store.tasks.find((task) => task.status === 'todo');
    expect(target).toBeDefined();

    expect(await store.toggleTaskStatus(target!.id)).toBe(true);
    let updated = useAppStore.getState().tasks.find((task) => task.id === target!.id);
    expect(updated?.status).toBe('done');
    expect(updated?.completedAt).not.toBeNull();
    expect(useAppStore.getState().updatingIds[target!.id]).toBe(false);

    expect(await store.toggleTaskStatus(target!.id)).toBe(true);
    updated = useAppStore.getState().tasks.find((task) => task.id === target!.id);
    expect(updated?.status).toBe('todo');
    expect(updated?.completedAt).toBeNull();

    expect(await store.setTaskPriority(target!.id, 'high')).toBe(true);
    expect(useAppStore.getState().tasks.find((task) => task.id === target!.id)?.priority).toBe('high');
    expect(await store.toggleTaskStatus('does-not-exist')).toBe(false);
  });

  it('deletes a task and clears completed tasks', async () => {
    await bootMock();
    const store = useAppStore.getState();
    const victim = store.tasks[0]!;
    expect(await store.deleteTask(victim.id)).toBe(true);
    expect(useAppStore.getState().tasks.some((task) => task.id === victim.id)).toBe(false);
    expect(useAppStore.getState().tasks).toHaveLength(9);

    const cleared = await useAppStore.getState().clearDone();
    expect(cleared).toBe(2);
    expect(useAppStore.getState().tasks.every((task) => task.status !== 'done')).toBe(true);
    expect(useAppStore.getState().tasks).toHaveLength(7);
    expect(await useAppStore.getState().clearDone()).toBe(0);
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'info' });
  });
});

describe('sync orchestration', () => {
  it('runs an incremental sync driven by mock SSE events', async () => {
    await bootMock();
    const store = useAppStore.getState();
    expect(await store.runSync('incremental')).toBe(true);
    expect(useAppStore.getState().syncing).toBe(true);
    expect(useAppStore.getState().syncProgress).not.toBeNull();

    await waitFor(() => !useAppStore.getState().syncing);
    const state = useAppStore.getState();
    expect(state.syncProgress).toBeNull();
    expect(state.tasks).toHaveLength(11);
    expect(state.syncRuns[0]).toMatchObject({ status: 'completed', tasksCreated: 1 });
    expect(state.lastSyncSummary?.tasksCreated).toBe(1);
    expect(state.toasts.some((toast) => toast.text.includes('同步完成'))).toBe(true);
  });

  it('rejects overlapping sync requests with a toast', async () => {
    await bootMock({ syncDurationMs: 40 });
    const store = useAppStore.getState();
    expect(await store.runSync('incremental')).toBe(true);
    expect(useAppStore.getState().syncing).toBe(true);
    expect(await useAppStore.getState().runSync('rescan', 3)).toBe(false);
    expect(useAppStore.getState().toasts.at(-1)?.text).toContain('已有同步任务进行中');
    await waitFor(() => !useAppStore.getState().syncing, 4000);
    expect(useAppStore.getState().lastSyncSummary?.mode).toBe('incremental');
  });

  it('surfaces sync start failures and resets state', async () => {
    const client = await bootMock();
    client.startSync = async () => {
      throw 'HTTP 409: {"error":"已有同步任务进行中"}';
    };
    expect(await useAppStore.getState().runSync('incremental')).toBe(false);
    expect(useAppStore.getState().syncing).toBe(false);
    expect(useAppStore.getState().syncProgress).toBeNull();
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'error' });
    expect(useAppStore.getState().toasts.at(-1)?.text).toContain('已有同步任务进行中');
  });
});

describe('config, WeChat and LLM actions', () => {
  it('saves config with write-only API key and never stores the raw key', async () => {
    await bootMock();
    const rawKey = 'sk-very-secret-9876';
    const saved = await useAppStore.getState().saveConfig({
      backend: 'deepseek',
      model: 'deepseek-chat',
      base_url: 'https://api.deepseek.com',
      interval_minutes: 10,
      quiet_hours_start: '22:00',
      quiet_hours_end: '07:30',
      max_sessions: 20,
      watch_sessions: ['项目交付群'],
      api_key: rawKey,
    });
    expect(saved?.apiKeySet).toBe(true);
    expect(saved?.apiKeyMasked).toBe('sk-****9876');
    const state = useAppStore.getState();
    expect(JSON.stringify(state.config)).not.toContain(rawKey);
    expect(JSON.stringify(state)).not.toContain(rawKey);
    expect(state.savingConfig).toBe(false);
    expect(state.toasts.at(-1)).toMatchObject({ kind: 'success', text: '配置已保存' });

    const result = await useAppStore.getState().testLlm();
    expect(result?.ok).toBe(true);
    expect(useAppStore.getState().llmTest?.latencyMs).toBe(142);
    expect(useAppStore.getState().testingLlm).toBe(false);
  });

  it('decrypts, imports legacy keys and validates manual keys', async () => {
    await bootMock();
    expect(await useAppStore.getState().decryptWechat(true)).toBe(true);
    expect(useAppStore.getState().wechatBusy).toBe(false);
    expect(useAppStore.getState().toasts.at(-1)?.text).toContain('已解密');

    expect(await useAppStore.getState().importLegacyKeys()).toBe(true);
    expect(useAppStore.getState().toasts.at(-1)?.text).toContain('导入 3 把');

    const bad = await useAppStore.getState().addWechatKey('bad-key');
    expect(bad.ok).toBe(false);
    const good = await useAppStore.getState().addWechatKey('abcdef0123456789'.repeat(4), 'wxid_x');
    expect(good.ok).toBe(true);
    expect(await useAppStore.getState().refreshWechat().then(() => useAppStore.getState().wechat?.keysCount)).toBe(7);
  });
});

describe('core event handling', () => {
  it('updates connection state from connection events', async () => {
    await bootMock();
    useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: false, reason: '核心服务未连接' } });
    let state = useAppStore.getState();
    expect(state.connected).toBe(false);
    expect(state.connectionError).toBe('核心服务未连接');

    useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: true } });
    state = useAppStore.getState();
    expect(state.connected).toBe(true);
    expect(state.connectionError).toBeNull();
  });

  it('refreshes data when the mock emits task/config/wechat change events', async () => {
    const client = await bootMock();
    // External (e.g. another window's) mutations still reach this window via events.
    await client.createTask({ title: '来自另一个窗口' });
    await waitFor(() => useAppStore.getState().tasks.length === 11);
    expect(useAppStore.getState().tasks.some((task) => task.title === '来自另一个窗口')).toBe(true);

    await client.updateConfig({ model: 'deepseek-chat', backend: 'deepseek' });
    await waitFor(() => useAppStore.getState().config?.model === 'deepseek-chat');
    expect(useAppStore.getState().config?.backend).toBe('deepseek');
  });

  it('updates float/pill visibility from window.visibility events', async () => {
    await bootMock();
    useAppStore.getState().handleCoreEvent({ type: 'window.visibility', payload: { label: 'float', visible: true } });
    expect(useAppStore.getState().floatVisible).toBe(true);
    useAppStore.getState().handleCoreEvent({ type: 'window.visibility', payload: { label: 'pill', visible: false } });
    expect(useAppStore.getState().pillVisible).toBe(false);
  });

  it('refreshes tasks and health when the current window is revealed', async () => {
    const client = await bootMock();
    let taskFetches = 0;
    let healthFetches = 0;
    const originalListTasks = client.listTasks.bind(client);
    const originalHealth = client.health.bind(client);
    client.listTasks = async (params) => {
      taskFetches += 1;
      return originalListTasks(params);
    };
    client.health = async () => {
      healthFetches += 1;
      return originalHealth();
    };

    useAppStore.setState({ route: 'float' });
    useAppStore.getState().handleCoreEvent({ type: 'window.visibility', payload: { label: 'float', visible: true } });
    expect(useAppStore.getState().floatVisible).toBe(true);
    await waitFor(() => taskFetches === 1 && healthFetches === 1);

    // Hiding this window or revealing another one must not refetch.
    useAppStore.getState().handleCoreEvent({ type: 'window.visibility', payload: { label: 'float', visible: false } });
    useAppStore.getState().handleCoreEvent({ type: 'window.visibility', payload: { label: 'pill', visible: true } });
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(taskFetches).toBe(1);
    expect(healthFetches).toBe(1);

    useAppStore.setState({ route: 'pill' });
    useAppStore.getState().handleCoreEvent({ type: 'window.visibility', payload: { label: 'pill', visible: true } });
    await waitFor(() => taskFetches === 2 && healthFetches === 2);
  });

  it('keeps task, progress and completion events in sync across main/float/pill routes', async () => {
    const client = await bootMock();
    const counts = { tasks: 0, runs: 0, health: 0 };
    const originalListTasks = client.listTasks.bind(client);
    const originalListRuns = client.listSyncRuns.bind(client);
    const originalHealth = client.health.bind(client);
    const baseTask = useAppStore.getState().tasks[0]!;

    for (const route of ['main', 'float', 'pill'] as const) {
      const expectedTask = { ...baseTask, id: `from_${route}`, title: `来自 ${route} 的刷新` };
      client.listTasks = async (params) => {
        counts.tasks += 1;
        const result = await originalListTasks(params);
        return { ...result, tasks: [expectedTask, ...result.tasks] };
      };
      client.listSyncRuns = async () => {
        counts.runs += 1;
        return originalListRuns();
      };
      client.health = async () => {
        counts.health += 1;
        return originalHealth();
      };
      counts.tasks = 0;
      counts.runs = 0;
      counts.health = 0;
      useAppStore.setState({ route });

      useAppStore.getState().handleCoreEvent({ type: 'task.changed', payload: { action: 'created' } });
      await waitFor(() => counts.tasks === 1 && useAppStore.getState().tasks[0]?.id === expectedTask.id);

      useAppStore.getState().handleCoreEvent({
        type: 'sync.progress',
        payload: { run_id: `run_${route}`, phase: 'extract', current: 2, total: 4, percent: 50 },
      });
      expect(useAppStore.getState().syncing).toBe(true);
      expect(useAppStore.getState().syncProgress).toMatchObject({
        runId: `run_${route}`,
        phase: 'extract',
        current: 2,
        total: 4,
        percent: 50,
      });

      useAppStore.getState().handleCoreEvent({
        type: 'sync.completed',
        payload: { run_id: `done_${route}`, mode: 'incremental', tasks_created: 1 },
      });
      expect(useAppStore.getState().syncing).toBe(false);
      expect(useAppStore.getState().syncProgress).toBeNull();
      expect(useAppStore.getState().lastSyncSummary).toMatchObject({
        runId: `done_${route}`,
        tasksCreated: 1,
      });
      await waitFor(() => counts.tasks === 2 && counts.runs === 1 && counts.health === 1);
    }
  });

  it('dismisses toasts and marks offline banner dismissal', async () => {
    await bootMock();
    useAppStore.getState().pushToast('info', '测试提示');
    const toast = useAppStore.getState().toasts.at(-1)!;
    expect(toast.text).toBe('测试提示');
    useAppStore.getState().dismissToast(toast.id);
    expect(useAppStore.getState().toasts.some((item) => item.id === toast.id)).toBe(false);
    useAppStore.getState().dismissOfflineBanner();
    expect(useAppStore.getState().offlineBannerDismissed).toBe(true);
  });
});

describe('v1.1 notifications, chat context and WeChat sessions', () => {
  it('dedupes sync alert notifications per task id and respects notifications_enabled', async () => {
    await bootMock();
    const sent: Array<{ title: string; body: string }> = [];
    setDesktopNotifier(async (title, body) => {
      sent.push({ title, body });
      return true;
    });
    const alert = (id: string, title: string) => ({
      id,
      title,
      priority: 'high',
      deadline: '明天 18:00',
      advance_bucket: 'advance',
      advance_badge: '提前 7 天',
      source_talker_name: '研究生通知群',
    });

    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_a', tasks_created: 2, alert_tasks: [alert('a1', '任务一'), alert('a2', '任务二')] },
    });
    expect(sent).toHaveLength(1);
    expect(sent[0]?.title).toBe('发现 2 条高优/临期微信待办');
    expect(sent[0]?.body).toContain('任务一');
    expect(sent[0]?.body).toContain('等 2 条');

    // Same task IDs in the same session must not trigger another notification.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_b', alert_tasks: [alert('a1', '任务一'), alert('a2', '任务二')] },
    });
    expect(sent).toHaveLength(1);

    // Only the unseen task ID is included in the next burst.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_c', alert_tasks: [alert('a1', '任务一'), alert('a3', '任务三')] },
    });
    expect(sent).toHaveLength(2);
    expect(sent[1]?.title).toBe('发现 1 条高优/临期微信待办');
    expect(sent[1]?.body).toContain('任务三');

    // Turning notifications off suppresses delivery.
    await useAppStore.getState().saveConfig({ notifications_enabled: false });
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_d', alert_tasks: [alert('a4', '任务四')] },
    });
    expect(sent).toHaveLength(2);

    // Re-enabling lets a previously suppressed task notify once.
    await useAppStore.getState().saveConfig({ notifications_enabled: true });
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_e', alert_tasks: [alert('a4', '任务四')] },
    });
    expect(sent).toHaveLength(3);
    expect(sent[2]?.body).toContain('任务四');
  });

  it('only fires native sync alerts from the main window route', async () => {
    await bootMock();
    const sent: Array<{ title: string; body: string }> = [];
    setDesktopNotifier(async (title, body) => {
      sent.push({ title, body });
      return true;
    });
    const payload = {
      run_id: 'run_float',
      alert_tasks: [
        {
          id: 'f1',
          title: '浮窗不应重复通知',
          priority: 'high',
          deadline: '明天 18:00',
          advance_bucket: 'advance',
          advance_badge: '提前',
          source_talker_name: '项目交付群',
        },
      ],
    };
    useAppStore.setState({ route: 'float' });
    useAppStore.getState().handleCoreEvent({ type: 'sync.completed', payload });
    expect(sent).toHaveLength(0);

    useAppStore.setState({ route: 'main' });
    useAppStore.getState().handleCoreEvent({ type: 'sync.completed', payload });
    expect(sent).toHaveLength(1);
    expect(sent[0]?.body).toContain('浮窗不应重复通知');
  });

  it('sends a test notification and reports unavailable transports', async () => {
    await bootMock();
    const sent: Array<{ title: string; body: string }> = [];
    setDesktopNotifier(async (title, body) => {
      sent.push({ title, body });
      return true;
    });
    expect(await useAppStore.getState().sendTestNotification()).toBe(true);
    expect(sent).toHaveLength(1);
    expect(sent[0]?.title).toContain('系统通知测试');
    expect(useAppStore.getState().toasts.at(-1)?.text).toContain('已发送测试系统通知');
    expect(useAppStore.getState().sendingTestNotification).toBe(false);

    setDesktopNotifier(null);
    expect(await useAppStore.getState().sendTestNotification()).toBe(false);
    expect(useAppStore.getState().toasts.at(-1)?.text).toContain('无法发送系统通知');
  });

  it('loads WeChat sessions for the picker and manages context modal state', async () => {
    await bootMock();
    await useAppStore.getState().refreshWechatSessions({ limit: 80 });
    const state = useAppStore.getState();
    expect(state.sessionsLoading).toBe(false);
    expect(state.sessionsError).toBeNull();
    expect(state.sessionsAvailable).toBe(true);
    expect(state.wechatSessions.length).toBeGreaterThan(0);
    expect(state.wechatSessions.some((session) => session.isGroup)).toBe(true);

    const task = state.tasks.find((item) => item.platform === 'wechat')!;
    useAppStore.getState().openTaskContext(task);
    expect(useAppStore.getState().contextTask?.id).toBe(task.id);
    useAppStore.getState().closeTaskContext();
    expect(useAppStore.getState().contextTask).toBeNull();
  });

  it('surfaces session list failures gracefully', async () => {
    const client = await bootMock();
    client.listWechatSessions = async () => {
      throw 'HTTP 500: {"error":"会话读取失败"}';
    };
    await useAppStore.getState().refreshWechatSessions({ limit: 80 });
    expect(useAppStore.getState().sessionsError).toBe('会话读取失败');
    expect(useAppStore.getState().sessionsLoading).toBe(false);
    expect(useAppStore.getState().sessionsAvailable).toBe(true);
  });
});

describe('window + float preference actions', () => {
  it('tracks visibility and persists float prefs', async () => {
    await bootMock();
    const store = useAppStore.getState();
    expect(useAppStore.getState().floatVisible).toBe(false);
    expect(useAppStore.getState().pillVisible).toBe(true);

    await store.openFloat();
    expect(useAppStore.getState().floatVisible).toBe(true);
    await store.toggleFloat();
    expect(useAppStore.getState().floatVisible).toBe(false);
    await store.toggleFloat();
    expect(useAppStore.getState().floatVisible).toBe(true);

    await store.restoreFromPill();
    expect(useAppStore.getState().floatVisible).toBe(true);
    expect(useAppStore.getState().pillVisible).toBe(false);

    await store.showPill();
    expect(useAppStore.getState().pillVisible).toBe(true);
    await store.togglePill();
    expect(useAppStore.getState().pillVisible).toBe(false);
    await store.hideFloat();
    expect(useAppStore.getState().floatVisible).toBe(false);

    await store.setFloatPinned(false);
    store.setFloatOpacity(0.6);
    store.setFloatZoom(2);
    expect(useAppStore.getState().floatPinned).toBe(false);
    expect(useAppStore.getState().floatOpacity).toBe(0.85);
    expect(useAppStore.getState().floatZoom).toBe(1.25);
    const persisted = JSON.parse(localStorage.getItem('wx-todo-studio:float-prefs') ?? '{}');
    expect(persisted).toEqual({ pinned: false, opacity: 0.85, zoom: 1.25 });

    await useAppStore.getState().windowCloseOrHide('float');
    expect(useAppStore.getState().floatVisible).toBe(false);
    await useAppStore.getState().windowMinimize('main');
    expect(useAppStore.getState().toasts.at(-1)?.text).toContain('预览模式');
  });
});

describe('dev preview toggle', () => {
  it('switches to live core (offline in tests) and back to mock gracefully', async () => {
    await bootMock();
    await useAppStore.getState().setPreviewMode(false);
    await waitFor(() => !useAppStore.getState().loading);
    let state = useAppStore.getState();
    expect(state.providerMode).toBe('live');
    expect(state.previewEnabled).toBe(false);
    expect(state.tasks).toEqual([]);
    expect(state.connected).toBe(false);
    expect(state.connectionError).toBeTruthy();
    expect(state.bootstrapped).toBe(true);
    expect(localStorage.getItem('wx-todo-studio:preview-mode')).toBe('live');

    // Inject a fast mock before toggling back so the test does not wait on browser defaults.
    await useAppStore.getState().setPreviewMode(true);
    await waitFor(() => useAppStore.getState().tasks.length === 10);
    state = useAppStore.getState();
    expect(state.providerMode).toBe('mock');
    expect(state.connected).toBe(true);
    expect(localStorage.getItem('wx-todo-studio:preview-mode')).toBe('mock');
  });
});
