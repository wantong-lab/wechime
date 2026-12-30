import { describe, expect, it } from 'vitest';
import { CoreApiError } from './client';
import { MockCoreClient } from './mock';
import type { CoreEvent } from './types';

function createMock(overrides: ConstructorParameters<typeof MockCoreClient>[0] = {}): MockCoreClient {
  return new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false, ...overrides });
}

async function waitFor(condition: () => boolean, timeoutMs = 2000): Promise<void> {
  const start = Date.now();
  while (!condition()) {
    if (Date.now() - start > timeoutMs) throw new Error('waitFor timed out');
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
}

describe('MockCoreClient CRUD', () => {
  it('exposes a consistent seed dataset and stats', async () => {
    const mock = createMock();
    const health = await mock.health();
    expect(health.ok).toBe(true);
    expect(health.version).toContain('mock');
    expect(health.wechatReady).toBe(true);
    expect(health.accountWxid).toContain('*');

    const status = await mock.coreStatus();
    expect(status).toMatchObject({
      socketReachable: true,
      mcpBinaryPath: '/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp',
      mcpBinaryAvailable: true,
      mcpSocketArg: null,
    });
    expect(await mock.coreStatus()).toEqual(status);

    const { tasks, stats } = await mock.listTasks();
    expect(tasks).toHaveLength(10);
    expect(stats).toEqual({ todo: 8, high: 3, done: 2, total: 10 });
    expect(tasks.some((task) => task.platform === 'wechat')).toBe(true);
    expect(tasks.some((task) => task.platform === 'manual')).toBe(true);
    expect(tasks.some((task) => task.urgency === 'expired')).toBe(true);
    expect(tasks.some((task) => task.urgency === 'advance_pin')).toBe(true);
  });

  it('supports server-style filters', async () => {
    const mock = createMock();
    const wechat = await mock.listTasks({ platform: 'wechat' });
    expect(wechat.tasks).toHaveLength(6);
    expect(wechat.tasks.every((task) => task.platform === 'wechat')).toBe(true);

    const high = await mock.listTasks({ priority: 'high' });
    expect(high.tasks).toHaveLength(3);

    const search = await mock.listTasks({ q: '报销' });
    expect(search.tasks).toHaveLength(1);
    expect(search.tasks[0]?.title).toContain('报销');
  });

  it('creates a task with parsed deadline and emits task.changed', async () => {
    const mock = createMock();
    const events: CoreEvent[] = [];
    mock.subscribe((event) => events.push(event));

    const created = await mock.createTask({ title: '  提交开题报告  ', detail: ' 附上指标 ', priority: 'high', deadline_raw: '明天 10:00' });
    expect(created.title).toBe('提交开题报告');
    expect(created.detail).toBe('附上指标');
    expect(created.priority).toBe('high');
    expect(created.status).toBe('todo');
    expect(created.platform).toBe('manual');
    expect(created.deadline).not.toBeNull();
    expect(new Date(created.deadline as string).getHours()).toBe(10);
    expect(created.leadDays).toBe(7); // "周报" matches 报告 keyword → 7 day lead
    expect(created.leadDeadline).not.toBeNull();

    const { tasks, stats } = await mock.listTasks();
    expect(tasks.find((task) => task.id === created.id)?.title).toBe('提交开题报告');
    const newest = await mock.listTasks({ sort: 'created' });
    expect(newest.tasks[0]?.id).toBe(created.id);
    expect(stats.total).toBe(11);
    expect(stats.high).toBe(4);
    expect(events.some((event) => event.type === 'task.changed')).toBe(true);
  });

  it('rejects empty titles and supports optional deadline-less creation', async () => {
    const mock = createMock();
    await expect(mock.createTask({ title: '   ' })).rejects.toMatchObject({ status: 400 });
    const plain = await mock.createTask({ title: '随手记一条' });
    expect(plain.deadline).toBeNull();
    expect(plain.urgency).toBe('normal');
    expect(plain.priority).toBe('normal');
  });

  it('updates tasks, toggles completion timestamps and recomputes urgency', async () => {
    const mock = createMock();
    const created = await mock.createTask({ title: '测试更新' });

    const done = await mock.updateTask(created.id, { status: 'done' });
    expect(done.status).toBe('done');
    expect(done.completedAt).not.toBeNull();

    const reopened = await mock.updateTask(created.id, { status: 'todo' });
    expect(reopened.completedAt).toBeNull();

    const expired = await mock.updateTask(created.id, { deadline_raw: '昨天 18:00', priority: 'high' });
    expect(expired.urgency).toBe('expired');
    expect(expired.priority).toBe('high');

    await expect(mock.updateTask(created.id, { title: '  ' })).rejects.toMatchObject({ status: 400 });
    await expect(mock.updateTask('missing', { title: 'x' })).rejects.toMatchObject({ status: 404 });
  });

  it('deletes tasks and clears completed ones', async () => {
    const mock = createMock();
    const created = await mock.createTask({ title: '待删除' });
    await mock.deleteTask(created.id);
    await expect(mock.deleteTask(created.id)).rejects.toBeInstanceOf(CoreApiError);
    expect((await mock.listTasks()).stats.total).toBe(10);

    const cleared = await mock.clearDone();
    expect(cleared.cleared).toBe(2);
    const after = await mock.listTasks();
    expect(after.stats.done).toBe(0);
    expect(after.stats.total).toBe(8);
    expect((await mock.clearDone()).cleared).toBe(0);
  });
});

describe('MockCoreClient sync simulation', () => {
  it('emits progress then completion, adds one synced task and records the run', async () => {
    const mock = createMock();
    const events: CoreEvent[] = [];
    mock.subscribe((event) => events.push(event));

    const started = await mock.startSync({ mode: 'incremental' });
    expect(started.runId).toMatch(/^run_mock_/);
    await waitFor(() => events.some((event) => event.type === 'sync.completed'));

    const progress = events.filter((event) => event.type === 'sync.progress');
    expect(progress.length).toBe(3);
    expect(progress.map((event) => (event.payload as { percent: number }).percent)).toEqual([25, 60, 85]);

    const completed = events.find((event) => event.type === 'sync.completed');
    expect(completed?.payload).toMatchObject({ run_id: started.runId, status: 'completed', tasks_created: 1 });

    const { tasks } = await mock.listTasks();
    expect(tasks).toHaveLength(11);
    expect(tasks.some((task) => task.title.includes('团建报名接龙'))).toBe(true);

    const runs = await mock.listSyncRuns();
    expect(runs[0]).toMatchObject({ id: started.runId, status: 'completed', tasksCreated: 1 });
    expect((await mock.health()).lastSync).not.toBeNull();

    // A second sync must not duplicate the same extracted task.
    const again = await mock.startSync({ mode: 'rescan', lookback_hours: 3 });
    await waitFor(() => {
      const found = events.filter((event) => event.type === 'sync.completed');
      return found.length >= 2 && (found[1]?.payload as { run_id?: string }).run_id === again.runId;
    });
    expect((await mock.listTasks()).tasks).toHaveLength(11);
    expect((await mock.listSyncRuns())[0]).toMatchObject({ mode: 'rescan', lookbackHours: 3, tasksCreated: 0 });
  });

  it('includes alert_tasks on sync.completed messages', async () => {
    const mock = createMock();
    const events: CoreEvent[] = [];
    mock.subscribe((event) => events.push(event));
    await mock.startSync({ mode: 'incremental' });
    await waitFor(() => events.some((event) => event.type === 'sync.completed'));
    const completed = events.find((event) => event.type === 'sync.completed');
    const payload = completed?.payload as { alert_tasks?: Array<Record<string, unknown>> };
    expect(Array.isArray(payload.alert_tasks)).toBe(true);
    expect(payload.alert_tasks!.length).toBeGreaterThan(0);
    expect(payload.alert_tasks![0]).toMatchObject({
      id: expect.any(String),
      title: expect.any(String),
      priority: expect.any(String),
      deadline: expect.any(String),
      advance_bucket: expect.any(String),
      advance_badge: expect.any(String),
      source_talker_name: expect.any(String),
    });
    expect(typeof payload.alert_tasks![0]!.source_talker_name).toBe('string');
    expect(String(payload.alert_tasks![0]!.source_talker_name).length).toBeGreaterThan(0);
  });

  it('rejects overlapping syncs with 409', async () => {
    const mock = createMock({ syncDurationMs: 30 });
    await mock.startSync({ mode: 'incremental' });
    await expect(mock.startSync({ mode: 'incremental' })).rejects.toMatchObject({ status: 409 });
    await waitFor(() => false, 60).catch(() => undefined);
    await new Promise((resolve) => setTimeout(resolve, 70));
    const second = await mock.startSync({ mode: 'incremental' });
    expect(second.runId).toBeTruthy();
    mock.dispose();
  });
});

describe('MockCoreClient v1.1 context & sessions', () => {
  it('returns read-only context with a single anchor and respects before/after', async () => {
    const mock = createMock();
    const ctx = await mock.getTaskContext('tsk_mock_001', { before: 5, after: 3 });
    expect(ctx.available).toBe(true);
    expect(ctx.taskId).toBe('tsk_mock_001');
    expect(ctx.talker).toBe('mock_chat_研究生通知群');
    expect(ctx.talkerName).toBe('研究生通知群');
    expect(ctx.messages).toHaveLength(9);
    const anchorIndex = ctx.messages.findIndex((message) => message.isAnchor);
    expect(anchorIndex).toBe(5);
    expect(ctx.messages.filter((message) => message.isAnchor)).toHaveLength(1);
    expect(ctx.messages[anchorIndex]).toMatchObject({
      senderName: '教务老师',
      isSelf: false,
      isAnchor: true,
    });
    expect(ctx.messages[anchorIndex]!.content).toContain('开题报告');
    expect(ctx.messages.some((message) => message.isSelf)).toBe(true);
    expect(ctx.messages.some((message) => message.isSelf && message.senderName === '我')).toBe(true);
    expect(ctx.messages.map((message) => message.seq)).toEqual([...ctx.messages.map((message) => message.seq)].sort((a, b) => a - b));
    expect(ctx.messages[anchorIndex]!.timeIso).toBeTruthy();
    expect(ctx.messages[anchorIndex]!.time).toBeTypeOf('number');

    const small = await mock.getTaskContext('tsk_mock_001', { before: 1, after: 0 });
    expect(small.messages).toHaveLength(2);
    expect(small.messages[1]?.isAnchor).toBe(true);

    const manual = await mock.getTaskContext('tsk_mock_004');
    expect(manual.available).toBe(false);
    expect(manual.reason).toContain('手动创建');
    expect(manual.messages).toEqual([]);

    await expect(mock.getTaskContext('missing-task')).rejects.toMatchObject({ status: 404 });
  });

  it('lists WeChat sessions with limit, search and groups_only filters', async () => {
    const mock = createMock();
    const all = await mock.listWechatSessions();
    expect(all.available).toBe(true);
    expect(all.sessions.length).toBeGreaterThanOrEqual(6);
    expect(all.sessions[0]).toMatchObject({ talker: '123456@chatroom', name: '研究生通知群', isGroup: true, unread: 3 });
    expect(all.sessions[0]?.lastTimeIso).toBeTruthy();
    expect(all.sessions.some((session) => session.isGroup)).toBe(true);
    expect(all.sessions.some((session) => !session.isGroup)).toBe(true);
    const times = all.sessions.map((session) => session.lastTime ?? 0);
    expect([...times].sort((a, b) => b - a)).toEqual(times);

    const limited = await mock.listWechatSessions({ limit: 2 });
    expect(limited.sessions).toHaveLength(2);

    const groups = await mock.listWechatSessions({ groupsOnly: true });
    expect(groups.sessions.length).toBeGreaterThan(0);
    expect(groups.sessions.every((session) => session.isGroup)).toBe(true);

    const search = await mock.listWechatSessions({ q: '项目交付' });
    expect(search.sessions).toHaveLength(1);
    expect(search.sessions[0]?.name).toBe('项目交付群');

    const byTalker = await mock.listWechatSessions({ q: 'wxid_zhang' });
    expect(byTalker.sessions).toHaveLength(1);
    expect(byTalker.sessions[0]?.isGroup).toBe(false);
  });
});

describe('MockCoreClient WeChat & config', () => {
  it('simulates decrypt / legacy import and validates manual keys', async () => {
    const mock = createMock();
    const status = await mock.wechatStatus();
    expect(status.wechatReady).toBe(true);
    expect(status.keysCount).toBe(6);
    expect(status.decryptedDbs).toBe(4);
    expect(status.keys.every((key) => key.preview.includes('****'))).toBe(true);

    const importResult = await mock.importLegacyKeys();
    expect(importResult.imported).toBe(3);
    expect(importResult.verified).toBe(3);

    const decrypted = await mock.decryptWechat(true);
    expect(decrypted.failed).toBe(0);
    expect(decrypted.decrypted).toBe(4);

    await expect(mock.addWechatKey('not-a-key')).rejects.toMatchObject({ status: 400 });
    const validKey = '0123456789abcdef'.repeat(4);
    const added = await mock.addWechatKey(validKey, 'wxid_demo');
    expect(added.ok).toBe(true);
    expect(added.message ?? '').not.toContain(validKey);
    expect(added.message ?? '').toContain('****');
    expect((await mock.wechatStatus()).keysCount).toBe(7);
  });

  it('masks API keys and never echoes or stores raw secrets', async () => {
    const mock = createMock();
    const events: CoreEvent[] = [];
    mock.subscribe((event) => events.push(event));

    const initial = await mock.getConfig();
    expect(initial).toMatchObject({
      enabled: true,
      backend: 'ollama',
      intervalMinutes: 15,
      quietHoursStart: '23:00',
      quietHoursEnd: '08:00',
      maxSessions: 30,
      apiKeySet: false,
      apiKeyMasked: '',
    });

    const rawKey = 'sk-mock-secret-9f2a';
    const saved = await mock.updateConfig({
      backend: 'deepseek',
      model: 'deepseek-chat',
      base_url: 'https://api.deepseek.com',
      interval_minutes: 5,
      quiet_hours_start: '22:30',
      quiet_hours_end: '07:15',
      max_sessions: 12,
      watch_sessions: [' 项目交付群 ', '', '实验室周会群'],
      api_key: rawKey,
    });
    expect(saved.apiKeySet).toBe(true);
    expect(saved.apiKeyMasked).toBe('sk-****9f2a');
    expect(saved.watchSessions).toEqual(['项目交付群', '实验室周会群']);
    expect(JSON.stringify(saved)).not.toContain(rawKey);
    expect(JSON.stringify(await mock.getConfig())).not.toContain(rawKey);
    expect(events.some((event) => event.type === 'config.changed')).toBe(true);
    const changed = events.find((event) => event.type === 'config.changed');
    expect(JSON.stringify(changed?.payload)).not.toContain(rawKey);

    // Leaving api_key blank keeps the previously masked secret intact.
    const kept = await mock.updateConfig({ model: 'deepseek-reasoner', api_key: '   ' });
    expect(kept.apiKeySet).toBe(true);
    expect(kept.apiKeyMasked).toBe('sk-****9f2a');
  });

  it('tests the LLM connection based on backend + API key state', async () => {
    const mock = createMock();
    const local = await mock.testLlm();
    expect(local.ok).toBe(true);
    expect(local.latencyMs).toBe(142);
    expect(local.model).toBe('qwen2.5:14b');

    await mock.updateConfig({ backend: 'deepseek' });
    const missing = await mock.testLlm();
    expect(missing.ok).toBe(false);
    expect(missing.error).toContain('API Key');

    await mock.updateConfig({ api_key: 'sk-0123456789' });
    expect((await mock.testLlm()).ok).toBe(true);
  });

  it('persists ignore_sessions and notifications_enabled through config', async () => {
    const mock = createMock();
    const saved = await mock.updateConfig({
      watch_sessions: ['项目交付群'],
      ignore_sessions: [' 家庭群 ', '家庭群', ''],
      notifications_enabled: false,
    });
    expect(saved.watchSessions).toEqual(['项目交付群']);
    expect(saved.ignoreSessions).toEqual(['家庭群']);
    expect(saved.notificationsEnabled).toBe(false);
    const reread = await mock.getConfig();
    expect(reread.ignoreSessions).toEqual(['家庭群']);
    expect(reread.notificationsEnabled).toBe(false);
    const defaulted = createMock();
    expect((await defaulted.getConfig())).toMatchObject({ ignoreSessions: [], notificationsEnabled: true });
  });

  it('persists v1.2 extraction strictness and noise keywords', async () => {
    const mock = createMock();
    const defaults = await mock.getConfig();
    expect(defaults.extractStrictness).toBe('balanced');
    expect(defaults.noiseKeywords).toEqual([]);
    const saved = await mock.updateConfig({
      extract_strictness: 'relaxed',
      noise_keywords: [' 打卡 ', '打卡', '接龙'],
    });
    expect(saved.extractStrictness).toBe('relaxed');
    expect(saved.noiseKeywords).toEqual(['打卡', '接龙']);
    const reread = await mock.getConfig();
    expect(reread.extractStrictness).toBe('relaxed');
    expect(reread.noiseKeywords).toEqual(['打卡', '接龙']);
  });

  it('persists state to localStorage when enabled and reseeds on reset', async () => {
    const first = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    first.reset();
    const created = await first.createTask({ title: '持久化测试' });
    first.dispose();

    const second = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    const { tasks } = await second.listTasks();
    expect(tasks.some((task) => task.id === created.id)).toBe(true);
    second.reset();
    const { tasks: afterReset } = await second.listTasks();
    expect(afterReset.some((task) => task.id === created.id)).toBe(false);
    expect(afterReset).toHaveLength(10);
    second.dispose();
  });
});
