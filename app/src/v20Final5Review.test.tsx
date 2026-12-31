import { act } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { CoreConfig } from './api/types';
import { resetAppStore, useAppStore } from './stores/appStore';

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

describe('v2.0 final-5 review: config evidence from delivered fields and PUT failure recovery', () => {
  it('accepts a valid enabled PUT after same-account partial SSE and discards a crossing GET', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const account = (oldConfig.wechatAccount ?? '').trim();
    const targetEnabled = !oldConfig.enabled;
    const savedConfig: CoreConfig = {
      ...oldConfig,
      enabled: targetEnabled,
      noiseKeywords: ['旧关键词'],
    };
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: targetEnabled });
      await Promise.resolve();
    });
    expect(useAppStore.getState().savingConfig).toBe(true);

    const delayedGetGate = deferred<CoreConfig>();
    const getSpy = vi.spyOn(client, 'getConfig').mockImplementationOnce(() => delayedGetGate.promise);
    await act(async () => {
      useAppStore.getState().handleCoreEvent({
        type: 'config.changed',
        payload: { wechat_account: account },
      });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(getSpy).toHaveBeenCalledTimes(1);
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);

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
    expect(useAppStore.getState().savingConfig).toBe(false);
    expect(useAppStore.getState().toasts.some((toast) => toast.text === '配置已保存')).toBe(true);

    const delayedGet: CoreConfig = {
      ...oldConfig,
      noiseKeywords: [],
      model: '跨越PUT的旧GET模型',
    };
    await act(async () => {
      delayedGetGate.resolve(delayedGet);
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['旧关键词']);
    expect(useAppStore.getState().config?.model).toBe(savedConfig.model);

    // A fresh GET started after the successful PUT captures the new epoch and applies.
    const freshGet: CoreConfig = {
      ...savedConfig,
      noiseKeywords: ['新词一', '新词二'],
      model: '新GET模型',
    };
    vi.spyOn(client, 'getConfig').mockResolvedValueOnce(freshGet);
    await act(async () => {
      await useAppStore.getState().refreshConfig();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['新词一', '新词二']);
    expect(useAppStore.getState().config?.model).toBe('新GET模型');
  });

  it('applies an in-flight refreshConfig read while a failed PUT is pending', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const targetEnabled = !oldConfig.enabled;
    const newer: CoreConfig = {
      ...oldConfig,
      enabled: targetEnabled,
      noiseKeywords: ['失败PUT前已发出的新词'],
      model: '失败后恢复的GET模型',
    };
    const getGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    const refreshPromise = useAppStore.getState().refreshConfig();
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: targetEnabled });
      await Promise.resolve();
    });

    await act(async () => {
      getGate.resolve(newer);
      await refreshPromise;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);

    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.reject(new Error('HTTP 500: {"error":"save failed"}'));
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).toBeNull();
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['失败PUT前已发出的新词']);
    expect(useAppStore.getState().config?.model).toBe('失败后恢复的GET模型');
    expect(useAppStore.getState().config?.enabled).toBe(targetEnabled);
    expect(useAppStore.getState().savingConfig).toBe(false);
  });

  it('applies an in-flight refreshAll read while a failed PUT is pending', async () => {
    const client = await bootstrapStore();
    const oldConfig = useAppStore.getState().config!;
    const targetEnabled = !oldConfig.enabled;
    const newer: CoreConfig = {
      ...oldConfig,
      enabled: targetEnabled,
      noiseKeywords: ['refreshAll新词'],
      model: 'refreshAll恢复模型',
    };
    const getGate = deferred<CoreConfig>();
    vi.spyOn(client, 'getConfig').mockImplementationOnce(() => getGate.promise);
    let allPromise!: Promise<void>;
    await act(async () => {
      allPromise = useAppStore.getState().refreshAll();
      await Promise.resolve();
    });
    const updateGate = deferred<CoreConfig>();
    vi.spyOn(client, 'updateConfig').mockImplementationOnce(() => updateGate.promise);
    let pending!: Promise<CoreConfig | null>;
    await act(async () => {
      pending = useAppStore.getState().saveConfig({ enabled: targetEnabled });
      await Promise.resolve();
    });
    await act(async () => {
      getGate.resolve(newer);
      await allPromise;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(oldConfig.noiseKeywords);

    let saved: CoreConfig | null | undefined;
    await act(async () => {
      updateGate.reject(new Error('HTTP 500: {"error":"refreshAll save failed"}'));
      saved = await pending;
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(saved).toBeNull();
    expect(useAppStore.getState().config?.noiseKeywords).toEqual(['refreshAll新词']);
    expect(useAppStore.getState().config?.model).toBe('refreshAll恢复模型');
    expect(useAppStore.getState().config?.enabled).toBe(targetEnabled);
    expect(useAppStore.getState().savingConfig).toBe(false);
  });
});
