import { act, fireEvent, render, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { CoreApiError, parseCoreError } from './api/client';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type {
  CommittedDismissResult,
  DismissFeedbackListResponse,
  HealthResponse,
  UndoDismissOperationResult,
} from './api/types';
import { UndoBar } from './components/common/UndoBar';
import { resetAppStore, useAppStore, type RouteName, type UndoEntry } from './stores/appStore';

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
    operationId: 'op-review',
    taskId: 'tsk_mock_001',
    feedbackId: 'fb-review',
    feedback: { id: 'fb-review', revision: 1 },
    contextStatus: 'captured',
    contextCount: 0,
    mutedChat: null,
    addedKeyword: null,
    configChanged: false,
    undo: { operationId: 'op-review', expiresAt: 1012, feedbackId: 'fb-review', feedbackRevision: 1 },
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

function chatExpanded(dialog: HTMLElement): boolean {
  const trigger = dialog.querySelector('.qq-dismiss-fold__trigger') as HTMLButtonElement | null;
  return trigger?.getAttribute('aria-expanded') === 'true';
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

describe('v2.0 review regressions: dismiss modal locking and modes', () => {
  it('keeps reason_only after collapsing the chat fold and preserves drafts when capabilities disappear', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const dialog = openDismissDialog(container, 'tsk_mock_001');
    expect(dialog.getAttribute('data-mode')).toBe('v2');
    const reason = dialog.querySelector('#dismiss-reason') as HTMLTextAreaElement;
    fireEvent.change(reason, { target: { value: '这是背景通知' } });

    const chatTrigger = dialog.querySelector('.qq-dismiss-fold__trigger') as HTMLButtonElement;
    fireEvent.click(chatTrigger);
    await waitFor(() =>
      expect(dialog.querySelector('.qq-dismiss-fold__trigger')?.textContent).toContain('关联聊天 ·'),
    );
    expect(chatExpanded(dialog)).toBe(true);
    const reasonOnlyLabel = Array.from(dialog.querySelectorAll('label.qq-dismiss-check')).find((label) =>
      label.textContent?.includes('仅保存原因'),
    ) as HTMLLabelElement;
    const reasonOnlyInput = reasonOnlyLabel.querySelector('input') as HTMLInputElement;
    fireEvent.click(reasonOnlyInput);
    expect(reasonOnlyInput.checked).toBe(true);

    // Collapse after checking reason_only: the mode must still be honoured.
    fireEvent.click(dialog.querySelector('.qq-dismiss-fold__trigger') as HTMLButtonElement);
    expect(chatExpanded(dialog)).toBe(false);

    const dismissSpy = vi.spyOn(client, 'dismissTaskWithFeedback');
    fireEvent.click(dialog.querySelector('button[type="submit"]') as HTMLButtonElement);
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));
    expect(dismissSpy.mock.calls[0]?.[1]).toMatchObject({ context_mode: 'reason_only' });
    expect(dismissSpy.mock.calls[0]?.[1].expected_context_digest).toBeUndefined();
    await waitFor(() => expect(document.querySelector('.qq-dismiss-modal')).toBeNull());

    // Protocol mode and initial account stay locked; losing capabilities must
    // never turn a non-empty draft into ordinary /dismiss.
    const second = openDismissDialog(container, 'tsk_mock_002');
    expect(second.getAttribute('data-mode')).toBe('v2');
    const draft = second.querySelector('#dismiss-reason') as HTMLTextAreaElement;
    fireEvent.change(draft, { target: { value: '切能力前草稿' } });
    const legacySpy = vi.spyOn(client, 'dismissTask');
    const health = useAppStore.getState().health!;
    act(() => {
      useAppStore.setState({ health: { ...health, capabilities: undefined } as unknown as HealthResponse });
    });
    expect(second.getAttribute('data-mode')).toBe('v2');
    fireEvent.click(second.querySelector('button[type="submit"]') as HTMLButtonElement);
    await waitFor(() => expect(second.querySelector('[role="alert"]')?.textContent).toBeTruthy());
    expect(second.querySelector('[role="alert"]')?.textContent).not.toContain('request_id');
    expect((second.querySelector('#dismiss-reason') as HTMLTextAreaElement).value).toBe('切能力前草稿');
    expect(dismissSpy).toHaveBeenCalledTimes(1);
    expect(legacySpy).not.toHaveBeenCalled();
    expect(document.querySelector('.qq-dismiss-modal')).toBeTruthy();
  });

  it('sanitizes internal request_id error prompts for both wire and mock errors', () => {
    const conflict = parseCoreError(
      'HTTP 409: {"code":"IDEMPOTENCY_CONFLICT","error":"request_id was already used with a different request"}',
    );
    expect(conflict.code).toBe('IDEMPOTENCY_CONFLICT');
    expect(conflict.message).not.toContain('request_id');
    const empty = parseCoreError('HTTP 400: {"code":"BAD_REQUEST","error":"request_id must not be empty"}');
    expect(empty.message).not.toContain('request_id');
    const partial = parseCoreError(
      'HTTP 500: {"code":"CONFIG_APPLIED_DISMISS_FAILED","error":"config applied but dismiss failed; retry with the same request_id"}',
    );
    expect(partial.message).toContain('设置已保存');
    expect(partial.message).not.toContain('request_id');
    const direct = parseCoreError(new CoreApiError('request_id 已用于不同请求', 409, 'IDEMPOTENCY_CONFLICT'));
    expect(direct.message).not.toContain('request_id');
  });
});

describe('v2.0 review regressions: feedback manager account and deletion safety', () => {
  it('preserves the edit draft and shows 记录已被删除 when another window deletes the record', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_001', '原因甲', 'req-review-edit');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));

    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector(`[data-feedback-id="${feedbackId}"]`)).toBeTruthy());
    const row = manager.querySelector(`[data-feedback-id="${feedbackId}"]`) as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '编辑' }));
    await waitFor(() => expect(manager.querySelector('#feedback-edit-reason')).toBeTruthy());
    const editArea = manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement;
    fireEvent.change(editArea, { target: { value: '本地未保存草稿' } });
    // Edit view has a single footer 取消 and no duplicate top 返回 button.
    expect(within(manager).queryByRole('button', { name: /返回/ })).toBeNull();
    expect(within(manager).getByRole('button', { name: '取消' })).toBeTruthy();

    const item = useAppStore.getState().feedbackItems.find((entry) => entry.id === feedbackId)!;
    await act(async () => {
      await client.deleteDismissFeedback(item.id, item.revision);
    });
    await waitFor(() => expect(manager.textContent).toContain('记录已被删除'));
    expect(manager.querySelector('#feedback-edit-reason')).toBeTruthy();
    expect((manager.querySelector('#feedback-edit-reason') as HTMLTextAreaElement).value).toBe('本地未保存草稿');
    expect(manager.querySelectorAll('.qq-feedback-row')).toHaveLength(0);
  });

  it('resets manager state on account switch and drops stale recapture previews without posting', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const feedbackId = await dismissDirect('tsk_mock_003', '仅保存原因', 'req-review-acct', 'reason_only');
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));
    const item = useAppStore.getState().feedbackItems[0]!;
    expect(item.id).toBe(feedbackId);
    const oldPreview = await client.getDismissFeedbackRecapturePreview(feedbackId);
    const gate = deferred<typeof oldPreview>();
    let previewStarted!: () => void;
    const started = new Promise<void>((resolve) => {
      previewStarted = resolve;
    });
    vi.spyOn(client, 'getDismissFeedbackRecapturePreview').mockImplementationOnce(() => {
      previewStarted();
      return gate.promise;
    });
    const recapturePostSpy = vi.spyOn(client, 'recaptureDismissFeedback');

    const manager = await openFeedbackManager(container);
    await waitFor(() => expect(manager.querySelector('[data-feedback-id]')).toBeTruthy());
    const row = manager.querySelector('[data-feedback-id]') as HTMLElement;
    fireEvent.click(within(row).getByRole('button', { name: '重新关联聊天' }));
    await started;
    expect(manager.querySelector('.qq-feedback-recapture')).toBeTruthy();

    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await waitFor(() => expect(manager.querySelector('.qq-feedback-recapture')).toBeNull());
    expect(manager.querySelectorAll('.qq-feedback-row')).toHaveLength(0);

    await act(async () => {
      gate.resolve(oldPreview);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(manager.querySelector('.qq-feedback-recapture')).toBeNull();
    expect(manager.querySelector('.qq-feedback-row')).toBeNull();
    expect(recapturePostSpy).not.toHaveBeenCalled();
  });
});

describe('v2.0 review regressions: store generation guards, undo timing and SSE', () => {
  it('accounts for refresh latency in undo duration and falls back to one toast when no window remains', async () => {
    const client = await bootstrapStore();
    const store = useAppStore.getState();
    const task1 = store.tasks.find((item) => item.id === 'tsk_mock_001')!;
    const task2 = store.tasks.find((item) => item.id === 'tsk_mock_002')!;
    let now = 1000;
    const dateSpy = vi.spyOn(Date, 'now').mockImplementation(() => now);
    try {
      vi.spyOn(client, 'dismissTaskWithFeedback').mockImplementationOnce(async () => {
        now = 5000;
        return committedResult({
          taskId: task1.id,
          feedbackId: 'fb-latency-1',
          feedback: { id: 'fb-latency-1', revision: 1 },
          undo: { operationId: 'op-latency-1', expiresAt: 1012, feedbackId: 'fb-latency-1', feedbackRevision: 1 },
          serverNow: 1000,
        });
      });
      vi.spyOn(client, 'listDismissFeedback').mockImplementationOnce(() => {
        // Refresh took 6s after the response, leaving only the 12s server deadline.
        now = 11_000;
        return Promise.resolve({ items: [], total: 0, talks: [], limit: 10, offset: 0 });
      });
      let outcome = await act(async () =>
        useAppStore.getState().dismissTaskWithFeedback(task1.id, {
          reason: '刷新延迟一',
          contextMode: 'fresh',
          expectedTaskRevision: task1.taskRevision ?? '',
          requestId: 'req-latency-1',
        }),
      );
      expect(outcome.ok).toBe(true);
      expect(outcome.durationMs).toBe(2_000);
      const entry = useAppStore.getState().undoEntry;
      expect(entry?.kind).toBe('dismiss');
      if (entry?.kind === 'dismiss') {
        expect(entry.armedAt).toBe(11_000);
        expect(entry.expiresAt).toBe(13_000);
        expect(entry.durationMs).toBe(2_000);
      }

      now = 20_000;
      const before = useAppStore
        .getState()
        .toasts.filter((toast) => toast.text.includes('已标记为非待办')).length;
      vi.spyOn(client, 'dismissTaskWithFeedback').mockImplementationOnce(async () => {
        now = 24_000;
        return committedResult({
          taskId: task2.id,
          feedbackId: 'fb-latency-2',
          feedback: { id: 'fb-latency-2', revision: 1 },
          undo: { operationId: 'op-latency-2', expiresAt: 1012, feedbackId: 'fb-latency-2', feedbackRevision: 1 },
          serverNow: 1000,
        });
      });
      vi.spyOn(client, 'listDismissFeedback').mockImplementationOnce(() => {
        // Refresh consumed the entire 12s window: no UndoBar, one compact toast.
        now = 40_000;
        return Promise.resolve({ items: [], total: 0, talks: [], limit: 10, offset: 0 });
      });
      outcome = await act(async () =>
        useAppStore.getState().dismissTaskWithFeedback(task2.id, {
          reason: '刷新延迟二',
          contextMode: 'fresh',
          expectedTaskRevision: task2.taskRevision ?? '',
          requestId: 'req-latency-2',
        }),
      );
      expect(outcome.ok).toBe(true);
      expect(outcome.durationMs).toBe(0);
      expect(useAppStore.getState().undoEntry).toBeNull();
      expect(
        useAppStore.getState().toasts.filter((toast) => toast.text.includes('已标记为非待办')).length,
      ).toBe(before + 1);
    } finally {
      dateSpy.mockRestore();
    }
  });

  it('drops stale dismiss responses after the refresh await and clears old undo on account switch', async () => {
    const client = await bootstrapStore();
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const gate = deferred<DismissFeedbackListResponse>();
    let started!: () => void;
    const listStarted = new Promise<void>((resolve) => {
      started = resolve;
    });
    const listSpy = vi.spyOn(client, 'listDismissFeedback').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const pending = useAppStore.getState().dismissTaskWithFeedback(task.id, {
      reason: '切号在刷新中',
      contextMode: 'fresh',
      expectedTaskRevision: task.taskRevision ?? '',
      requestId: 'req-stale-refresh',
      initialAccount: useAppStore.getState().feedbackAccountKey,
    });
    await listStarted;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      gate.resolve({ items: [], total: 0, talks: [], limit: 10, offset: 0 });
      await Promise.resolve();
    });
    const outcome = await pending;
    expect(outcome.ok).toBe(false);
    expect(outcome.code).toBe('ACCOUNT_CHANGED');
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(useAppStore.getState().feedbackItems).toHaveLength(0);
    expect(listSpy).toHaveBeenCalled();
  });

  it('never merges a stale undo response from the old account after account switch', async () => {
    const client = await bootstrapStore();
    const originalTask = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const feedbackId = await dismissDirect('tsk_mock_001', '旧账号撤销', 'req-stale-undo');
    const entry = useAppStore.getState().undoEntry;
    expect(entry?.kind).toBe('dismiss');
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    const gate = deferred<UndoDismissOperationResult>();
    let started!: () => void;
    const undoStarted = new Promise<void>((resolve) => {
      started = resolve;
    });
    vi.spyOn(client, 'undoDismissOperation').mockImplementationOnce(() => {
      started();
      return gate.promise;
    });
    const pending = useAppStore.getState().undoLast();
    await undoStarted;
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await act(async () => {
      gate.resolve({
        ok: true,
        operationState: 'undone',
        alreadyUndone: false,
        restored: true,
        feedbackRemoved: true,
        operationId: entry.operationId,
        taskId: originalTask.id,
        feedbackId,
        task: { ...originalTask, sourceAccount: 'wxid_account_a' },
        taskRevision: originalTask.taskRevision ?? undefined,
        serverNow: 1200,
      });
      await Promise.resolve();
    });
    expect(await pending).toBe(false);
    expect(useAppStore.getState().undoing).toBe(false);
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(useAppStore.getState().tasks.some((task) => task.id === originalTask.id)).toBe(false);
  });

  it('ordinary dismiss with an armed UndoBar does not duplicate a toast', async () => {
    await bootstrapStore();
    const before = useAppStore
      .getState()
      .toasts.filter((toast) => toast.text.includes('已标记为非待办')).length;
    let ok = false;
    await act(async () => {
      ok = await useAppStore.getState().dismissTaskAsNoise('tsk_mock_003');
    });
    expect(ok).toBe(true);
    expect(useAppStore.getState().undoEntry?.kind).toBe('restore');
    expect(
      useAppStore.getState().toasts.filter((toast) => toast.text.includes('已标记为非待办')).length,
    ).toBe(before);
  });

  it('refreshes open manager detail on reconnect, invalidates it on already_undone undo, and refreshes count on account switch', async () => {
    const client = await bootstrapStore();
    const taskSnapshot = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const feedbackId = await dismissDirect('tsk_mock_001', '管理缓存', 'req-detail-cache');
    await act(async () => {
      useAppStore.getState().openFeedbackManager();
    });
    await act(async () => {
      await useAppStore.getState().openFeedbackDetail(feedbackId);
    });
    await waitFor(() => expect(useAppStore.getState().feedbackDetail?.id).toBe(feedbackId));

    const detailSpy = vi.spyOn(client, 'getDismissFeedback');
    useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: false, reason: '断开' } });
    useAppStore.getState().handleCoreEvent({ type: 'connection', payload: { connected: true } });
    await waitFor(() => expect(detailSpy).toHaveBeenCalledWith(feedbackId));
    expect(useAppStore.getState().feedbackDetailId).toBe(feedbackId);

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
      tasks: [taskSnapshot, ...useAppStore.getState().tasks],
      stats: {} as never,
      doneTotal: useAppStore.getState().doneTotal ?? 0,
    });
    await act(async () => {
      await useAppStore.getState().undoLast();
    });
    expect(useAppStore.getState().feedbackDetailId).toBeNull();
    expect(useAppStore.getState().feedbackDetail).toBeNull();
    expect(useAppStore.getState().undoEntry).toBeNull();

    const listSpy = vi.spyOn(client, 'listDismissFeedback');
    await act(async () => {
      await client.updateConfig({ wechat_account: 'wxid_account_b' });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b'));
    await waitFor(() => expect(listSpy).toHaveBeenCalled());
    expect(listSpy.mock.calls.some((call) => call[0]?.offset === 0)).toBe(true);
  });
});

describe('v2.0 review regressions: UndoBar timing and keyboard pass-through', () => {
  it('keeps the countdown bar anchored to fixed armedAt/expiresAt across re-renders', () => {
    const dateSpy = vi.spyOn(Date, 'now').mockReturnValue(3_000);
    const entry: UndoEntry = {
      id: 'undo_timer',
      opId: 'undo_timer',
      label: '已标记为非待办',
      kind: 'dismiss',
      operationId: 'op_timer',
      taskId: 'tsk_timer',
      feedbackId: 'fb_timer',
      feedbackRevision: 1,
      armedAt: 1_000,
      expiresAt: 9_000,
      durationMs: 8_000,
    };
    useAppStore.setState({ undoEntry: entry, undoing: false });
    const view = render(<UndoBar />);
    try {
      let timer = view.container.querySelector('.qq-undo-bar__timer') as HTMLElement;
      expect(timer.style.animationDuration).toBe('8000ms');
      expect(timer.style.animationDelay).toBe('-2000ms');

      // A later re-render (e.g. conflict label change) must not shift the delay.
      dateSpy.mockReturnValue(5_000);
      act(() => {
        useAppStore.setState({
          undoEntry: { ...entry, conflict: true, label: '记录已修改，将保留' },
        });
      });
      timer = view.container.querySelector('.qq-undo-bar__timer') as HTMLElement;
      expect(timer.style.animationDuration).toBe('8000ms');
      expect(timer.style.animationDelay).toBe('-2000ms');
      expect(view.container.querySelector('.qq-undo-bar')?.getAttribute('data-armed-at')).toBe('1000');
      expect(view.container.querySelector('.qq-undo-bar')?.getAttribute('data-expires-at')).toBe('9000');
    } finally {
      act(() => view.unmount());
      dateSpy.mockRestore();
      useAppStore.setState({ undoEntry: null });
    }
  });

  it('lets native text undo pass through while the feedback manager is open', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    act(() => {
      useAppStore.setState({ feedbackManagerOpen: true });
    });
    const search = (await waitFor(() => {
      const input = document.querySelector('.qq-feedback-search') as HTMLInputElement | null;
      expect(input).toBeTruthy();
      return input!;
    })) as HTMLInputElement;
    const event = new KeyboardEvent('keydown', {
      key: 'z',
      metaKey: true,
      bubbles: true,
      cancelable: true,
    });
    search.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(false);

    const editable = document.createElement('div');
    editable.setAttribute('contenteditable', 'true');
    Object.defineProperty(editable, 'isContentEditable', { configurable: true, value: true });
    document.body.appendChild(editable);
    try {
      const editableEvent = new KeyboardEvent('keydown', {
        key: 'z',
        metaKey: true,
        bubbles: true,
        cancelable: true,
      });
      editable.dispatchEvent(editableEvent);
      expect(editableEvent.defaultPrevented).toBe(false);
    } finally {
      editable.remove();
    }

    const backgroundEvent = new KeyboardEvent('keydown', {
      key: 'z',
      metaKey: true,
      bubbles: true,
      cancelable: true,
    });
    window.dispatchEvent(backgroundEvent);
    expect(backgroundEvent.defaultPrevented).toBe(true);
  });
});
