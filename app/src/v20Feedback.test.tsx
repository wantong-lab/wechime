import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { CoreApiError } from './api/client';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { CommittedDismissResult } from './api/types';
import { resetAppStore, useAppStore, type RouteName } from './stores/appStore';
import { appendReasonChip, countCodePoints } from './utils/feedback';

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

function committedResult(
  overrides: Partial<CommittedDismissResult> = {},
): CommittedDismissResult {
  return {
    operationState: 'committed',
    ok: true,
    dismissed: true,
    operationId: 'op-test',
    taskId: 'tsk_mock_001',
    feedbackId: 'fb-test',
    feedback: { id: 'fb-test', revision: 1 },
    contextStatus: 'captured',
    contextCount: 0,
    mutedChat: null,
    addedKeyword: null,
    configChanged: false,
    undo: { operationId: 'op-test', expiresAt: 1012, feedbackId: 'fb-test', feedbackRevision: 1 },
    serverNow: 1000,
    ...overrides,
  };
}

async function openDismissModal(container: HTMLElement, taskId: string): Promise<HTMLElement> {
  const card = container.querySelector(`[data-task-id="${taskId}"]`) as HTMLElement;
  fireEvent.click(within(card).getByRole('button', { name: '非待办' }));
  return screen.findByRole('dialog', { name: '标记非待办' });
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

describe('v2.0 dismiss modal input, chips and context preview', () => {
  it('appends chips safely, counts Unicode code points, guards IME and validates empty reasons', async () => {
    expect(appendReasonChip('', '他人负责的分工')).toBe('他人负责的分工');
    expect(appendReasonChip('他人负责的分工', '他人负责的分工')).toBe('他人负责的分工');
    expect(appendReasonChip('已有内容', '无需我跟进', 160)).toBe('已有内容；无需我跟进');
    expect(appendReasonChip('他人负责的分工。', '他人负责的分工')).toBe('他人负责的分工。');
    expect(appendReasonChip('无需我跟进！', '无需我跟进')).toBe('无需我跟进！');
    const nearLimit = '字'.repeat(159);
    expect(appendReasonChip(nearLimit, '纯背景/通知', 160)).toBe(nearLimit);
    expect(countCodePoints('😀😀')).toBe(2);

    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const dismissSpy = vi.spyOn(client, 'dismissTaskWithFeedback');
    const dialog = await openDismissModal(container, 'tsk_mock_001');
    expect(dialog.getAttribute('data-mode')).toBe('v2');

    const reason = within(dialog).getByLabelText('原因（可选，供 AI 参考）') as HTMLTextAreaElement;
    expect(document.activeElement).toBe(reason);
    fireEvent.click(within(dialog).getByRole('button', { name: '他人负责的分工' }));
    expect(reason.value).toBe('他人负责的分工');
    fireEvent.click(within(dialog).getByRole('button', { name: '他人负责的分工' }));
    expect(reason.value).toBe('他人负责的分工');
    fireEvent.click(within(dialog).getByRole('button', { name: '无需我跟进' }));
    expect(reason.value).toBe('他人负责的分工；无需我跟进');

    fireEvent.change(reason, { target: { value: '😀'.repeat(161) } });
    expect(countCodePoints(reason.value)).toBe(160);

    fireEvent.change(reason, { target: { value: '纯背景/通知' } });
    fireEvent.compositionStart(reason);
    fireEvent.keyDown(reason, { key: 'Enter', metaKey: true });
    expect(dismissSpy).not.toHaveBeenCalled();
    fireEvent.compositionEnd(reason);
    fireEvent.keyDown(reason, { key: 'Enter', metaKey: true });
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));
    const payload = dismissSpy.mock.calls[0]?.[1];
    expect(payload).toMatchObject({
      reason: '纯背景/通知',
      context_mode: 'fresh',
      mute_chat: false,
      expected_task_revision: expect.any(String),
    });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());

    // Leaving the optional reason blank deliberately uses ordinary dismissal.
    const ordinarySpy = vi.spyOn(client, 'dismissTask');
    const blankDialog = await openDismissModal(container, 'tsk_mock_002');
    fireEvent.change(within(blankDialog).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '   ' } });
    fireEvent.click(within(blankDialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(ordinarySpy).toHaveBeenCalledTimes(1));
    expect(dismissSpy).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());
  });

  it('loads anonymous preview, supports reason_only and resets legacy confirmation on digest change', async () => {
    const client = installFastMock();
    await client.restoreTask({
      id: 'legacy_group',
      title: '旧版群任务',
      status: 'todo',
      priority: 'normal',
      platform: 'wechat',
      source_type: 'wechat',
      source_talker: 'mock_chat_项目交付群',
      source_chat_name: '项目交付群',
      source_account: 'wxid_dm****mock',
      source_msg_seq: 777,
      source_time: 1798000000,
      created_at: 1798000000,
    });
    const originalPreview = client.getTaskDismissContext.bind(client);
    let previewCalls = 0;
    const previewSpy = vi.spyOn(client, 'getTaskDismissContext').mockImplementation(async (id) => {
      const result = await originalPreview(id);
      previewCalls += 1;
      if (previewCalls === 2) {
        return { ...result, contextDigest: 'digest-changed-after-refresh' };
      }
      return result;
    });
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(11));
    const dismissSpy = vi.spyOn(client, 'dismissTaskWithFeedback');
    const dialog = await openDismissModal(container, 'legacy_group');
    const reason = within(dialog).getByLabelText('原因（可选，供 AI 参考）') as HTMLTextAreaElement;
    fireEvent.change(reason, { target: { value: '旧群任务不是我的分工' } });

    const chatToggle = within(dialog).getByRole('button', { name: '▸ 关联聊天' });
    expect(chatToggle.textContent).toBe('▸ 关联聊天');
    fireEvent.click(chatToggle);
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /▾ 关联聊天 · \d+ 条/ })).toBeTruthy());
    expect(dialog.textContent).not.toContain('教务老师');
    expect(dialog.textContent).toContain('其他成员 1');
    const legacyCheckbox = within(dialog).getByRole('checkbox', { name: '附带此旧片段' }) as HTMLInputElement;
    expect(legacyCheckbox.checked).toBe(false);
    fireEvent.click(legacyCheckbox);
    expect(legacyCheckbox.checked).toBe(true);

    // Collapse preserves the selection; re-expand refreshes and a changed digest resets it.
    fireEvent.click(within(dialog).getByRole('button', { name: /▾ 关联聊天/ }));
    expect(within(dialog).getByRole('button', { name: '▸ 关联聊天' })).toBeTruthy();
    fireEvent.click(within(dialog).getByRole('button', { name: '▸ 关联聊天' }));
    await waitFor(() => expect(previewSpy).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect((within(dialog).getByRole('checkbox', { name: '附带此旧片段' }) as HTMLInputElement).checked).toBe(false),
    );
    // Refresh once more with the real digest so the submitted digest matches server state.
    fireEvent.click(within(dialog).getByRole('button', { name: /▾ 关联聊天/ }));
    fireEvent.click(within(dialog).getByRole('button', { name: '▸ 关联聊天' }));
    await waitFor(() => expect(previewSpy).toHaveBeenCalledTimes(3));
    const expectedDigest = (await originalPreview('legacy_group')).contextDigest;
    await waitFor(() =>
      expect(within(dialog).getByRole('button', { name: /▾ 关联聊天 · \d+ 条/ })).toBeTruthy(),
    );
    fireEvent.click(within(dialog).getByRole('checkbox', { name: '附带此旧片段' }));

    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));
    expect(dismissSpy.mock.calls[0]?.[1]).toMatchObject({
      context_mode: 'preview_matched',
      expected_context_digest: expectedDigest,
      include_legacy_context: true,
    });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());
  });

  it('submits reason_only when explicitly selected or when preview loading fails', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const dismissSpy = vi.spyOn(client, 'dismissTaskWithFeedback');
    const dialog = await openDismissModal(container, 'tsk_mock_001');
    fireEvent.change(within(dialog).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '背景通知' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '▸ 关联聊天' }));
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /▾ 关联聊天 · \d+ 条/ })).toBeTruthy());
    fireEvent.click(within(dialog).getByRole('checkbox', { name: '仅保存原因' }));
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));
    const callPayload = dismissSpy.mock.calls[0]?.[1];
    expect(callPayload?.context_mode).toBe('reason_only');
    expect(callPayload?.expected_context_digest).toBeUndefined();
    expect(callPayload?.include_legacy_context).toBe(false);
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());

    // Preview failure degrades to reason_only without losing the reason.
    const second = await openDismissModal(container, 'tsk_mock_002');
    vi.spyOn(client, 'getTaskDismissContext').mockRejectedValueOnce(new Error('preview boom'));
    fireEvent.change(within(second).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '预览失败保留' } });
    fireEvent.click(within(second).getByRole('button', { name: '▸ 关联聊天' }));
    await waitFor(() => expect(within(second).getByText('未读取到关联聊天')).toBeTruthy());
    fireEvent.click(within(second).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(2));
    expect(dismissSpy.mock.calls[1]?.[1]).toMatchObject({
      reason: '预览失败保留',
      context_mode: 'reason_only',
    });
  });
});

describe('v2.0 modal locking, account guard and submitting lock', () => {
  it('locks the initial task revision, keeps input on errors, and never falls back to legacy dismiss', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const before = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_001')!;
    const initialRev = before.taskRevision!;
    const dialog = await openDismissModal(container, 'tsk_mock_001');
    const reason = within(dialog).getByLabelText('原因（可选，供 AI 参考）') as HTMLTextAreaElement;
    fireEvent.change(reason, { target: { value: '开窗时的草稿' } });

    await client.updateTask('tsk_mock_001', { title: '外部更新后的标题' });
    await waitFor(() =>
      expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_001')?.title).toBe('外部更新后的标题'),
    );
    const dismissSpy = vi.spyOn(client, 'dismissTaskWithFeedback');
    const legacySpy = vi.spyOn(client, 'dismissTask');
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));
    expect(dismissSpy.mock.calls[0]?.[1].expected_task_revision).toBe(initialRev);
    await waitFor(() => expect(within(dialog).getByRole('alert').textContent).toContain('待办已更新'));
    expect((within(dialog).getByLabelText('原因（可选，供 AI 参考）') as HTMLTextAreaElement).value).toBe('开窗时的草稿');
    expect(legacySpy).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog', { name: '标记非待办' })).toBeTruthy();
  });

  it('blocks submit after account switch and locks close/backdrop/Esc while submitting', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    // Submitting locks every close path until the request settles.
    const original = client.dismissTaskWithFeedback.bind(client);
    let release!: () => void;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    vi.spyOn(client, 'dismissTaskWithFeedback').mockImplementation(async (...args) => {
      const result = await original(...args);
      await gate;
      return result;
    });
    const dialog = await openDismissModal(container, 'tsk_mock_001');
    fireEvent.change(within(dialog).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '提交中锁定' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(within(dialog).getByRole('button', { name: '处理中…' }).hasAttribute('disabled')).toBe(true));
    expect((within(dialog).getByRole('button', { name: '关闭非待办窗口' }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.keyDown(window, { key: 'Escape' });
    fireEvent.mouseDown(dialog.parentElement!);
    expect(screen.getByRole('dialog', { name: '标记非待办' })).toBeTruthy();
    await act(async () => {
      release();
      await Promise.resolve();
    });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());

    // Account switch after opening blocks submit and invalidates feedback caches.
    const second = await openDismissModal(container, 'tsk_mock_002');
    fireEvent.change(within(second).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '切号前草稿' } });
    const spyAfter = vi.spyOn(client, 'dismissTaskWithFeedback');
    spyAfter.mockClear();
    await client.updateConfig({ wechat_account: 'wxid_other_account' });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_other_account'));
    fireEvent.click(within(second).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(within(second).getByRole('alert').textContent).toContain('账号已切换'));
    expect(spyAfter).not.toHaveBeenCalled();
    expect((within(second).getByLabelText('原因（可选，供 AI 参考）') as HTMLTextAreaElement).value).toBe('切号前草稿');
  });

  it('refreshes preview on CONTEXT_CHANGED without closing', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const previewSpy = vi.spyOn(client, 'getTaskDismissContext');
    const dialog = await openDismissModal(container, 'tsk_mock_001');
    fireEvent.change(within(dialog).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '上下文变化' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '▸ 关联聊天' }));
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /▾ 关联聊天 · \d+ 条/ })).toBeTruthy());
    const beforePreviewCalls = previewSpy.mock.calls.length;
    vi.spyOn(client, 'dismissTaskWithFeedback').mockRejectedValueOnce(
      new CoreApiError('context changed', 409, 'CONTEXT_CHANGED'),
    );
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(within(dialog).getByRole('alert').textContent).toContain('关联聊天已更新'));
    await waitFor(() => expect(previewSpy.mock.calls.length).toBeGreaterThan(beforePreviewCalls));
    expect(screen.getByRole('dialog', { name: '标记非待办' })).toBeTruthy();
    expect((within(dialog).getByLabelText('原因（可选，供 AI 参考）') as HTMLTextAreaElement).value).toBe('上下文变化');
  });
});

describe('v2.0 UndoBar persistence, timing and conflict', () => {
  it('keeps UndoBar mounted across workspace/settings switch and restores via dedicated undo', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const dialog = await openDismissModal(container, 'tsk_mock_002');
    fireEvent.change(within(dialog).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '跨页撤销' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')).toBeTruthy());
    expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('已标记为非待办'))).toBe(false);
    const timer = container.querySelector('.qq-undo-bar__timer') as HTMLElement;
    expect(timer.style.animationDuration).toMatch(/^\d+ms$/);

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    expect(container.querySelector('.qq-main-app > .qq-undo-bar')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: '撤销 (⌘Z)' }));
    await waitFor(() => expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_002')).toBe(true));
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')).toBeNull());
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(0));
    expect((await client.listTasks()).tasks.some((task) => task.id === 'tsk_mock_002')).toBe(true);
  });

  it('computes undo duration from server deadline and full RTT, and degrades to one toast at zero', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    // Full RTT (5000ms) is subtracted before the cap; 12s deadline -> 7s.
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    vi.spyOn(client, 'dismissTaskWithFeedback').mockResolvedValueOnce(
      committedResult({
        taskId: task.id,
        feedbackId: 'fb-rtt',
        feedback: { id: 'fb-rtt', revision: 1 },
        undo: { operationId: 'op-rtt', expiresAt: 1012, feedbackId: 'fb-rtt', feedbackRevision: 1 },
        serverNow: 1000,
      }),
    );
    const dateSpy = vi.spyOn(Date, 'now');
    let calls = 0;
    dateSpy.mockImplementation(() => {
      calls += 1;
      if (calls === 1) return 1000;
      return 6000;
    });
    try {
      const outcome = await act(async () =>
        useAppStore.getState().dismissTaskWithFeedback(task.id, {
          reason: 'RTT 测试',
          contextMode: 'fresh',
          expectedTaskRevision: task.taskRevision!,
          requestId: 'req-rtt',
        }),
      );
      expect(outcome.ok).toBe(true);
      const entry = useAppStore.getState().undoEntry;
      expect(entry?.kind).toBe('dismiss');
      if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo entry');
      expect(entry.durationMs).toBe(7000);
      expect(entry.expiresAt).toBe(13000);
    } finally {
      dateSpy.mockRestore();
    }

    // Zero remaining after RTT -> no UndoBar, exactly one compact status toast.
    const task2 = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    const beforeToasts = useAppStore.getState().toasts.filter((toast) => toast.text.includes('已标记为非待办')).length;
    vi.spyOn(client, 'dismissTaskWithFeedback').mockResolvedValueOnce(
      committedResult({
        taskId: task2.id,
        feedbackId: 'fb-zero',
        feedback: { id: 'fb-zero', revision: 1 },
        undo: { operationId: 'op-zero', expiresAt: 1000, feedbackId: 'fb-zero', feedbackRevision: 1 },
        serverNow: 1000,
      }),
    );
    const zero = await act(async () =>
      useAppStore.getState().dismissTaskWithFeedback(task2.id, {
        reason: '零剩余',
        contextMode: 'fresh',
        expectedTaskRevision: task2.taskRevision!,
        requestId: 'req-zero',
      }),
    );
    expect(zero.ok).toBe(true);
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(
      useAppStore.getState().toasts.filter((toast) => toast.text.includes('已标记为非待办')).length,
    ).toBe(beforeToasts + 1);
    expect(container.querySelector('.qq-undo-bar')).toBeNull();
  });

  it('marks FEEDBACK_CHANGED conflict as explicit-only and blocks Cmd+Z auto-confirm', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const dialog = await openDismissModal(container, 'tsk_mock_001');
    fireEvent.change(within(dialog).getByLabelText('原因（可选，供 AI 参考）'), { target: { value: '冲突撤销' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')).toBeTruthy());

    const origUndo = client.undoDismissOperation.bind(client);
    let first = true;
    const undoSpy = vi.spyOn(client, 'undoDismissOperation').mockImplementation(async (...args) => {
      if (first) {
        first = false;
        throw new CoreApiError('changed', 409, 'FEEDBACK_CHANGED');
      }
      return origUndo(...args);
    });

    fireEvent.click(screen.getByRole('button', { name: '撤销 (⌘Z)' }));
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')?.textContent).toContain('记录已修改，将保留'));
    expect(within(container.querySelector('.qq-undo-bar') as HTMLElement).getByRole('button', { name: '仅恢复待办' })).toBeTruthy();
    expect(undoSpy).toHaveBeenCalledTimes(1);
    expect(undoSpy.mock.calls[0]?.[1]).toEqual({});

    // Cmd+Z must not auto-confirm the conflict.
    fireEvent.keyDown(window, { key: 'z', metaKey: true });
    expect(undoSpy).toHaveBeenCalledTimes(1);

    fireEvent.click(within(container.querySelector('.qq-undo-bar') as HTMLElement).getByRole('button', { name: '仅恢复待办' }));
    await waitFor(() => expect(undoSpy).toHaveBeenCalledTimes(2));
    expect(undoSpy.mock.calls[1]?.[1]).toEqual({ keep_feedback: true });
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')).toBeNull());
    expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_001')).toBe(true);
  });
});

describe('v2.0 feedback management modal', () => {
  it('opens from Settings, preserves drafts, supports search/filter, conflict-safe edit, delete, recapture and shortcuts', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const dismissDirect = async (taskId: string, reason: string, requestId: string, extra: Partial<{ contextMode: 'fresh' | 'reason_only' }> = {}) => {
      const task = useAppStore.getState().tasks.find((item) => item.id === taskId)!;
      const outcome = await act(async () =>
        useAppStore.getState().dismissTaskWithFeedback(taskId, {
          reason,
          contextMode: extra.contextMode ?? 'fresh',
          expectedTaskRevision: task.taskRevision!,
          requestId,
        }),
      );
      expect(outcome.ok).toBe(true);
    };
    await dismissDirect('tsk_mock_001', '原因甲', 'req-mgmt-1');
    await dismissDirect('tsk_mock_006', '原因乙', 'req-mgmt-2');
    await dismissDirect('tsk_mock_003', '仅保存原因', 'req-mgmt-3', { contextMode: 'reason_only' });
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(3));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByText('非待办记录 · 3 条')).toBeTruthy());
    const noiseInput = screen.getByLabelText('添加降噪关键词') as HTMLInputElement;
    fireEvent.change(noiseInput, { target: { value: '未按回车草稿' } });

    const configGetSpy = vi.spyOn(client, 'getConfig');
    const configPutSpy = vi.spyOn(client, 'updateConfig');
    const manageBtn = screen.getByRole('button', { name: '管理记录 ›' });
    manageBtn.focus();
    fireEvent.click(manageBtn);
    const manager = await screen.findByRole('dialog', { name: '非待办记录' });
    expect(manager.closest('.qq-settings__scroll')).toBeNull();
    expect(document.activeElement?.getAttribute('aria-label')).toBe('搜索非待办记录');
    expect(noiseInput.value).toBe('未按回车草稿');
    expect(within(manager).getAllByRole('option').length).toBeGreaterThanOrEqual(4);

    // Search and full talks group filter.
    const search = within(manager).getByLabelText('搜索非待办记录') as HTMLInputElement;
    fireEvent.change(search, { target: { value: '原因乙' } });
    await waitFor(() => expect(within(manager).getAllByRole('listitem').filter((li) => li.classList.contains('qq-feedback-row'))).toHaveLength(1));
    expect(manager.textContent).toContain('原因乙');
    fireEvent.change(search, { target: { value: '' } });
    await waitFor(() => expect(within(manager).getAllByRole('listitem').filter((li) => li.classList.contains('qq-feedback-row'))).toHaveLength(3));
    const filter = within(manager).getByLabelText('按群筛选') as HTMLSelectElement;
    fireEvent.change(filter, { target: { value: 'mock_chat_行政通知群' } });
    await waitFor(() => expect(within(manager).getAllByRole('listitem').filter((li) => li.classList.contains('qq-feedback-row'))).toHaveLength(1));
    expect(manager.textContent).toContain('原因乙');
    fireEvent.change(filter, { target: { value: '' } });
    await waitFor(() => expect(within(manager).getAllByRole('listitem').filter((li) => li.classList.contains('qq-feedback-row'))).toHaveLength(3));

    // View detail then back, locating the row by feedback ID rather than relying
    // on cross-second mock timestamp ordering.
    const feedbackA = useAppStore.getState().feedbackItems.find((item) => item.reason === '原因甲')!;
    const rowA = manager.querySelector(`[data-feedback-id="${feedbackA.id}"]`) as HTMLElement;
    fireEvent.click(within(rowA).getByRole('button', { name: '查看' }));
    await waitFor(() => expect(manager.textContent).toContain('原因甲'));
    fireEvent.click(within(manager).getByRole('button', { name: /返回/ }));
    await waitFor(() => expect(manager.querySelectorAll('.qq-feedback-row')).toHaveLength(3));

    // Edit preserves draft when an external change arrives, then saves after conflict resolution.
    const rowA2 = manager.querySelector(`[data-feedback-id="${feedbackA.id}"]`) as HTMLElement;
    fireEvent.click(within(rowA2).getByRole('button', { name: '编辑' }));
    const editArea = await within(manager).findByLabelText('原因') as HTMLTextAreaElement;
    fireEvent.change(editArea, { target: { value: '本地草稿' } });
    await client.updateDismissFeedback(feedbackA.id, { reason: '外部修改', revision: 1 });
    await waitFor(() => expect(within(manager).getByText('记录已修改，草稿已保留')).toBeTruthy());
    expect((within(manager).getByLabelText('原因') as HTMLTextAreaElement).value).toBe('本地草稿');

    fireEvent.click(within(manager).getByRole('button', { name: '保存' }));
    await waitFor(() => expect(useAppStore.getState().feedbackItems.find((item) => item.id === feedbackA.id)?.revision).toBe(2));
    expect((within(manager).getByLabelText('原因') as HTMLTextAreaElement).value).toBe('本地草稿');
    fireEvent.click(within(manager).getByRole('button', { name: '保存' }));
    await waitFor(() =>
      expect(useAppStore.getState().feedbackItems.find((item) => item.id === feedbackA.id)?.reason).toBe('本地草稿'),
    );
    await waitFor(() => expect(manager.textContent).toContain('本地草稿'));
    fireEvent.click(within(manager).getByRole('button', { name: /返回/ }));
    await waitFor(() => expect(manager.querySelectorAll('.qq-feedback-row')).toHaveLength(3));

    // Recapture a reason-only record with a non-zero anchor (two-step preview + confirm).
    const feedbackC = useAppStore.getState().feedbackItems.find((item) => item.reason === '仅保存原因')!;
    const rowC = manager.querySelector(`[data-feedback-id="${feedbackC.id}"]`) as HTMLElement;
    expect(feedbackC.contextStatus).toBe('unavailable');
    fireEvent.click(within(rowC).getByRole('button', { name: '重新关联聊天' }));
    const confirmRecapture = await within(manager).findByRole('button', { name: '确认重新关联' });
    await waitFor(() => expect(confirmRecapture.hasAttribute('disabled')).toBe(false));
    fireEvent.click(confirmRecapture);
    await waitFor(() =>
      expect(useAppStore.getState().feedbackItems.find((item) => item.id === feedbackC.id)?.contextStatus).toBe('captured'),
    );

    // Delete uses revision and removes the row.
    const feedbackB = useAppStore.getState().feedbackItems.find((item) => item.reason === '原因乙')!;
    const rowB = manager.querySelector(`[data-feedback-id="${feedbackB.id}"]`) as HTMLElement;
    fireEvent.click(within(rowB).getByRole('button', { name: '删除' }));
    await waitFor(() => expect(useAppStore.getState().feedbackItems.some((item) => item.id === feedbackB.id)).toBe(false));
    await waitFor(() => expect(manager.querySelectorAll('.qq-feedback-row')).toHaveLength(2));

    // Shortcut mutex while manager is open.
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    expect(document.querySelector('#RetroCommandPalette')).toBeNull();
    expect(screen.getByRole('dialog', { name: '非待办记录' })).toBeTruthy();

    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '非待办记录' })).toBeNull());
    expect(document.activeElement).toBe(manageBtn);
    expect(noiseInput.value).toBe('未按回车草稿');
    expect(container.querySelectorAll('textarea')).toHaveLength(1);
    expect(configGetSpy).not.toHaveBeenCalled();
    expect(configPutSpy).not.toHaveBeenCalled();
  });
});

describe('v2.0 restore snapshot idempotency & account isolation', () => {
  it('binds one stable request_id per restore snapshot and reuses it across retries', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const originalRestore = client.restoreTask.bind(client);
    const calls: Array<{ request_id?: string; title: string }> = [];
    let failSecond = true;
    vi.spyOn(client, 'restoreTask').mockImplementation(async (snapshot) => {
      calls.push({ request_id: snapshot.request_id, title: snapshot.title });
      if (failSecond && calls.length === 2) {
        throw new Error('HTTP 500: {"error":"restore boom"}');
      }
      return originalRestore(snapshot);
    });
    await act(async () => {
      await useAppStore.getState().bulkTasks(['tsk_mock_001', 'tsk_mock_002'], 'delete');
    });
    const entry = useAppStore.getState().undoEntry;
    expect(entry?.kind).toBe('restore');
    if (entry?.kind !== 'restore') throw new Error('expected restore entry');
    const ids = entry.snapshots.map((snapshot) => snapshot.request_id);
    expect(ids).toHaveLength(2);
    expect(ids[0]).toBeTruthy();
    expect(ids[1]).toBeTruthy();
    expect(ids[0]).not.toBe(ids[1]);

    await act(async () => {
      await useAppStore.getState().undoLast();
    });
    expect(calls.map((call) => call.request_id)).toEqual([ids[0], ids[1]]);
    const remaining = useAppStore.getState().undoEntry;
    expect(remaining?.kind).toBe('restore');
    if (remaining?.kind === 'restore') {
      expect(remaining.snapshots).toHaveLength(1);
      expect(remaining.snapshots[0]?.request_id).toBe(ids[1]);
    }
    failSecond = false;
    calls.length = 0;
    await act(async () => {
      await useAppStore.getState().undoLast();
    });
    expect(calls.map((call) => call.request_id)).toEqual([ids[1]]);
    expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_001')).toBe(true);
    expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_002')).toBe(true);
    expect((await client.listTasks()).tasks.some((task) => task.id === 'tsk_mock_002')).toBe(true);
  });

  it('clears feedback caches on account switch and ignores stale in-flight dismiss responses', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const firstTask = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_001')!;
    await act(async () => {
      await useAppStore.getState().dismissTaskWithFeedback('tsk_mock_001', {
        reason: '旧账号记录',
        contextMode: 'fresh',
        expectedTaskRevision: firstTask.taskRevision!,
        requestId: 'acct-req-1',
      });
    });
    await waitFor(() => expect(useAppStore.getState().feedbackTotal).toBe(1));

    // Stale in-flight response from the old account must be ignored.
    const secondTask = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_002')!;
    const originalDismiss = client.dismissTaskWithFeedback.bind(client);
    let release!: () => void;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const dismissSpy = vi.spyOn(client, 'dismissTaskWithFeedback').mockImplementation(async (...args) => {
      const result = await originalDismiss(...args);
      await gate;
      return result;
    });
    const pending = useAppStore.getState().dismissTaskWithFeedback('tsk_mock_002', {
      reason: '在途响应',
      contextMode: 'fresh',
      expectedTaskRevision: secondTask.taskRevision!,
      requestId: 'acct-req-2',
    });
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));
    await client.updateConfig({ wechat_account: 'wxid_next_account' });
    await waitFor(() => expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_next_account'));
    await waitFor(() => expect(useAppStore.getState().feedbackItems).toHaveLength(0));
    expect(useAppStore.getState().feedbackTotal).toBe(0);
    release();
    const outcome = await pending;
    expect(outcome.ok).toBe(false);
    expect(outcome.code).toBe('ACCOUNT_CHANGED');
    expect(useAppStore.getState().undoEntry).toBeNull();
    expect(container.querySelector('.qq-undo-bar')).toBeNull();
  });
});
