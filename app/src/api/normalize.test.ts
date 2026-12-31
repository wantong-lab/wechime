import { describe, expect, it } from 'vitest';
import {
  normalizeAddKeyResult,
  normalizeAlertTasks,
  normalizeConfig,
  normalizeDecryptResult,
  normalizeHealth,
  normalizeHostStatus,
  normalizeImportLegacyResult,
  normalizeLlmTest,
  normalizeSyncRuns,
  normalizeSyncStart,
  normalizeTask,
  normalizeTaskContext,
  normalizeTaskList,
  normalizeWechatSessions,
  normalizeWechatStatus,
} from './normalize';

describe('normalizeTask', () => {
  it('maps the frozen snake_case wire schema', () => {
    const task = normalizeTask({
      id: 'tsk_1',
      title: '提交周报',
      detail: '周五前发群',
      status: 'todo',
      priority: 'high',
      platform: 'wechat',
      chat_id: '123@chatroom',
      chat_name: '项目交付群',
      sender_name: '陈经理',
      deadline: '2026-12-25T10:00:00Z',
      deadline_raw: '周五 18:00',
      lead_days: 3,
      lead_deadline: '2026-12-22T10:00:00Z',
      urgency: 'advance_pin',
      created_at: '2026-12-20T02:00:00Z',
      updated_at: '2026-12-21T02:00:00Z',
      completed_at: null,
    });
    expect(task).toEqual({
      id: 'tsk_1',
      title: '提交周报',
      detail: '周五前发群',
      status: 'todo',
      priority: 'high',
      platform: 'wechat',
      chatId: '123@chatroom',
      chatName: '项目交付群',
      rawChatName: '项目交付群',
      senderName: '陈经理',
      deadline: '2026-12-25T10:00:00.000Z',
      deadlineRaw: '周五 18:00',
      leadDays: 3,
      leadDeadline: '2026-12-22T10:00:00.000Z',
      urgency: 'advance_pin',
      sourceMsgSeq: null,
      sourceTime: null,
      sourceAccount: null,
      deadlineDate: null,
      originSourceSeq: 0,
      originSourceTime: 0,
      taskRevision: '',
      createdAt: '2026-12-20T02:00:00.000Z',
      updatedAt: '2026-12-21T02:00:00.000Z',
      completedAt: null,
    });
  });

  it('preserves optional WeChat source_msg_seq / source_time anchors', () => {
    const numeric = normalizeTask({
      id: 'tsk_anchor_1',
      title: '微信锚点待办',
      platform: 'wechat',
      source_msg_seq: 428,
      source_time: 1798020000,
      created_at: 1798010000,
    });
    expect(numeric.sourceMsgSeq).toBe(428);
    expect(numeric.sourceTime).toBe(1798020000);

    const stringTime = normalizeTask({
      id: 'tsk_anchor_2',
      title: '字符串时间锚点',
      sourceMsgSeq: '429',
      sourceTime: '2026-12-23T18:00:00+08:00',
    });
    expect(stringTime.sourceMsgSeq).toBe(429);
    expect(stringTime.sourceTime).toBe('2026-12-23T18:00:00+08:00');

    const legacySeq = normalizeTask({ id: 'tsk_anchor_3', title: '旧 seq', source_seq: 55, source_time: 1798020000 });
    expect(legacySeq.sourceMsgSeq).toBe(55);
    expect(legacySeq.sourceTime).toBe(1798020000);
  });

  it('accepts camelCase, synonym keys and legacy source-as-chat shapes', () => {
    const camel = normalizeTask({
      taskId: 'tsk_2',
      summary: 'Review PR',
      description: '看看 KV 优化',
      status: 'completed',
      priority: 'urgent',
      source: '项目交付群',
      groupName: '项目交付群',
      dueAt: '2026-12-24T08:30:00+08:00',
      leadDays: '7',
      urgencyBucket: 'overdue',
      createdAt: '2026-12-22T00:00:00Z',
    });
    expect(camel.id).toBe('tsk_2');
    expect(camel.title).toBe('Review PR');
    expect(camel.detail).toBe('看看 KV 优化');
    expect(camel.status).toBe('done');
    expect(camel.priority).toBe('high');
    expect(camel.platform).toBe('wechat');
    expect(camel.chatName).toBe('项目交付群');
    expect(camel.deadline).toBe('2026-12-24T00:30:00.000Z');
    expect(camel.leadDays).toBe(7);
    expect(camel.urgency).toBe('expired');
  });

  it('treats legacy source-only chat names as WeChat sources', () => {
    const task = normalizeTask({ id: 'tsk_3', title: '旧格式', source: '实验室周会群', priority: 'medium' });
    expect(task.platform).toBe('wechat');
    expect(task.chatName).toBe('实验室周会群');
    expect(task.rawChatName).toBe('实验室周会群');
    expect(task.priority).toBe('normal');
  });

  it('keeps the persisted raw chat name separate from a synthesized display name', () => {
    const task = normalizeTask({
      id: 'tsk_display',
      title: '群聊待办',
      platform: 'wechat',
      chat_id: '123@chatroom',
      source_talker_name: '123@chatroom',
      source_talker_display_name: '项目交付群',
    });
    expect(task.chatName).toBe('项目交付群');
    expect(task.rawChatName).toBe('123@chatroom');

    const camel = normalizeTask({
      id: 'tsk_display_camel',
      title: '群聊待办',
      platform: 'wechat',
      chatId: '456@chatroom',
      source_talker_name: '456@chatroom',
      sourceTalkerDisplayName: '行政通知群',
    });
    expect(camel.chatName).toBe('行政通知群');
    expect(camel.rawChatName).toBe('456@chatroom');

    // Without a display name the raw name is used for both fields.
    const rawOnly = normalizeTask({ id: 'tsk_raw', title: '原始群名', platform: 'wechat', chat_name: '实验室周会群' });
    expect(rawOnly.chatName).toBe('实验室周会群');
    expect(rawOnly.rawChatName).toBe('实验室周会群');
  });

  it('treats manual keyword sources as manual and defaults missing platform to manual', () => {
    expect(normalizeTask({ id: 'a', title: 'A', source: 'manual' }).platform).toBe('manual');
    expect(normalizeTask({ id: 'b', title: 'B' }).platform).toBe('manual');
  });

  it('converts epoch seconds/millis, drops Go zero times and tolerates bad urgency', () => {
    const task = normalizeTask({
      id: 'tsk_4',
      title: '  ',
      deadline: 1798012800,
      created_at: 1798012800000,
      completed_at: '0001-01-01T00:00:00Z',
      urgency: 'weird',
      status: 'pending',
    });
    expect(task.title).toBe('（未命名待办）');
    expect(task.deadline).toBe(new Date(1798012800 * 1000).toISOString());
    expect(task.createdAt).toBe(new Date(1798012800000).toISOString());
    expect(task.completedAt).toBeNull();
    expect(task.urgency).toBeNull();
    expect(task.status).toBe('todo');
  });

  it('ignores garbage input safely', () => {
    const task = normalizeTask(null);
    expect(task.id).toBe('');
    expect(task.title).toBe('（未命名待办）');
    expect(task.status).toBe('todo');
    expect(task.priority).toBe('normal');
  });
});

describe('normalizeTaskList', () => {
  it('wraps tasks + stats and drops tasks without ids', () => {
    const result = normalizeTaskList({
      tasks: [
        { id: 'a', title: 'A' },
        { title: 'missing id' },
        { id: 'b', title: 'B', status: 'done' },
      ],
      stats: { todo: 1, high: 0, done: 1, total: 2 },
    });
    expect(result.tasks.map((t) => t.id)).toEqual(['a', 'b']);
    expect(result.stats).toEqual({ todo: 1, high: 0, done: 1, total: 2 });
  });

  it('accepts a bare array and derives stats from tasks when omitted', () => {
    const result = normalizeTaskList([{ id: 'a', title: 'A' }, { id: 'b', title: 'B', status: 'done' }]);
    expect(result.tasks).toHaveLength(2);
    expect(result.stats).toEqual({ todo: 1, high: 0, done: 1, total: 2 });
  });
});

describe('normalizeConfig', () => {
  it('normalizes times, defaults and watch sessions', () => {
    const config = normalizeConfig({
      enabled: 0,
      backend: 'deepseek',
      model: 'deepseek-chat',
      base_url: 'https://api.deepseek.com',
      interval_minutes: '10',
      quiet_hours_start: 23,
      quiet_hours_end: '7:5',
      max_sessions: 12,
      watch_sessions: '项目交付群, 实验室周会群\n研究生通知群',
      ignore_sessions: ' 家庭群 , , 行政通知群 ',
      notifications_enabled: false,
      api_key_set: true,
      api_key_masked: 'sk-****9f2a',
      api_key: 'sk-secret-should-be-ignored',
    });
    expect(config).toEqual({
      enabled: false,
      backend: 'deepseek',
      model: 'deepseek-chat',
      baseUrl: 'https://api.deepseek.com',
      intervalMinutes: 10,
      quietHoursStart: '23:00',
      quietHoursEnd: '07:05',
      maxSessions: 12,
      watchSessions: ['项目交付群', '实验室周会群', '研究生通知群'],
      ignoreSessions: ['家庭群', '行政通知群'],
      selfAliases: [],
      mentionOnlySessions: [],
      notificationsEnabled: false,
      extractStrictness: 'balanced',
      noiseKeywords: [],
      apiKeySet: true,
      apiKeyMasked: 'sk-****9f2a',
      visionEnabled: false,
      visionModel: '',
      visionMaxImagesPerSync: 6,
      remindersEnabled: false,
      remindersListName: '微信待办',
      attachmentExtractEnabled: true,
      selfRoleProfile: '',
    });
    expect('apiKey' in config).toBe(false);
  });

  it('fills safe defaults for missing fields', () => {
    const config = normalizeConfig({});
    expect(config.backend).toBe('ollama');
    expect(config.enabled).toBe(true);
    expect(config.quietHoursStart).toBe('23:00');
    expect(config.quietHoursEnd).toBe('08:00');
    expect(config.intervalMinutes).toBe(15);
    expect(config.watchSessions).toEqual([]);
    expect(config.ignoreSessions).toEqual([]);
    expect(config.notificationsEnabled).toBe(true);
    expect(config.apiKeySet).toBe(false);
  });

  it('accepts camelCase ignore sessions and notifications toggle', () => {
    const config = normalizeConfig({
      ignoreSessions: ['家庭群', ' 家庭群 ', ''],
      notificationsEnabled: false,
      watchSessions: ['项目交付群'],
    });
    expect(config.ignoreSessions).toEqual(['家庭群']);
    expect(config.notificationsEnabled).toBe(false);
    expect(config.watchSessions).toEqual(['项目交付群']);
  });

  it('normalizes v1.2 extraction strictness and noise keywords with safe defaults', () => {
    expect(normalizeConfig({ extract_strictness: 'strict', noise_keywords: '打卡, 接龙，打卡' })).toMatchObject({
      extractStrictness: 'strict',
      noiseKeywords: ['打卡', '接龙'],
    });
    expect(normalizeConfig({ extractStrictness: 'relaxed', noiseKeywords: ['  接龙 ', '', '接龙'] })).toMatchObject({
      extractStrictness: 'relaxed',
      noiseKeywords: ['接龙'],
    });
    const defaults = normalizeConfig({});
    expect(defaults.extractStrictness).toBe('balanced');
    expect(defaults.noiseKeywords).toEqual([]);
    expect(normalizeConfig({ extract_strictness: 'unknown' }).extractStrictness).toBe('balanced');
  });
});

describe('normalizeTaskContext', () => {
  it('maps the frozen snake_case context wire schema', () => {
    const ctx = normalizeTaskContext({
      ok: true,
      available: true,
      reason: '',
      task_id: 'tsk_1',
      talker: '123456@chatroom',
      talker_name: '架构评审群',
      messages: [
        {
          seq: 1000,
          time: 1798020000,
          time_iso: '2026-12-23T18:00:00+08:00',
          sender: 'wxid_abc',
          sender_name: '王工',
          is_self: false,
          content: '明天 18:00 前把接口联调文档发群里',
          is_anchor: true,
        },
        {
          seq: 1001,
          time: '1798020065',
          sender: 'self',
          sender_name: '我',
          is_self: true,
          content: '收到，我记到待办里了。',
          is_anchor: false,
        },
      ],
    });
    expect(ctx.available).toBe(true);
    expect(ctx.taskId).toBe('tsk_1');
    expect(ctx.talker).toBe('123456@chatroom');
    expect(ctx.talkerName).toBe('架构评审群');
    expect(ctx.messages).toHaveLength(2);
    expect(ctx.messages[0]).toEqual({
      seq: 1000,
      time: 1798020000,
      timeIso: '2026-12-23T10:00:00.000Z',
      sender: 'wxid_abc',
      senderName: '王工',
      isSelf: false,
      content: '明天 18:00 前把接口联调文档发群里',
      isAnchor: true,
    });
    expect(ctx.messages[1]).toMatchObject({ seq: 1001, senderName: '我', isSelf: true, isAnchor: false, time: 1798020065 });
    expect(ctx.messages[1]?.timeIso).toBe(new Date(1798020065 * 1000).toISOString());
  });

  it('handles unavailable/empty/garbage responses safely', () => {
    const unavailable = normalizeTaskContext({
      available: false,
      reason: '微信数据库尚未解密',
      task_id: 'tsk_2',
      messages: [],
    });
    expect(unavailable).toMatchObject({ available: false, reason: '微信数据库尚未解密', taskId: 'tsk_2', messages: [] });

    const empty = normalizeTaskContext({});
    expect(empty.available).toBe(true);
    expect(empty.messages).toEqual([]);
    expect(normalizeTaskContext(null).messages).toEqual([]);
  });
});

describe('normalizeWechatSessions', () => {
  it('maps the frozen sessions wire schema and derives group flags/timestamps', () => {
    const result = normalizeWechatSessions({
      ok: true,
      available: true,
      sessions: [
        {
          talker: '123456@chatroom',
          name: '架构评审群',
          is_group: true,
          unread: 3,
          last_time: 1798027000,
          last_time_iso: '2026-12-23T19:56:40+08:00',
        },
        {
          talker: 'wxid_friend',
          name: '张师兄',
          is_group: false,
          unread: -2,
          last_time: 1798020000,
        },
        { talker: '234@chatroom', unread: '1' },
        { name: 'missing talker' },
      ],
    });
    expect(result.available).toBe(true);
    expect(result.sessions).toHaveLength(3);
    expect(result.sessions[0]).toEqual({
      talker: '123456@chatroom',
      name: '架构评审群',
      isGroup: true,
      unread: 3,
      lastTime: 1798027000,
      lastTimeIso: '2026-12-23T11:56:40.000Z',
    });
    expect(result.sessions[1]).toMatchObject({
      talker: 'wxid_friend',
      name: '张师兄',
      isGroup: false,
      unread: 0,
      lastTimeIso: new Date(1798020000 * 1000).toISOString(),
    });
    expect(result.sessions[2]).toMatchObject({ talker: '234@chatroom', isGroup: true, unread: 1 });
  });

  it('defaults available to true and tolerates bare arrays / garbage', () => {
    expect(normalizeWechatSessions([{ talker: 'a@chatroom' }])).toMatchObject({
      available: true,
      sessions: [{ talker: 'a@chatroom', isGroup: true }],
    });
    expect(normalizeWechatSessions({ available: false, sessions: [] })).toEqual({ available: false, sessions: [] });
    expect(normalizeWechatSessions(null)).toEqual({ available: true, sessions: [] });
  });

  it('marks synthesized session names only when the wire flag is true', () => {
    const result = normalizeWechatSessions({
      sessions: [
        { talker: '123@chatroom', name: '综合通知群', is_group: true, name_synthesized: true },
        { talker: '456@chatroom', name: '项目交付群', is_group: true, nameSynthesized: true },
        { talker: '789@chatroom', name: '实验室周会群', is_group: true, name_synthesized: false },
        { talker: '000@chatroom', name: '行政通知群', is_group: true },
      ],
    });
    expect(result.sessions[0]).toMatchObject({ talker: '123@chatroom', name: '综合通知群', nameSynthesized: true });
    expect(result.sessions[1]).toMatchObject({ talker: '456@chatroom', name: '项目交付群', nameSynthesized: true });
    expect(result.sessions[2].nameSynthesized).toBeUndefined();
    expect(result.sessions[3].nameSynthesized).toBeUndefined();
    expect('nameSynthesized' in result.sessions[2]).toBe(false);
    expect('nameSynthesized' in result.sessions[3]).toBe(false);
  });
});

describe('normalizeAlertTasks', () => {
  it('maps alert_tasks payloads and drops malformed entries', () => {
    const alerts = normalizeAlertTasks([
      {
        id: 'tsk_1',
        title: '提交开题报告终稿',
        priority: 'high',
        deadline: '明天 18:00',
        advance_bucket: 'advance',
        advance_badge: '提前 7 天',
        source_talker_name: '研究生通知群',
      },
      { task_id: 'tsk_2', summary: '客户验收', priority: 'urgent', deadline_raw: '周五 10:00' },
      { id: '', title: '无 id' },
      { id: 'tsk_3', title: '   ' },
      null,
    ]);
    expect(alerts).toEqual([
      {
        id: 'tsk_1',
        title: '提交开题报告终稿',
        priority: 'high',
        deadline: '明天 18:00',
        advanceBucket: 'advance',
        advanceBadge: '提前 7 天',
        sourceTalkerName: '研究生通知群',
      },
      {
        id: 'tsk_2',
        title: '客户验收',
        priority: 'high',
        deadline: '周五 10:00',
        advanceBucket: '',
        advanceBadge: '',
        sourceTalkerName: '',
      },
    ]);
    expect(normalizeAlertTasks(undefined)).toEqual([]);
    expect(normalizeAlertTasks({ not: 'an array' })).toEqual([]);
  });
});

describe('other normalizers', () => {
  it('normalizes health and host status', () => {
    expect(
      normalizeHealth({
        ok: true,
        version: '0.1.0',
        wechat_ready: true,
        account_wxid: 'wxid_a',
        decrypted_dbs: 4,
        keys_count: 6,
        last_sync: '2026-12-23T02:00:00Z',
      }),
    ).toMatchObject({ ok: true, wechatReady: true, decryptedDbs: 4, keysCount: 6, lastSync: '2026-12-23T02:00:00.000Z' });

    expect(
      normalizeHostStatus({
        socket_path: '/tmp/core.sock',
        socket_reachable: true,
        sidecar_state: 'running',
        app_version: '0.1.0',
        core_version: '0.1.0',
      }),
    ).toMatchObject({ socketPath: '/tmp/core.sock', socketReachable: true, sidecarState: 'running', appVersion: '0.1.0' });

    expect(
      normalizeHostStatus({
        socketPath: '/tmp/core.sock',
        socketReachable: false,
        sidecarState: 'missing',
        appVersion: '0.1.0',
        coreVersion: null,
        home: '/tmp/home',
      }),
    ).toMatchObject({ socketReachable: false, sidecarState: 'missing', home: '/tmp/home' });
  });

  it('normalizes MCP host status fields and enforces the availability invariant', () => {
    const binary = '/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp';
    expect(
      normalizeHostStatus({
        mcp_binary_path: binary,
        mcp_binary_available: true,
        mcp_socket_arg: '/tmp/home/core.sock',
      }),
    ).toMatchObject({
      mcpBinaryPath: binary,
      mcpBinaryAvailable: true,
      mcpSocketArg: '/tmp/home/core.sock',
    });

    expect(
      normalizeHostStatus({
        mcpBinaryPath: binary,
        mcpBinaryAvailable: true,
        mcpSocketArg: null,
      }),
    ).toMatchObject({ mcpBinaryPath: binary, mcpBinaryAvailable: true, mcpSocketArg: null });

    // Defaults when the wire payload omits the fields.
    expect(normalizeHostStatus({})).toMatchObject({
      mcpBinaryPath: null,
      mcpBinaryAvailable: false,
      mcpSocketArg: null,
    });

    // Availability requires a non-empty safe path even when the wire flag is true.
    for (const badPath of ['', '   ', '/tmp/a\u0000b', '/tmp/a\nb', '/tmp/a\u2028b', '/tmp/a\u2029b']) {
      expect(
        normalizeHostStatus({ mcp_binary_path: badPath, mcp_binary_available: true }),
        JSON.stringify(badPath),
      ).toMatchObject({ mcpBinaryPath: null, mcpBinaryAvailable: false });
    }
    expect(normalizeHostStatus({ mcp_binary_available: true })).toMatchObject({
      mcpBinaryPath: null,
      mcpBinaryAvailable: false,
    });

    // A valid path with an explicit false wire flag stays unavailable.
    expect(
      normalizeHostStatus({ mcp_binary_path: binary, mcp_binary_available: false }),
    ).toMatchObject({ mcpBinaryPath: binary, mcpBinaryAvailable: false });
    expect(
      normalizeHostStatus({ mcpBinaryPath: binary, mcpBinaryAvailable: 'false' }),
    ).toMatchObject({ mcpBinaryPath: binary, mcpBinaryAvailable: false });
    // A valid path without a wire flag inherits availability from the path.
    expect(normalizeHostStatus({ mcp_binary_path: binary })).toMatchObject({
      mcpBinaryPath: binary,
      mcpBinaryAvailable: true,
    });

    // Socket args reject empty/control values.
    expect(normalizeHostStatus({ mcp_socket_arg: '   ' }).mcpSocketArg).toBeNull();
    expect(normalizeHostStatus({ mcp_socket_arg: '/tmp/a\nb' }).mcpSocketArg).toBeNull();
    expect(normalizeHostStatus({ mcp_socket_arg: '/tmp/home/core.sock' }).mcpSocketArg).toBe('/tmp/home/core.sock');
  });

  it('normalizes wechat status without leaking raw keys', () => {
    const status = normalizeWechatStatus({
      wechat_ready: true,
      installed: true,
      account_wxid: 'wxid_dm****mock',
      keys_count: 2,
      decrypted_dbs: 4,
      keys: [
        { db: 'contact/contact.db', preview: '9f3a****71c2', key_hex: 'raw-secret' },
        { name: 'session/session.db', masked: '4b7e****0d18' },
        { preview: 'missing-db' },
      ],
    });
    expect(status.wechatReady).toBe(true);
    expect(status.keysCount).toBe(2);
    expect(status.decryptedDbs).toBe(4);
    expect(status.keys).toEqual([
      { db: 'contact/contact.db', preview: '9f3a****71c2' },
      { db: 'session/session.db', preview: '4b7e****0d18' },
    ]);

    // Object-map key previews (db path -> masked preview) are also accepted.
    const mapped = normalizeWechatStatus({
      ready: true,
      account: 'wxid_map****ing',
      key_previews: {
        'contact/contact.db': 'ab12****cd34',
        'session/session.db': { masked: 'ef56****7890' },
      },
    });
    expect(mapped.wechatReady).toBe(true);
    expect(mapped.accountWxid).toBe('wxid_map****ing');
    expect(mapped.keysCount).toBe(2);
    expect(mapped.keys).toEqual([
      { db: 'contact/contact.db', preview: 'ab12****cd34' },
      { db: 'session/session.db', preview: 'ef56****7890' },
    ]);
  });

  it('normalizes sync runs, start, llm test and mutating results', () => {
    const runs = normalizeSyncRuns({
      runs: [
        {
          run_id: 'run_1',
          mode: 'rescan',
          status: 'completed',
          started_at: '2026-12-23T01:00:00Z',
          finished_at: '2026-12-23T01:01:00Z',
          lookback_hours: 3,
          sessions_scanned: 6,
          messages_scanned: 92,
          tasks_created: 2,
          tasks_updated: 1,
          error: '',
        },
      ],
    });
    expect(runs[0]).toMatchObject({
      id: 'run_1',
      mode: 'rescan',
      status: 'completed',
      lookbackHours: 3,
      sessionsScanned: 6,
      messagesScanned: 92,
      tasksCreated: 2,
      tasksUpdated: 1,
      error: null,
    });
    expect(normalizeSyncRuns([{ id: 'x', status: 'failed', error: 'boom' }])[0]).toMatchObject({ id: 'x', error: 'boom' });
    expect(normalizeSyncStart({ run_id: 'run_9', mode: 'incremental', status: 'running' })).toEqual({
      runId: 'run_9',
      mode: 'incremental',
      status: 'running',
    });
    expect(normalizeLlmTest({ ok: true, latency_ms: 142, model: 'qwen2.5:14b', message: 'pong' })).toEqual({
      ok: true,
      latencyMs: 142,
      model: 'qwen2.5:14b',
      message: 'pong',
      error: null,
    });
    expect(normalizeDecryptResult({ decrypted: 3, failed: 0, skipped: 1 })).toMatchObject({ decrypted: 3, skipped: 1 });
    expect(normalizeImportLegacyResult({ imported: 3, verified: 3, skipped: 0 })).toMatchObject({ imported: 3, verified: 3 });
    expect(normalizeAddKeyResult({ ok: true, verified: true, message: 'saved' })).toEqual({
      ok: true,
      verified: true,
      message: 'saved',
    });
  });

  it('aligns with real Go core-daemon wire payloads (tasks, config, wechat status, decrypt)', () => {
    const list = normalizeTaskList({
      ok: true,
      count: 2,
      total: 2,
      tasks: [
        {
          id: '01MANUAL',
          title: '手动联调任务',
          detail: '核对字段',
          status: 'todo',
          priority: 'high',
          platform: 'macos',
          source_type: 'manual',
          deadline: '明天 18:00',
          deadline_at: 1798106400,
          lead_days: 3,
          is_expired: false,
          is_in_advance_window: true,
          advance_bucket: 'advance',
          created_at: 1798027211,
          updated_at: 1798027211,
        },
        {
          id: '01WECHAT',
          title: '群聊评审',
          status: 'done',
          priority: 'normal',
          platform: 'macos',
          source_type: 'wechat',
          source_talker: '123@chatroom',
          source_talker_name: '架构评审群',
          deadline: '',
          created_at: 1798027211,
          updated_at: 1798027211,
        },
      ],
    });
    expect(list.stats).toEqual({ todo: 1, high: 1, done: 1, total: 2 });
    expect(list.tasks[0]).toMatchObject({
      platform: 'manual',
      deadlineRaw: '明天 18:00',
      urgency: 'advance_pin',
    });
    expect(list.tasks[0].deadline).toBe(new Date(1798106400 * 1000).toISOString());
    expect(list.tasks[1]).toMatchObject({
      platform: 'wechat',
      chatId: '123@chatroom',
      chatName: '架构评审群',
    });

    const cfg = normalizeConfig({
      ok: true,
      llm_backend: 'deepseek',
      llm_model: 'deepseek-chat',
      llm_base_url: 'https://api.deepseek.com/v1',
      sync_enabled: false,
      sync_interval_minutes: 30,
      quiet_hours_start: 23,
      quiet_hours_end: 6,
      max_sessions: 25,
      watch_sessions: ['群A'],
      ignore_sessions: ['家庭群'],
      notifications_enabled: true,
      extract_strictness: 'strict',
      noise_keywords: ['打卡', '接龙'],
      api_key_set: true,
      api_key_masked: 'sk-****9999',
    });
    expect(cfg).toEqual({
      enabled: false,
      backend: 'deepseek',
      model: 'deepseek-chat',
      baseUrl: 'https://api.deepseek.com/v1',
      intervalMinutes: 30,
      quietHoursStart: '23:00',
      quietHoursEnd: '06:00',
      maxSessions: 25,
      watchSessions: ['群A'],
      ignoreSessions: ['家庭群'],
      selfAliases: [],
      mentionOnlySessions: [],
      notificationsEnabled: true,
      extractStrictness: 'strict',
      noiseKeywords: ['打卡', '接龙'],
      apiKeySet: true,
      apiKeyMasked: 'sk-****9999',
      visionEnabled: false,
      visionModel: '',
      visionMaxImagesPerSync: 6,
      remindersEnabled: false,
      remindersListName: '微信待办',
      attachmentExtractEnabled: true,
      selfRoleProfile: '',
    });

    const ws = normalizeWechatStatus({
      ok: true,
      available: true,
      account: 'wxid_demo',
      accounts: [
        {
          wxid: 'wxid_demo',
          core_db_count: 6,
          has_keys: true,
          key_count: 6,
          decrypted_dbs: ['contact/contact.db', 'session/session.db', 'message/message_4.db'],
          decrypted_ready: true,
        },
      ],
      keys_imported: true,
      decrypted_ready: true,
    });
    expect(ws).toMatchObject({
      wechatReady: true,
      installed: true,
      accountWxid: 'wxid_demo',
      keysCount: 6,
      decryptedDbs: 3,
    });

    const dec = normalizeDecryptResult({
      ok: true,
      decrypted: ['contact/contact.db', 'message/message_4.db'],
      skipped: ['message/message_1.db'],
      failed: [],
      message: 'ok',
    });
    expect(dec).toEqual({ decrypted: 2, skipped: 1, failed: 0, message: 'ok' });
  });
});
