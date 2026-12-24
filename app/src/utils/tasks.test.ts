import { describe, expect, it } from 'vitest';
import type { Task } from '../api/types';
import {
  collectChatGroups,
  completionPercent,
  computeStats,
  countUrgent,
  DEFAULT_TASK_FILTER,
  filterAndSortTasks,
  filterTasks,
  isOverdue,
  matchesQuickView,
  pickNextUrgentTask,
  resolveUrgency,
  sortTasks,
  taskToRestoreInput,
} from './tasks';

const NOW = new Date('2026-12-23T02:00:00Z'); // 10:00 Asia/Shanghai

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
    createdAt: '2026-12-20T02:00:00Z',
    updatedAt: '2026-12-20T02:00:00Z',
    completedAt: null,
    ...overrides,
  };
}

describe('urgency resolution', () => {
  it('trusts an explicit server urgency bucket', () => {
    const task = makeTask({ id: 'a', urgency: 'advance_pin', deadline: '2026-12-20T00:00:00Z' });
    expect(resolveUrgency(task, NOW)).toBe('advance_pin');
  });

  it('derives expired from a past deadline', () => {
    expect(resolveUrgency(makeTask({ id: 'a', deadline: '2026-12-22T02:00:00Z' }), NOW)).toBe('expired');
  });

  it('derives advance_pin once lead_deadline has passed', () => {
    expect(
      resolveUrgency(
        makeTask({ id: 'a', deadline: '2026-12-25T02:00:00Z', leadDeadline: '2026-12-23T01:00:00Z' }),
        NOW,
      ),
    ).toBe('advance_pin');
  });

  it('defaults to normal when no timestamps or future lead window', () => {
    expect(resolveUrgency(makeTask({ id: 'a' }), NOW)).toBe('normal');
    expect(
      resolveUrgency(
        makeTask({ id: 'b', deadline: '2026-12-30T02:00:00Z', leadDeadline: '2026-12-28T02:00:00Z' }),
        NOW,
      ),
    ).toBe('normal');
  });

  it('isOverdue ignores completed tasks even with an expired deadline', () => {
    const done = makeTask({ id: 'a', status: 'done', urgency: 'expired' });
    expect(isOverdue(done, NOW)).toBe(false);
    expect(isOverdue(makeTask({ id: 'b', urgency: 'expired' }), NOW)).toBe(true);
  });
});

describe('quick views & filtering', () => {
  const tasks: Task[] = [
    makeTask({ id: '1', title: '提交开题报告', urgency: 'advance_pin', priority: 'high', platform: 'wechat', chatName: '研究生通知群' }),
    makeTask({ id: '2', title: '整理报销发票', urgency: 'expired', priority: 'normal' }),
    makeTask({ id: '3', title: '周五团建报名', urgency: 'normal', priority: 'high', platform: 'wechat', chatName: '行政通知群', detail: '填写饮食偏好' }),
    makeTask({ id: '4', title: '已完成的周报', status: 'done', urgency: 'normal', priority: 'high' }),
    makeTask({ id: '5', title: '归还图书', urgency: 'normal', priority: 'low' }),
  ];

  it('matches each quick view', () => {
    expect(tasks.filter((t) => matchesQuickView(t, 'all', NOW)).map((t) => t.id)).toEqual(['1', '2', '3', '4', '5']);
    expect(tasks.filter((t) => matchesQuickView(t, 'todo', NOW)).map((t) => t.id)).toEqual(['1', '2', '3', '5']);
    expect(tasks.filter((t) => matchesQuickView(t, 'high', NOW)).map((t) => t.id)).toEqual(['1', '3']);
    expect(tasks.filter((t) => matchesQuickView(t, 'expired', NOW)).map((t) => t.id)).toEqual(['2']);
    expect(tasks.filter((t) => matchesQuickView(t, 'advance', NOW)).map((t) => t.id)).toEqual(['1']);
    expect(tasks.filter((t) => matchesQuickView(t, 'done', NOW)).map((t) => t.id)).toEqual(['4']);
  });

  it('combines quick view, platform, chat and search query', () => {
    expect(filterTasks(tasks, { ...DEFAULT_TASK_FILTER, platform: 'wechat' }, NOW).map((t) => t.id)).toEqual(['1', '3']);
    expect(filterTasks(tasks, { ...DEFAULT_TASK_FILTER, platform: 'manual' }, NOW).map((t) => t.id)).toEqual(['2', '4', '5']);
    expect(filterTasks(tasks, { ...DEFAULT_TASK_FILTER, chat: '行政通知群' }, NOW).map((t) => t.id)).toEqual(['3']);
    expect(filterTasks(tasks, { ...DEFAULT_TASK_FILTER, q: '饮食偏好' }, NOW).map((t) => t.id)).toEqual(['3']);
    expect(filterTasks(tasks, { ...DEFAULT_TASK_FILTER, q: '研究生通知群' }, NOW).map((t) => t.id)).toEqual(['1']);
    expect(filterTasks(tasks, { ...DEFAULT_TASK_FILTER, quickView: 'high', platform: 'wechat', q: '团建' }, NOW).map((t) => t.id)).toEqual(['3']);
    expect(filterTasks(tasks, { ...DEFAULT_TASK_FILTER, q: '不存在的关键词' }, NOW)).toEqual([]);
  });
});

describe('sorting', () => {
  const tasks: Task[] = [
    makeTask({ id: 'normal-late', deadline: '2026-12-28T02:00:00Z', priority: 'high', createdAt: '2026-12-21T00:00:00Z' }),
    makeTask({ id: 'expired', urgency: 'expired', deadline: '2026-12-22T00:00:00Z', priority: 'normal', createdAt: '2026-12-22T00:00:00Z' }),
    makeTask({ id: 'advance', urgency: 'advance_pin', deadline: '2026-12-25T00:00:00Z', priority: 'normal', createdAt: '2026-12-20T00:00:00Z' }),
    makeTask({ id: 'done', status: 'done', deadline: '2026-12-20T00:00:00Z', priority: 'high', createdAt: '2026-12-23T00:00:00Z' }),
    makeTask({ id: 'no-deadline', priority: 'low', createdAt: '2026-12-19T00:00:00Z' }),
  ];

  it('smart sort puts active first, expired -> advance -> normal, then deadline', () => {
    expect(sortTasks(tasks, 'smart', NOW).map((t) => t.id)).toEqual([
      'expired',
      'advance',
      'normal-late',
      'no-deadline',
      'done',
    ]);
  });

  it('deadline sort puts unknown deadlines last', () => {
    expect(sortTasks(tasks, 'deadline', NOW).map((t) => t.id)[0]).toBe('done');
    expect(sortTasks(tasks, 'deadline', NOW).map((t) => t.id).at(-1)).toBe('no-deadline');
  });

  it('priority sort orders high -> normal -> low and respects status', () => {
    const order = sortTasks(tasks, 'priority', NOW).map((t) => t.id);
    expect(order.slice(0, 2)).toEqual(['normal-late', 'done']);
    expect(order.at(-1)).toBe('no-deadline');
  });

  it('created sort is newest first', () => {
    const order = sortTasks(tasks, 'created', NOW).map((t) => t.id);
    expect(order[0]).toBe('done');
    expect(order.at(-1)).toBe('no-deadline');
  });

  it('filterAndSortTasks composes filtering and sorting', () => {
    const result = filterAndSortTasks(tasks, { ...DEFAULT_TASK_FILTER, quickView: 'high' }, 'smart', NOW);
    expect(result.map((t) => t.id)).toEqual(['normal-late', 'done'].filter((id) => id !== 'done'));
  });
});

describe('stats & aggregates', () => {
  const tasks: Task[] = [
    makeTask({ id: '1', priority: 'high', urgency: 'expired' }),
    makeTask({ id: '2', priority: 'high', urgency: 'advance_pin' }),
    makeTask({ id: '3', priority: 'normal', urgency: 'normal' }),
    makeTask({ id: '4', status: 'done', priority: 'high' }),
    makeTask({ id: '5', status: 'dismissed', priority: 'normal' }),
  ];

  it('computes stats', () => {
    expect(computeStats(tasks)).toEqual({ todo: 3, high: 2, done: 1, total: 5 });
  });

  it('computes completion percentage safely', () => {
    expect(completionPercent({ todo: 0, done: 0 })).toBe(0);
    expect(completionPercent({ todo: 2, done: 2 })).toBe(50);
    expect(completionPercent({ todo: 1, done: 2 })).toBe(67);
  });

  it('counts urgent buckets for todo tasks only', () => {
    expect(countUrgent(tasks, NOW)).toEqual({ expired: 1, advance: 1 });
  });

  it('picks the next urgent todo', () => {
    expect(pickNextUrgentTask(tasks, NOW)?.id).toBe('1');
    expect(pickNextUrgentTask([makeTask({ id: 'done', status: 'done', urgency: 'expired' })], NOW)).toBeNull();
  });

  it('collects chat groups ordered by todo count', () => {
    const groups = collectChatGroups([
      makeTask({ id: 'a', platform: 'wechat', chatName: '行政通知群' }),
      makeTask({ id: 'b', platform: 'wechat', chatName: '项目交付群' }),
      makeTask({ id: 'c', platform: 'wechat', chatName: '项目交付群', status: 'done' }),
      makeTask({ id: 'd', platform: 'wechat', chatName: '项目交付群' }),
      makeTask({ id: 'e', platform: 'manual' }),
    ]);
    expect(groups).toEqual([
      { name: '项目交付群', count: 2, total: 3 },
      { name: '行政通知群', count: 1, total: 1 },
    ]);
  });

  it('builds restore snapshots with numeric Unix seconds and omits non-numeric source_time', () => {
    const anchored = makeTask({
      id: 'anchor',
      platform: 'wechat',
      chatName: '研究生通知群',
      chatId: '123@chatroom',
      senderName: '教务老师',
      sourceMsgSeq: 428,
      sourceTime: 1798020000,
      createdAt: '2026-12-20T02:00:00.000Z',
    });
    expect(taskToRestoreInput(anchored)).toMatchObject({
      title: anchored.title,
      platform: 'wechat',
      source_type: 'wechat',
      source_chat_name: '研究生通知群',
      source_sender: '教务老师',
      source_talker: '123@chatroom',
      source_msg_seq: 428,
      source_time: 1798020000,
      created_at: 1797732000,
    });

    // ISO strings never go into the numeric `source_time` field.
    const isoAnchor = taskToRestoreInput(
      makeTask({ id: 'iso', platform: 'wechat', sourceMsgSeq: 12, sourceTime: '2026-12-23T10:00:00Z' }),
    );
    expect(isoAnchor.source_msg_seq).toBe(12);
    expect(isoAnchor.source_time).toBeUndefined();

    // Manual tasks with no numeric source_time omit source_time entirely.
    const fallback = taskToRestoreInput(
      makeTask({
        id: 'fallback',
        sourceTime: null,
        createdAt: '2026-12-20T02:00:00.000Z',
        completedAt: '2026-12-21T03:00:00.000Z',
        sourceAccount: 'wxid_me',
        deadlineDate: '2026-12-25',
      }),
    );
    expect(fallback.source_time).toBeUndefined();
    expect(fallback.source_msg_seq).toBeUndefined();
    expect(fallback.created_at).toBe(1797732000);
    expect(fallback.completed_at).toBe(1797822000);
    expect(fallback.source_account).toBe('wxid_me');
    expect(fallback.deadline_date).toBe('2026-12-25');
  });
});
