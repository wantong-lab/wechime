import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { TauriCoreClient } from './api/client';
import { normalizeSyncProgressEvent } from './api/events';
import { MockCoreClient } from './api/mock';
import {
  normalizeBulkResult,
  normalizeConfig,
  normalizeHealth,
  normalizeSelfRoleProfile,
  normalizeSyncCompleted,
  normalizeSyncProgress,
  normalizeTaskList,
} from './api/normalize';
import { setActiveProvider } from './api/runtime';
import type { HealthResponse, InvokeFn, Task, TaskListResponse } from './api/types';
import { resetAppStore, useAppStore, type RouteName } from './stores/appStore';
import { toggleIgnoreSessionEntry, toggleWatchSessionEntry } from './utils/sessions';
import { taskToRestoreInput, toUnixSeconds } from './utils/tasks';

function installFastMock(): MockCoreClient {
  const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
  setActiveProvider({
    mode: 'mock',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  });
  return client;
}

function renderRoute(route: RouteName) {
  window.location.hash = `#/${route}`;
  useAppStore.getState().setRoute(route);
  return render(<App />);
}

function makeTask(overrides: Partial<Task> & { id: string }): Task {
  return {
    title: `任务 ${overrides.id}`,
    detail: '',
    status: 'todo',
    priority: 'normal',
    platform: 'manual',
    chatId: null,
    chatName: null,
    senderName: null,
    deadline: null,
    deadlineRaw: null,
    leadDays: 0,
    leadDeadline: null,
    urgency: null,
    createdAt: '2026-12-23T02:00:00.000Z',
    updatedAt: '2026-12-23T02:00:00.000Z',
    completedAt: null,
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

async function bootStore(client?: MockCoreClient): Promise<MockCoreClient> {
  const active = client ?? installFastMock();
  useAppStore.getState().setRoute('main');
  await act(async () => {
    await useAppStore.getState().bootstrap();
  });
  return active;
}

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

function assertCleanCopy(root: ParentNode = document.body): void {
  const chunks: string[] = [root.textContent ?? ''];
  if (root instanceof Element) chunks.push(root.innerHTML);
  root.querySelectorAll('*').forEach((element) => {
    for (const attribute of ['title', 'placeholder', 'aria-label', 'alt']) {
      const value = element.getAttribute(attribute);
      if (value) chunks.push(value);
    }
  });
  const joined = chunks.join('\n');
  for (const pattern of FORBIDDEN_COPY) {
    expect(joined, `forbidden copy matched ${pattern}`).not.toMatch(pattern);
  }
}

/** UI tests run under parallel worker load; give React/jsdom tests a generous ceiling. */
function uiIt(name: string, fn: () => Promise<void>): void {
  it(name, fn, 30_000);
}

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
  installFastMock();
});

describe('v1.7 selfRoleProfile normalization & wire contract', () => {
  it('trims, normalizes newlines, strips control characters and clamps to 300 runes', () => {
    expect(normalizeSelfRoleProfile(null)).toBe('');
    expect(normalizeSelfRoleProfile('   ')).toBe('');
    expect(normalizeSelfRoleProfile('  安全售后工程师\r\n负责告警排查\u0000\u0007  ')).toBe(
      '安全售后工程师\n负责告警排查',
    );
    const long = '角'.repeat(320);
    const normalized = normalizeSelfRoleProfile(long);
    expect(Array.from(normalized)).toHaveLength(300);
    expect(normalized).toBe('角'.repeat(300));
    const emoji = '😀'.repeat(305);
    expect(Array.from(normalizeSelfRoleProfile(emoji))).toHaveLength(300);
  });

  it('normalizes snake_case / camelCase config fields and defaults to an empty string', () => {
    expect(normalizeConfig({}).selfRoleProfile).toBe('');
    expect(normalizeConfig({ self_role_profile: '  安全售后  ' }).selfRoleProfile).toBe('安全售后');
    expect(normalizeConfig({ selfRoleProfile: '  工程师\n负责续期  ' }).selfRoleProfile).toBe('工程师\n负责续期');
    expect(Array.from(normalizeConfig({ self_role_profile: '长'.repeat(350) }).selfRoleProfile)).toHaveLength(300);
  });

  it('TauriCoreClient serializes selfRoleProfile as self_role_profile on PUT /v1/config', async () => {
    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      if (args?.method === 'GET') {
        return { self_role_profile: ' 服务工程师 ' } as T;
      }
      return { self_role_profile: (args?.body as Record<string, unknown>)?.self_role_profile } as T;
    };
    const client = new TauriCoreClient(invoke);

    const fetched = await client.getConfig();
    expect(fetched.selfRoleProfile).toBe('服务工程师');

    const saved = await client.updateConfig({ model: 'qwen2.5:14b', selfRoleProfile: '安全售后工程师' });
    expect(saved.selfRoleProfile).toBe('安全售后工程师');
    const putCall = calls.find((call) => call.args?.method === 'PUT');
    expect(putCall?.args?.body).toEqual({ model: 'qwen2.5:14b', self_role_profile: '安全售后工程师' });
    const body = putCall?.args?.body as Record<string, unknown>;
    expect('selfRoleProfile' in body).toBe(false);
  });

  it('MockCoreClient and appStore.saveConfig normalize and persist selfRoleProfile', async () => {
    const mock = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
    expect((await mock.getConfig()).selfRoleProfile).toBe('');
    const saved = await mock.updateConfig({ selfRoleProfile: `  ${'角'.repeat(310)}\r\n  ` });
    expect(saved.selfRoleProfile).toBe('角'.repeat(300));
    expect((await mock.getConfig()).selfRoleProfile).toBe('角'.repeat(300));
    mock.dispose();

    const client = await bootStore();
    const result = await useAppStore.getState().saveConfig({ selfRoleProfile: '  安全售后工程师  ' });
    expect(result?.selfRoleProfile).toBe('安全售后工程师');
    expect(useAppStore.getState().config?.selfRoleProfile).toBe('安全售后工程师');
    expect((await client.getConfig()).selfRoleProfile).toBe('安全售后工程师');
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'success', text: '配置已保存' });
  });
});

describe('v1.7 manual task Undo restore snapshot (#02)', () => {
  it('never sends ISO source_time and emits integer Unix seconds for created_at / completed_at', () => {
    const manual = makeTask({
      id: 'manual_1',
      platform: 'manual',
      status: 'done',
      sourceTime: '2026-12-24T10:00:00.000Z',
      sourceAccount: 'wxid_account_1',
      deadlineDate: '2026-12-30',
      createdAt: '2026-12-23T02:00:00.000Z',
      completedAt: '2026-12-24T04:00:00.000Z',
    });
    const snapshot = taskToRestoreInput(manual);
    expect('source_time' in snapshot).toBe(false);
    expect(snapshot.created_at).toBe(toUnixSeconds(manual.createdAt));
    expect(snapshot.completed_at).toBe(toUnixSeconds(manual.completedAt));
    expect(snapshot.created_at).toBe(1797991200);
    expect(snapshot.completed_at).toBe(1798084800);
    expect(snapshot.source_account).toBe('wxid_account_1');
    expect(snapshot.deadline_date).toBe('2026-12-30');

    // Legacy ISO / zero blank anchors are omitted rather than forwarded as strings.
    expect('source_time' in taskToRestoreInput(makeTask({ id: 'm2', sourceTime: '0001-01-01T00:00:00Z' }))).toBe(
      false,
    );
    expect('source_time' in taskToRestoreInput(makeTask({ id: 'm3', sourceTime: 0 }))).toBe(false);
  });

  it('forwards numeric / epoch-string source_time as integer seconds', () => {
    expect(taskToRestoreInput(makeTask({ id: 'n1', sourceTime: 1798020000 })).source_time).toBe(1798020000);
    expect(taskToRestoreInput(makeTask({ id: 'n2', sourceTime: '1798020000' })).source_time).toBe(1798020000);
    expect(taskToRestoreInput(makeTask({ id: 'n3', sourceTime: '1798020000000' })).source_time).toBe(1798020000);
    expect(taskToRestoreInput(makeTask({ id: 'n4', createdAt: null, completedAt: null }))).not.toHaveProperty(
      'created_at',
    );
    expect('source_time' in taskToRestoreInput(makeTask({ id: 'n5' }))).toBe(false);
  });

  it('mock restoreTask accepts a manual snapshot without source_time and preserves account/deadline_date', async () => {
    const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
    const original = makeTask({ id: 'manual_src', platform: 'manual', title: '手动待办' });
    const snapshot = taskToRestoreInput(original);
    expect('source_time' in snapshot).toBe(false);
    const restored = await client.restoreTask({
      ...snapshot,
      source_account: 'wxid_account_2',
      deadline_date: '2026-12-31',
      completed_at: 1798084800,
      status: 'done',
    });
    expect(restored.platform).toBe('manual');
    expect(restored.sourceTime).toBeNull();
    expect(restored.sourceAccount).toBe('wxid_account_2');
    expect(restored.deadlineDate).toBe('2026-12-31');
    expect(restored.completedAt).toBe(new Date(1798084800 * 1000).toISOString());
    client.dispose();
  });

  it('deleting and undoing a manual task succeeds without leaking a string source_time', async () => {
    const client = await bootStore();
    const restoreSpy = vi.spyOn(client, 'restoreTask');
    const manual = useAppStore.getState().tasks.find((task) => task.platform === 'manual' && task.status === 'todo');
    expect(manual).toBeTruthy();
    const before = useAppStore.getState().tasks.length;
    await act(async () => {
      await useAppStore.getState().deleteTask(manual!.id);
    });
    const entry = useAppStore.getState().undoEntry;
    expect(entry?.kind).toBe('restore');
    if (entry?.kind === 'restore') {
      expect('source_time' in entry.snapshots[0]!).toBe(false);
      expect(typeof entry.snapshots[0]!.created_at).toBe('number');
    }
    const undone = await act(async () => await useAppStore.getState().undoLast());
    expect(undone).toBe(true);
    expect(restoreSpy).toHaveBeenCalledTimes(1);
    const snapshotArg = restoreSpy.mock.calls[0]?.[0];
    expect('source_time' in (snapshotArg ?? {})).toBe(false);
    expect(useAppStore.getState().tasks).toHaveLength(before);
    expect(useAppStore.getState().toasts.some((toast) => toast.kind === 'error' && toast.text.includes('撤销失败'))).toBe(
      false,
    );
  });
});

describe('v1.7 done_total & clear-done confirmation (#01)', () => {
  it('normalizes done_total aliases and omits it when absent or null', () => {
    expect(normalizeTaskList({ tasks: [] })).not.toHaveProperty('doneTotal');
    expect(normalizeTaskList({ tasks: [], done_total: null })).not.toHaveProperty('doneTotal');
    expect(normalizeTaskList({ tasks: [], done_total: '7' }).doneTotal).toBe(7);
    expect(normalizeTaskList({ tasks: [], doneTotal: 9 }).doneTotal).toBe(9);
    expect(normalizeTaskList({ tasks: [], done_total: -3 }).doneTotal).toBe(0);
  });

  it('uses server cleared count strictly and keeps tasks untouched when cleared is 0', async () => {
    const client = await bootStore();
    const before = useAppStore.getState().tasks;
    expect(useAppStore.getState().doneTotal).toBe(before.filter((task) => task.status === 'done').length);
    client.clearDone = async () => ({ cleared: 0 });
    let cleared = -1;
    await act(async () => {
      cleared = await useAppStore.getState().clearDone();
    });
    expect(cleared).toBe(0);
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'info', text: '没有已完成的待办' });
    expect(useAppStore.getState().tasks).toHaveLength(before.length);
  });

  it('adjusts a numeric doneTotal locally on delete/update/restore and clamps at zero', async () => {
    await bootStore();
    const store = () => useAppStore.getState();
    expect(store().doneTotal).toBe(2);

    // todo -> done increments, and undoing the status patch decrements.
    await store().updateTask('tsk_mock_001', { status: 'done' });
    expect(store().doneTotal).toBe(3);
    expect(store().undoEntry?.kind).toBe('patch');
    await store().undoLast();
    expect(store().doneTotal).toBe(2);
    expect(store().tasks.find((task) => task.id === 'tsk_mock_001')?.status).toBe('todo');

    // done -> todo decrements, and undoing the status patch increments.
    await store().updateTask('tsk_mock_010', { status: 'todo' });
    expect(store().doneTotal).toBe(1);
    await store().undoLast();
    expect(store().doneTotal).toBe(2);

    // Deleting a done task decrements; undoing its restore increments.
    await store().deleteTask('tsk_mock_009');
    expect(store().doneTotal).toBe(1);
    await store().undoLast();
    expect(store().doneTotal).toBe(2);

    // Deleting/restoring a todo task leaves doneTotal unchanged.
    await store().deleteTask('tsk_mock_002');
    expect(store().doneTotal).toBe(2);
    await store().undoLast();
    expect(store().doneTotal).toBe(2);

    // Populated counts clamp at zero.
    useAppStore.setState({ doneTotal: 0 });
    const doneTask = store().tasks.find((task) => task.status === 'done')!;
    await store().deleteTask(doneTask.id);
    expect(store().doneTotal).toBe(0);

    // Null counts stay null (never invented locally).
    useAppStore.setState({ doneTotal: null });
    const todoTask = store().tasks.find((task) => task.status === 'todo')!;
    await store().updateTask(todoTask.id, { status: 'done' });
    expect(store().doneTotal).toBeNull();
  });

  uiIt('uses doneTotal for the overflow button and confirmation count even when local done tasks are fewer', async () => {
    const client = installFastMock();
    const originalListTasks = client.listTasks.bind(client);
    client.listTasks = async (params) => {
      const result = await originalListTasks(params);
      return { ...result, doneTotal: 12 };
    };
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(screen.getByRole('button', { name: '更多操作' }));
    const menu = screen.getByRole('menu', { name: '更多操作' });
    const clearItem = within(menu).getByRole('menuitem', { name: '清除已完成（12）' });
    expect(clearItem.hasAttribute('disabled')).toBe(false);
    fireEvent.click(clearItem);

    const dialog = await screen.findByRole('dialog', { name: '清除已完成' });
    expect(dialog.textContent).toContain('将删除全部 12 条已完成待办');
    fireEvent.click(within(dialog).getByRole('button', { name: '取消' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '清除已完成' })).toBeNull());
  });
});

describe('v1.7 watch_sessions exact talker alignment (#04)', () => {
  it('stores exact talkers, removes legacy display-name keys and enforces watch/ignore exclusion', () => {
    // New 关注 stores the exact talker even when a legacy name for another session is present.
    const watched = toggleWatchSessionEntry(['研究生通知群'], ['567890@chatroom'], '234567@chatroom', '项目交付群');
    expect(watched.watch).toEqual(['研究生通知群', '234567@chatroom']);
    expect(watched.ignore).toEqual(['567890@chatroom']);

    // 关注 and 屏蔽 are mutually exclusive for the same session.
    const excluded = toggleWatchSessionEntry(['项目交付群'], ['345678@chatroom'], '345678@chatroom', '实验室周会群');
    expect(excluded.watch).toEqual(['项目交付群', '345678@chatroom']);
    expect(excluded.ignore).toEqual([]);

    // Toggling an already-watched legacy name removes it cleanly.
    const toggledOff = toggleWatchSessionEntry(['研究生通知群'], [], '123456@chatroom', '研究生通知群');
    expect(toggledOff.watch).toEqual([]);

    // 屏蔽 stores exact talker, removes from watch and leaves unrelated ignore entries.
    const ignored = toggleIgnoreSessionEntry(['234567@chatroom'], ['567890@chatroom'], '234567@chatroom', '项目交付群');
    expect(ignored.watch).toEqual([]);
    expect(ignored.ignore).toEqual(['567890@chatroom', '234567@chatroom']);

    // Toggling 关注 on an ignored session removes it from ignore by reference.
    const watchedBack = toggleWatchSessionEntry(ignored.watch, ignored.ignore, '234567@chatroom', '项目交付群');
    expect(watchedBack.watch).toEqual(['234567@chatroom']);
    expect(watchedBack.ignore).toEqual(['567890@chatroom']);
  });

  uiIt('SettingsTab 关注 stores the exact talker, renders the display name and saves watch_sessions', async () => {
    const client = installFastMock();
    const updateSpy = vi.spyOn(client, 'updateConfig');
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '微信本地数据库' })).toBeTruthy());
    fireEvent.click(screen.getByRole('tab', { name: '同步与提醒' }));
    await waitFor(() => expect(screen.getByRole('heading', { name: '同步策略' })).toBeTruthy());
    const picker = container.querySelector('.qq-session-picker') as HTMLElement;
    await waitFor(() => expect(picker.querySelectorAll('.qq-session-row').length).toBeGreaterThanOrEqual(6));

    // Seeded watch talkers resolve to display names in chips and mark watched rows as 已关注.
    const seededWatchChips = Array.from(container.querySelectorAll<HTMLElement>('.qq-chip--watch'));
    expect(seededWatchChips.map((chip) => chip.getAttribute('data-watch-talker'))).toEqual([
      '123456@chatroom',
      '234567@chatroom',
      '345678@chatroom',
    ]);
    expect(seededWatchChips.map((chip) => chip.querySelector('.qq-chip__name')?.textContent)).toEqual([
      '研究生通知群',
      '项目交付群',
      '实验室周会群',
    ]);
    const seededWatchedRow = picker.querySelector('[data-session-name="研究生通知群"]') as HTMLElement;
    expect(
      within(seededWatchedRow).getByRole('button', { name: '已关注' }).getAttribute('aria-pressed'),
    ).toBe('true');
    expect(within(seededWatchedRow).queryByRole('button', { name: '+ 关注' })).toBeNull();

    const row = picker.querySelector('[data-session-name="家庭群"]') as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '+ 关注' }));
    const watchChip = container.querySelector('.qq-chip--watch[data-watch-talker="567890@chatroom"]') as HTMLElement;
    expect(watchChip).toBeTruthy();
    expect(watchChip.querySelector('.qq-chip__name')?.textContent).toBe('家庭群');
    expect(within(row).getByRole('button', { name: '已关注' }).getAttribute('aria-pressed')).toBe('true');
    expect(within(row).queryByRole('button', { name: '+ 关注' })).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalled());
    const lastWatchUpdate = updateSpy.mock.calls.at(-1)?.[0];
    expect(lastWatchUpdate?.watch_sessions).toContain('567890@chatroom');
    expect(lastWatchUpdate?.watch_sessions).not.toContain('家庭群');
    expect((await client.getConfig()).watchSessions).toContain('567890@chatroom');

    // Switching the same session to 屏蔽 moves the exact talker to ignore_sessions.
    fireEvent.click(within(row).getByRole('button', { name: '屏蔽' }));
    expect(container.querySelector('.qq-chip--watch[data-watch-talker="567890@chatroom"]')).toBeNull();
    expect(within(row).getByRole('button', { name: '+ 关注' }).getAttribute('aria-pressed')).toBe('false');
    const ignoreChip = container.querySelector('.qq-chip--ignore[data-ignore-talker="567890@chatroom"]') as HTMLElement;
    expect(ignoreChip).toBeTruthy();
    expect(ignoreChip.querySelector('.qq-chip__name')?.textContent).toBe('家庭群');

    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(updateSpy.mock.calls.at(-1)?.[0]?.ignore_sessions).toContain('567890@chatroom'));
    const lastIgnoreUpdate = updateSpy.mock.calls.at(-1)?.[0];
    expect(lastIgnoreUpdate?.ignore_sessions).toContain('567890@chatroom');
    expect(lastIgnoreUpdate?.watch_sessions).not.toContain('567890@chatroom');
    expect((await client.getConfig()).ignoreSessions).toContain('567890@chatroom');
  });
});

describe('v1.7 sync SSE normalization, failure toasts & reconciliation', () => {
  it('normalizes canonical sessions_done/sessions_total/total_new_messages and legacy aliases', () => {
    const progress = normalizeSyncProgress({
      run_id: 'run_9',
      phase: 'extract',
      sessions_done: 3,
      sessions_total: 6,
      sessions_failed: 1,
      tasks_created: 2,
      total_new_messages: 17,
    });
    expect(progress).toMatchObject({
      runId: 'run_9',
      phase: 'extract',
      sessionsDone: 3,
      sessionsTotal: 6,
      sessionsFailed: 1,
      tasksCreated: 2,
      totalNewMessages: 17,
      current: 3,
      total: 6,
      percent: 50,
    });

    const legacy = normalizeSyncProgress({ runId: 'legacy', current: 1, total: 4, percent: 25 });
    expect(legacy).toMatchObject({ runId: 'legacy', sessionsDone: 1, sessionsTotal: 4, current: 1, total: 4, percent: 25 });

    const event = normalizeSyncProgressEvent({
      type: 'sync.progress',
      payload: { sessions_done: 2, sessions_total: 5, total_new_messages: 8 },
    });
    expect(event).toMatchObject({ sessionsDone: 2, sessionsTotal: 5, totalNewMessages: 8, current: 2, total: 5 });

    const completed = normalizeSyncCompleted({
      run_id: 'run_9',
      status: 'failed',
      sessions_scanned: 6,
      sessions_failed: 2,
      total_new_messages: 11,
      tasks_created: 0,
      tasks_updated: 1,
      error: '模型超时',
    });
    expect(completed).toMatchObject({
      runId: 'run_9',
      status: 'failed',
      sessionsScanned: 6,
      sessionsFailed: 2,
      totalNewMessages: 11,
      tasksCreated: 0,
      tasksUpdated: 1,
      error: '模型超时',
    });
  });

  it('shows error / warning / success toasts on sync.completed and dedupes per run id', async () => {
    await bootStore();
    const baseline = useAppStore.getState().toasts.length;

    useAppStore.getState().handleCoreEvent({
      type: 'sync.progress',
      payload: {
        run_id: 'run_fail',
        phase: 'extract',
        sessions_done: 2,
        sessions_total: 4,
        sessions_failed: 1,
        tasks_created: 0,
        total_new_messages: 9,
      },
    });
    expect(useAppStore.getState().syncing).toBe(true);
    expect(useAppStore.getState().syncProgress).toMatchObject({
      runId: 'run_fail',
      sessionsDone: 2,
      sessionsTotal: 4,
      sessionsFailed: 1,
      tasksCreated: 0,
      totalNewMessages: 9,
      percent: 50,
    });

    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_fail', status: 'failed', error: '模型限流', tasks_created: 0 },
    });
    expect(useAppStore.getState().syncing).toBe(false);
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_fail',
      tasksCreated: 0,
      error: '模型限流',
    });
    expect(useAppStore.getState().toasts.length).toBe(baseline + 1);
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'error', text: '同步失败：模型限流' });

    // Replaying the same run id never emits a duplicate toast.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_fail', status: 'failed', error: '模型限流' },
    });
    expect(useAppStore.getState().toasts.length).toBe(baseline + 1);

    // Partial failures without an error string produce a warning, not a green success.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_partial',
        status: 'completed',
        sessions_failed: 2,
        total_new_messages: 14,
        tasks_created: 1,
      },
    });
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({
      kind: 'warn',
      text: '同步完成 · 新增 1 条待办 · 2 个会话失败',
    });

    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_ok', status: 'completed', sessions_failed: 0, total_new_messages: 5, tasks_created: 3 },
    });
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({
      kind: 'success',
      text: '同步完成 · 新增 3 条待办',
    });
  });

  it('follows external sync.progress and reconciles syncing via health sync_running on reconnect / window re-show', async () => {
    const client = installFastMock();
    let healthCalls = 0;
    let running = false;
    client.health = async (): Promise<HealthResponse> => {
      healthCalls += 1;
      return {
        ok: true,
        version: '1.7.0-mock',
        wechatReady: true,
        accountWxid: '',
        decryptedDbs: 0,
        keysCount: 0,
        lastSync: null,
        syncRunning: running,
      };
    };
    await bootStore(client);
    expect(normalizeHealth({ sync_running: true }).syncRunning).toBe(true);

    // External window/scheduler starts a run: progress enters syncing and starts reconciliation.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.progress',
      payload: {
        run_id: 'run_external',
        phase: 'extract',
        sessions_done: 1,
        sessions_total: 4,
        total_new_messages: 3,
      },
    });
    expect(useAppStore.getState().syncing).toBe(true);
    expect(useAppStore.getState().syncProgress).toMatchObject({
      runId: 'run_external',
      sessionsDone: 1,
      sessionsTotal: 4,
      totalNewMessages: 3,
    });

    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_external', status: 'completed', tasks_created: 0 },
    });
    await waitFor(() => expect(useAppStore.getState().syncing).toBe(false));

    // Stuck "同步中" state is cleared by health sync_running=false after SSE reconnect.
    useAppStore.setState({
      syncing: true,
      connected: false,
      syncProgress: {
        runId: 'stuck',
        phase: 'extract',
        message: '正在提取',
        current: 0,
        total: 0,
        percent: 10,
        sessionsDone: 0,
        sessionsTotal: 0,
        sessionsFailed: 0,
        tasksCreated: 0,
        totalNewMessages: 0,
      },
    });
    running = false;
    const beforeHealth = healthCalls;
    useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: true } });
    await waitFor(() => expect(healthCalls).toBeGreaterThan(beforeHealth));
    await waitFor(() => expect(useAppStore.getState().syncing).toBe(false));
    expect(useAppStore.getState().syncProgress).toBeNull();

    // Window re-show also refreshes health and clears a stuck state.
    useAppStore.setState({
      syncing: true,
      syncProgress: {
        runId: 'stuck2',
        phase: 'extract',
        message: '正在提取',
        current: 0,
        total: 0,
        percent: 10,
        sessionsDone: 0,
        sessionsTotal: 0,
        sessionsFailed: 0,
        tasksCreated: 0,
        totalNewMessages: 0,
      },
    });
    const beforeVisibility = healthCalls;
    useAppStore.getState().handleCoreEvent({ type: 'window.visibility', payload: { label: 'main', visible: true } });
    await waitFor(() => expect(healthCalls).toBeGreaterThan(beforeVisibility));
    await waitFor(() => expect(useAppStore.getState().syncing).toBe(false));

    // health sync_running=true reconciles into syncing when another actor owns the run.
    running = true;
    await act(async () => {
      await useAppStore.getState().refreshHealth();
    });
    expect(useAppStore.getState().syncing).toBe(true);

    // A later health refresh with sync_running=false clears it again.
    running = false;
    await act(async () => {
      await useAppStore.getState().refreshHealth();
    });
    await waitFor(() => expect(useAppStore.getState().syncing).toBe(false));
  });
});

describe('v1.7 refreshAll race, bulk affected semantics & Undo opId race', () => {
  it('ignores a stale slow refreshAll task response after a newer SSE task refresh', async () => {
    const client = await bootStore();
    const stale = makeTask({ id: 'stale_task', title: '过期响应任务' });
    const fresh = makeTask({ id: 'fresh_task', title: '最新 SSE 任务' });
    const originalList = client.listTasks.bind(client);
    const base = await originalList({ sort: 'smart' });
    const slow = deferred<TaskListResponse>();
    let calls = 0;
    client.listTasks = () => {
      calls += 1;
      if (calls === 1) return slow.promise;
      return Promise.resolve({ ...base, tasks: [fresh, ...base.tasks], doneTotal: base.doneTotal });
    };

    let refreshPromise: Promise<void> = Promise.resolve();
    act(() => {
      refreshPromise = useAppStore.getState().refreshAll();
    });
    expect(calls).toBe(1);

    useAppStore.getState().handleCoreEvent({ type: 'task.changed', payload: { action: 'created' } });
    await waitFor(() => expect(useAppStore.getState().tasks[0]?.id).toBe('fresh_task'));
    expect(useAppStore.getState().tasks.some((task) => task.id === 'fresh_task')).toBe(true);

    await act(async () => {
      slow.resolve({ ...base, tasks: [stale], doneTotal: 0 });
      await refreshPromise;
    });
    expect(useAppStore.getState().tasks.some((task) => task.id === 'fresh_task')).toBe(true);
    expect(useAppStore.getState().tasks.some((task) => task.id === 'stale_task')).toBe(false);
    expect(useAppStore.getState().doneTotal).toBe(base.doneTotal);
  });

  it('respects affected === 0 strictly without inventing undo entries', async () => {
    const client = await bootStore();
    const before = useAppStore.getState().tasks.length;
    client.bulkTasks = async (_ids, action) => ({ ok: true, affected: 0, action });
    const ok = await useAppStore.getState().bulkTasks(['tsk_mock_001', 'tsk_mock_002'], 'delete');
    expect(ok).toBe(true);
    expect(useAppStore.getState().tasks).toHaveLength(before);
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'info', text: '没有可操作的待办' });
    expect(normalizeBulkResult({ ok: true, affected: 0, affected_ids: [] })).toEqual({
      ok: true,
      affected: 0,
      action: '',
      affectedIds: [],
    });
  });

  it('scopes bulk-delete Undo snapshots strictly to affected_ids', async () => {
    const client = await bootStore();
    const originalList = client.listTasks.bind(client);
    const deleted = new Set<string>();
    client.bulkTasks = async (ids, action) => {
      if (action !== 'delete') return { ok: true, affected: 0, action, affectedIds: [] };
      const hit = ids.filter((id) => id === 'tsk_mock_002');
      hit.forEach((id) => deleted.add(id));
      return { ok: true, affected: hit.length, action, affectedIds: hit };
    };
    client.listTasks = async (params) => {
      const result = await originalList(params);
      return { ...result, tasks: result.tasks.filter((task) => !deleted.has(task.id)) };
    };
    const restoreSpy = vi.spyOn(client, 'restoreTask');

    const ok = await useAppStore.getState().bulkTasks(['tsk_mock_001', 'tsk_mock_002'], 'delete');
    expect(ok).toBe(true);
    expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_001')).toBe(true);
    expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_002')).toBe(false);
    expect(useAppStore.getState().toasts.at(-1)).toMatchObject({ kind: 'info', text: '已批量删除 1 项待办' });

    const entry = useAppStore.getState().undoEntry;
    expect(entry?.kind).toBe('restore');
    if (entry?.kind !== 'restore') throw new Error('expected restore entry');
    expect(entry.label).toBe('已批量删除 1 项');
    expect(entry.snapshots).toHaveLength(1);
    expect(entry.snapshots[0]?.title).toContain('客户验收评审');

    await act(async () => {
      await useAppStore.getState().undoLast();
    });
    expect(restoreSpy).toHaveBeenCalledTimes(1);
    expect(restoreSpy.mock.calls[0]?.[0]?.title).toContain('客户验收评审');
  });

  it('keeps a newer Undo entry when an earlier async undo succeeds or fails (opId race #22)', async () => {
    const client = await bootStore();
    const taskA = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_001')!;
    const taskB = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_003')!;

    // Success race: undo A is in flight while B is deleted.
    let pendingRestore = deferred<Task>();
    client.restoreTask = () => pendingRestore.promise;
    await useAppStore.getState().deleteTask(taskA.id);
    const entryA = useAppStore.getState().undoEntry!;
    expect(entryA.opId).toBeTruthy();
    const undoA = useAppStore.getState().undoLast();
    expect(useAppStore.getState().undoing).toBe(true);
    await useAppStore.getState().deleteTask(taskB.id);
    const entryB = useAppStore.getState().undoEntry!;
    expect(entryB.opId).not.toBe(entryA.opId);
    expect(entryB.kind).toBe('restore');

    await act(async () => {
      pendingRestore.resolve({ ...taskA, id: 'restored_a' });
      await undoA;
    });
    expect(useAppStore.getState().undoing).toBe(false);
    expect(useAppStore.getState().undoEntry?.opId).toBe(entryB.opId);
    expect(useAppStore.getState().tasks.some((task) => task.id === 'restored_a')).toBe(true);
    expect(useAppStore.getState().tasks.some((task) => task.id === taskB.id)).toBe(false);

    // Failure race: undo C rejects while D is deleted; D's Undo entry must survive.
    client.restoreTask = () => Promise.reject(new Error('restore failed'));
    const current = useAppStore.getState().tasks[0]!;
    await useAppStore.getState().deleteTask(current.id);
    const entryC = useAppStore.getState().undoEntry!;
    const undoC = useAppStore.getState().undoLast();
    const another = useAppStore
      .getState()
      .tasks.find((task) => task.id !== current.id && task.id !== taskB.id && task.status === 'todo')!;
    await useAppStore.getState().deleteTask(another.id);
    const entryD = useAppStore.getState().undoEntry!;
    expect(entryD.opId).not.toBe(entryC.opId);
    await act(async () => {
      const result = await undoC;
      expect(result).toBe(false);
    });
    expect(useAppStore.getState().undoEntry?.opId).toBe(entryD.opId);
    expect(useAppStore.getState().undoing).toBe(false);
    expect(useAppStore.getState().toasts.some((toast) => toast.kind === 'error' && toast.text.includes('撤销失败'))).toBe(
      true,
    );
  });
});

describe('v1.7 SettingsTab self role profile, TagInput cap & quiet-hour selects', () => {
  uiIt('wires 我的角色与工作视角 with maxLength 300, counter, dirty footer, disabled test connection and dirty preservation', async () => {
    const client = installFastMock();
    const updateSpy = vi.spyOn(client, 'updateConfig');
    const originalGetConfig = client.getConfig.bind(client);
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);

    // Clean form: footer is absent and the test-connection button is enabled.
    expect(container.querySelector('.qq-settings__footer')).toBeNull();
    const testBtn = screen.getByRole('button', { name: '测试连接' });
    expect(testBtn.hasAttribute('disabled')).toBe(false);

    const textarea = screen.getByLabelText('我的角色与工作视角') as HTMLTextAreaElement;
    expect(textarea.tagName).toBe('TEXTAREA');
    expect(textarea.getAttribute('maxlength')).toBe('300');
    expect(textarea.getAttribute('rows')).toBe('3');
    expect(textarea.getAttribute('placeholder')).toBe(
      '例如：安全售后工程师，负责客户设备维保续期、告警排查与策略放通',
    );
    expect(container.querySelector('.qq-form-counter')?.textContent).toBe('0/300');

    // Counter uses Unicode code points so surrogate pairs match Go rune validation.
    fireEvent.change(textarea, { target: { value: '😀😀😀' } });
    expect(container.querySelector('.qq-form-counter')?.textContent).toBe('3/300');

    // IME composition guards Enter while keeping the textarea usable.
    const composingEnter = new KeyboardEvent('keydown', {
      key: 'Enter',
      isComposing: true,
      bubbles: true,
      cancelable: true,
    });
    textarea.dispatchEvent(composingEnter);
    expect(composingEnter.defaultPrevented).toBe(true);

    const roleText = '安全售后工程师，负责客户设备维保续期与告警排查';
    fireEvent.change(textarea, { target: { value: roleText } });
    expect(container.querySelector('.qq-form-counter')?.textContent).toBe(`${roleText.length}/300`);
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    expect(container.querySelector('.qq-settings__footer')).toBeTruthy();
    expect(screen.getByRole('button', { name: '测试连接' }).hasAttribute('disabled')).toBe(true);
    expect(screen.getByRole('button', { name: '测试连接' }).getAttribute('title')).toBe('请先保存配置');

    // A background config refresh must not reset dirty form edits.
    client.getConfig = async () => {
      const base = await originalGetConfig();
      return { ...base, model: 'external-model' };
    };
    useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: {} });
    await waitFor(() => expect(useAppStore.getState().config?.model).toBe('external-model'));
    expect(textarea.value).toBe(roleText);
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    expect(container.querySelector('.qq-settings__footer')).toBeTruthy();

    // 还原修改 restores the latest saved config and hides the footer.
    fireEvent.click(screen.getByRole('button', { name: '还原修改' }));
    await waitFor(() => expect(textarea.value).toBe(''));
    expect(container.querySelector('.qq-settings__footer')).toBeNull();

    // Save trims and persists self_role_profile, then re-enables 测试连接.
    fireEvent.change(textarea, { target: { value: `  ${roleText}\n  ` } });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.selfRoleProfile).toBe(roleText));
    expect(updateSpy.mock.calls.at(-1)?.[0]).toMatchObject({ selfRoleProfile: roleText });
    expect(useAppStore.getState().savingConfig).toBe(false);
    expect((await originalGetConfig()).selfRoleProfile).toBe(roleText);
    await waitFor(() => expect(container.querySelector('.qq-settings__footer')).toBeNull());
    expect(textarea.value).toBe(roleText);
    expect(screen.getByRole('button', { name: '测试连接' }).hasAttribute('disabled')).toBe(false);

    // Self aliases use the compact TagInput with a 16-tag control cap.
    const aliasInput = screen.getByLabelText('我的自定义称呼') as HTMLInputElement;
    expect(aliasInput.tagName).toBe('INPUT');
    expect(aliasInput.getAttribute('maxlength')).toBe('32');
    for (let index = 0; index < 16; index += 1) {
      fireEvent.change(aliasInput, { target: { value: `称呼${index}` } });
      fireEvent.keyDown(aliasInput, { key: 'Enter' });
    }
    expect(screen.getAllByRole('button', { name: /移除称呼：/ })).toHaveLength(16);
    expect(aliasInput.hasAttribute('disabled')).toBe(true);
    expect(aliasInput.getAttribute('placeholder')).toBe('已达上限');
  });

  uiIt('uses 24-hour whole-hour selects for quiet hours and persists the selected values', async () => {
    const client = installFastMock();
    const updateSpy = vi.spyOn(client, 'updateConfig');
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '微信本地数据库' })).toBeTruthy());
    fireEvent.click(screen.getByRole('tab', { name: '同步与提醒' }));
    await waitFor(() => expect(screen.getByRole('heading', { name: '同步策略' })).toBeTruthy());
    expect(container.querySelector('.qq-form-grid--2')).toBeTruthy();
    expect(container.querySelector('.qq-form-grid--3')).toBeNull();

    const start = screen.getByLabelText('免打扰开始') as HTMLSelectElement;
    const end = screen.getByLabelText('免打扰结束') as HTMLSelectElement;
    expect(start.tagName).toBe('SELECT');
    expect(end.tagName).toBe('SELECT');
    expect(start.options).toHaveLength(24);
    expect(start.options[0]?.value).toBe('00:00');
    expect(start.options[0]?.textContent).toBe('00:00');
    expect(start.options[23]?.value).toBe('23:00');
    expect(start.value).toBe('23:00');
    expect(end.value).toBe('08:00');
    expect(container.querySelector('input[type="time"]')).toBeNull();

    fireEvent.change(start, { target: { value: '22:00' } });
    fireEvent.change(end, { target: { value: '07:00' } });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalled());
    const update = updateSpy.mock.calls.at(-1)?.[0];
    expect(update?.quiet_hours_start).toBe('22:00');
    expect(update?.quiet_hours_end).toBe('07:00');
    expect(await client.getConfig()).toMatchObject({ quietHoursStart: '22:00', quietHoursEnd: '07:00' });
  });
});

describe('v1.7 workspace, cards, edit modal & responsive structure', () => {
  uiIt('shows the filter title directly, hides QuickAdd in batch mode, exposes overflow menu and compact mock banner', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    expect(container.querySelector('.qq-paper__title')?.textContent).toBe('全部任务');
    expect(container.textContent).not.toContain('待办工作台 · ');
    const banner = container.querySelector('.qq-banner--mock.qq-banner--compact') as HTMLElement;
    expect(banner).toBeTruthy();
    expect(banner.textContent).toContain('MOCK');
    expect(banner.textContent).toContain('离线预览');

    fireEvent.click(screen.getByRole('button', { name: '更多操作' }));
    const menu = screen.getByRole('menu', { name: '更多操作' });
    expect(within(menu).getByRole('menuitem', { name: '刷新' })).toBeTruthy();
    expect(within(menu).getByText('清除已完成（2）')).toBeTruthy();
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('menu', { name: '更多操作' })).toBeNull());

    // Secondary card actions stay mounted in the DOM for keyboard/screen-reader use.
    const card = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
    expect(within(card).getByRole('button', { name: '编辑' })).toBeTruthy();
    expect(within(card).getByRole('button', { name: '非待办' })).toBeTruthy();
    expect(within(card).getByRole('button', { name: /删除待办：/ })).toBeTruthy();
    expect(card.querySelector('.qq-card-quick-snooze')).toBeTruthy();

    // Batch mode hides the bottom QuickAddComposer so the batch bar never double-stacks.
    expect(container.querySelector('.qq-composer')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '批量' }));
    expect(container.querySelector('.qq-composer')).toBeNull();
    expect(container.querySelector('.qq-batch-bar')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '退出' }));
    expect(container.querySelector('.qq-composer')).toBeTruthy();
  });

  uiIt('TaskEditModal offers 低优 alongside 高优 and 普通 and persists it', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const card = container.querySelector('[data-task-id="tsk_mock_005"]') as HTMLElement;
    fireEvent.click(within(card).getByRole('button', { name: '编辑' }));
    const dialog = await screen.findByRole('dialog', { name: '编辑待办' });
    const low = within(dialog).getByRole('radio', { name: '低优' });
    expect(low.getAttribute('aria-checked')).toBe('false');
    expect(within(dialog).getByRole('radio', { name: '高优' })).toBeTruthy();
    expect(within(dialog).getByRole('radio', { name: '普通' })).toBeTruthy();
    fireEvent.click(low);
    expect(low.getAttribute('aria-checked')).toBe('true');
    fireEvent.click(within(dialog).getByRole('button', { name: /保存修改/ }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑待办' })).toBeNull());
    expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_005')?.priority).toBe('low');
  });
});

describe('v1.7 FloatWindow UndoBar and ChatSearchModal auto-requery', () => {
  uiIt('mounts a compact UndoBar in FloatWindow and supports Cmd/Ctrl+Z undo', async () => {
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThanOrEqual(1));
    const before = useAppStore.getState().tasks.length;
    const deleteBtn = container.querySelector('.qq-fb-task__del') as HTMLButtonElement;
    fireEvent.click(deleteBtn);
    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(before - 1));
    const undoBar = container.querySelector('.qq-float-content .qq-undo-bar') as HTMLElement;
    expect(undoBar).toBeTruthy();
    expect(undoBar.textContent).toContain('已删除待办');

    fireEvent.keyDown(window, { key: 'z', metaKey: true });
    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(before));
    await waitFor(() => expect(container.querySelector('.qq-float-content .qq-undo-bar')).toBeNull());
    expect(container.textContent).not.toContain('安全只读');
    assertCleanCopy(container);
  });

  uiIt('re-runs chat search automatically when switching time-range pills with a query', async () => {
    const client = installFastMock();
    const searchSpy = vi.spyOn(client, 'searchChat');
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    const dialog = await screen.findByRole('dialog', { name: '查聊天' });

    // Empty query: switching range does not trigger a search.
    fireEvent.click(within(dialog).getByRole('button', { name: '今天' }));
    expect(searchSpy).not.toHaveBeenCalled();

    fireEvent.change(screen.getByLabelText('搜索聊天关键词'), { target: { value: '验收' } });
    fireEvent.keyDown(screen.getByLabelText('搜索聊天关键词'), { key: 'Enter' });
    await waitFor(() => expect(searchSpy).toHaveBeenCalledTimes(1));
    expect(searchSpy.mock.calls[0]?.[0]?.start).toBeTruthy();

    fireEvent.click(within(dialog).getByRole('button', { name: '近 7 天' }));
    await waitFor(() => expect(searchSpy).toHaveBeenCalledTimes(2));
    expect(searchSpy.mock.calls[1]?.[0]?.start).toBeTruthy();
    expect(within(dialog).getByRole('button', { name: '近 7 天' }).getAttribute('aria-pressed')).toBe('true');

    fireEvent.click(within(dialog).getByRole('button', { name: '近 30 天' }));
    await waitFor(() => expect(searchSpy).toHaveBeenCalledTimes(3));
    expect(searchSpy.mock.calls[2]?.[0]?.start).toBeTruthy();

    const todayStart = searchSpy.mock.calls[0]?.[0]?.start ?? '';
    const weekStart = searchSpy.mock.calls[1]?.[0]?.start ?? '';
    expect(weekStart < todayStart).toBe(true);

    fireEvent.click(within(dialog).getByRole('button', { name: '全部' }));
    await waitFor(() => expect(searchSpy).toHaveBeenCalledTimes(4));
    expect(searchSpy.mock.calls[3]?.[0]?.start).toBeUndefined();
  });
});

describe('v1.7 AGENTS.md Section 4 clean copy & single shield indicator', () => {
  uiIt('renders zero leaked API/protocol/internal strings across main workspace, settings, modals and palette', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    // Only ONE subtle shield icon remains: StatusBar, icon-only with hover tooltip.
    const shields = container.querySelectorAll('.qq-statusbar__safe');
    expect(shields).toHaveLength(1);
    const shield = shields[0] as HTMLElement;
    expect(shield.textContent?.trim()).toBe('');
    expect(shield.getAttribute('title')).toBe('仅读取本地微信数据，不修改微信、不发送消息');
    expect(container.querySelectorAll('svg').length).toBeGreaterThan(0);
    assertCleanCopy(container);
    expect(container.textContent).not.toContain('只读微信待办工作台');

    // Settings: every tab renders no leaked internal/API copy and no watch/ignore textareas.
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    for (const tab of ['wechat', 'ai', 'sync', 'system']) {
      fireEvent.click(container.querySelector(`[data-settings-tab="${tab}"]`) as HTMLButtonElement);
      assertCleanCopy(container);
      // Watch/ignore textareas are gone; only the AI tab keeps the role-profile textarea.
      expect(container.querySelectorAll('textarea').length).toBe(tab === 'ai' ? 1 : 0);
      if (tab === 'ai') expect(container.querySelector('#llm-role-profile')).toBeTruthy();
      if (tab === 'system') {
        expect(container.textContent).not.toContain('当前构建固定为 Mock 预览模式');
        expect(container.textContent).not.toContain('实时模式，核心服务未启动时会自动重连');
      }
    }

    // Main workspace modal surfaces.
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="tasks"]') as HTMLButtonElement);
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const wechatCard = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
    fireEvent.click(within(wechatCard).getByRole('button', { name: '编辑' }));
    await screen.findByRole('dialog', { name: '编辑待办' });
    assertCleanCopy(container);
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑待办' })).toBeNull());

    fireEvent.click(within(wechatCard).getByRole('button', { name: '非待办' }));
    await screen.findByRole('dialog', { name: '标记非待办' });
    assertCleanCopy(container);
    fireEvent.keyDown(window, { key: 'Escape' });

    fireEvent.click(within(wechatCard).getByRole('button', { name: '查看原话' }));
    const contextDialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(contextDialog.querySelector('.qq-chat-msg')).toBeTruthy());
    assertCleanCopy(container);
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());

    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    await screen.findByRole('dialog', { name: '查聊天' });
    assertCleanCopy(container);
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查聊天' })).toBeNull());

    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeTruthy());
    assertCleanCopy(container);
  });
});
