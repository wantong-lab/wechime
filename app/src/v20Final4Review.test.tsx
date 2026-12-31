import { act } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { CoreConfig, UndoDismissOperationResult } from './api/types';
import { resetAppStore, resolveFeedbackAccount, useAppStore } from './stores/appStore';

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

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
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

async function dismissDirect(taskId: string, reason: string, requestId: string): Promise<string> {
  const task = useAppStore.getState().tasks.find((item) => item.id === taskId);
  if (!task) throw new Error(`missing task ${taskId}`);
  let feedbackId = '';
  await act(async () => {
    const outcome = await useAppStore.getState().dismissTaskWithFeedback(taskId, {
      reason,
      contextMode: 'fresh',
      expectedTaskRevision: task.taskRevision ?? '',
      requestId,
    });
    expect(outcome.ok).toBe(true);
    feedbackId = outcome.result?.operationState === 'committed' ? outcome.result.feedback.id : '';
  });
  return feedbackId;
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

describe('v2.0 final-4 review: config SSE normalization and ordering', () => {
  it('normalizes Core SSE integer quiet hours so SSE -> PUT -> GET succeeds', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const savedConfig: CoreConfig = {
      ...oldConfig,
      notificationsEnabled: !oldConfig.notificationsEnabled,
      quietHoursStart: '23:00',
      quietHoursEnd: '08:00',
    };
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    const getGate = deferred<CoreConfig>();
    const getSpy = vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({
        notifications_enabled: savedConfig.notificationsEnabled,
        quiet_hours_start: '23:00',
        quiet_hours_end: '08:00',
      });
      await Promise.resolve();
    });
    expect(useAppStore.getState().savingConfig).toBe(true);
    const coreRawPayload = {
      ok: true,
      llm_backend: savedConfig.backend,
      llm_model: savedConfig.model,
      llm_base_url: savedConfig.baseUrl,
      sync_enabled: savedConfig.enabled,
      sync_interval_minutes: savedConfig.intervalMinutes,
      quiet_hours_start: 23,
      quiet_hours_end: 8,
      watch_sessions: savedConfig.watchSessions,
      ignore_sessions: savedConfig.ignoreSessions,
      self_aliases: savedConfig.selfAliases,
      mention_only_sessions: savedConfig.mentionOnlySessions,
      extract_strictness: savedConfig.extractStrictness,
      noise_keywords: savedConfig.noiseKeywords,
      max_sessions: savedConfig.maxSessions,
      notifications_enabled: savedConfig.notificationsEnabled,
      vision_enabled: savedConfig.visionEnabled,
      vision_model: savedConfig.visionModel,
      vision_max_images_per_sync: savedConfig.visionMaxImagesPerSync,
      reminders_enabled: savedConfig.remindersEnabled,
      reminders_list_name: savedConfig.remindersListName,
      attachment_extract_enabled: savedConfig.attachmentExtractEnabled,
      self_role_profile: savedConfig.selfRoleProfile,
      api_key_set: savedConfig.apiKeySet,
      api_key_masked: savedConfig.apiKeyMasked,
      ...(savedConfig.wechatAccount ? { wechat_account: savedConfig.wechatAccount } : {}),
    };
    await act(async () => {
      useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: coreRawPayload });
      await Promise.resolve();
    });
    expect(getSpy).toHaveBeenCalled();
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve(savedConfig);
      saved = await pending;
      await Promise.resolve();
    });
    expect(saved).not.toBeNull();
    expect(saved?.quietHoursStart).toBe('23:00');
    expect(saved?.quietHoursEnd).toBe('08:00');
    expect(useAppStore.getState().config?.quietHoursStart).toBe('23:00');
    expect(useAppStore.getState().config?.quietHoursEnd).toBe('08:00');
    expect(useAppStore.getState().savingConfig).toBe(false);
    expect(useAppStore.getState().toasts.some((toast) => toast.text === '配置已保存')).toBe(true);

    await act(async () => {
      getGate.resolve(savedConfig);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.quietHoursStart).toBe('23:00');
    expect(useAppStore.getState().config?.notificationsEnabled).toBe(savedConfig.notificationsEnabled);
  });

  it('rejects partial account-only SSE merge rollback by an old PUT while keeping later GET valid', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const account = (oldConfig.wechatAccount ?? '').trim();
    const targetEnabled = !oldConfig.enabled;
    const newerTwo: CoreConfig = {
      ...oldConfig,
      enabled: targetEnabled,
      noiseKeywords: ['新词一', '新词二'],
    };
    const oldSaved: CoreConfig = {
      ...oldConfig,
      enabled: targetEnabled,
      noiseKeywords: ['旧词'],
    };
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: targetEnabled });
      await Promise.resolve();
    });
    const laterGetGate = deferred<CoreConfig>();
    let getCalls = 0;
    vi.spyOn(client, 'getConfig').mockImplementation(() => {
      getCalls += 1;
      if (getCalls === 1) return Promise.resolve(newerTwo);
      return laterGetGate.promise;
    });
    await act(async () => {
      await useAppStore.getState().refreshConfig();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['新词一', '新词二']);

    await act(async () => {
      useAppStore.getState().handleCoreEvent({ type: 'config.changed', payload: { wechat_account: account } });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['新词一', '新词二']);
    expect(getCalls).toBe(2);

    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve(oldSaved);
      saved = await pending;
      await Promise.resolve();
    });
    expect(saved).toBeNull();
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['新词一', '新词二']);
    expect(useAppStore.getState().savingConfig).toBe(false);
    expect(useAppStore.getState().toasts.some((toast) => toast.text === '配置已保存')).toBe(false);

    const afterGet: CoreConfig = {
      ...newerTwo,
      model: '后续GET已生效',
      noiseKeywords: ['新词一', '新词二'],
    };
    await act(async () => {
      laterGetGate.resolve(afterGet);
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.model).toBe('后续GET已生效');
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['新词一', '新词二']);
  });

  it('ignores a stale GET started before a proactive account switch PUT', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const oldGetGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => oldGetGate.promise);
    const oldRefresh = useAppStore.getState().refreshConfig();
    const putGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => putGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ wechat_account: 'wxid_account_b' });
      await Promise.resolve();
    });
    await act(async () => {
      oldGetGate.resolve({ ...oldConfig, noiseKeywords: ['旧GET关键词'] });
      await oldRefresh;
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.noiseKeywords).not.toEqual(['旧GET关键词']);
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      putGate.resolve({ ...oldConfig, wechatAccount: 'wxid_account_b' });
      saved = await pending;
      await Promise.resolve();
    });
    expect(saved?.wechatAccount).toBe('wxid_account_b');
    expect(useAppStore.getState().config?.wechatAccount).toBe('wxid_account_b');
    expect(useAppStore.getState().feedbackAccountKey).toBe('wxid_account_b');
    expect(useAppStore.getState().savingConfig).toBe(false);
    expect(useAppStore.getState().toasts.some((toast) => toast.text === '配置已保存')).toBe(true);
  });

  it('ignores a stale GET started before a proactive account clear PUT', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const oldGetGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => oldGetGate.promise);
    const oldRefresh = useAppStore.getState().refreshConfig();
    const putGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => putGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ wechat_account: '' });
      await Promise.resolve();
    });
    await act(async () => {
      oldGetGate.resolve(oldConfig);
      await oldRefresh;
      await Promise.resolve();
    });
    const clearedConfig: CoreConfig = { ...oldConfig };
    delete clearedConfig.wechatAccount;
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      putGate.resolve(clearedConfig);
      saved = await pending;
      await Promise.resolve();
    });
    expect(saved).not.toBeNull();
    expect(resolveFeedbackAccount(useAppStore.getState())).toBe('');
    expect(useAppStore.getState().config?.wechatAccount ?? '').toBe('');
    expect(useAppStore.getState().feedbackAccountCleared).toBe(true);
    expect(useAppStore.getState().savingConfig).toBe(false);
  });
});

describe('v2.0 final-4 review: undo response task id mismatch', () => {
  it('rejects mismatched response taskId/task.id before supplement list fetch', async () => {
    const client = await bootstrapStore();
    const taskSnapshot = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const other = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    await dismissDirect(taskSnapshot.id, '响应异目标直接拒绝', 'req-final4-undo-mismatch');
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    const entry = useAppStore.getState().undoEntry;
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    const listSpy = vi.spyOn(client, 'listTasks');
    const undoSpy = vi.spyOn(client, 'undoDismissOperation');
    const mismatchByTaskId: UndoDismissOperationResult = {
      ok: true,
      operationState: 'undone',
      alreadyUndone: true,
      restored: false,
      feedbackRemoved: false,
      operationId: entry.operationId,
      taskId: other.id,
      feedbackId: entry.feedbackId,
      serverNow: 1300,
    };
    const mismatchByTaskObject: UndoDismissOperationResult = {
      ok: true,
      operationState: 'undone',
      alreadyUndone: false,
      restored: true,
      feedbackRemoved: true,
      operationId: entry.operationId,
      taskId: entry.taskId,
      feedbackId: entry.feedbackId,
      task: { ...taskSnapshot, id: other.id, sourceAccount: taskSnapshot.sourceAccount ?? '' },
      serverNow: 1300,
    };
    undoSpy.mockResolvedValueOnce(mismatchByTaskId).mockResolvedValueOnce(mismatchByTaskObject);
    for (const label of ['taskId', 'task.id']) {
      const beforeTasks = useAppStore.getState().tasks;
      const beforeDone = useAppStore.getState().doneTotal;
      const beforeSuccessToasts = useAppStore
        .getState()
        .toasts.filter((toast) => toast.text === '已撤销上一步操作').length;
      let ok = true;
      await act(async () => {
        ok = await useAppStore.getState().undoLast();
      });
      expect(ok, label).toBe(false);
      expect(useAppStore.getState().tasks, label).toEqual(beforeTasks);
      expect(useAppStore.getState().doneTotal, label).toBe(beforeDone);
      expect(
        useAppStore.getState().toasts.filter((toast) => toast.text === '已撤销上一步操作').length,
        label,
      ).toBe(beforeSuccessToasts);
      expect(useAppStore.getState().undoing, label).toBe(false);
    }
    expect(listSpy).not.toHaveBeenCalled();
  });
});
