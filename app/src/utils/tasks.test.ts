import { describe, expect, it } from 'vitest';
import { MockCoreClient } from '../api/mock';
import type { DailyDigestCounts, Task } from '../api/types';
import {
  collectChatGroups,
  completionPercent,
  computeStats,
  countUrgent,
  DEFAULT_TASK_FILTER,
  filterAndSortTasks,
  filterTasks,
  formatDailyDigestToast,
  groupTasksByBucket,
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
      { key: 'name:项目交付群', name: '项目交付群', count: 2, total: 3 },
      { key: 'name:行政通知群', name: '行政通知群', count: 1, total: 1 },
    ]);
  });

  it('merges old and new tasks under one stable id key and prefers a readable chat name', () => {
    const groups = collectChatGroups([
      makeTask({
        id: 'old',
        platform: 'wechat',
        sourceAccount: 'acct_1',
        chatId: '123@chatroom',
        chatName: '123@chatroom',
      }),
      makeTask({
        id: 'new',
        platform: 'wechat',
        sourceAccount: 'acct_1',
        chatId: '123@chatroom',
        chatName: '项目交付群',
      }),
      makeTask({
        id: 'done',
        platform: 'wechat',
        sourceAccount: 'acct_1',
        chatId: '123@chatroom',
        chatName: '项目交付群',
        status: 'done',
      }),
      makeTask({
        id: 'other-account',
        platform: 'wechat',
        sourceAccount: 'acct_2',
        chatId: '123@chatroom',
        chatName: '项目交付群',
      }),
      makeTask({ id: 'id-only', platform: 'wechat', chatId: '456@chatroom' }),
    ]);
    const expectedKey = `id:${encodeURIComponent('acct_1')}:${encodeURIComponent('123@chatroom')}`;
    expect(groups).toEqual([
      { key: expectedKey, name: '项目交付群', count: 2, total: 3 },
      {
        key: `id::${encodeURIComponent('456@chatroom')}`,
        name: '456@chatroom',
        count: 1,
        total: 1,
      },
      {
        key: `id:${encodeURIComponent('acct_2')}:${encodeURIComponent('123@chatroom')}`,
        name: '项目交付群',
        count: 1,
        total: 1,
      },
    ]);

    // When no readable chatName exists, fall back to any chatName before chatId.
    const fallback = collectChatGroups([
      makeTask({ id: 'id-only', platform: 'wechat', chatId: '789@chatroom' }),
      makeTask({ id: 'raw-chat', platform: 'wechat', chatId: '789@chatroom', chatName: '群聊@chatroom' }),
    ]);
    expect(fallback).toEqual([
      {
        key: `id::${encodeURIComponent('789@chatroom')}`,
        name: '群聊@chatroom',
        count: 2,
        total: 2,
      },
    ]);
  });

  it('filters by stable id/name keys while keeping legacy plain-name matching', () => {
    const keyed = [
      makeTask({
        id: 'id-task',
        platform: 'wechat',
        sourceAccount: 'acct_1',
        chatId: '123@chatroom',
        chatName: '项目交付群',
      }),
      makeTask({ id: 'name-task', platform: 'wechat', chatName: '行政通知群' }),
      makeTask({ id: 'manual-task', platform: 'manual', chatName: '项目交付群' }),
    ];
    const idKey = `id:${encodeURIComponent('acct_1')}:${encodeURIComponent('123@chatroom')}`;
    expect(filterTasks(keyed, { ...DEFAULT_TASK_FILTER, chat: idKey }, NOW).map((t) => t.id)).toEqual(['id-task']);
    expect(filterTasks(keyed, { ...DEFAULT_TASK_FILTER, chat: 'name:行政通知群' }, NOW).map((t) => t.id)).toEqual([
      'name-task',
    ]);
    // Legacy plain-name filters still match chatName (and chatId) directly.
    expect(filterTasks(keyed, { ...DEFAULT_TASK_FILTER, chat: '项目交付群' }, NOW).map((t) => t.id)).toEqual([
      'id-task',
      'manual-task',
    ]);
    expect(filterTasks(keyed, { ...DEFAULT_TASK_FILTER, chat: '123@chatroom' }, NOW).map((t) => t.id)).toEqual([
      'id-task',
    ]);
    // Text search also matches chatId.
    expect(filterTasks(keyed, { ...DEFAULT_TASK_FILTER, q: '123@chatroom' }, NOW).map((t) => t.id)).toEqual([
      'id-task',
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

  it('restores the persisted raw chat name instead of a synthesized display name', () => {
    const synthesized = makeTask({
      id: 'synth',
      platform: 'wechat',
      chatId: '123@chatroom',
      chatName: '项目交付群（自动）',
      rawChatName: '123@chatroom',
    });
    expect(taskToRestoreInput(synthesized).source_chat_name).toBe('123@chatroom');

    const rawNull = makeTask({
      id: 'raw-null',
      platform: 'wechat',
      chatId: '123@chatroom',
      chatName: '项目交付群（自动）',
      rawChatName: null,
    });
    expect(taskToRestoreInput(rawNull).source_chat_name).toBeUndefined();

    // Legacy tasks without rawChatName keep the existing chatName fallback.
    const legacy = makeTask({ id: 'legacy', platform: 'wechat', chatName: '实验室周会群' });
    expect(taskToRestoreInput(legacy).source_chat_name).toBe('实验室周会群');
  });
});

describe('daily digest toast formatting', () => {
  const counts = (overrides: Partial<DailyDigestCounts> = {}): DailyDigestCounts => ({
    overdue: 0,
    today: 0,
    upcoming: 0,
    later: 0,
    doneToday: 0,
    ...overrides,
  });

  it('reports an empty digest when no buckets have tasks', () => {
    expect(formatDailyDigestToast(counts())).toBe('已复制全部待办简报 · 当前无待办');
  });

  it('keeps completed-today outside the active-todo total for done-only digests', () => {
    expect(formatDailyDigestToast(counts({ doneToday: 2 }))).toBe('已复制全部待办简报 · 当前无待办 · 今日完成 2');
  });

  it('formats later-only and single-bucket active digests', () => {
    expect(formatDailyDigestToast(counts({ later: 5, doneToday: 2 }))).toBe(
      '已复制全部待办简报 · 待办 5（稍后 5） · 今日完成 2',
    );
    expect(formatDailyDigestToast(counts({ overdue: 3 }))).toBe('已复制全部待办简报 · 待办 3（过期 3）');
    expect(formatDailyDigestToast(counts({ today: 2 }))).toBe('已复制全部待办简报 · 待办 2（今日 2）');
    expect(formatDailyDigestToast(counts({ upcoming: 4 }))).toBe('已复制全部待办简报 · 待办 4（临期 4）');
  });

  it('conserves all five buckets and keeps 今日完成 outside the parentheses', () => {
    const text = formatDailyDigestToast(counts({ overdue: 1, today: 2, upcoming: 3, later: 4, doneToday: 5 }));
    expect(text).toBe('已复制全部待办简报 · 待办 10（过期 1 · 今日 2 · 临期 3 · 稍后 4） · 今日完成 5');
    expect(text).toMatch(/待办 10（[^）]+） · 今日完成 5$/);
  });

  it('clamps negative, fractional, NaN and infinite buckets individually before summing', () => {
    expect(
      formatDailyDigestToast(
        counts({ overdue: -3, today: Number.NaN, upcoming: 2.9, later: Number.POSITIVE_INFINITY, doneToday: -1 }),
      ),
    ).toBe('已复制全部待办简报 · 待办 2（临期 2）');
    expect(formatDailyDigestToast(counts({ doneToday: Number.NaN }))).toBe('已复制全部待办简报 · 当前无待办');
    expect(formatDailyDigestToast(counts({ overdue: 1, doneToday: -5 }))).toBe(
      '已复制全部待办简报 · 待办 1（过期 1）',
    );
    expect(formatDailyDigestToast(counts({ later: Number.NaN, doneToday: Number.POSITIVE_INFINITY }))).toBe(
      '已复制全部待办简报 · 当前无待办',
    );
  });
});

describe('groupTasksByBucket calendar-day alignment', () => {
  const bucketsById = (tasks: readonly Task[], now: Date): Record<string, string[]> => {
    const result: Record<string, string[]> = {};
    for (const bucket of groupTasksByBucket(tasks, now)) {
      result[bucket.key] = bucket.tasks.map((task) => task.id);
    }
    return result;
  };

  it('puts local Day+3 23:59 in upcoming and Day+4 00:00 in later', () => {
    const now = new Date(2026, 11, 23, 10, 0, 0); // Wed Dec 23 10:00 local
    const tasks: Task[] = [
      makeTask({ id: 'day-plus-3-end', deadline: new Date(2026, 11, 26, 23, 59, 0).toISOString() }),
      makeTask({ id: 'day-plus-4-start', deadline: new Date(2026, 11, 27, 0, 0, 0).toISOString() }),
      makeTask({ id: 'day-plus-4-noon', deadline: new Date(2026, 11, 27, 12, 0, 0).toISOString() }),
      makeTask({ id: 'day-plus-1-start', deadline: new Date(2026, 11, 24, 0, 0, 0).toISOString() }),
    ];
    const buckets = bucketsById(tasks, now);
    expect(buckets.upcoming).toEqual(['day-plus-3-end', 'day-plus-1-start']);
    expect(buckets.later).toEqual(['day-plus-4-start', 'day-plus-4-noon']);
  });

  it('uses local calendar arithmetic across DST spring-forward and fall-back boundaries', () => {
    // US spring-forward 2026-03-08: a naive now+72h window would end mid-day Mar 9.
    const springNow = new Date(2026, 2, 6, 12, 0, 0);
    const spring = bucketsById(
      [
        makeTask({ id: 'spring-day-plus-3', deadline: new Date(2026, 2, 9, 23, 59, 0).toISOString() }),
        makeTask({ id: 'spring-day-plus-4', deadline: new Date(2026, 2, 10, 0, 0, 0).toISOString() }),
      ],
      springNow,
    );
    expect(spring.upcoming).toEqual(['spring-day-plus-3']);
    expect(spring.later).toEqual(['spring-day-plus-4']);

    // US fall-back 2026-11-01: a naive now+72h window would end before Day+3 23:59.
    const fallNow = new Date(2026, 9, 30, 12, 0, 0);
    const fall = bucketsById(
      [
        makeTask({ id: 'fall-day-plus-3', deadline: new Date(2026, 10, 2, 23, 59, 0).toISOString() }),
        makeTask({ id: 'fall-day-plus-4', deadline: new Date(2026, 10, 3, 0, 0, 0).toISOString() }),
      ],
      fallNow,
    );
    expect(fall.upcoming).toEqual(['fall-day-plus-3']);
    expect(fall.later).toEqual(['fall-day-plus-4']);
  });

  it('keeps distant advance_pin reminders in upcoming', () => {
    const now = new Date(2026, 11, 23, 10, 0, 0);
    const tasks = [
      makeTask({ id: 'advance-far', deadline: new Date(2026, 11, 30, 10, 0, 0).toISOString(), urgency: 'advance_pin' }),
      makeTask({ id: 'later-far', deadline: new Date(2026, 11, 30, 10, 0, 0).toISOString() }),
    ];
    const buckets = bucketsById(tasks, now);
    expect(buckets.upcoming).toEqual(['advance-far']);
    expect(buckets.later).toEqual(['later-far']);
  });
});

describe('MockCoreClient digest parity', () => {
  it('preserves original completedAt on repeat completion and does not inflate doneToday', async () => {
    const fixedNow = new Date(2026, 11, 23, 10, 0, 0);
    const mock = new MockCoreClient({
      now: fixedNow,
      latencyMs: 0,
      syncDurationMs: 0,
      persist: false,
      broadcast: false,
    });
    try {
      const oldCompleted = new Date(2026, 11, 20, 9, 0, 0);
      const restored = await mock.restoreTask({
        title: '三天前已完成',
        status: 'done',
        created_at: Math.floor(new Date(2026, 11, 18, 9, 0, 0).getTime() / 1000),
        completed_at: Math.floor(oldCompleted.getTime() / 1000),
      });
      expect(restored.completedAt).toBe(oldCompleted.toISOString());
      expect((await mock.getDailyDigest()).counts.doneToday).toBe(0);

      // Repeat completion via updateTask must keep the original completedAt.
      const repeated = await mock.updateTask(restored.id, { status: 'done' });
      expect(repeated.completedAt).toBe(oldCompleted.toISOString());
      expect(repeated.updatedAt).toBe(fixedNow.toISOString());
      expect((await mock.getDailyDigest()).counts.doneToday).toBe(0);

      // Repeat completion via bulkTasks must also keep the original completedAt.
      const bulk = await mock.bulkTasks([restored.id], 'done');
      expect(bulk).toEqual({ ok: true, affected: 1, action: 'done', affectedIds: [restored.id] });
      const afterBulk = (await mock.listTasks()).tasks.find((task) => task.id === restored.id);
      expect(afterBulk?.completedAt).toBe(oldCompleted.toISOString());
      expect((await mock.getDailyDigest()).counts.doneToday).toBe(0);

      // A task genuinely completed today is counted exactly once.
      const fresh = await mock.createTask({ title: '今天完成' });
      const completedToday = await mock.updateTask(fresh.id, { status: 'done' });
      expect(completedToday.completedAt).toBe(fixedNow.toISOString());
      expect((await mock.getDailyDigest()).counts.doneToday).toBe(1);
    } finally {
      mock.dispose();
    }
  });

  it('falls back to updatedAt in mock digest when legacy completedAt is null', async () => {
    const fixedNow = new Date(2026, 11, 23, 10, 0, 0);
    // Seed a persisted snapshot whose done task predates completedAt tracking.
    localStorage.setItem(
      'wx-todo-studio:mock:v2',
      JSON.stringify({
        version: 2,
        tasks: [
          {
            id: 'legacy-done',
            title: '旧版已完成任务',
            detail: '',
            status: 'done',
            priority: 'normal',
            platform: 'manual',
            chatId: null,
            chatName: null,
            senderName: null,
            deadline: null,
            deadlineRaw: null,
            leadDays: 0,
            leadDeadline: null,
            urgency: 'normal',
            createdAt: '2026-12-20T01:00:00.000Z',
            updatedAt: fixedNow.toISOString(),
            completedAt: null,
          },
          {
            id: 'old-done-edited',
            title: '旧完成今日被编辑',
            detail: '',
            status: 'done',
            priority: 'normal',
            platform: 'manual',
            chatId: null,
            chatName: null,
            senderName: null,
            deadline: null,
            deadlineRaw: null,
            leadDays: 0,
            leadDeadline: null,
            urgency: 'normal',
            createdAt: '2026-12-20T01:00:00.000Z',
            updatedAt: fixedNow.toISOString(),
            completedAt: '2026-12-21T09:00:00.000Z',
          },
        ],
        config: {},
        runs: [],
        runSeq: 2,
        lastSync: null,
      }),
    );
    const mock = new MockCoreClient({
      now: fixedNow,
      latencyMs: 0,
      syncDurationMs: 0,
      persist: true,
      broadcast: false,
    });
    try {
      const digest = await mock.getDailyDigest();
      expect(digest.counts.doneToday).toBe(1);
      expect(digest.markdown).toContain('旧版已完成任务');
      expect(digest.markdown).not.toContain('旧完成今日被编辑');
    } finally {
      mock.dispose();
      localStorage.removeItem('wx-todo-studio:mock:v2');
    }
  });
});
