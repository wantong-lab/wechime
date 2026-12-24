import { describe, expect, it, vi } from 'vitest';
import { CoreApiError, TauriCoreClient, isTauriRuntime, parseCoreError } from './client';
import type { InvokeFn } from './types';

describe('parseCoreError', () => {
  it('parses HTTP errors with JSON error bodies', () => {
    const err = parseCoreError('HTTP 400: {"error":"待办标题不能为空"}');
    expect(err).toBeInstanceOf(CoreApiError);
    expect(err.status).toBe(400);
    expect(err.message).toBe('待办标题不能为空');
    expect(err.code).toBe('BAD_REQUEST');
  });

  it('keeps plain-text HTTP error bodies', () => {
    const err = parseCoreError('HTTP 404: not found');
    expect(err.status).toBe(404);
    expect(err.code).toBe('NOT_FOUND');
    expect(err.message).toBe('not found');
  });

  it('maps wire prefixes and fallback messages', () => {
    expect(parseCoreError('CORE_UNAVAILABLE: 无法连接').code).toBe('CORE_UNAVAILABLE');
    expect(parseCoreError('CORE_TIMEOUT').message).toBe('核心服务响应超时');
    expect(parseCoreError('CORE_BAD_REQUEST: 不支持').status).toBe(400);
    expect(parseCoreError(new Error('')).message).toBe('未知错误');
    const existing = new CoreApiError('same', 409, 'CONFLICT');
    expect(parseCoreError(existing)).toBe(existing);
  });
});

describe('TauriCoreClient', () => {
  function makeInvoke(responder: (cmd: string, args?: Record<string, unknown>) => unknown) {
    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      return (await responder(cmd, args)) as T;
    };
    return { invoke, calls };
  }

  it('proxies REST calls through core_request over the UDS bridge', async () => {
    const { invoke, calls } = makeInvoke((_cmd, args) => {
      const path = String(args?.path ?? '');
      if (path.startsWith('/v1/health')) {
        return { ok: true, version: '0.1.0', wechat_ready: true, decrypted_dbs: 4, keys_count: 6, last_sync: null };
      }
      if (path === '/v1/tasks/clear-done') return { cleared: 2 };
      if (path === '/v1/tasks/bulk') return { ok: true, affected: 2, action: 'done' };
      if (path === '/v1/tasks/restore') return { ok: true, task: { id: 't9', title: '恢复任务', status: 'todo' } };
      if (path === '/v1/tasks/digest') {
        return {
          ok: true,
          generated_at: '2026-12-23T10:00:00+08:00',
          counts: { overdue: 1, today: 2, upcoming: 3, later: 4, done_today: 5 },
          markdown: '# 今日待办简报',
        };
      }
      if (path.endsWith('/dismiss')) {
        return { ok: true, dismissed: true, id: 't1', muted_chat: '群A', added_keyword: '打卡' };
      }
      if (path === '/v1/tasks' || path.startsWith('/v1/tasks?')) {
        if (args?.method === 'GET') return { tasks: [{ id: 't1', title: 'A' }], stats: {} };
        if (args?.method === 'POST') return { id: 't2', title: '新建', status: 'todo' };
      }
      if (path.includes('/context?')) {
        return {
          ok: true,
          available: true,
          reason: '',
          task_id: 't1',
          talker: '123@chatroom',
          talker_name: '项目交付群',
          messages: [
            {
              seq: 7,
              time: 1798020000,
              time_iso: '2026-12-23T18:00:00+08:00',
              sender: 'wxid_a',
              sender_name: '王工',
              is_self: false,
              content: '原话内容',
              is_anchor: true,
            },
          ],
        };
      }
      if (path.startsWith('/v1/tasks/')) return { id: 't2', title: '更新', status: 'done' };
      if (path.startsWith('/v1/wechat/sessions')) {
        return {
          ok: true,
          available: true,
          sessions: [
            {
              talker: '123456@chatroom',
              name: '项目交付群',
              is_group: true,
              unread: 2,
              last_time: 1798027000,
              last_time_iso: '2026-12-23T19:56:40+08:00',
            },
          ],
        };
      }
      if (path === '/v1/sync') return { run_id: 'run_1', mode: 'rescan', status: 'running' };
      if (path === '/v1/sync/runs') return { runs: [{ id: 'run_1', status: 'completed' }] };
      if (path === '/v1/wechat/status') return { wechat_ready: true, keys_count: 1, keys: [{ db: 'a.db', preview: 'aa****bb' }] };
      if (path === '/v1/wechat/decrypt') return { decrypted: 2, failed: 0, skipped: 1 };
      if (path === '/v1/wechat/keys/import-legacy') return { imported: 3, verified: 3, skipped: 0 };
      if (path === '/v1/wechat/keys') return { ok: true, verified: true };
      if (path === '/v1/config') return args?.method === 'PUT' ? { backend: 'ollama', api_key_masked: 'sk-****1234' } : { backend: 'ollama' };
      if (path === '/v1/llm/test') return { ok: true, latency_ms: 42, model: 'm' };
      return {};
    });
    const client = new TauriCoreClient(invoke);

    expect((await client.health()).wechatReady).toBe(true);
    const list = await client.listTasks({ sort: 'smart', status: 'todo', q: '周报' });
    expect(list.tasks[0]?.id).toBe('t1');
    const queryCall = calls.find((c) => c.cmd === 'core_request' && String(c.args?.path).includes('/v1/tasks?'));
    expect(String(queryCall?.args?.path)).toContain('sort=smart');
    expect(String(queryCall?.args?.path)).toContain('status=todo');
    expect(String(queryCall?.args?.path)).toContain('q=%E5%91%A8%E6%8A%A5');

    expect((await client.createTask({ title: '新建', priority: 'high' })).title).toBe('新建');
    expect((await client.updateTask('t/2', { status: 'done' })).status).toBe('done');
    const patchCall = calls.find((c) => c.args?.method === 'PATCH');
    expect(patchCall?.args?.path).toBe('/v1/tasks/t%2F2');

    await client.deleteTask('t2');
    expect(calls.some((c) => c.args?.method === 'DELETE' && c.args?.path === '/v1/tasks/t2')).toBe(true);
    expect(await client.clearDone()).toEqual({ cleared: 2 });
    expect(await client.startSync({ mode: 'rescan', lookback_hours: 3 })).toMatchObject({ runId: 'run_1', mode: 'rescan' });
    expect((await client.listSyncRuns())[0]?.status).toBe('completed');
    expect((await client.wechatStatus()).keys[0]).toEqual({ db: 'a.db', preview: 'aa****bb' });
    expect(await client.decryptWechat(true)).toMatchObject({ decrypted: 2 });
    expect(await client.importLegacyKeys()).toMatchObject({ imported: 3 });
    expect(await client.addWechatKey('  abc  ', 'wxid_1')).toMatchObject({ ok: true });
    expect(await client.getConfig()).toMatchObject({ backend: 'ollama' });
    expect(await client.updateConfig({ api_key: 'sk-raw' })).toMatchObject({ apiKeyMasked: 'sk-****1234' });
    expect(await client.testLlm()).toMatchObject({ ok: true, latencyMs: 42 });

    const context = await client.getTaskContext('t/1');
    expect(context).toMatchObject({ available: true, taskId: 't1', talker: '123@chatroom', talkerName: '项目交付群' });
    expect(context.messages[0]).toMatchObject({ seq: 7, senderName: '王工', isAnchor: true, content: '原话内容' });
    const contextCall = calls.find((call) => String(call.args?.path).includes('/context?'));
    expect(contextCall?.args?.path).toBe('/v1/tasks/t%2F1/context?before=5&after=3');

    const sessions = await client.listWechatSessions({ limit: 80, q: '交付', groupsOnly: true });
    expect(sessions.sessions[0]).toMatchObject({ talker: '123456@chatroom', name: '项目交付群', isGroup: true, unread: 2 });
    const sessionCall = calls.find((call) => String(call.args?.path).startsWith('/v1/wechat/sessions'));
    expect(sessionCall?.args?.path).toBe('/v1/wechat/sessions?limit=80&q=%E4%BA%A4%E4%BB%98&groups_only=true');

    await client.listWechatSessions();
    const defaultSessionCall = calls.filter((call) => String(call.args?.path).startsWith('/v1/wechat/sessions')).at(-1);
    expect(defaultSessionCall?.args?.path).toBe('/v1/wechat/sessions?limit=50');

    const bulk = await client.bulkTasks(['t1', 't2'], 'done');
    expect(bulk).toEqual({ ok: true, affected: 2, action: 'done' });
    const bulkCall = calls.find((call) => call.args?.path === '/v1/tasks/bulk');
    expect(bulkCall?.args?.method).toBe('POST');
    expect(bulkCall?.args?.body).toEqual({ ids: ['t1', 't2'], action: 'done' });

    const dismissed = await client.dismissTask('t/1', { mute_chat: true, noise_keyword: ' 打卡 ' });
    expect(dismissed).toEqual({ ok: true, dismissed: true, id: 't1', mutedChat: '群A', addedKeyword: '打卡' });
    const dismissCall = calls.find((call) => String(call.args?.path).endsWith('/dismiss'));
    expect(dismissCall?.args?.path).toBe('/v1/tasks/t%2F1/dismiss');
    expect(dismissCall?.args?.body).toEqual({ mute_chat: true, noise_keyword: '打卡' });

    const restored = await client.restoreTask({ title: '恢复任务', priority: 'high' });
    expect(restored.id).toBe('t9');
    expect(restored.title).toBe('恢复任务');
    const restoreCall = calls.find((call) => call.args?.path === '/v1/tasks/restore');
    expect(restoreCall?.args?.body).toEqual({ title: '恢复任务', priority: 'high' });

    const digest = await client.getDailyDigest();
    expect(digest).toEqual({
      ok: true,
      generatedAt: '2026-12-23T02:00:00.000Z',
      counts: { overdue: 1, today: 2, upcoming: 3, later: 4, doneToday: 5 },
      markdown: '# 今日待办简报',
    });
    expect(calls.some((call) => call.args?.method === 'GET' && call.args?.path === '/v1/tasks/digest')).toBe(true);
  });

  it('passes null bodies as undefined-safe core_request args', async () => {
    const { invoke, calls } = makeInvoke(() => ({ ok: true }));
    const client = new TauriCoreClient(invoke);
    await client.health();
    expect(calls[0]).toEqual({ cmd: 'core_request', args: { method: 'GET', path: '/v1/health', body: null } });
  });

  it('converts invoke rejections into structured CoreApiError', async () => {
    const { invoke } = makeInvoke(() => {
      throw 'HTTP 409: {"error":"已有同步任务进行中"}';
    });
    const client = new TauriCoreClient(invoke);
    await expect(client.startSync({ mode: 'incremental' })).rejects.toMatchObject({
      name: 'CoreApiError',
      status: 409,
      code: 'CONFLICT',
      message: '已有同步任务进行中',
    });
  });

  it('exposes core_status on the Tauri client', async () => {
    const { invoke } = makeInvoke(() => ({
      socketPath: '/tmp/core.sock',
      socketReachable: false,
      sidecarState: 'missing',
      appVersion: '0.1.0',
    }));
    const client = new TauriCoreClient(invoke);
    const status = await client.coreStatus();
    expect(status.socketReachable).toBe(false);
    expect(status.sidecarState).toBe('missing');
    expect(status.appVersion).toBe('0.1.0');
  });

  it('detects the Tauri runtime via __TAURI_INTERNALS__', () => {
    expect(isTauriRuntime()).toBe(false);
    const target = window as unknown as Record<string, unknown>;
    target.__TAURI_INTERNALS__ = {};
    try {
      expect(isTauriRuntime()).toBe(true);
    } finally {
      delete target.__TAURI_INTERNALS__;
    }
  });

  it('gives a friendly error when live mode is forced in a plain browser', async () => {
    const client = new TauriCoreClient();
    await expect(client.health()).rejects.toMatchObject({ code: 'CORE_UNAVAILABLE' });
    await expect(client.health()).rejects.toThrow('Mock 离线预览模式');
    await expect(client.coreStatus()).rejects.toThrow('Tauri 桌面环境');
  });

  it('never logs secrets while failing', async () => {
    const spy = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const { invoke } = makeInvoke(() => {
      throw 'CORE_UNAVAILABLE: 无法连接核心服务';
    });
    const client = new TauriCoreClient(invoke);
    await expect(client.updateConfig({ api_key: 'sk-super-secret' })).rejects.toThrow('无法连接核心服务');
    expect(spy).not.toHaveBeenCalled();
  });
});
