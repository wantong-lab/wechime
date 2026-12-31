import { beforeEach, describe, expect, it } from 'vitest';
import { CoreApiError, TauriCoreClient, normalizeDismissWithFeedbackResult, parseCoreError } from './client';
import { MockCoreClient } from './mock';
import type { DismissWithFeedbackInput, InvokeFn } from './types';
import { taskToRestoreInput } from '../utils/tasks';

function createMock(overrides: ConstructorParameters<typeof MockCoreClient>[0] = {}): MockCoreClient {
  return new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false, ...overrides });
}

const foundTask = (mock: MockCoreClient, id: string) => mock.listTasks().then((res) => res.tasks.find((t) => t.id === id)!);

beforeEach(() => {
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
});

describe('v2.0 client contract', () => {
  it('preserves backend business code and details in parseCoreError', () => {
    const err = parseCoreError(
      'HTTP 409: {"ok":false,"code":"FEEDBACK_CHANGED","error":"dismiss feedback was modified"}',
    );
    expect(err).toBeInstanceOf(CoreApiError);
    expect(err.status).toBe(409);
    expect(err.code).toBe('FEEDBACK_CHANGED');
    expect(err.message).toBe('dismiss feedback was modified');
    expect(err.details).toMatchObject({ code: 'FEEDBACK_CHANGED' });

    const contextErr = parseCoreError(
      'HTTP 409: {"code":"CONTEXT_CHANGED","error":"context changed","context_digest":"abc"}',
    );
    expect(contextErr.code).toBe('CONTEXT_CHANGED');
    expect(contextErr.details).toMatchObject({ context_digest: 'abc' });
  });

  it('strictly validates committed/undone dismiss branches and never falls back to /dismiss', async () => {
    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    let response: unknown;
    const client = new TauriCoreClient((async (cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      return response;
    }) as unknown as InvokeFn);

    response = {
      ok: true,
      operation_state: 'committed',
      dismissed: true,
      operation_id: 'op1',
      task_id: 't/1',
      feedback_id: 'fb1',
      feedback: { id: 'fb1', revision: 1 },
      undo: { operation_id: 'op1', expires_at: 1700000012, feedback_id: 'fb1', feedback_revision: 1 },
      server_now: 1700000000,
      context_status: 'captured',
      context_count: 2,
      muted_chat: '项目群',
      added_keyword: '打卡',
      config_changed: true,
    };
    const committed = await client.dismissTaskWithFeedback('t/1', {
      request_id: 'rq1',
      expected_task_revision: 'rev1',
      reason: ' 纯背景通知 ',
      context_mode: 'fresh',
      mute_chat: true,
      noise_keyword: ' 打卡 ',
    });
    expect(committed.operationState).toBe('committed');
    if (committed.operationState !== 'committed') throw new Error('expected committed');
    expect(committed.feedback.id).toBe('fb1');
    expect(committed.undo.expiresAt).toBe(1700000012);
    const call = calls.at(-1)!;
    expect(call.args?.method).toBe('POST');
    expect(call.args?.path).toBe('/v1/tasks/t%2F1/dismiss-with-feedback');
    expect(call.args?.body).toMatchObject({
      request_id: 'rq1',
      expected_task_revision: 'rev1',
      reason: ' 纯背景通知 ',
      context_mode: 'fresh',
      mute_chat: true,
      noise_keyword: '打卡',
    });

    response = {
      ok: true,
      operation_state: 'undone',
      already_undone: true,
      dismissed: false,
      operation_id: 'op1',
      task_id: 't/1',
      feedback_id: 'fb1',
      server_now: 1700000020,
    };
    const undone = await client.dismissTaskWithFeedback('t/1', {
      request_id: 'rq1',
      expected_task_revision: 'rev1',
      reason: 'x',
      context_mode: 'reason_only',
    });
    expect(undone).toMatchObject({ operationState: 'undone', dismissed: false, alreadyUndone: true });

    const invalidBranches: unknown[] = [
      { ok: true, operation_state: 'committed', dismissed: true, undo: { operation_id: 'op', expires_at: 1 }, feedback: {}, server_now: 1 },
      { ok: true, operation_state: 'committed', dismissed: true, undo: { operation_id: '', expires_at: 1 }, feedback: { id: 'f' }, server_now: 1 },
      { ok: true, operation_state: 'committed', dismissed: true, undo: { operation_id: 'op', expires_at: null }, feedback: { id: 'f' }, server_now: 1 },
      { ok: true, operation_state: 'committed', dismissed: false, undo: { operation_id: 'op', expires_at: 1 }, feedback: { id: 'f' }, server_now: 1 },
      { ok: true, operation_state: 'undone', dismissed: false, operation_id: 'op' },
      { ok: true, operation_state: 'undone', already_undone: true, dismissed: true, operation_id: 'op' },
      { ok: true, operation_state: 'weird', dismissed: false },
    ];
    for (const bad of invalidBranches) {
      response = bad;
      await expect(
        client.dismissTaskWithFeedback('t/1', {
          request_id: 'rq1',
          expected_task_revision: 'rev1',
          reason: 'x',
          context_mode: 'fresh',
        }),
      ).rejects.toMatchObject({ code: 'PROTOCOL_ERROR' });
    }
    expect(normalizeDismissWithFeedbackResult).toBeTypeOf('function');
  });

  it('calls undo and management routes with snake_case payloads', async () => {
    const calls: Array<{ method: string; path: string; body: unknown }> = [];
    const client = new TauriCoreClient((async (_cmd: string, args?: Record<string, unknown>) => {
      const method = String(args?.method);
      const path = String(args?.path);
      calls.push({ method, path, body: args?.body });
      if (path.includes('/undo')) {
        return {
          ok: true,
          operation_state: 'undone',
          already_undone: false,
          restored: true,
          feedback_removed: true,
          operation_id: 'op1',
          task_id: 't1',
          feedback_id: 'fb1',
          task: { id: 't1', title: '恢复', status: 'todo', priority: 'normal', platform: 'wechat', task_revision: 'rev2' },
          task_revision: 'rev2',
          server_now: 1700000001,
        };
      }
      if (path.includes('recapture-preview')) {
        return {
          ok: true,
          revision: 2,
          context_status: 'captured',
          context_digest: 'dig',
          messages: [{ role: 'self', sender: 'self', sender_name: 'self', is_self: true, is_anchor: true, content: 'x', seq: 1, time: 10, msg_type: 1 }],
        };
      }
      if (path.includes('/recapture')) {
        return {
          ok: true,
          revision: 3,
          context_status: 'captured',
          context_digest: 'dig2',
          messages: [],
          item: { id: 'fb1', revision: 3, reason: 'r', task_title: 'T', context_status: 'captured', messages: [] },
        };
      }
      if (path.includes('/dismiss-feedback/fb1') && method === 'PATCH') {
        return { ok: true, item: { id: 'fb1', revision: 3, reason: '新原因', task_title: 'T', messages: [] } };
      }
      if (path.includes('/dismiss-feedback/fb1') && method === 'DELETE') {
        return { ok: true, deleted: true, id: 'fb1' };
      }
      if (path.includes('/dismiss-feedback/fb1')) {
        return { ok: true, item: { id: 'fb1', revision: 2, reason: 'r', task_title: 'T', messages: [] } };
      }
      if (path.startsWith('/v1/dismiss-feedback')) {
        return { ok: true, items: [], total: 0, talks: [], limit: 10, offset: 0 };
      }
      if (path.includes('/dismiss-context')) {
        return { ok: true, task_revision: 'rev1', context_status: 'captured', context_digest: 'dig', messages: [] };
      }
      if (path.startsWith('/v1/tasks/restore')) {
        return { ok: true, task: { id: 'restored', title: 'T', status: 'todo', priority: 'normal', platform: 'manual' }, task_revision: 'revR' };
      }
      return {};
    }) as unknown as InvokeFn);

    const undone = await client.undoDismissOperation('op/1', { keep_feedback: true });
    expect(undone).toMatchObject({ operationState: 'undone', restored: true, taskRevision: 'rev2', feedbackRemoved: true });
    expect(calls.at(-1)).toMatchObject({
      method: 'POST',
      path: '/v1/dismiss-operations/op%2F1/undo',
      body: { keep_feedback: true },
    });

    await client.listDismissFeedback({ limit: 10, offset: 20, talker: '123@chatroom', q: ' 周报 ' });
    expect(calls.at(-1)?.path).toBe('/v1/dismiss-feedback?limit=10&offset=20&talker=123%40chatroom&q=%E5%91%A8%E6%8A%A5');
    await client.getDismissFeedback('fb/1');
    expect(calls.at(-1)).toMatchObject({ method: 'GET', path: '/v1/dismiss-feedback/fb%2F1' });
    await client.updateDismissFeedback('fb1', { reason: '新原因', revision: 2 });
    expect(calls.at(-1)).toMatchObject({ method: 'PATCH', path: '/v1/dismiss-feedback/fb1', body: { reason: '新原因', revision: 2 } });
    await client.deleteDismissFeedback('fb1', 3);
    expect(calls.at(-1)).toMatchObject({ method: 'DELETE', path: '/v1/dismiss-feedback/fb1', body: { revision: 3 } });
    const preview = await client.getDismissFeedbackRecapturePreview('fb1');
    expect(preview.contextDigest).toBe('dig');
    expect(calls.at(-1)?.path).toBe('/v1/dismiss-feedback/fb1/recapture-preview');
    const recaptured = await client.recaptureDismissFeedback('fb1', {
      revision: 2,
      expected_context_digest: 'dig',
      include_legacy_context: true,
    });
    expect(recaptured.revision).toBe(3);
    expect(calls.at(-1)).toMatchObject({
      method: 'POST',
      path: '/v1/dismiss-feedback/fb1/recapture',
      body: { revision: 2, expected_context_digest: 'dig', include_legacy_context: true },
    });
    const context = await client.getTaskDismissContext('t/1');
    expect(context.taskRevision).toBe('rev1');
    expect(calls.at(-1)?.path).toBe('/v1/tasks/t%2F1/dismiss-context');
    const restored = await client.restoreTask({ title: 'T', request_id: 'rq' });
    expect(restored.taskRevision).toBe('revR');
    expect(calls.at(-1)?.body).toMatchObject({ request_id: 'rq' });
  });
});

describe('v2.0 mock dismiss feedback loop', () => {
  it('persists feedback atomically, idempotently replays, and undoes by original task id', async () => {
    const mock = createMock();
    const events: string[] = [];
    mock.subscribe((event) => events.push(event.type));
    const task = await foundTask(mock, 'tsk_mock_001');
    expect(task.originSourceSeq).toBeGreaterThan(0);
    expect(task.taskRevision).toBeTruthy();
    expect((await mock.health()).capabilities).toMatchObject({ dismiss_feedback: 1, dismiss_undo: 1 });

    const input: DismissWithFeedbackInput = {
      request_id: 'req-1',
      expected_task_revision: task.taskRevision!,
      reason: ' 报价由销售负责，我只负责技术方案 ',
      context_mode: 'preview_matched',
      expected_context_digest: (await mock.getTaskDismissContext(task.id)).contextDigest,
      mute_chat: true,
      noise_keyword: '打卡',
    };
    const first = await mock.dismissTaskWithFeedback(task.id, input);
    expect(first.operationState).toBe('committed');
    if (first.operationState !== 'committed') throw new Error('expected committed');
    expect(first.dismissed).toBe(true);
    expect(first.feedback.id).toBeTruthy();
    expect(first.undo.operationId).toBe(first.operationId);
    expect(first.undo.expiresAt - first.serverNow).toBe(12);
    expect(first.contextStatus).toBe('captured');
    expect(first.mutedChat).toBe('研究生通知群');
    expect(first.addedKeyword).toBe('打卡');
    expect(first.configChanged).toBe(true);
    expect((await mock.listTasks()).tasks.some((item) => item.id === task.id)).toBe(false);
    expect((await mock.listDismissFeedback()).total).toBe(1);
    const config = await mock.getConfig();
    expect(config.ignoreSessions).toContain('研究生通知群');
    expect(config.noiseKeywords).toContain('打卡');
    expect(events).toContain('feedback.changed');

    // Same request_id + same fingerprint replays without re-running config or duplicating feedback.
    const replay = await mock.dismissTaskWithFeedback(task.id, input);
    expect(replay).toMatchObject({ operationState: 'committed', operationId: first.operationId });
    expect((await mock.listDismissFeedback()).total).toBe(1);
    await expect(
      mock.dismissTaskWithFeedback(task.id, { ...input, reason: '另一个原因' }),
    ).rejects.toMatchObject({ status: 409, code: 'IDEMPOTENCY_CONFLICT' });

    const undo = await mock.undoDismissOperation(first.operationId);
    expect(undo).toMatchObject({
      ok: true,
      operationState: 'undone',
      alreadyUndone: false,
      restored: true,
      feedbackRemoved: true,
      taskId: task.id,
    });
    expect(undo.task?.id).toBe(task.id);
    expect((await mock.listTasks()).tasks.some((item) => item.id === task.id)).toBe(true);
    expect((await mock.listDismissFeedback()).total).toBe(0);
    // Config extras survive dedicated undo.
    expect((await mock.getConfig()).noiseKeywords).toContain('打卡');

    const secondUndo = await mock.undoDismissOperation(first.operationId);
    expect(secondUndo).toMatchObject({ alreadyUndone: true, restored: false, feedbackRemoved: false });
    const replayAfterUndo = await mock.dismissTaskWithFeedback(task.id, input);
    expect(replayAfterUndo).toMatchObject({
      operationState: 'undone',
      alreadyUndone: true,
      dismissed: false,
      operationId: first.operationId,
    });
    expect((await mock.listTasks()).tasks.some((item) => item.id === task.id)).toBe(true);
  });

  it('supports preview modes, legacy context confirmation, recapture and conflict-safe management', async () => {
    const mock = createMock();
    // Create a legacy group task (origin anchors zero) with a best-effort old anchor.
    const legacy = await mock.restoreTask({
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
    expect(legacy.originSourceSeq).toBe(0);
    const legacyPreview = await mock.getTaskDismissContext('legacy_group');
    expect(legacyPreview.contextStatus).toBe('legacy_unverified');
    expect(legacyPreview.messages.length).toBeGreaterThan(0);

    // Wrong preview digest is rejected without deleting the task.
    await expect(
      mock.dismissTaskWithFeedback('legacy_group', {
        request_id: 'legacy-bad',
        expected_task_revision: legacy.taskRevision!,
        reason: '旧任务',
        context_mode: 'preview_matched',
        expected_context_digest: 'wrong',
      }),
    ).rejects.toMatchObject({ status: 409, code: 'CONTEXT_CHANGED' });
    expect((await mock.listTasks()).tasks.some((item) => item.id === 'legacy_group')).toBe(true);

    // Without explicit legacy inclusion, only the reason is stored.
    const legacyDismiss = await mock.dismissTaskWithFeedback('legacy_group', {
      request_id: 'legacy-no-include',
      expected_task_revision: legacy.taskRevision!,
      reason: '旧任务原因',
      context_mode: 'preview_matched',
      expected_context_digest: legacyPreview.contextDigest,
      include_legacy_context: false,
    });
    expect(legacyDismiss.operationState).toBe('committed');
    if (legacyDismiss.operationState !== 'committed') throw new Error('expected committed');
    expect(legacyDismiss.contextStatus).toBe('legacy_unverified');
    expect(legacyDismiss.contextCount).toBe(0);
    const legacyItem = await mock.getDismissFeedback(legacyDismiss.feedbackId);
    expect(legacyItem.messages).toEqual([]);
    expect(legacyItem.sourceSeq).toBe(0);
    expect(legacyItem.sourceTime).toBe(0);

    // reason_only skips context; zero-anchor items cannot be recaptured.
    const task2 = await foundTask(mock, 'tsk_mock_002');
    const reasonOnly = await mock.dismissTaskWithFeedback(task2.id, {
      request_id: 'reason-only-1',
      expected_task_revision: task2.taskRevision!,
      reason: '纯背景/通知',
      context_mode: 'reason_only',
    });
    expect(reasonOnly.operationState).toBe('committed');
    if (reasonOnly.operationState !== 'committed') throw new Error('expected committed');
    expect(reasonOnly.contextStatus).toBe('unavailable');
    expect(reasonOnly.contextCount).toBe(0);

    // Management list filters + full talks (not truncated by query/pagination).
    const page = await mock.listDismissFeedback({ q: '旧任务', limit: 1, offset: 0 });
    expect(page.total).toBe(1);
    expect(page.items[0]?.id).toBe(legacyDismiss.feedbackId);
    expect(page.talks).toEqual([{ talker: 'mock_chat_项目交付群', talkerName: '项目交付群', count: 2 }]);

    await expect(mock.getDismissFeedbackRecapturePreview(legacyDismiss.feedbackId)).rejects.toMatchObject({
      status: 400,
      code: 'ANCHOR_UNAVAILABLE',
    });

    // Edit with stale revision -> 409; valid edit bumps revision.
    await expect(
      mock.updateDismissFeedback(legacyDismiss.feedbackId, { reason: '新原因', revision: 9 }),
    ).rejects.toMatchObject({ status: 409, code: 'FEEDBACK_CHANGED' });
    const edited = await mock.updateDismissFeedback(legacyDismiss.feedbackId, { reason: '编辑后的原因', revision: 1 });
    expect(edited.revision).toBe(2);
    expect(edited.reason).toBe('编辑后的原因');

    // Recapture on a non-legacy item: two-step digest must match current preview.
    const rpTask = await mock.restoreTask({
      title: '可重抓任务',
      status: 'todo',
      priority: 'normal',
      platform: 'wechat',
      source_type: 'wechat',
      source_talker: 'mock_chat_项目交付群',
      source_chat_name: '项目交付群',
      source_account: 'wxid_dm****mock',
      source_msg_seq: 900,
      source_time: 1798001000,
      origin_source_seq: 900,
      origin_source_time: 1798001000,
      request_id: 'restore-rp-1',
    });
    const rpDismiss = await mock.dismissTaskWithFeedback(rpTask.id, {
      request_id: 'req-rp-dismiss',
      expected_task_revision: rpTask.taskRevision!,
      reason: '可重抓',
      context_mode: 'fresh',
    });
    if (rpDismiss.operationState !== 'committed') throw new Error('expected committed');
    const rpPreview = await mock.getDismissFeedbackRecapturePreview(rpDismiss.feedbackId);
    expect(rpPreview.contextStatus).toBe('captured');
    await expect(
      mock.recaptureDismissFeedback(rpDismiss.feedbackId, {
        revision: rpPreview.revision,
        expected_context_digest: 'wrong',
      }),
    ).rejects.toMatchObject({ status: 409, code: 'CONTEXT_CHANGED' });
    const recaptured = await mock.recaptureDismissFeedback(rpDismiss.feedbackId, {
      revision: rpPreview.revision,
      expected_context_digest: rpPreview.contextDigest,
    });
    expect(recaptured.revision).toBe(2);
    expect(recaptured.contextStatus).toBe('captured');

    // Delete with revision; stale delete conflicts.
    await expect(mock.deleteDismissFeedback(rpDismiss.feedbackId, 1)).rejects.toMatchObject({
      status: 409,
      code: 'FEEDBACK_CHANGED',
    });
    const deleted = await mock.deleteDismissFeedback(rpDismiss.feedbackId, 2);
    expect(deleted).toEqual({ ok: true, deleted: true, id: rpDismiss.feedbackId });
    await expect(mock.getDismissFeedback(rpDismiss.feedbackId)).rejects.toMatchObject({ status: 404 });
  });

  it('keeps restore request_id idempotent, reuses free ids and falls back when occupied', async () => {
    const mock = createMock();
    const source = await foundTask(mock, 'tsk_mock_002');
    await mock.deleteTask(source.id);
    const snapshot = taskToRestoreInput(source);
    expect(snapshot.id).toBe(source.id);
    expect(snapshot.origin_source_seq).toBe(source.originSourceSeq);
    expect(snapshot.origin_source_time).toBe(source.originSourceTime);

    const restored = await mock.restoreTask({ ...snapshot, request_id: 'restore-req-1' });
    expect(restored.id).toBe(source.id);
    expect(restored.originSourceSeq).toBe(source.originSourceSeq);
    expect(restored.originSourceTime).toBe(source.originSourceTime);
    const totalAfter = (await mock.listTasks()).tasks.length;
    const replay = await mock.restoreTask({ ...snapshot, request_id: 'restore-req-1' });
    expect(replay.id).toBe(source.id);
    expect((await mock.listTasks()).tasks.length).toBe(totalAfter);

    // Same snapshot id occupied by a different exercised restore -> fresh id.
    const duplicate = await mock.restoreTask({ ...snapshot, request_id: 'restore-req-2' });
    expect(duplicate.id).not.toBe(source.id);
    expect((await mock.listTasks()).tasks.length).toBe(totalAfter + 1);
  });

  it('persists feedback/operations across instances and guards disposed writes', async () => {
    const first = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    first.reset();
    const task = await foundTask(first, 'tsk_mock_003');
    const res = await first.dismissTaskWithFeedback(task.id, {
      request_id: 'persist-req',
      expected_task_revision: task.taskRevision!,
      reason: '持久化测试',
      context_mode: 'fresh',
    });
    expect(res.operationState).toBe('committed');
    const opId = (res as Extract<typeof res, { operationState: 'committed' }>).operationId;
    first.dispose();

    const second = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    const list = await second.listDismissFeedback();
    expect(list.total).toBe(1);
    expect(list.items[0]?.reason).toBe('持久化测试');
    const undo = await second.undoDismissOperation(opId);
    expect(undo.restored).toBe(true);
    second.dispose();
    await expect(second.undoDismissOperation(opId)).rejects.toThrow();
    localStorage.removeItem('wx-todo-studio:mock:v2');
  });

  it('syncs persisted snapshots between windows without stale 404s or lost concurrent writes', async () => {
    const a = createMock({ persist: true });
    const b = createMock({ persist: true });
    try {
      const taskA = await foundTask(a, 'tsk_mock_001');
      const first = await a.dismissTaskWithFeedback(taskA.id, {
        request_id: 'dual-req-1',
        expected_task_revision: taskA.taskRevision!,
        reason: '窗口甲',
        context_mode: 'reason_only',
      });
      expect(first.operationState).toBe('committed');
      if (first.operationState !== 'committed') throw new Error('expected committed');
      // B never received a BroadcastChannel event but must see A's persisted record.
      expect((await b.listDismissFeedback()).total).toBe(1);
      expect((await b.getDismissFeedback(first.feedbackId)).reason).toBe('窗口甲');

      const taskB = (await b.listTasks()).tasks.find((task) => task.id === 'tsk_mock_002')!;
      const taskC = (await a.listTasks()).tasks.find((task) => task.id === 'tsk_mock_003')!;
      const [r1, r2] = await Promise.all([
        a.dismissTaskWithFeedback(taskC.id, {
          request_id: 'dual-req-2',
          expected_task_revision: taskC.taskRevision!,
          reason: '窗口甲二',
          context_mode: 'reason_only',
        }),
        b.dismissTaskWithFeedback(taskB.id, {
          request_id: 'dual-req-3',
          expected_task_revision: taskB.taskRevision!,
          reason: '窗口乙',
          context_mode: 'reason_only',
        }),
      ]);
      expect(r1.operationState).toBe('committed');
      expect(r2.operationState).toBe('committed');
      const c = createMock({ persist: true });
      try {
        expect((await c.listDismissFeedback()).total).toBe(3);
      } finally {
        c.dispose();
      }
    } finally {
      a.dispose();
      b.dispose();
      localStorage.removeItem('wx-todo-studio:mock:v2');
    }
  });

  it('rejects a consumed restore request_id after the restored task is deleted again', async () => {
    const mock = createMock();
    const source = await foundTask(mock, 'tsk_mock_002');
    await mock.deleteTask(source.id);
    const snapshot = taskToRestoreInput(source);
    const restored = await mock.restoreTask({ ...snapshot, request_id: 'restore-consumed-1' });
    expect(restored.id).toBe(source.id);
    await mock.deleteTask(restored.id);
    const before = (await mock.listTasks()).tasks.length;
    await expect(
      mock.restoreTask({ ...snapshot, request_id: 'restore-consumed-1' }),
    ).rejects.toMatchObject({ status: 409, code: 'RESTORE_REQUEST_CONSUMED' });
    expect((await mock.listTasks()).tasks.length).toBe(before);
  });
});
