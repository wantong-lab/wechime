import { act } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { CoreApiError } from './api/client';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { CoreConfig } from './api/types';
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

describe('v2.0 final-3 review: idempotent undo verifies the original target task', () => {
  it('ignores a response-supplied different taskId and rejects when entry.taskId is absent', async () => {
    const client = await bootstrapStore();
    const taskSnapshot = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const other = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    await dismissDirect(taskSnapshot.id, '响应异目标校验', 'req-final3-undo-other-target');
    const entry = useAppStore.getState().undoEntry;
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    vi.spyOn(client, 'undoDismissOperation').mockResolvedValueOnce({
      ok: true,
      operationState: 'undone',
      alreadyUndone: true,
      restored: false,
      feedbackRemoved: false,
      operationId: entry.operationId,
      taskId: other.id,
      feedbackId: entry.feedbackId,
      serverNow: 1300,
    });
    vi.spyOn(client, 'listTasks').mockResolvedValueOnce({
      tasks: [{ ...other, sourceAccount: taskSnapshot.sourceAccount ?? '' }],
      stats: {} as never,
      doneTotal: 7,
    });
    const beforeTasks = useAppStore.getState().tasks;
    const beforeDone = useAppStore.getState().doneTotal;
    const beforeSuccessToasts = useAppStore
      .getState()
      .toasts.filter((toast) => toast.text === '已撤销上一步操作').length;
    let ok = true;
    await act(async () => {
      ok = await useAppStore.getState().undoLast();
    });
    expect(ok).toBe(false);
    expect(useAppStore.getState().tasks).toEqual(beforeTasks);
    expect(useAppStore.getState().doneTotal).toBe(beforeDone);
    expect(
      useAppStore.getState().toasts.filter((toast) => toast.text === '已撤销上一步操作').length,
    ).toBe(beforeSuccessToasts);
    expect(useAppStore.getState().undoing).toBe(false);
  });

  it('rejects missing target, timeout and empty-owner evidence without writing tasks/doneTotal or toasting success', async () => {
    const client = await bootstrapStore();
    const taskSnapshot = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_003')!;
    await dismissDirect(taskSnapshot.id, '补查证据校验', 'req-final3-undo-evidence');
    const entry = useAppStore.getState().undoEntry;
    if (entry?.kind !== 'dismiss') throw new Error('expected dismiss undo');
    vi.spyOn(client, 'undoDismissOperation').mockResolvedValue({
      ok: true,
      operationState: 'undone',
      alreadyUndone: true,
      restored: false,
      feedbackRemoved: false,
      operationId: entry.operationId,
      taskId: entry.taskId,
      feedbackId: entry.feedbackId,
      serverNow: 1300,
    });
    const listSpy = vi.spyOn(client, 'listTasks');
    const cases: Array<{ name: string; mock: () => void }> = [
      {
        name: 'missing target',
        mock: () =>
          listSpy.mockResolvedValueOnce({
            tasks: [],
            stats: {} as never,
            doneTotal: 6,
          }),
      },
      {
        name: 'timeout',
        mock: () =>
          listSpy.mockRejectedValueOnce(new CoreApiError('核心服务响应超时', null, 'CORE_TIMEOUT')),
      },
      {
        name: 'empty owner',
        mock: () =>
          listSpy.mockResolvedValueOnce({
            tasks: [{ ...taskSnapshot, sourceAccount: '' }],
            stats: {} as never,
            doneTotal: 6,
          }),
      },
    ];
    for (const item of cases) {
      item.mock();
      const beforeTasks = useAppStore.getState().tasks;
      const beforeDone = useAppStore.getState().doneTotal;
      const beforeSuccessToasts = useAppStore
        .getState()
        .toasts.filter((toast) => toast.text === '已撤销上一步操作').length;
      let ok = true;
      await act(async () => {
        ok = await useAppStore.getState().undoLast();
      });
      expect(ok, item.name).toBe(false);
      expect(useAppStore.getState().tasks, item.name).toEqual(beforeTasks);
      expect(useAppStore.getState().doneTotal, item.name).toBe(beforeDone);
      expect(
        useAppStore.getState().toasts.filter((toast) => toast.text === '已撤销上一步操作').length,
        item.name,
      ).toBe(beforeSuccessToasts);
      expect(useAppStore.getState().undoing, item.name).toBe(false);
    }
  });
});

describe('v2.0 final-3 review: proactive account PUT before SSE and late same-account config response', () => {
  it('applies a proactive account switch PUT response that arrives before config.changed SSE', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const genBefore = useAppStore.getState().feedbackAccountGen;
    vi.spyOn(client, 'updateConfig').mockResolvedValueOnce({
      ...oldConfig,
      wechatAccount: 'wxid_account_b',
    });
    let saved: CoreConfig | null = null;
    await act(async () => {
      saved = await useAppStore.getState().saveConfig({ wechat_account: 'wxid_account_b' });
    });
    expect((saved as CoreConfig | null)?.wechatAccount).toBe('wxid_account_b');
    const state = useAppStore.getState();
    expect(state.config?.wechatAccount).toBe('wxid_account_b');
    expect(state.feedbackAccountKey).toBe('wxid_account_b');
    expect(resolveFeedbackAccount(state)).toBe('wxid_account_b');
    expect(state.feedbackAccountCleared).toBe(false);
    expect(state.feedbackAccountGen).toBeGreaterThan(genBefore);
    expect(state.savingConfig).toBe(false);
    expect(state.toasts.some((toast) => toast.kind === 'success' && toast.text === '配置已保存')).toBe(true);
  });

  it('applies a proactive account clear PUT response that arrives before config.changed SSE', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const clearedConfig: CoreConfig = { ...oldConfig };
    delete clearedConfig.wechatAccount;
    const genBefore = useAppStore.getState().feedbackAccountGen;
    vi.spyOn(client, 'updateConfig').mockResolvedValueOnce(clearedConfig);
    let saved: CoreConfig | null = null;
    await act(async () => {
      saved = await useAppStore.getState().saveConfig({ wechat_account: '' });
    });
    expect(saved).not.toBeNull();
    const state = useAppStore.getState();
    expect(resolveFeedbackAccount(state)).toBe('');
    expect(state.config?.wechatAccount ?? '').toBe('');
    expect(state.feedbackAccountKey).toBe('');
    expect(state.feedbackAccountCleared).toBe(true);
    expect(state.feedbackAccountGen).toBeGreaterThan(genBefore);
    expect(state.savingConfig).toBe(false);
    expect(state.toasts.some((toast) => toast.kind === 'success' && toast.text === '配置已保存')).toBe(true);
  });

  it('discards a late same-account save response after a newer array config refresh', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const gate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => gate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ noise_keywords: ['旧词'] });
      await Promise.resolve();
    });
    expect(useAppStore.getState().savingConfig).toBe(true);
    const newer: CoreConfig = { ...oldConfig, noiseKeywords: ['新词一', '新词二'] };
    vi.spyOn(client, 'getConfig').mockResolvedValueOnce(newer);
    await act(async () => {
      await useAppStore.getState().refreshConfig();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['新词一', '新词二']);
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      gate.resolve({ ...oldConfig, noiseKeywords: ['旧词'] });
      saved = await pending;
      await Promise.resolve();
    });
    expect(saved).toBeNull();
    const state = useAppStore.getState();
    expect(state.config?.noiseKeywords).toEqual(['新词一', '新词二']);
    expect(state.savingConfig).toBe(false);
    expect(state.toasts.some((toast) => toast.text === '配置已保存')).toBe(false);
  });

  it('discards a late scalar save response that would roll back newer refreshed keywords', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const targetEnabled = !oldConfig.enabled;
    const gate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => gate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: targetEnabled });
      await Promise.resolve();
    });
    const newer: CoreConfig = { ...oldConfig, enabled: targetEnabled, noiseKeywords: ['新词一', '新词二'] };
    vi.spyOn(client, 'getConfig').mockResolvedValueOnce(newer);
    await act(async () => {
      await useAppStore.getState().refreshConfig();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['新词一', '新词二']);
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      gate.resolve({ ...oldConfig, enabled: targetEnabled, noiseKeywords: ['旧词'] });
      saved = await pending;
      await Promise.resolve();
    });
    expect(saved).toBeNull();
    const state = useAppStore.getState();
    expect(state.config?.noiseKeywords).toEqual(['新词一', '新词二']);
    expect(state.config?.enabled).toBe(targetEnabled);
    expect(state.savingConfig).toBe(false);
    expect(state.toasts.some((toast) => toast.text === '配置已保存')).toBe(false);
  });
});
