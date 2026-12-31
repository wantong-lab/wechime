import { beforeEach, describe, expect, it } from 'vitest';
import { CoreApiError, normalizeDismissWithFeedbackResult, parseCoreError } from './client';
import { MockCoreClient } from './mock';

const STORAGE_KEY = 'wx-todo-studio:mock:v2';

beforeEach(() => {
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
});

async function waitUntil(check: () => boolean, timeoutMs = 1500): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (check()) return;
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
  if (!check()) throw new Error('waitUntil timeout');
}

describe('v2.0 final review: protocol errors never leak internal fields', () => {
  it('throws user-facing generic protocol copy for malformed committed responses', () => {
    const invalid: unknown[] = [
      { ok: true, operation_state: 'committed', dismissed: true, undo: { operation_id: '', expires_at: 1 }, feedback: { id: 'f' }, server_now: 1 },
      { ok: true, operation_state: 'committed', dismissed: true, undo: { operation_id: 'op', expires_at: null }, feedback: { id: 'f' }, server_now: 1 },
      { ok: true, operation_state: 'committed', dismissed: true, undo: { operation_id: 'op', expires_at: 1 }, feedback: {}, server_now: 1 },
      { ok: true, operation_state: 'committed', dismissed: true, undo: { operation_id: 'op', expires_at: 1 }, feedback: { id: 'f' }, server_now: 0 },
      { ok: true, operation_state: 'unknown' },
    ];
    for (const raw of invalid) {
      let caught: unknown;
      try {
        normalizeDismissWithFeedbackResult(raw);
      } catch (error) {
        caught = error;
      }
      expect(caught).toBeInstanceOf(CoreApiError);
      const err = caught as CoreApiError;
      expect(err.code).toBe('PROTOCOL_ERROR');
      expect(err.message).toBe('核心服务响应异常，请稍后重试');
      expect(err.message).not.toMatch(/operation_id|server_now|expires_at|feedback\.id|undo\./i);
    }
  });

  it('sanitizes wire errors mentioning operation_id / server_now / feedback.id', () => {
    const wire = parseCoreError(
      'HTTP 500: {"code":"INTERNAL_ERROR","error":"undo.operation_id missing; server_now invalid; feedback.id absent; expires_at bad"}',
    );
    expect(wire.message).not.toMatch(/operation_id|server_now|feedback|expires_at|undo/i);
    const protocol = parseCoreError(
      new CoreApiError('committed 缺少 undo.operation_id', null, 'PROTOCOL_ERROR'),
    );
    expect(protocol.code).toBe('PROTOCOL_ERROR');
    expect(protocol.message).toBe('核心服务响应异常，请稍后重试');
    expect(protocol.message).not.toMatch(/operation_id|undo|server_now|expires_at/i);
  });
});

describe('v2.0 final review: mock persistence clears and cross-window merge', () => {
  it('keeps a configured-empty account empty across persistence restore without fallback', async () => {
    const first = new MockCoreClient({ persist: true, broadcast: false, latencyMs: 0, syncDurationMs: 0 });
    try {
      const cleared = await first.updateConfig({ wechat_account: '' });
      expect(cleared.wechatAccount ?? '').toBe('');
      expect((await first.getConfig()).wechatAccount ?? '').toBe('');
      expect((await first.health()).accountWxid).toBe('');
      await expect(first.listDismissFeedback()).rejects.toMatchObject({ code: 'ACCOUNT_UNAVAILABLE' });
      const second = new MockCoreClient({ persist: true, broadcast: false, latencyMs: 0, syncDurationMs: 0 });
      try {
        expect((await second.getConfig()).wechatAccount ?? '').toBe('');
        expect((await second.health()).accountWxid).toBe('');
        await expect(second.listDismissFeedback()).rejects.toMatchObject({ code: 'ACCOUNT_UNAVAILABLE' });
        const task = (await second.listTasks()).tasks.find((item) => item.id === 'tsk_mock_001')!;
        expect(task.taskRevision).toBeTruthy();
        await expect(second.getTaskDismissContext(task.id)).rejects.toMatchObject({ code: 'ACCOUNT_UNAVAILABLE' });
      } finally {
        second.dispose();
      }
    } finally {
      first.dispose();
    }
  });

  it('merges the latest persisted feedback before an in-flight sync completion saves', async () => {
    const writer = new MockCoreClient({ persist: true, broadcast: false, latencyMs: 0, syncDurationMs: 120 });
    const otherWindow = new MockCoreClient({ persist: true, broadcast: false, latencyMs: 0, syncDurationMs: 0 });
    let verifier: MockCoreClient | null = null;
    try {
      const task = (await otherWindow.listTasks()).tasks.find((item) => item.id === 'tsk_mock_001')!;
      expect(task.taskRevision).toBeTruthy();
      const started = await writer.startSync({ mode: 'incremental' });
      const dismissed = await otherWindow.dismissTaskWithFeedback(task.id, {
        request_id: 'req-dual-window-sync',
        expected_task_revision: task.taskRevision!,
        reason: '窗口乙在同步完成前新增的反馈',
        context_mode: 'fresh',
      });
      expect(dismissed.operationState).toBe('committed');
      await waitUntil(() => {
        try {
          const raw = localStorage.getItem(STORAGE_KEY);
          if (!raw) return false;
          const parsed = JSON.parse(raw) as { runs?: Array<{ id?: string; status?: string }> };
          return Boolean(parsed.runs?.some((run) => run.id === started.runId && run.status === 'completed'));
        } catch {
          return false;
        }
      });
      const persisted = JSON.parse(localStorage.getItem(STORAGE_KEY)!) as {
        feedback?: Array<{ reason?: string }>;
      };
      expect(persisted.feedback?.some((item) => item.reason === '窗口乙在同步完成前新增的反馈')).toBe(true);
      verifier = new MockCoreClient({ persist: true, broadcast: false, latencyMs: 0, syncDurationMs: 0 });
      const list = await verifier.listDismissFeedback();
      expect(list.total).toBe(1);
      expect(list.items[0]?.reason).toBe('窗口乙在同步完成前新增的反馈');
    } finally {
      verifier?.dispose();
      otherWindow.dispose();
      writer.dispose();
    }
  });
});
