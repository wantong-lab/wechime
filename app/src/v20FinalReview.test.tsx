import { act, fireEvent, render, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { CoreApiError } from './api/client';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type {
  CommittedDismissResult,
  CoreConfig,
  DismissFeedbackItem,
  DismissFeedbackListResponse,
  DismissTaskResult,
  TaskListResponse,
  UndoDismissOperationResult,
} from './api/types';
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

function committedResult(overrides: Partial<CommittedDismissResult> = {}): CommittedDismissResult {
  return {
    operationState: 'committed',
    ok: true,
    dismissed: true,
    operationId: 'op-final',
    taskId: 'tsk_mock_001',
    feedbackId: 'fb-final',
    feedback: { id: 'fb-final', revision: 1 },
    contextStatus: 'captured',
    contextCount: 0,
    mutedChat: null,
    addedKeyword: null,
    configChanged: false,
    undo: { operationId: 'op-final', expiresAt: 1012, feedbackId: 'fb-final', feedbackRevision: 1 },
    serverNow: 1000,
    ...overrides,
  };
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

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
});

describe('v2.0 final review: account switch stale guards', () => {
  it('drops an ordinary dismiss response after account switch without removing tasks or arming restore Undo', async () => {
    const client = await bootstrapStore();
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const gate = deferred<DismissTaskResult>();
    let started!: () => void;
    const startedP = new Promise<void>((resolve) => {
      started = resolve;
    });
    vi.spyOn(client, 'dismissTask').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const pending = useAppStore.getState().dismissTaskAsNoise(task.id);
    await startedP;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    const taskIdsBefore = useAppStore.getState().tasks.map((item) => item.id);
    await act(async () => {
      gate.resolve({ ok: true, dismissed: true, id: task.id, mutedChat: null, addedKeyword: null });
      await Promise.resolve();
    });
    expect(await pending).toBe(false);
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(useAppStore.getState().tasks.map((item) => item.id)).toEqual(taskIdsBefore);
    expect(useAppStore.getState().tasks.some((item) => item.id === task.id)).toBe(true);
  });

  it('drops an ordinary dismiss whose config refresh resolves after account switch', async () => {
    const client = await bootstrapStore();
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    const oldConfig = useAppStore.getState().config!;
    const gate = deferred<CoreConfig>();
    let started!: () => void;
    const startedP = new Promise<void>((resolve) => {
      started = resolve;
    });
    vi.spyOn(client, 'dismissTask').mockResolvedValueOnce({
      ok: true,
      dismissed: true,
      id: task.id,
      mutedChat: null,
      addedKeyword: '切号刷新词',
    });
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const pending = useAppStore.getState().dismissTaskAsNoise(task.id, { noiseKeyword: '切号刷新词' });
    await startedP;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      gate.resolve(oldConfig);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(await pending).toBe(false);
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(useAppStore.getState().tasks.some((item) => item.id === task.id)).toBe(true);
    expect(resolveFeedbackAccount(useAppStore.getState())).toBe('wxid_account_b');
  });

  it('shows an account-switch error in the dismiss dialog instead of closing after a stale ordinary request', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const dialog = openDismissDialog(container, 'tsk_mock_002');
    const gate = deferred<DismissTaskResult>();
    let started!: () => void;
    const startedP = new Promise<void>((resolve) => {
      started = resolve;
    });
    vi.spyOn(client, 'dismissTask').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await startedP;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      gate.resolve({ ok: true, dismissed: true, id: 'tsk_mock_002', mutedChat: null, addedKeyword: null });
      await Promise.resolve();
    });
    await waitFor(() => expect(within(dialog).getByRole('alert').textContent).toContain('账号已切换'));
    expect(document.querySelector('.qq-undo-bar')).toBeNull();
    expect(screenQueryDismissModal()).toBeTruthy();
  });

  it('guards idempotent undo refresh after account switch and never merges old-account tasks', async () => {
    const client = await bootstrapStore();
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    await dismissDirect(task.id, '幂等撤销继代', 'req-final-idempotent-undo');
    const entry = useAppStore.getState().undoEntry;
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    const gate = deferred<TaskListResponse>();
    let started!: () => void;
    const startedP = new Promise<void>((resolve) => {
      started = resolve;
    });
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
    vi.spyOn(client, 'listTasks').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const pending = useAppStore.getState().undoLast();
    await startedP;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      gate.resolve({ tasks: [{ ...task, sourceAccount: task.sourceAccount ?? 'wxid_dm****mock' }], stats: {} as never });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(await pending).toBe(false);
    expect(useAppStore.getState().tasks.some((item) => item.id === task.id)).toBe(false);
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(useAppStore.getState().undoing).toBe(false);
  });

  it('drops stale feedback list and detail responses after account switch', async () => {
    const client = await bootstrapStore();
    const feedbackId = await dismissDirect('tsk_mock_001', '旧账号列表详情', 'req-final-stale-list');
    const oldItem = useAppStore.getState().feedbackItems.find((item) => item.id === feedbackId)!;
    const listGate = deferred<DismissFeedbackListResponse>();
    const detailGate = deferred<DismissFeedbackItem>();
    let listStarted!: () => void;
    let detailStarted!: () => void;
    const listStartedP = new Promise<void>((resolve) => {
      listStarted = resolve;
    });
    const detailStartedP = new Promise<void>((resolve) => {
      detailStarted = resolve;
    });
    vi.spyOn(client, 'listDismissFeedback').mockImplementationOnce(() => {
      listStarted();
      return listGate.promise;
    });
    vi.spyOn(client, 'getDismissFeedback').mockImplementationOnce(() => {
      detailStarted();
      return detailGate.promise;
    });
    const listPending = useAppStore.getState().refreshFeedbackList();
    const detailPending = useAppStore.getState().openFeedbackDetail(feedbackId);
    await Promise.all([listStartedP, detailStartedP]);
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      listGate.resolve({ items: [oldItem], total: 1, talks: [], limit: 10, offset: 0 });
      detailGate.resolve(oldItem);
      await Promise.resolve();
      await Promise.resolve();
    });
    await Promise.all([listPending, detailPending]);
    expect(useAppStore.getState().feedbackItems).toHaveLength(0);
    expect(useAppStore.getState().feedbackTotal).toBe(0);
    expect(useAppStore.getState().feedbackDetailId).toBeNull();
    expect(useAppStore.getState().feedbackDetail).toBeNull();
  });
});

function screenQueryDismissModal(): Element | null {
  return document.querySelector('.qq-dismiss-modal');
}

describe('v2.0 final review: configured account cleared to empty', () => {
  it('clears account, caches, detail, undo and blocks old-account preview/recapture immediately', async () => {
    const client = await bootstrapStore();
    const feedbackId = await dismissDirect('tsk_mock_001', '清空账号前', 'req-final-clear');
    await act(async () => {
      useAppStore.getState().openFeedbackManager();
      await useAppStore.getState().openFeedbackDetail(feedbackId);
    });
    expect(useAppStore.getState().feedbackDetailId).toBe(feedbackId);
    expect(useAppStore.getState().undoEntry).not.toBeNull();
    const previewSpy = vi.spyOn(client, 'getDismissFeedbackRecapturePreview');
    const recaptureSpy = vi.spyOn(client, 'recaptureDismissFeedback');
    await act(async () => {
      await client.updateConfig({ wechat_account: '' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe(''));
    expect(resolveFeedbackAccount(useAppStore.getState())).toBe('');
    expect(useAppStore.getState().config?.wechatAccount ?? '').toBe('');
    expect(useAppStore.getState().feedbackItems).toHaveLength(0);
    expect(useAppStore.getState().feedbackTotal).toBe(0);
    expect(useAppStore.getState().feedbackDetailId).toBeNull();
    expect(useAppStore.getState().feedbackDetail).toBeNull();
    expect(useAppStore.getState().undoEntry).toBeNull();
    await expect(useAppStore.getState().getDismissFeedbackRecapturePreview(feedbackId)).rejects.toMatchObject({
      code: 'ACCOUNT_CHANGED',
    });
    await expect(
      useAppStore.getState().recaptureDismissFeedback(feedbackId, {
        revision: 1,
        expected_context_digest: 'stale-digest',
      }),
    ).rejects.toMatchObject({ code: 'ACCOUNT_CHANGED' });
    expect(previewSpy).not.toHaveBeenCalled();
    expect(recaptureSpy).not.toHaveBeenCalled();
    await act(async () => {
      await useAppStore.getState().refreshAll();
    });
    expect(resolveFeedbackAccount(useAppStore.getState())).toBe('');
    expect(useAppStore.getState().feedbackAccountKey).toBe('');
    expect(useAppStore.getState().feedbackItems).toHaveLength(0);
  });

  it('clears immediately on config.changed empty account and ignores an in-flight old config refresh', async () => {
    const client = await bootstrapStore();
    const feedbackId = await dismissDirect('tsk_mock_001', '事件清空前', 'req-final-event-clear');
    const oldConfig = useAppStore.getState().config!;
    expect(oldConfig.wechatAccount).toBeTruthy();
    const emptyConfig: CoreConfig = { ...oldConfig };
    delete emptyConfig.wechatAccount;
    const gate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig')
      .mockImplementationOnce(() => gate.promise)
      .mockResolvedValueOnce(emptyConfig);
    const refreshPending = useAppStore.getState().refreshConfig();
    await act(async () => {
      useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: { wechat_account: '' } });
    });
    expect(useAppStore.getState().feedbackAccountKey).toBe('');
    expect(resolveFeedbackAccount(useAppStore.getState())).toBe('');
    expect(useAppStore.getState().feedbackItems).toHaveLength(0);
    expect(useAppStore.getState().feedbackDetailId).toBeNull();
    expect(useAppStore.getState().undoEntry).toBeNull();
    await act(async () => {
      gate.resolve(oldConfig);
      await Promise.resolve();
      await Promise.resolve();
    });
    await refreshPending;
    expect(useAppStore.getState().feedbackAccountKey).toBe('');
    expect(resolveFeedbackAccount(useAppStore.getState())).toBe('');
    expect(useAppStore.getState().feedbackItems).toHaveLength(0);
    expect(useAppStore.getState().feedbackDetailId).toBeNull();
    expect(feedbackId).toBeTruthy();
  });

  it('drops an old recapture preview and blocks posting after account clears in the manager', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_003', '仅保存原因', 'req-final-clear-manager', 'reason_only');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));
    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const oldPreview = await client.getDismissFeedbackRecapturePreview(feedbackId);
    const gate = deferred<typeof oldPreview>();
    let started!: () => void;
    const startedP = new Promise<void>((resolve) => {
      started = resolve;
    });
    vi.spyOn(client, 'getDismissFeedbackRecapturePreview').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const recaptureSpy = vi.spyOn(client, 'recaptureDismissFeedback');
    const row = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '重新关联聊天' }));
    await startedP;
    expect(manager.querySelector('.qq-feedback-recapture')).toBeTruthy();
    await act(async () => {
      await client.updateConfig({ wechat_account: '' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe(''));
    await waitFor(() => expect(manager.querySelector('.qq-feedback-recapture')).toBeNull());
    expect(manager.querySelectorAll('.qq-feedback-row')).toHaveLength(0);
    await act(async () => {
      gate.resolve(oldPreview);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(manager.querySelector('.qq-feedback-recapture')).toBeNull();
    expect(manager.querySelectorAll('.qq-feedback-row')).toHaveLength(0);
    expect(recaptureSpy).not.toHaveBeenCalled();
  });
});

describe('v2.0 final review: reconnect detail 404 and manager locks', () => {
  function triggerReconnect() {
    act(() => {
      useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: false, reason: '断开' } });
      useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: true } });
    });
  }

  it('non-edit reconnect 404 clears detailId and shows a clear deleted alert on the list', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_001', '查看删除提示', 'req-final-reconnect-detail');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));
    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const row = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '查看' }));
    await waitFor(() => expect(useAppStore.getState().feedbackDetail?.id).toBe(feedbackId));
    vi.spyOn(client, 'getDismissFeedback').mockRejectedValueOnce(new CoreApiError('未找到该记录', 404, 'NOT_FOUND'));
    vi.spyOn(client, 'listDismissFeedback').mockResolvedValueOnce({
      items: [],
      total: 0,
      talks: [],
      limit: 10,
      offset: 0,
    });
    triggerReconnect();
    await waitFor(() => expect(useAppStore.getState().feedbackDetailId).toBeNull());
    await waitFor(() => expect(useAppStore.getState().feedbackDetailError).toBe('记录已被删除'));
    await waitFor(() => expect(manager.querySelector('.qq-feedback-search')).toBeTruthy());
    await waitFor(() => {
      const alert = manager.querySelector('.qq-feedback-manager__error[role="alert"]');
      expect(alert?.textContent).toContain('记录已被删除');
    });
    expect(useAppStore.getState().feedbackDetail).toBeNull();
  });

  it('edit reconnect 404 preserves the draft, marks deleted, and save never calls the API or duplicates prompts', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_001', '编辑外部删除', 'req-final-reconnect-edit');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));
    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const row = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '编辑' }));
    await waitFor(() => expect(manager.querySelector('#feedback-edit-reason')).toBeTruthy());
    const editArea = manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement;
    fireEvent.change(editArea, { target: { value: '本地未保存草稿' } });
    const updateSpy = vi.spyOn(client, 'updateDismissFeedback');
    vi.spyOn(client, 'getDismissFeedback').mockRejectedValueOnce(new CoreApiError('未找到该记录', 404, 'NOT_FOUND'));
    vi.spyOn(client, 'listDismissFeedback').mockResolvedValueOnce({
      items: [],
      total: 0,
      talks: [],
      limit: 10,
      offset: 0,
    });
    triggerReconnect();
    await waitFor(() => expect(useAppStore.getState().feedbackDetailId).toBeNull());
    await waitFor(() => expect(manager.textContent).toContain('记录已被删除'));
    expect((manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement).value).toBe('本地未保存草稿');
    expect(within(manager).getAllByText('记录已被删除')).toHaveLength(1);
    expect(manager.querySelector('[role="alert"]')).toBeNull();
    fireEvent.click(within(manager).getByRole('button', { name: '保存' }));
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(updateSpy).not.toHaveBeenCalled();
    expect(within(manager).getAllByText('记录已被删除')).toHaveLength(1);
    expect(manager.querySelector('[role="alert"]')).toBeNull();
    expect(manager.querySelector('#feedback-edit-reason')).toBeTruthy();
  });

  it('resets saving lock on account switch so the manager close key is usable for the new account', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_001', '保存中切号', 'req-final-saving-switch');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));
    const oldItem = useAppStore.getState().feedbackItems.find((item) => item.id === feedbackId)!;
    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const row = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '编辑' }));
    await waitFor(() => expect(manager.querySelector('#feedback-edit-reason')).toBeTruthy());
    fireEvent.change(manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement, {
      target: { value: '切号前保存草稿' },
    });
    const saveGate = deferred<DismissFeedbackItem>();
    vi.spyOn(client, 'updateDismissFeedback').mockImplementationOnce(() => saveGate.promise);
    fireEvent.click(within(manager).getByRole('button', { name: '保存' }));
    await waitFor(() => expect(within(manager).getByRole('button', { name: '保存中…' })).toBeTruthy());
    const closeButton = within(manager).getByRole('button', { name: '关闭非待办记录' }) as HTMLButtonElement;
    expect(closeButton.disabled).toBe(true);
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await waitFor(() => expect(manager.querySelector('#feedback-edit-reason')).toBeNull());
    expect(closeButton.disabled).toBe(false);
    await act(async () => {
      saveGate.resolve({ ...oldItem, reason: '旧账号迟到保存', revision: oldItem.revision + 1 });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(closeButton.disabled).toBe(false);
    expect(manager.querySelector('.qq-feedback-row')).toBeNull();
    fireEvent.click(closeButton);
    await waitFor(() => expect(document.querySelector('.qq-feedback-manager')).toBeNull());
  });
});

describe('v2.0 final review: keep_feedback replay, timers and protocol errors', () => {
  it('keep_feedback replay never falsely invalidates the open feedback detail', async () => {
    const client = await bootstrapStore();
    const taskSnapshot = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const feedbackId = await dismissDirect('tsk_mock_001', '保留反馈撤销', 'req-final-keep-feedback');
    const entry = useAppStore.getState().undoEntry;
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    await act(async () => {
      await useAppStore.getState().openFeedbackDetail(feedbackId);
    });
    expect(useAppStore.getState().feedbackDetailId).toBe(feedbackId);
    const undoSpy = vi.spyOn(client, 'undoDismissOperation').mockRejectedValueOnce(
      new CoreApiError('dismiss feedback was modified', 409, 'FEEDBACK_CHANGED'),
    );
    await act(async () => {
      await useAppStore.getState().undoLast();
    });
    const conflictEntry = useAppStore.getState().undoEntry;
    expect(conflictEntry?.kind === 'dismiss' && conflictEntry.conflict).toBe(true);
    expect(useAppStore.getState().feedbackDetailId).toBe(feedbackId);
    const replay: UndoDismissOperationResult = {
      ok: true,
      operationState: 'undone',
      alreadyUndone: true,
      restored: false,
      feedbackRemoved: false,
      operationId: entry.operationId,
      taskId: entry.taskId,
      feedbackId,
      serverNow: 1300,
    };
    undoSpy.mockResolvedValueOnce(replay);
    vi.spyOn(client, 'listTasks').mockResolvedValueOnce({
      tasks: [taskSnapshot, ...useAppStore.getState().tasks],
      stats: {} as never,
      doneTotal: useAppStore.getState().doneTotal ?? 0,
    });
    let result = false;
    await act(async () => {
      result = await useAppStore.getState().undoLast({ keepFeedback: true });
    });
    expect(result).toBe(true);
    expect(undoSpy.mock.calls.at(-1)?.[1]).toEqual({ keep_feedback: true });
    expect(useAppStore.getState().feedbackDetailId).toBe(feedbackId);
    expect(useAppStore.getState().feedbackDetail?.id).toBe(feedbackId);
    expect(useAppStore.getState().feedbackDetailError).toBeNull();
    expect(useAppStore.getState().undoEntry).toBeNull();
  });

  it('expires Undo exactly 8 seconds after arming under full fake timers', async () => {
    const client = await bootstrapStore();
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2027-01-01T00:00:00Z'));
    try {
      vi.spyOn(client, 'dismissTaskWithFeedback').mockResolvedValueOnce(
        committedResult({
          taskId: task.id,
          feedbackId: 'fb-fake-timer',
          feedback: { id: 'fb-fake-timer', revision: 1 },
          undo: { operationId: 'op-fake-timer', expiresAt: 1012, feedbackId: 'fb-fake-timer', feedbackRevision: 1 },
          serverNow: 1000,
        }),
      );
      await act(async () => {
        const outcome = await useAppStore.getState().dismissTaskWithFeedback(task.id, {
          reason: '完整假时钟计时',
          contextMode: 'fresh',
          expectedTaskRevision: task.taskRevision ?? '',
          requestId: 'req-fake-timer',
        });
        expect(outcome.ok).toBe(true);
      });
      expect(useAppStore.getState().undoEntry).not.toBeNull();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(7999);
      });
      expect(useAppStore.getState().undoEntry).not.toBeNull();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(useAppStore.getState().undoEntry).toBeNull();
    } finally {
      useAppStore.getState().clearUndo();
      vi.useRealTimers();
    }
  });

  it('shows generic user-facing copy for protocol anomalies without internal field names', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const dialog = openDismissDialog(container, 'tsk_mock_001');
    const reason = dialog.querySelector('#dismiss-reason') as HTMLTextAreaElement;
    fireEvent.change(reason, { target: { value: '协议异常草稿' } });
    vi.spyOn(client, 'dismissTaskWithFeedback').mockRejectedValueOnce(
      new CoreApiError('committed 缺少 undo.operation_id; server_now invalid; feedback.id absent', null, 'PROTOCOL_ERROR'),
    );
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(within(dialog).getByRole('alert').textContent).toBe('核心服务响应异常，请稍后重试'));
    const alertText = within(dialog).getByRole('alert').textContent ?? '';
    expect(alertText).not.toMatch(/operation_id|undo|server_now|expires_at|feedback|request_id|协议/i);
    expect((dialog.querySelector('#dismiss-reason') as HTMLTextAreaElement).value).toBe('协议异常草稿');
  });
});
