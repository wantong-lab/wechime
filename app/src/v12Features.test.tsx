import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { Task } from './api/types';
import { resetAppStore, useAppStore, type RouteName } from './stores/appStore';
import { computeSnoozeDeadline, groupTasksByBucket } from './utils/tasks';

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

function setHash(route: RouteName): void {
  window.location.hash = `#/${route}`;
}

/**
 * Install full Vitest fake timers (Date + all timers) and expose the `jest`
 * shim @testing-library/dom uses to advance fake timers inside waitFor.
 * No production timer workaround is needed to keep Undo deterministic.
 */
function installFullFakeTimers(frozenNow: number = Date.now()): void {
  vi.useFakeTimers();
  vi.setSystemTime(frozenNow);
  vi.stubGlobal('jest', {
    advanceTimersByTime: (ms: number) => {
      vi.advanceTimersByTime(ms);
    },
  });
}

function renderRoute(route: RouteName) {
  setHash(route);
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
    createdAt: '2026-12-20T02:00:00.000Z',
    updatedAt: '2026-12-20T02:00:00.000Z',
    completedAt: null,
    ...overrides,
  };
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

describe('v1.2 pure helpers', () => {
  it('computeSnoozeDeadline resolves tomorrow, +3 days, next Monday and clear', () => {
    const wednesday = new Date(2026, 11, 23, 10, 30, 0);
    expect(computeSnoozeDeadline('tomorrow', wednesday)).toBe('2026-12-24 18:00');
    expect(computeSnoozeDeadline('3days', wednesday)).toBe('2026-12-26 10:30');
    expect(computeSnoozeDeadline('nextMonday', wednesday)).toBe('2026-12-28 10:00');
    expect(computeSnoozeDeadline('clear', wednesday)).toBe('');

    // Monday rolls to next week's Monday; Sunday rolls to the next day.
    expect(computeSnoozeDeadline('nextMonday', new Date(2026, 11, 21, 9, 0, 0))).toBe('2026-12-28 10:00');
    expect(computeSnoozeDeadline('nextMonday', new Date(2026, 11, 27, 9, 0, 0))).toBe('2026-12-28 10:00');

    // Year rollover keeps local calendar arithmetic.
    const newYearsEve = new Date(2026, 11, 31, 23, 50, 0);
    expect(computeSnoozeDeadline('tomorrow', newYearsEve)).toBe('2027-01-01 18:00');
    expect(computeSnoozeDeadline('3days', newYearsEve)).toBe('2027-01-03 23:50');
  });

  it('groupTasksByBucket orders overdue -> today -> upcoming -> later -> done and omits empty buckets', () => {
    const now = new Date(2026, 11, 23, 10, 0, 0); // Wed 10:00 local
    const iso = (day: number, hour: number, minute = 0) => new Date(2026, 11, day, hour, minute, 0).toISOString();
    const tasks: Task[] = [
      makeTask({ id: 'overdue', deadline: iso(22, 18), urgency: 'expired' }),
      makeTask({ id: 'today', deadline: iso(23, 18) }),
      makeTask({ id: 'tomorrow', deadline: iso(24, 15) }),
      makeTask({ id: 'advance-far', deadline: iso(30, 10), urgency: 'advance_pin' }),
      makeTask({ id: 'later', deadline: iso(30, 10) }),
      makeTask({ id: 'no-deadline' }),
      makeTask({ id: 'done', status: 'done', completedAt: iso(23, 9) }),
      makeTask({ id: 'dismissed', status: 'dismissed' }),
    ];
    const buckets = groupTasksByBucket(tasks, now);
    expect(buckets.map((bucket) => bucket.key)).toEqual(['overdue', 'today', 'upcoming', 'later', 'done']);
    expect(buckets.map((bucket) => bucket.label)).toEqual(['已过期', '今日到期', '3 天内 / 提前提醒', '后续与无截止', '已完成']);
    expect(buckets.map((bucket) => bucket.tasks.map((task) => task.id))).toEqual([
      ['overdue'],
      ['today'],
      ['tomorrow', 'advance-far'],
      ['later', 'no-deadline'],
      ['done'],
    ]);

    const minimal = groupTasksByBucket([tasks[0]!], now);
    expect(minimal.map((bucket) => bucket.key)).toEqual(['overdue']);
  });
});

describe('v1.2 TaskEditModal & quick snooze', () => {
  it('opens via double-click or 编辑 button, applies snooze presets and saves edits', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const card = container.querySelector('[data-task-id="tsk_mock_005"]') as HTMLElement;
    fireEvent.doubleClick(card.querySelector('.qq-task-card__title') as HTMLElement);
    let dialog = await screen.findByRole('dialog', { name: '编辑待办' });
    expect((within(dialog).getByLabelText('标题') as HTMLInputElement).value).toContain('生日蛋糕');
    expect((within(dialog).getByLabelText('截止时间') as HTMLInputElement).value).toBe('周六 12:00');

    // Escape while composing must not close the dialog; plain Escape closes it.
    fireEvent(dialog, new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true }));
    fireEvent.keyDown(window, { key: 'Escape', keyCode: 229 });
    expect(screen.queryByRole('dialog', { name: '编辑待办' })).toBeTruthy();
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑待办' })).toBeNull());

    // Reopen via the compact 编辑 button.
    fireEvent.click(within(card).getByRole('button', { name: '编辑' }));
    dialog = await screen.findByRole('dialog', { name: '编辑待办' });
    const titleInput = within(dialog).getByLabelText('标题') as HTMLInputElement;
    const detailInput = within(dialog).getByLabelText('补充说明') as HTMLTextAreaElement;
    const deadlineInput = within(dialog).getByLabelText('截止时间') as HTMLInputElement;

    // Empty titles are rejected inline.
    fireEvent.change(titleInput, { target: { value: '   ' } });
    fireEvent.click(within(dialog).getByRole('button', { name: /保存修改/ }));
    expect(within(dialog).getByText('待办标题不能为空')).toBeTruthy();
    expect(screen.queryByRole('dialog', { name: '编辑待办' })).toBeTruthy();

    fireEvent.change(titleInput, { target: { value: '生日蛋糕改期并加购蜡烛' } });
    fireEvent.change(detailInput, { target: { value: '顺延到明天傍晚取货' } });
    fireEvent.click(within(dialog).getByRole('radio', { name: '高优' }));

    fireEvent.click(within(dialog).getByRole('button', { name: '明天 18:00' }));
    expect(deadlineInput.value).toMatch(/^\d{4}-\d{2}-\d{2} 18:00$/);
    fireEvent.click(within(dialog).getByRole('button', { name: '+3 天' }));
    expect(deadlineInput.value).toMatch(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/);
    fireEvent.click(within(dialog).getByRole('button', { name: '下周一 10:00' }));
    expect(deadlineInput.value).toMatch(/^\d{4}-\d{2}-\d{2} 10:00$/);
    fireEvent.click(within(dialog).getByRole('button', { name: '明天 18:00' }));

    fireEvent.click(within(dialog).getByRole('button', { name: /保存修改/ }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑待办' })).toBeNull());

    const updated = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_005')!;
    expect(updated.title).toBe('生日蛋糕改期并加购蜡烛');
    expect(updated.detail).toBe('顺延到明天傍晚取货');
    expect(updated.priority).toBe('high');
    expect(updated.deadlineRaw).toMatch(/^\d{4}-\d{2}-\d{2} 18:00$/);
    expect(updated.deadline).not.toBeNull();
    expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('已保存待办修改'))).toBe(true);

    // 清除截止 empties the input and clears the stored deadline on save.
    const refreshedCard = container.querySelector('[data-task-id="tsk_mock_005"]') as HTMLElement;
    fireEvent.click(within(refreshedCard).getByRole('button', { name: '编辑' }));
    dialog = await screen.findByRole('dialog', { name: '编辑待办' });
    fireEvent.click(within(dialog).getByRole('button', { name: '清除截止' }));
    expect((within(dialog).getByLabelText('截止时间') as HTMLInputElement).value).toBe('');
    fireEvent.click(within(dialog).getByRole('button', { name: /保存修改/ }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '编辑待办' })).toBeNull());
    await waitFor(() => {
      const cleared = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_005')!;
      expect(cleared.deadlineRaw).toBeNull();
      expect(cleared.deadline).toBeNull();
    });
  });

  it('quick-snoozes active cards and restores the previous deadline via Undo', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const card = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
    fireEvent.click(within(card).getByRole('button', { name: '顺延' }));
    await waitFor(() => {
      const snoozed = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_001')!;
      expect(snoozed.deadlineRaw).toMatch(/^\d{4}-\d{2}-\d{2} 18:00$/);
      expect(snoozed.deadline).not.toBeNull();
    });
    expect(container.querySelector('.qq-undo-bar')?.textContent).toContain('已顺延截止时间');

    fireEvent.click(screen.getByRole('button', { name: '撤销 (⌘Z)' }));
    await waitFor(() => {
      const restored = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_001')!;
      expect(restored.deadlineRaw).toBe('明天 18:00');
      expect(restored.deadline).not.toBeNull();
    });
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')).toBeNull());

    // Undoing a snooze on a deadline-less task clears the deadline again.
    await act(async () => {
      await useAppStore.getState().createTask({ title: '无截止顺延测试' });
    });
    await waitFor(() => expect(screen.getByText('无截止顺延测试')).toBeTruthy());
    const freshCard = screen.getByText('无截止顺延测试').closest('.qq-task-card') as HTMLElement;
    fireEvent.click(within(freshCard).getByRole('button', { name: '顺延' }));
    await waitFor(() => {
      const snoozed = useAppStore.getState().tasks.find((task) => task.title === '无截止顺延测试')!;
      expect(snoozed.deadline).not.toBeNull();
    });
    fireEvent.click(screen.getByRole('button', { name: '撤销 (⌘Z)' }));
    await waitFor(() => {
      const restored = useAppStore.getState().tasks.find((task) => task.title === '无截止顺延测试')!;
      expect(restored.deadline).toBeNull();
      expect(restored.deadlineRaw).toBeNull();
    });
  });
});

describe('v1.2 Smart Time Buckets', () => {
  it('groups visible tasks into collapsible QQ-style buckets and toggles back to flat list', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    expect(container.querySelectorAll('.qq-bucket')).toHaveLength(0);

    const now = new Date();
    const iso = (dayOffset: number, hour: number) =>
      new Date(now.getFullYear(), now.getMonth(), now.getDate() + dayOffset, hour, 0, 0).toISOString();
    const synthetic: Task[] = [
      makeTask({
        id: 'bucket-overdue',
        title: '已过期任务',
        deadline: iso(-1, 18),
        deadlineRaw: '昨天 18:00',
        urgency: 'expired',
      }),
      makeTask({
        id: 'bucket-today',
        title: '今日到期任务',
        deadline: new Date(now.getFullYear(), now.getMonth(), now.getDate(), 23, 59, 0).toISOString(),
        deadlineRaw: '今天 23:59',
      }),
      makeTask({ id: 'bucket-upcoming', title: '明天任务', deadline: iso(1, 15), deadlineRaw: '明天 15:00' }),
      makeTask({ id: 'bucket-later', title: '远期任务', deadline: iso(10, 10), deadlineRaw: '10 天后' }),
      makeTask({ id: 'bucket-done', title: '已完成任务', status: 'done', completedAt: iso(0, 9) }),
    ];
    act(() => {
      useAppStore.setState({ tasks: synthetic });
    });

    const toggle = screen.getByRole('button', { name: '分桶' });
    fireEvent.click(toggle);
    await waitFor(() => expect(container.querySelectorAll('.qq-bucket')).toHaveLength(5));
    expect(toggle.getAttribute('aria-pressed')).toBe('true');

    const keys = Array.from(container.querySelectorAll('.qq-bucket')).map((el) => el.getAttribute('data-bucket'));
    expect(keys).toEqual(['overdue', 'today', 'upcoming', 'later', 'done']);

    const overdue = container.querySelector('.qq-bucket[data-bucket="overdue"]') as HTMLElement;
    expect(overdue.textContent).toContain('已过期');
    expect(overdue.textContent).toContain('1');
    expect(overdue.textContent).toContain('已过期任务');

    const done = container.querySelector('.qq-bucket[data-bucket="done"]') as HTMLElement;
    expect(done.textContent).toContain('已完成');
    expect(done.textContent).toContain('已完成任务');

    const head = overdue.querySelector('.qq-bucket-head') as HTMLButtonElement;
    expect(head.getAttribute('aria-expanded')).toBe('true');
    fireEvent.click(head);
    expect(head.getAttribute('aria-expanded')).toBe('false');
    expect(overdue.querySelectorAll('.qq-task-card')).toHaveLength(0);
    expect(container.querySelectorAll('.qq-task-card')).toHaveLength(4);
    fireEvent.click(head);
    expect(head.getAttribute('aria-expanded')).toBe('true');
    expect(overdue.querySelectorAll('.qq-task-card')).toHaveLength(1);
    expect(container.querySelectorAll('.qq-task-card')).toHaveLength(5);

    // Filtering to "done" keeps only the done bucket; toggling off restores flat list.
    act(() => {
      useAppStore.getState().setQuickView('done');
    });
    await waitFor(() => expect(container.querySelectorAll('.qq-bucket')).toHaveLength(1));
    expect(container.querySelector('.qq-bucket')?.getAttribute('data-bucket')).toBe('done');
    fireEvent.click(toggle);
    expect(container.querySelectorAll('.qq-bucket')).toHaveLength(0);
    expect(container.querySelectorAll('.qq-task-card')).toHaveLength(1);
  });
});

describe('v1.2 Batch selection & bulk actions', () => {
  it('completes, reopens and deletes selected tasks with Undo support', async () => {
    // Freeze Date so the 8s Undo deadline cannot expire during loaded CI runs.
    const frozenNow = Date.now();
    installFullFakeTimers(frozenNow);
    try {
      const { container } = renderRoute('main');
      await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
      const batchToggle = () => container.querySelector('button[title="批量选择待办"]') as HTMLButtonElement;
      const undoAction = () => container.querySelector('.qq-undo-bar__btn') as HTMLButtonElement;

      fireEvent.click(batchToggle());
      let bar = container.querySelector('.qq-batch-bar') as HTMLElement;
      expect(bar).toBeTruthy();
      expect(within(bar).getByText('已选 0 项')).toBeTruthy();
      expect(container.querySelectorAll('.qq-select-check')).toHaveLength(10);

      const card1 = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
      const card2 = container.querySelector('[data-task-id="tsk_mock_002"]') as HTMLElement;
      fireEvent.click(within(card1).getByRole('checkbox', { name: '选择待办：【教务通知】12 月 26 日前提交开题报告终稿' }));
      fireEvent.click(within(card2).getByRole('checkbox', { name: /选择待办：客户验收评审/ }));
      expect(within(bar).getByText('已选 2 项')).toBeTruthy();
      expect(card1.className).toContain('is-selected');
      expect(card1.getAttribute('data-selected')).toBe('true');

      fireEvent.click(within(bar).getByRole('button', { name: '批量完成' }));
      await waitFor(() => expect(container.querySelector('.qq-batch-bar')).toBeNull());
      await waitFor(() => {
        const tasks = useAppStore.getState().tasks;
        expect(tasks.find((task) => task.id === 'tsk_mock_001')?.status).toBe('done');
        expect(tasks.find((task) => task.id === 'tsk_mock_002')?.status).toBe('done');
      });
      expect(container.querySelector('.qq-undo-bar')?.textContent).toContain('已批量完成 2 项');
      expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('已批量完成 2 项待办'))).toBe(true);

      fireEvent.click(undoAction());
      await waitFor(() => {
        const tasks = useAppStore.getState().tasks;
        expect(tasks.find((task) => task.id === 'tsk_mock_001')?.status).toBe('todo');
        expect(tasks.find((task) => task.id === 'tsk_mock_002')?.status).toBe('todo');
      });

      // Bulk "设为待办" on a completed task, then undo back to done.
      fireEvent.click(batchToggle());
      const doneCard = container.querySelector('[data-task-id="tsk_mock_009"]') as HTMLElement;
      fireEvent.click(within(doneCard).getByRole('checkbox', { name: /选择待办：/ }));
      bar = container.querySelector('.qq-batch-bar') as HTMLElement;
      fireEvent.click(within(bar).getByRole('button', { name: '设为待办' }));
      await waitFor(() => expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_009')?.status).toBe('todo'));
      fireEvent.click(undoAction());
      await waitFor(() => expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_009')?.status).toBe('done'));

      // Bulk delete restores snapshots via POST /v1/tasks/restore on Undo.
      fireEvent.click(batchToggle());
      const card5 = container.querySelector('[data-task-id="tsk_mock_005"]') as HTMLElement;
      fireEvent.click(within(card5).getByRole('checkbox', { name: /选择待办：/ }));
      bar = container.querySelector('.qq-batch-bar') as HTMLElement;
      fireEvent.click(within(bar).getByRole('button', { name: '批量删除' }));
      await waitFor(() => expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_005')).toBe(false));
      await waitFor(() => expect(container.querySelector('.qq-batch-bar')).toBeNull());
      expect(container.querySelector('.qq-undo-bar')?.textContent).toContain('已批量删除 1 项');
      expect(container.querySelectorAll('.qq-task-card')).toHaveLength(9);

      fireEvent.click(undoAction());
      await waitFor(() => expect(useAppStore.getState().tasks.some((task) => task.title.includes('生日蛋糕'))).toBe(true));
      await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
      expect(useAppStore.getState().tasks.some((task) => task.title.includes('生日蛋糕') && task.chatName === '家庭群')).toBe(true);

      // 全选当前 + 退出.
      fireEvent.click(batchToggle());
      bar = container.querySelector('.qq-batch-bar') as HTMLElement;
      fireEvent.click(within(bar).getByRole('button', { name: '全选当前' }));
      expect(within(bar).getByText('已选 10 项')).toBeTruthy();
      fireEvent.click(within(bar).getByRole('button', { name: '退出' }));
      await waitFor(() => expect(container.querySelector('.qq-batch-bar')).toBeNull());
      expect(container.querySelectorAll('.qq-select-check')).toHaveLength(0);
    } finally {
      useAppStore.getState().clearUndo();
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });
});

describe('v1.2 Undo bar & keyboard shortcuts', () => {
  it('supports Cmd/Ctrl+Z undo for delete and toggle while guarding inputs, IME and Shift combos', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    // Delete via card action.
    fireEvent.click(screen.getByRole('button', { name: '删除待办：整理 12 月报销发票并提交财务' }));
    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(9));
    expect(container.querySelector('.qq-undo-bar')?.textContent).toContain('已删除待办');

    // Focused input must never trigger global undo (native editing undo stays intact).
    const composer = screen.getByLabelText('待办内容') as HTMLTextAreaElement;
    composer.focus();
    fireEvent.keyDown(composer, { key: 'z', metaKey: true });
    expect(useAppStore.getState().tasks).toHaveLength(9);

    // IME composition flags (native + legacy keyCode 229) and Shift combos are ignored.
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'z', metaKey: true, isComposing: true, bubbles: true, cancelable: true }));
    expect(useAppStore.getState().tasks).toHaveLength(9);
    fireEvent.keyDown(window, { key: 'z', metaKey: true, keyCode: 229 });
    expect(useAppStore.getState().tasks).toHaveLength(9);
    fireEvent.keyDown(window, { key: 'z', metaKey: true, shiftKey: true });
    expect(useAppStore.getState().tasks).toHaveLength(9);

    // Blur the input, then Cmd+Z restores the deleted task through /v1/tasks/restore.
    composer.blur();
    fireEvent.keyDown(window, { key: 'z', metaKey: true });
    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(10));
    await waitFor(() => expect(screen.getByText('整理 12 月报销发票并提交财务')).toBeTruthy());
    expect(container.querySelector('.qq-undo-bar')).toBeNull();

    // Toggle completion, then Ctrl+Z reverts the status via PATCH.
    const card = container.querySelector('[data-task-id="tsk_mock_003"]') as HTMLElement;
    fireEvent.click(within(card).getByRole('checkbox', { name: /完成待办：/ }));
    await waitFor(() => expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_003')?.status).toBe('done'));
    expect(container.querySelector('.qq-undo-bar')?.textContent).toContain('已完成待办');
    fireEvent.keyDown(window, { key: 'Z', ctrlKey: true });
    await waitFor(() => expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_003')?.status).toBe('todo'));

    // The × button dismisses the undo bar and clears the pending undo.
    fireEvent.click(screen.getByRole('button', { name: '删除待办：整理 12 月报销发票并提交财务' }));
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')).toBeTruthy());
    fireEvent.click(screen.getByRole('button', { name: '关闭撤销提示' }));
    expect(container.querySelector('.qq-undo-bar')).toBeNull();
    fireEvent.keyDown(window, { key: 'z', metaKey: true });
    expect(useAppStore.getState().tasks).toHaveLength(9);
  });
});

describe('v1.2 partial undo failure recovery', () => {
  it('keeps already-restored tasks and shrinks restore undoEntry when a later snapshot fails', async () => {
    const frozenNow = Date.now();
    installFullFakeTimers(frozenNow);
    try {
      const client = installFastMock();
      const { container } = renderRoute('main');
      await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

      fireEvent.click(screen.getByRole('button', { name: '批量' }));
      const card1 = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
      const card2 = container.querySelector('[data-task-id="tsk_mock_002"]') as HTMLElement;
      fireEvent.click(within(card1).getByRole('checkbox', { name: /选择待办：/ }));
      fireEvent.click(within(card2).getByRole('checkbox', { name: /选择待办：/ }));
      fireEvent.click(within(container.querySelector('.qq-batch-bar') as HTMLElement).getByRole('button', { name: '批量删除' }));
      await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(8));

      const entry = useAppStore.getState().undoEntry;
      expect(entry?.kind).toBe('restore');
      if (entry?.kind !== 'restore') throw new Error('expected restore undo entry');
      expect(entry.snapshots).toHaveLength(2);
      const firstTitle = entry.snapshots[0]!.title;
      const secondTitle = entry.snapshots[1]!.title;

      const originalRestore = client.restoreTask.bind(client);
      let restoreCalls = 0;
      let failCallIndex = 2;
      client.restoreTask = async (snapshot) => {
        restoreCalls += 1;
        if (restoreCalls === failCallIndex) throw new Error('HTTP 500: {"error":"restore boom"}');
        return originalRestore(snapshot);
      };

      fireEvent.click(container.querySelector('.qq-undo-bar__btn') as HTMLButtonElement);
      await waitFor(() =>
        expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('撤销失败：restore boom'))).toBe(true),
      );
      await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(9));
      expect(useAppStore.getState().tasks.filter((task) => task.title === firstTitle)).toHaveLength(1);
      expect(useAppStore.getState().tasks.some((task) => task.title === secondTitle)).toBe(false);

      const remaining = useAppStore.getState().undoEntry;
      expect(remaining?.kind).toBe('restore');
      if (remaining?.kind !== 'restore') throw new Error('expected shrunk restore entry');
      expect(remaining.snapshots).toHaveLength(1);
      expect(remaining.snapshots[0]?.title).toBe(secondTitle);
      expect(container.querySelector('.qq-undo-bar')).toBeTruthy();

      // Retry restores only the remaining snapshot; the first one is not duplicated.
      failCallIndex = -1;
      const callsBeforeRetry = restoreCalls;
      vi.setSystemTime(frozenNow + 2_000);
      fireEvent.click(container.querySelector('.qq-undo-bar__btn') as HTMLButtonElement);
      await waitFor(() => expect(useAppStore.getState().undoEntry).toBeNull());
      expect(restoreCalls).toBe(callsBeforeRetry + 1);
      expect(useAppStore.getState().tasks).toHaveLength(10);
      expect(useAppStore.getState().tasks.filter((task) => task.title === firstTitle)).toHaveLength(1);
      expect(useAppStore.getState().tasks.filter((task) => task.title === secondTitle)).toHaveLength(1);
    } finally {
      useAppStore.getState().clearUndo();
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });

  it('shrinks bulk-status undoEntry to remaining done items when todo succeeds and done fails', async () => {
    const frozenNow = Date.now();
    installFullFakeTimers(frozenNow);
    try {
      const client = installFastMock();
      const { container } = renderRoute('main');
      await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
      const batchToggle = () => container.querySelector('button[title="批量选择待办"]') as HTMLButtonElement;
      const undoAction = () => container.querySelector('.qq-undo-bar__btn') as HTMLButtonElement;

      // Mixed previous statuses: tsk_mock_001 is todo, tsk_mock_009 is already done.
      fireEvent.click(batchToggle());
      const todoCard = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
      const doneCard = container.querySelector('[data-task-id="tsk_mock_009"]') as HTMLElement;
      fireEvent.click(within(todoCard).getByRole('checkbox', { name: /选择待办：/ }));
      fireEvent.click(within(doneCard).getByRole('checkbox', { name: /选择待办：/ }));
      fireEvent.click(within(container.querySelector('.qq-batch-bar') as HTMLElement).getByRole('button', { name: '批量完成' }));
      await waitFor(() => expect(container.querySelector('.qq-batch-bar')).toBeNull());
      await waitFor(() => expect(useAppStore.getState().undoEntry?.kind).toBe('bulk-status'));

      const pending = useAppStore.getState().undoEntry;
      if (pending?.kind !== 'bulk-status') throw new Error('expected bulk-status undo entry');
      expect(pending.previous.map((item) => item.status).sort()).toEqual(['done', 'todo']);

      const originalBulk = client.bulkTasks.bind(client);
      const bulkCalls: Array<{ ids: string[]; action: string }> = [];
      let failDone = true;
      client.bulkTasks = async (ids, action) => {
        bulkCalls.push({ ids: [...ids], action });
        if (action === 'done' && failDone) throw new Error('HTTP 500: {"error":"bulk done boom"}');
        return originalBulk(ids, action);
      };

      fireEvent.click(undoAction());
      await waitFor(() =>
        expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('撤销失败：bulk done boom'))).toBe(true),
      );
      expect(bulkCalls).toEqual([
        { ids: ['tsk_mock_001'], action: 'todo' },
        { ids: ['tsk_mock_009'], action: 'done' },
      ]);
      await waitFor(() => expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_001')?.status).toBe('todo'));
      expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_009')?.status).toBe('done');

      const remaining = useAppStore.getState().undoEntry;
      expect(remaining?.kind).toBe('bulk-status');
      if (remaining?.kind !== 'bulk-status') throw new Error('expected shrunk bulk-status entry');
      expect(remaining.previous).toEqual([{ id: 'tsk_mock_009', status: 'done' }]);

      // Retry only restores the remaining done item within the deterministic clock window.
      failDone = false;
      bulkCalls.length = 0;
      vi.setSystemTime(frozenNow + 2_000);
      fireEvent.click(undoAction());
      await waitFor(() => expect(useAppStore.getState().undoEntry).toBeNull());
      expect(bulkCalls).toEqual([{ ids: ['tsk_mock_009'], action: 'done' }]);
      expect(useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_009')?.status).toBe('done');
    } finally {
      useAppStore.getState().clearUndo();
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });
});

describe('v1.2 False-positive noise dismissal', () => {
  it('dismisses a wechat task with mute_chat + noise_keyword, updates config and offers Undo', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    // Only active WeChat cards expose 非待办.
    const wechatCard = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
    expect(within(wechatCard).getByRole('button', { name: '非待办' })).toBeTruthy();
    const manualCard = container.querySelector('[data-task-id="tsk_mock_004"]') as HTMLElement;
    expect(within(manualCard).queryByRole('button', { name: '非待办' })).toBeNull();
    const doneCard = container.querySelector('[data-task-id="tsk_mock_009"]') as HTMLElement;
    expect(within(doneCard).queryByRole('button', { name: '非待办' })).toBeNull();

    fireEvent.click(within(wechatCard).getByRole('button', { name: '非待办' }));
    const dialog = await screen.findByRole('dialog', { name: '标记非待办' });
    expect(dialog.textContent).toContain('【教务通知】12 月 26 日前提交开题报告终稿');
    expect(dialog.textContent).toContain('研究生通知群');

    const reason = within(dialog).getByLabelText(/原因/) as HTMLTextAreaElement;
    fireEvent.change(reason, { target: { value: '纯背景/通知，不需要我跟进' } });

    fireEvent.click(within(dialog).getByRole('button', { name: '▸ 更多降噪选项' }));
    const muteCheckbox = within(dialog).getByRole('checkbox', {
      name: '同时屏蔽会话「研究生通知群」',
    }) as HTMLInputElement;
    expect(muteCheckbox.checked).toBe(false);
    fireEvent.click(muteCheckbox);
    expect(muteCheckbox.checked).toBe(true);

    const keywordInput = within(dialog).getByLabelText(/降噪关键词/) as HTMLInputElement;
    fireEvent.change(keywordInput, { target: { value: '打卡' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));

    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());
    await waitFor(() => expect(useAppStore.getState().tasks.some((task) => task.id === 'tsk_mock_001')).toBe(false));
    await waitFor(() => expect(useAppStore.getState().config?.noiseKeywords).toEqual(['打卡']));
    const config = useAppStore.getState().config!;
    expect(config.ignoreSessions).toContain('研究生通知群');
    // Single-point feedback: the UndoBar is shown instead of a duplicate toast.
    expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('已标记为非待办'))).toBe(false);
    expect(container.querySelector('.qq-undo-bar')).toBeTruthy();
    expect(container.querySelector('.qq-undo-bar')?.textContent).toContain('已标记为非待办（撤销仅恢复待办）');

    const persisted = await client.getConfig();
    expect(persisted.noiseKeywords).toEqual(['打卡']);
    expect(persisted.ignoreSessions).toContain('研究生通知群');

    fireEvent.click(screen.getByRole('button', { name: '撤销 (⌘Z)' }));
    await waitFor(() => expect(useAppStore.getState().tasks.some((task) => task.title.includes('开题报告终稿'))).toBe(true));
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    // Undo restores the task and removes this feedback, but keeps explicit config extras.
    expect((await client.getConfig()).noiseKeywords).toEqual(['打卡']);
  });

  it('keeps the plain undo label when no chat mute or keyword is added', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const card = container.querySelector('[data-task-id="tsk_mock_002"]') as HTMLElement;
    fireEvent.click(within(card).getByRole('button', { name: '非待办' }));
    const dialog = await screen.findByRole('dialog', { name: '标记非待办' });
    fireEvent.change(within(dialog).getByLabelText(/原因/) as HTMLTextAreaElement, {
      target: { value: '只是背景通知' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '确认非待办' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '标记非待办' })).toBeNull());
    await waitFor(() => expect(container.querySelector('.qq-undo-bar')).toBeTruthy());

    const undoBar = container.querySelector('.qq-undo-bar') as HTMLElement;
    expect(undoBar.textContent).toContain('已标记为非待办');
    expect(undoBar.textContent).not.toContain('撤销仅恢复待办');
    expect(useAppStore.getState().config?.noiseKeywords).toEqual([]);
    expect(useAppStore.getState().config?.ignoreSessions).toEqual([]);
    expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('已标记为非待办'))).toBe(false);

    fireEvent.click(screen.getByRole('button', { name: '撤销 (⌘Z)' }));
    await waitFor(() => expect(useAppStore.getState().tasks.some((task) => task.title.includes('客户验收评审'))).toBe(true));
    // Dedicated undo removed the feedback as well.
    const remaining = await client.listDismissFeedback();
    expect(remaining.total).toBe(0);
  });
});

describe('v1.2 Settings extraction strictness & noise keywords', () => {
  it('tracks dirty state, guards keyword input IME and persists via 保存配置', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);

    const strict = screen.getByRole('radio', { name: '严格（少误报）' });
    const balanced = screen.getByRole('radio', { name: '标准（推荐）' });
    const relaxed = screen.getByRole('radio', { name: '宽松（少遗漏）' });
    expect(balanced.getAttribute('aria-checked')).toBe('true');
    expect(strict.getAttribute('aria-checked')).toBe('false');

    fireEvent.click(strict);
    expect(strict.getAttribute('aria-checked')).toBe('true');
    expect(balanced.getAttribute('aria-checked')).toBe('false');
    expect(relaxed.getAttribute('aria-checked')).toBe('false');
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();

    const input = screen.getByLabelText('添加降噪关键词') as HTMLInputElement;
    // IME composition guards (composition events + keyCode 229) must not add chips.
    fireEvent.change(input, { target: { value: '接龙' } });
    fireEvent.compositionStart(input);
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(screen.queryByRole('button', { name: '移除关键词：接龙' })).toBeNull();
    fireEvent.compositionEnd(input);
    fireEvent.keyDown(input, { key: 'Enter', keyCode: 229 });
    expect(screen.queryByRole('button', { name: '移除关键词：接龙' })).toBeNull();

    fireEvent.keyDown(input, { key: 'Enter' });
    expect(screen.getByRole('button', { name: '移除关键词：接龙' })).toBeTruthy();
    expect(input.value).toBe('');

    fireEvent.change(input, { target: { value: '打卡' } });
    fireEvent.click(screen.getByRole('radio', { name: '严格（少误报）' }));
    fireEvent.keyDown(input, { key: 'Enter' });
    // Duplicate keyword is ignored.
    fireEvent.change(input, { target: { value: '接龙' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(screen.getAllByRole('button', { name: /移除关键词：/ })).toHaveLength(2);

    // Removing a chip marks config dirty and updates the list.
    fireEvent.click(screen.getByRole('button', { name: '移除关键词：打卡' }));
    expect(screen.queryByRole('button', { name: '移除关键词：打卡' })).toBeNull();
    fireEvent.change(input, { target: { value: '打卡' } });
    fireEvent.keyDown(input, { key: 'Enter' });

    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.extractStrictness).toBe('strict'));
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['接龙', '打卡']);
    const persisted = await client.getConfig();
    expect(persisted.extractStrictness).toBe('strict');
    expect(persisted.noiseKeywords).toEqual(['接龙', '打卡']);
    await waitFor(() => expect(screen.queryByText('● 有未保存的修改')).toBeNull());

    // Ctrl+Z inside the keyword input must not fire global task undo.
    input.focus();
    fireEvent.keyDown(input, { key: 'z', metaKey: true });
    expect(useAppStore.getState().config?.extractStrictness).toBe('strict');
  });
});

describe('v1.2 Daily digest copy', () => {
  it('copies markdown via the header 简报 button and the Cmd+K palette action', async () => {
    const writes: string[] = [];
    const originalClipboard = Object.getOwnPropertyDescriptor(navigator, 'clipboard');
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: {
        writeText: async (text: string) => {
          writes.push(text);
        },
      },
    });

    try {
      const client = installFastMock();
      const { container } = renderRoute('main');
      await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

      const digest = await client.getDailyDigest();
      expect(digest.ok).toBe(true);
      expect(digest.generatedAt).not.toBe('');
      expect(digest.counts).toEqual({
        overdue: expect.any(Number),
        today: expect.any(Number),
        upcoming: expect.any(Number),
        later: expect.any(Number),
        doneToday: expect.any(Number),
      });
      expect(digest.markdown).toContain('# 待办摘要（');
      expect(digest.markdown).toContain('整理 12 月报销发票并提交财务');
      expect(digest.markdown).toMatch(/^> 待办 \d+（[^）]+） · 今日完成 \d+$/m);
      expect(digest.markdown).not.toMatch(/^## .+（0）$/m);

      const digestButton = screen.getByRole('button', { name: '简报' });
      expect(digestButton.getAttribute('title')).toBe('复制全部待办简报');
      fireEvent.click(digestButton);
      await waitFor(() => expect(writes).toHaveLength(1));
      expect(writes[0]).toContain('# 待办摘要（');
      expect(writes[0]).toContain('## 已逾期');
      await waitFor(() =>
        expect(
          useAppStore
            .getState()
            .toasts.some((toast) => /已复制全部待办简报 · 待办 \d+（[^）]+）(?: · 今日完成 \d+)?/.test(toast.text)),
        ).toBe(true),
      );

      // Open the command palette and run the digest action.
      fireEvent.click(screen.getByRole('button', { name: '打开命令面板' }));
      const palette = document.querySelector('#RetroCommandPalette') as HTMLElement;
      expect(palette).toBeTruthy();
      const option = within(palette).getByRole('option', { name: /复制全部待办简报/ });
      fireEvent.click(option);
      await waitFor(() => expect(writes).toHaveLength(2));
      expect(writes[1]).toContain('# 待办摘要（');
      await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeNull());
    } finally {
      if (originalClipboard) Object.defineProperty(navigator, 'clipboard', originalClipboard);
      else delete (navigator as unknown as Record<string, unknown>).clipboard;
    }
  });

  it('MockCoreClient bulk/dismiss/restore/digest mirror the frozen v1.2 wire contract', async () => {
    const client = installFastMock();
    const before = await client.listTasks();
    expect(before.tasks).toHaveLength(10);

    const digest = await client.getDailyDigest();
    expect(digest.counts.overdue).toBeGreaterThanOrEqual(1);
    expect(digest.counts.later).toBeGreaterThanOrEqual(1);
    expect(digest.markdown).toContain('## 已逾期');

    const bulkDone = await client.bulkTasks(['tsk_mock_001', 'tsk_mock_002'], 'done');
    expect(bulkDone).toEqual({ ok: true, affected: 2, action: 'done', affectedIds: ['tsk_mock_001', 'tsk_mock_002'] });
    const afterDone = await client.listTasks();
    expect(afterDone.tasks.find((task) => task.id === 'tsk_mock_001')?.status).toBe('done');
    expect(afterDone.tasks.find((task) => task.id === 'tsk_mock_002')?.status).toBe('done');

    const bulkTodo = await client.bulkTasks(['tsk_mock_001', 'tsk_mock_002'], 'todo');
    expect(bulkTodo.affected).toBe(2);

    const restored = await client.restoreTask({
      title: '恢复的手动待办',
      detail: '来自撤销',
      deadline_raw: '明天 18:00',
      priority: 'high',
      status: 'todo',
      platform: 'wechat',
      source_type: 'wechat',
      source_chat_name: '项目交付群',
      source_sender: '陈经理',
      source_talker: 'mock_chat_项目交付群',
      source_msg_seq: 428,
      source_time: 1798020000,
    });
    expect(restored.title).toBe('恢复的手动待办');
    expect(restored.platform).toBe('wechat');
    expect(restored.chatName).toBe('项目交付群');
    expect(restored.priority).toBe('high');
    expect(restored.deadlineRaw).toBe('明天 18:00');
    expect(restored.sourceMsgSeq).toBe(428);
    expect(restored.sourceTime).toBe(1798020000);

    // Restored WeChat task keeps its 查看原话 anchor (time + seq) in the mock context.
    const restoredContext = await client.getTaskContext(restored.id);
    expect(restoredContext.available).toBe(true);
    const restoredAnchor = restoredContext.messages.find((message) => message.isAnchor);
    expect(restoredAnchor?.timeIso).toBe(new Date(1798020000 * 1000).toISOString());
    expect(restoredAnchor?.seq).toBeGreaterThan(428);

    const dismissed = await client.dismissTask('tsk_mock_003', { mute_chat: true, noise_keyword: '打卡' });
    expect(dismissed).toMatchObject({
      ok: true,
      dismissed: true,
      id: 'tsk_mock_003',
      mutedChat: '实验室周会群',
      addedKeyword: '打卡',
    });
    const after = await client.listTasks();
    expect(after.tasks.some((task) => task.id === 'tsk_mock_003')).toBe(false);
    const config = await client.getConfig();
    expect(config.ignoreSessions).toContain('345678@chatroom');
    expect(config.watchSessions).not.toContain('345678@chatroom');
    expect(config.noiseKeywords).toEqual(['打卡']);

    const bulkDeleted = await client.bulkTasks(['tsk_mock_004', 'tsk_mock_005'], 'delete');
    expect(bulkDeleted).toEqual({ ok: true, affected: 2, action: 'delete', affectedIds: ['tsk_mock_004', 'tsk_mock_005'] });
    // 10 seeded - 1 dismissed + 1 restored - 2 bulk-deleted = 8.
    expect((await client.listTasks()).tasks).toHaveLength(8);
  });

  it('renders compact non-empty digest sections and an explicit empty state', async () => {
    const client = installFastMock();
    const before = await client.listTasks();
    const digest = await client.getDailyDigest();
    expect(digest.markdown).toMatch(/^# 待办摘要（\d{4}-\d{2}-\d{2}）$/m);
    expect(digest.markdown).toMatch(/^> 待办 \d+（[^）]+） · 今日完成 \d+$/m);
    expect(digest.markdown).not.toMatch(/^## .+（0）$/m);
    expect(digest.markdown).toContain('## 已逾期（');
    expect(digest.markdown).toContain(' — ');
    expect(digest.markdown).toContain('截止：');
    expect(digest.markdown).toContain(
      '- [高] 【教务通知】12 月 26 日前提交开题报告终稿 — 研究生通知群 · 截止：明天 18:00',
    );

    const secretTask = await client.createTask({ title: '跟进 sk-live-secret123456 事项' });
    const withSecret = await client.getDailyDigest();
    expect(withSecret.markdown).toContain('sk-[REDACTED]');
    expect(withSecret.markdown).not.toContain('sk-live-secret123456');
    await client.deleteTask(secretTask.id);

    await client.bulkTasks(
      before.tasks.map((task) => task.id),
      'delete',
    );
    const empty = await client.getDailyDigest();
    expect(empty.counts).toEqual({ overdue: 0, today: 0, upcoming: 0, later: 0, doneToday: 0 });
    expect(empty.markdown).toContain('# 待办摘要（');
    expect(empty.markdown).toContain('> 待办 0 · 今日完成 0');
    expect(empty.markdown).toContain('暂无待办事项');
    expect(empty.markdown).not.toContain('## ');
  });

  it('keeps done-only digests compact with 今日完成 outside the active total', async () => {
    const client = installFastMock();
    const before = await client.listTasks();
    await client.bulkTasks(
      before.tasks.map((task) => task.id),
      'delete',
    );
    const created = await client.createTask({ title: '今天完成的唯一待办' });
    await client.updateTask(created.id, { status: 'done' });
    const digest = await client.getDailyDigest();
    expect(digest.counts).toEqual({ overdue: 0, today: 0, upcoming: 0, later: 0, doneToday: 1 });
    expect(digest.markdown).toContain('> 待办 0 · 今日完成 1');
    expect(digest.markdown).toContain('## 今日完成（1）');
    expect(digest.markdown).not.toContain('## 已逾期');
    expect(digest.markdown).not.toContain('暂无待办事项');
  });
});
