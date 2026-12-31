import { act } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { CoreConfig, TaskListResponse } from './api/types';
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

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
});

describe('v2.0 final-6 review: delivered SSE fields and configEpoch concurrency', () => {
  it('accepts a legal PUT when a four-field partial SSE omits non-empty noise keywords', async () => {
    const client = await bootstrapStore();
    await act(async () => {
      await client.updateConfig({ noise_keywords: ['打卡'] });
      await useAppStore.getState().refreshConfig();
    });
    const oldConfig = useAppStore.getState().config!;
    expect(oldConfig.noiseKeywords).toEqual(['打卡']);
    const account = (oldConfig.wechatAccount ?? '').trim();
    const targetEnabled = !oldConfig.enabled;

    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: targetEnabled });
      await Promise.resolve();
    });
    expect(useAppStore.getState().savingConfig).toBe(true);

    const getGate = deferred<CoreConfig>();
    const getSpy = vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    await act(async () => {
      useAppStore.getState().handleCoreEvent({
        type: 'config.changed',
        payload: {
          wechat_account: account,
          enabled: targetEnabled,
          backend: oldConfig.backend,
          model: oldConfig.model,
        },
      });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(getSpy).toHaveBeenCalledTimes(1);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['打卡']);

    const savedConfig: CoreConfig = { ...oldConfig, enabled: targetEnabled };
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve(savedConfig);
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).not.toBeNull();
    expect(saved?.enabled).toBe(targetEnabled);
    expect(useAppStore.getState().config?.enabled).toBe(targetEnabled);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['打卡']);
    expect(useAppStore.getState().toasts.some((toast) => toast.text === '配置已保存')).toBe(true);

    await act(async () => {
      getGate.resolve({ ...oldConfig, enabled: oldConfig.enabled, noiseKeywords: [] });
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.enabled).toBe(targetEnabled);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['打卡']);
  });

  it('discards a refreshConfig read of old enabled=true released after a successful enabled=false PUT', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    expect(oldConfig.enabled).toBe(true);
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: false });
      await Promise.resolve();
    });

    const getGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    const refreshPromise = useAppStore.getState().refreshConfig();
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve({ ...oldConfig, enabled: false });
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).not.toBeNull();
    expect(useAppStore.getState().config?.enabled).toBe(false);

    await act(async () => {
      getGate.resolve({ ...oldConfig, enabled: true, noiseKeywords: ['旧GET回滚词'], model: '旧GET' });
      await refreshPromise;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.enabled).toBe(false);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);
    expect(useAppStore.getState().config?.model).toBe(oldConfig.model);
  });

  it('discards a refreshAll read of old enabled=true released after a successful enabled=false PUT', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    expect(oldConfig.enabled).toBe(true);
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: false });
      await Promise.resolve();
    });

    const getGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    let allPromise!: Promise<void>;
    await act(async () => {
      allPromise = useAppStore.getState().refreshAll();
      await Promise.resolve();
    });
    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve({ ...oldConfig, enabled: false });
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).not.toBeNull();
    expect(useAppStore.getState().config?.enabled).toBe(false);

    await act(async () => {
      getGate.resolve({ ...oldConfig, enabled: true, noiseKeywords: ['旧refreshAll回滚词'], model: '旧refreshAll' });
      await allPromise;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.enabled).toBe(false);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);
    expect(useAppStore.getState().config?.model).toBe(oldConfig.model);
  });

  async function runInterleavedNewReadAccount(
    entry: 'refreshConfig' | 'refreshAll',
    nextAccount: 'wxid_account_b' | '',
  ): Promise<void> {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    expect((oldConfig.wechatAccount ?? '').trim()).not.toBe('');
    const baseTask = useAppStore.getState().tasks[0]!;
    let listGate: ReturnType<typeof deferred<TaskListResponse>> | null = null;
    let listCalls = 0;
    let oldBatchTask = baseTask;
    let newAccountTask = baseTask;
    if (entry === 'refreshAll') {
      const gate = deferred<TaskListResponse>();
      listGate = gate;
      oldBatchTask = { ...baseTask, id: 'tsk_old_batch_task', title: '旧批账号任务' };
      newAccountTask = {
        ...baseTask,
        id: 'tsk_new_account_task',
        title: '新账号任务',
        sourceAccount: nextAccount || '',
      };
      vi.spyOn(client, 'listTasks')
        .mockImplementationOnce(() => {
          listCalls += 1;
          return gate.promise;
        })
        .mockImplementationOnce(() => {
          listCalls += 1;
          return Promise.resolve({ tasks: [newAccountTask], stats: {} as never, doneTotal: 1 });
        });
    }

    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: false });
      await Promise.resolve();
    });
    expect(useAppStore.getState().savingConfig).toBe(true);

    const getGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    let readPromise!: Promise<void>;
    let readSettled = false;
    await act(async () => {
      readPromise = entry === 'refreshAll'
        ? useAppStore.getState().refreshAll()
        : useAppStore.getState().refreshConfig();
      void readPromise.then(() => {
        readSettled = true;
      });
      await Promise.resolve();
    });

    const newer: CoreConfig = { ...oldConfig };
    if (nextAccount === '') delete newer.wechatAccount;
    else newer.wechatAccount = nextAccount;
    await act(async () => {
      getGate.resolve(newer);
      if (entry === 'refreshConfig') await readPromise;
      for (let i = 0; i < 8; i += 1) await Promise.resolve();
    });
    if (entry === 'refreshAll') {
      expect(readSettled).toBe(false);
      expect(listCalls).toBe(2);
      expect(useAppStore.getState().tasks.map((task) => task.id)).toEqual(['tsk_new_account_task']);
      expect(useAppStore.getState().doneTotal).toBe(1);
    }
    const afterGet = useAppStore.getState();
    expect(afterGet.config?.wechatAccount ?? '').toBe(nextAccount);
    expect(afterGet.feedbackAccountKey).toBe(nextAccount);
    expect(resolveFeedbackAccount(afterGet)).toBe(nextAccount);
    expect(afterGet.feedbackAccountCleared).toBe(nextAccount === '');
    const genAfterGet = afterGet.feedbackAccountGen;

    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve({ ...oldConfig, enabled: false });
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).toBeNull();
    const afterPut = useAppStore.getState();
    expect(afterPut.config?.wechatAccount ?? '').toBe(nextAccount);
    expect(afterPut.config?.enabled).toBe(oldConfig.enabled);
    expect(afterPut.feedbackAccountKey).toBe(nextAccount);
    expect(resolveFeedbackAccount(afterPut)).toBe(nextAccount);
    expect(afterPut.feedbackAccountCleared).toBe(nextAccount === '');
    expect(afterPut.feedbackAccountGen).toBe(genAfterGet);
    expect(afterPut.savingConfig).toBe(false);
    expect(afterPut.toasts.some((toast) => toast.text === '配置已保存')).toBe(false);

    if (listGate) {
      // Old batch tasks still hanging; releasing them must not overwrite the
      // already-reloaded new-account task list.
      await act(async () => {
        listGate!.resolve({ tasks: [oldBatchTask], stats: {} as never, doneTotal: 99 });
        await readPromise;
        for (let i = 0; i < 4; i += 1) await Promise.resolve();
      });
      expect(useAppStore.getState().tasks.map((task) => task.id)).toEqual(['tsk_new_account_task']);
      expect(useAppStore.getState().doneTotal).toBe(1);
      expect(useAppStore.getState().config?.wechatAccount ?? '').toBe(nextAccount);
    }
  }

  it('keeps PUT enabled=false when older same-account refreshConfig returns enabled=true first', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    expect(oldConfig.enabled).toBe(true);
    const getGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    const oldRefresh = useAppStore.getState().refreshConfig();
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: false });
      await Promise.resolve();
    });

    await act(async () => {
      getGate.resolve({
        ...oldConfig,
        enabled: true,
        noiseKeywords: ['旧GET回退词'],
        model: '旧GET模型',
      });
      await oldRefresh;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);
    expect(useAppStore.getState().config?.model).toBe(oldConfig.model);

    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve({ ...oldConfig, enabled: false });
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).not.toBeNull();
    expect(saved?.enabled).toBe(false);
    expect(useAppStore.getState().config?.enabled).toBe(false);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);
    expect(useAppStore.getState().savingConfig).toBe(false);
    expect(useAppStore.getState().toasts.some((toast) => toast.text === '配置已保存')).toBe(true);
  });

  it('keeps PUT enabled=false when older same-account refreshAll returns enabled=true first', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    expect(oldConfig.enabled).toBe(true);
    const getGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    const oldRefresh = useAppStore.getState().refreshAll();
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: false });
      await Promise.resolve();
    });

    await act(async () => {
      getGate.resolve({
        ...oldConfig,
        enabled: true,
        noiseKeywords: ['旧refreshAll回退词'],
        model: '旧refreshAll模型',
      });
      await oldRefresh;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);
    expect(useAppStore.getState().config?.model).toBe(oldConfig.model);

    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.resolve({ ...oldConfig, enabled: false });
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).not.toBeNull();
    expect(saved?.enabled).toBe(false);
    expect(useAppStore.getState().config?.enabled).toBe(false);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);
    expect(useAppStore.getState().savingConfig).toBe(false);
    expect(useAppStore.getState().toasts.some((toast) => toast.text === '配置已保存')).toBe(true);
  });

  it('refreshConfig applies newer account B read while PUT A is pending and rejects late A PUT', async () => {
    await runInterleavedNewReadAccount('refreshConfig', 'wxid_account_b');
  });

  it('refreshConfig applies newer empty-account read while PUT A is pending and rejects late A PUT', async () => {
    await runInterleavedNewReadAccount('refreshConfig', '');
  });

  it('refreshAll applies newer account B read while PUT A is pending and rejects late A PUT', async () => {
    await runInterleavedNewReadAccount('refreshAll', 'wxid_account_b');
  });

  it('refreshAll applies newer empty-account read while PUT A is pending and rejects late A PUT', async () => {
    await runInterleavedNewReadAccount('refreshAll', '');
  });

});
