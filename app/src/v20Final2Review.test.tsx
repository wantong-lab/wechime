import { act, fireEvent, render, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { CoreApiError } from './api/client';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { CoreConfig, DismissFeedbackItem, TaskListResponse } from './api/types';
import { resetAppStore, resolveFeedbackAccount, useAppStore, type RouteName } from './stores/appStore';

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

function renderRoute(route: RouteName = 'main') {
  window.location.hash = `#/${route}`;
  useAppStore.getState().setRoute(route);
  return render(<App />);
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

async function bootstrapStore(): Promise<MockCoreClient> {
  const client = installFastMock();
  await act(async () => {
    await useAppStore.getState().bootstrap();
  });
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
  return client;
}

async function dismissDirect(
  taskId: string,
  reason: string,
  requestId: string,
  contextMode: 'fresh' | 'reason_only' = 'fresh',
): Promise<string> {
  const task = useAppStore.getState().tasks.find((item) => item.id === taskId);
  if (!task) throw new Error(`missing task ${taskId}`);
  let feedbackId = '';
  await act(async () => {
    const outcome = await useAppStore.getState().dismissTaskWithFeedback(taskId, {
      reason,
      contextMode,
      expectedTaskRevision: task.taskRevision ?? '',
      requestId,
    });
    expect(outcome.ok).toBe(true);
    feedbackId = outcome.result?.operationState === 'committed' ? outcome.result.feedback.id : '';
  });
  return feedbackId;
}

function openDismissDialog(container: HTMLElement, taskId: string): HTMLElement {
  const card = container.querySelector(`[data-task-id="${taskId}"]`) as HTMLElement;
  const button = Array.from(card.querySelectorAll('button')).find((item) =>
    item.textContent?.includes('非待办'),
  ) as HTMLButtonElement;
  fireEvent.click(button);
  const dialog = document.querySelector('.qq-dismiss-modal') as HTMLElement | null;
  if (!dialog) throw new Error('dismiss dialog did not open');
  return dialog;
}

async function openFeedbackManager(container: HTMLElement): Promise<HTMLElement> {
  fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
  await waitFor(() => expect(container.querySelector('[data-settings-tab="ai"]')).toBeTruthy());
  fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);
  await waitFor(() => expect(container.querySelector('.qq-feedback-manage-row__btn')).toBeTruthy());
  fireEvent.click(container.querySelector('.qq-feedback-manage-row__btn') as HTMLButtonElement);
  await waitFor(() => expect(document.querySelector('.qq-feedback-manager')).toBeTruthy());
  return document.querySelector('.qq-feedback-manager') as HTMLElement;
}

function triggerReconnect(): void {
  act(() => {
    useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: false, reason: '断开' } });
    useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: true } });
  });
}

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
});

describe('v2.0 final-2 review: idempotent undo ownership', () => {
  it('rejects a same-generation different-owner target in the idempotent undo refresh without touching tasks/doneTotal', async () => {
    const client = await bootstrapStore();
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    await dismissDirect(task.id, '幂等异主校验', 'req-final2-idempotent-owner');
    const entry = useAppStore.getState().undoEntry;
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    vi.spyOn(client, 'undoDismissOperation').mockResolvedValueOnce({
      ok: true,
      operationState: 'undone',
      alreadyUndone: true,
      restored: false,
      feedbackRemoved: false,
      operationId: entry.operationId,
      taskId: entry.taskId,
      feedbackId: entry.feedbackId,
      serverNow: 1300,
    });
    vi.spyOn(client, 'listTasks').mockResolvedValueOnce({
      tasks: [{ ...task, sourceAccount: 'wxid_account_other', taskRevision: task.taskRevision }],
      stats: {} as never,
      doneTotal: 9,
    });
    const beforeTasks = useAppStore.getState().tasks;
    const beforeDone = useAppStore.getState().doneTotal;
    let ok = true;
    await act(async () => {
      ok = await useAppStore.getState().undoLast();
    });
    expect(ok).toBe(false);
    expect(useAppStore.getState().tasks).toEqual(beforeTasks);
    expect(useAppStore.getState().doneTotal).toBe(beforeDone);
    expect(useAppStore.getState().undoing).toBe(false);
  });

  it('rejects a restored task that is not owned by the current account (including empty owner)', async () => {
    const client = await bootstrapStore();
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    await dismissDirect(task.id, '恢复异主校验', 'req-final2-restored-owner');
    const entry = useAppStore.getState().undoEntry;
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    const beforeTasks = useAppStore.getState().tasks;
    const beforeDone = useAppStore.getState().doneTotal;
    for (const owner of ['wxid_account_other', '']) {
      vi.spyOn(client, 'undoDismissOperation').mockResolvedValueOnce({
        ok: true,
        operationState: 'undone',
        alreadyUndone: false,
        restored: true,
        feedbackRemoved: true,
        operationId: entry.operationId,
        taskId: entry.taskId,
        feedbackId: entry.feedbackId,
        task: { ...task, sourceAccount: owner, taskRevision: task.taskRevision },
        serverNow: 1300,
      });
      let ok = true;
      await act(async () => {
        ok = await useAppStore.getState().undoLast();
      });
      expect(ok).toBe(false);
      expect(useAppStore.getState().tasks).toEqual(beforeTasks);
      expect(useAppStore.getState().doneTotal).toBe(beforeDone);
      expect(useAppStore.getState().undoing).toBe(false);
    }
  });
});

describe('v2.0 final-2 review: explicit accountGen/cleared state and config generation', () => {
  it('never falls back to the stale health account when the first config load fails', async () => {
    const client = installFastMock();
    const health = await client.health();
    expect(health.accountWxid).toBeTruthy();
    vi.spyOn(client, 'getConfig').mockRejectedValueOnce(new Error('HTTP 500: {"error":"config failed"}'));
    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    const state = useAppStore.getState();
    expect(state.config).toBeNull();
    expect(state.health?.accountWxid).toBeTruthy();
    expect(state.feedbackAccountKey).toBe('');
    expect(resolveFeedbackAccount(state)).toBe('');
    expect(state.feedbackAccountGen).toBe(0);
  });

  it('applies its own saveConfig account switch with the matching config.changed event', async () => {
    await bootstrapStore();
    const saved = await act(async () =>
      useAppStore.getState().saveConfig({ wechat_account: 'wxid_account_b' }),
    );
    expect((saved as CoreConfig | null)?.wechatAccount).toBe('wxid_account_b');
    expect(useAppStore.getState().config?.wechatAccount).toBe('wxid_account_b');
    expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b');
    expect(useAppStore.getState().feedbackAccountCleared).toBe(false);
    expect(useAppStore.getState().savingConfig).toBe(false);
  });

  it('discards a late saveConfig response that would roll back a cleared account', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const gate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => gate.promise);
    const pending = useAppStore.getState().saveConfig({ backend: 'deepseek' });
    expect(useAppStore.getState().savingConfig).toBe(true);
    await act(async () => {
      await client.updateConfig({ wechat_account: '' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe(''));
    expect(useAppStore.getState().feedbackAccountCleared).toBe(true);
    expect(resolveFeedbackAccount(useAppStore.getState())).toBe('');
    await act(async () => {
      gate.resolve({ ...oldConfig, backend: 'ollama' });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(await pending).toBeNull();
    const state = useAppStore.getState();
    expect(resolveFeedbackAccount(state)).toBe('');
    expect(state.config?.wechatAccount ?? '').toBe('');
    expect(state.feedbackAccountCleared).toBe(true);
    expect(state.savingConfig).toBe(false);
  });

  it('unmounts recapture preview and clears saving lock on batched A -> empty -> A accountGen change', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_003', '同批切号预览', 'req-final2-batch-gen', 'reason_only');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));
    const accountA = resolveFeedbackAccount(useAppStore.getState());
    expect(accountA).toBeTruthy();
    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const row = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '重新关联聊天' }));
    await waitFor(() => expect(manager.querySelector('.qq-feedback-recapture')).toBeTruthy());
    const genBefore = useAppStore.getState().feedbackAccountGen;
    await act(async () => {
      useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: { wechat_account: '' } });
      useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: { wechat_account: accountA } });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().feedbackAccountKey).toBe(accountA);
    expect(useAppStore.getState().feedbackAccountGen).toBeGreaterThan(genBefore);
    await waitFor(() => expect(manager.querySelector('.qq-feedback-recapture')).toBeNull());

    // Same batch transition must also clear an in-flight edit saving lock.
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const row2 = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row2).getByRole('button', { name: '编辑' }));
    await waitFor(() => expect(manager.querySelector('#feedback-edit-reason')).toBeTruthy());
    const item = useAppStore.getState().feedbackItems.find((entry) => entry.id === feedbackId)!;
    const saveGate = deferred<DismissFeedbackItem>();
    vi.spyOn(client, 'updateDismissFeedback').mockImplementationOnce(() => saveGate.promise);
    fireEvent.click(within(manager).getByRole('button', { name: '保存' }));
    await waitFor(() => expect(within(manager).getByRole('button', { name: '保存中…' })).toBeTruthy());
    await act(async () => {
      useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: { wechat_account: '' } });
      useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: { wechat_account: accountA } });
      await Promise.resolve();
      await Promise.resolve();
    });
    await waitFor(() => expect(manager.querySelector('#feedback-edit-reason')).toBeNull());
    const closeButton = within(manager).getByRole('button', { name: '关闭非待办记录' }) as HTMLButtonElement;
    expect(closeButton.disabled).toBe(false);
    await act(async () => {
      saveGate.resolve({ ...item, reason: '旧账号迟到保存', revision: item.revision + 1 });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(manager.querySelector('#feedback-edit-reason')).toBeNull();
    expect(closeButton.disabled).toBe(false);
    fireEvent.click(closeButton);
    await waitFor(() => expect(document.querySelector('.qq-feedback-manager')).toBeNull());
  });
});

describe('v2.0 final-2 review: bootstrap account switch reloads tasks', () => {
  it('re-fetches tasks for the new account when bootstrap task load is invalidated by account switch', async () => {
    const client = installFastMock();
    const gate = deferred<TaskListResponse>();
    let started!: () => void;
    const startedP = new Promise<void>((resolve) => {
      started = resolve;
    });
    const listSpy = vi.spyOn(client, 'listTasks').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const boot = useAppStore.getState().bootstrap();
    await startedP;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      gate.resolve({ tasks: [], stats: {} as never, doneTotal: 0 });
      await Promise.resolve();
      await Promise.resolve();
    });
    await boot;
    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(10));
    expect(listSpy.mock.calls.length).toBeGreaterThanOrEqual(2);
    expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_001')).toBe(true);
  });

  it('retriggers refreshTasks when accountGen changes while a task load is in flight', async () => {
    const client = await bootstrapStore();
    const gate = deferred<TaskListResponse>();
    let started!: () => void;
    const startedP = new Promise<void>((resolve) => {
      started = resolve;
    });
    vi.spyOn(client, 'listTasks').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const pending = useAppStore.getState().refreshTasks();
    await startedP;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      gate.resolve({ tasks: [], stats: {} as never, doneTotal: 0 });
      await Promise.resolve();
      await Promise.resolve();
    });
    await pending;
    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(10));
  });
});

describe('v2.0 final-2 review: edit invalidation token and single prompt', () => {
  async function openEditWithDraft() {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_001', '编辑失效令牌', 'req-final2-edit-token');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));
    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const row = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '编辑' }));
    await waitFor(() => expect(manager.querySelector('#feedback-edit-reason')).toBeTruthy());
    fireEvent.change(manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement, {
      target: { value: '本地未保存草稿' },
    });
    return { client, manager, feedbackId };
  }

  function mockReconnectDetail404(client: MockCoreClient): void {
    vi.spyOn(client, 'getDismissFeedback').mockRejectedValueOnce(new CoreApiError('未找到该记录', 404, 'NOT_FOUND'));
    vi.spyOn(client, 'listDismissFeedback').mockResolvedValueOnce({
      items: [],
      total: 0,
      talks: [],
      limit: 10,
      offset: 0,
    });
  }

  it('keeps the draft and shows one deleted status when a late old save succeeds after reconnect 404', async () => {
    const { client, manager, feedbackId } = await openEditWithDraft();
    const item = useAppStore.getState().feedbackItems.find((entry) => entry.id === feedbackId)!;
    const saveGate = deferred<DismissFeedbackItem>();
    vi.spyOn(client, 'updateDismissFeedback').mockImplementationOnce(() => saveGate.promise);
    fireEvent.click(within(manager).getByRole('button', { name: '保存' }));
    await waitFor(() => expect(within(manager).getByRole('button', { name: '保存中…' })).toBeTruthy());
    mockReconnectDetail404(client);
    triggerReconnect();
    await waitFor(() => expect(manager.textContent).toContain('记录已被删除'));
    await waitFor(() => expect(within(manager).getByRole('button', { name: '保存' }).hasAttribute('disabled')).toBe(true));
    await act(async () => {
      saveGate.resolve({ ...item, reason: '旧保存成功', revision: item.revision + 1 });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect((manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement).value).toBe('本地未保存草稿');
    expect(manager.textContent).toContain('记录已被删除');
    expect(within(manager).getAllByText('记录已被删除')).toHaveLength(1);
    expect(manager.querySelector('[role="alert"]')).toBeNull();
  });

  it('shows only one clear prompt when a late old save times out after reconnect 404', async () => {
    const { client, manager } = await openEditWithDraft();
    const saveGate = deferred<DismissFeedbackItem>();
    vi.spyOn(client, 'updateDismissFeedback').mockImplementationOnce(() => saveGate.promise);
    fireEvent.click(within(manager).getByRole('button', { name: '保存' }));
    await waitFor(() => expect(within(manager).getByRole('button', { name: '保存中…' })).toBeTruthy());
    mockReconnectDetail404(client);
    triggerReconnect();
    await waitFor(() => expect(manager.textContent).toContain('记录已被删除'));
    await act(async () => {
      saveGate.reject(new CoreApiError('核心服务响应超时', null, 'CORE_TIMEOUT'));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect((manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement).value).toBe('本地未保存草稿');
    expect(within(manager).getAllByText('记录已被删除')).toHaveLength(1);
    expect(manager.querySelector('[role="alert"]')).toBeNull();
  });
});

describe('v2.0 final-2 review: user-facing dismiss errors', () => {
  it('maps raw internal-field failures to concise Chinese alert copy in the dismiss dialog', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const dialog = openDismissDialog(container, 'tsk_mock_001');
    const reason = dialog.querySelector('#dismiss-reason') as HTMLTextAreaElement;
    fireEvent.change(reason, { target: { value: '降噪词上限草稿' } });
    vi.spyOn(client, 'dismissTaskWithFeedback').mockRejectedValueOnce(
      new CoreApiError('noise_keywords must contain at most 100 entries', 400, 'BAD_REQUEST'),
    );
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() =>
      expect(within(dialog).getByRole('alert').textContent).toBe('降噪关键词已达上限，请先清理部分关键词'),
    );
    expect(within(dialog).getByRole('alert').textContent).not.toMatch(/noise_keywords/i);

    vi.spyOn(client, 'dismissTaskWithFeedback').mockRejectedValueOnce(
      new CoreApiError('preview_matched requires expected_context_digest', 400, 'INVALID_CONTEXT_MODE'),
    );
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(within(dialog).getByRole('alert').textContent).not.toMatch(/expected_context_digest/i));
    expect(within(dialog).getByRole('alert').textContent?.length).toBeGreaterThan(0);
    expect((dialog.querySelector('#dismiss-reason') as HTMLTextAreaElement).value).toBe('降噪词上限草稿');
  });
});
