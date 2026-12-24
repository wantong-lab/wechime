import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import pkg from '../package.json';
import tauriConf from '../src-tauri/tauri.conf.json';
import cargoToml from '../src-tauri/Cargo.toml?raw';
import { App } from './App';
import { TauriCoreClient } from './api/client';
import { MockCoreClient, type MockOptions } from './api/mock';
import {
  normalizeHealth,
  normalizeHostStatus,
  normalizeSyncCompleted,
  normalizeSyncCoverage,
  normalizeSyncRun,
} from './api/normalize';
import { setActiveProvider, type ApiProvider } from './api/runtime';
import type { HealthResponse, InvokeFn, SyncRun } from './api/types';
import { resetAppStore, useAppStore } from './stores/appStore';
import { buildSyncText } from './views/selectors';

function installFastMock(options: MockOptions = {}): MockCoreClient {
  const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false, ...options });
  setActiveProvider({
    mode: 'mock',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  });
  return client;
}

async function bootMock(): Promise<MockCoreClient> {
  const client = installFastMock();
  useAppStore.getState().setRoute('main');
  await act(async () => {
    await useAppStore.getState().bootstrap();
  });
  return client;
}

/** Live-mode provider backed by the in-memory mock client (drives polling/reconciliation). */
async function bootLiveMock(): Promise<MockCoreClient> {
  const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
  const provider: ApiProvider = {
    mode: 'live',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  };
  setActiveProvider(provider);
  useAppStore.setState({ providerMode: 'live', previewEnabled: false });
  await act(async () => {
    await useAppStore.getState().bootstrap();
  });
  return client;
}

function makeRun(overrides: Partial<SyncRun> & { id: string }): SyncRun {
  const { id, ...rest } = overrides;
  return {
    mode: 'incremental',
    status: 'completed',
    startedAt: '2026-12-24T01:00:00.000Z',
    finishedAt: '2026-12-24T01:00:10.000Z',
    lookbackHours: null,
    sessionsScanned: 5,
    messagesScanned: 20,
    sessionsFailed: 0,
    sessionsDeferred: 0,
    skippedVoiceMessages: 0,
    totalNewMessages: 20,
    tasksCreated: 1,
    tasksUpdated: 0,
    error: null,
    ...rest,
    id,
  };
}

function lastToast(): { kind: string; text: string } | undefined {
  return useAppStore.getState().toasts.at(-1);
}

function expectNoOverpromise(text: string): void {
  expect(text).not.toMatch(/下轮|下一轮|必完|必定完成|一定完成|立即完成/);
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

describe('v1.8 version alignment', () => {
  it('bumps app package, Tauri config and Cargo package to 1.8.1 while keeping the WeChime identity', () => {
    const conf = tauriConf as Record<string, unknown>;
    expect(pkg.version).toBe('1.8.1');
    expect(conf.version).toBe('1.8.1');
    expect(conf.productName).toBe('WeChime');
    expect(conf.identifier).toBe('com.wxtodostudio.desktop');
    expect(conf.mainBinaryName).toBeUndefined();
    expect(cargoToml).toMatch(/^version = "1\.8\.1"$/m);
    // Version fallback defaults align with the 1.8.1 release.
    expect(normalizeHostStatus({}).appVersion).toBe('1.8.1');
  });
});

describe('v1.8 deferred-session & voice-skip wire normalization', () => {
  it('normalizes sessions_deferred and skipped_voice_messages on sync runs and sync.completed', () => {
    expect(
      normalizeSyncRun({
        id: 'run_18',
        status: 'completed',
        sessions_scanned: 5,
        sessions_failed: 1,
        sessions_deferred: 2,
        skipped_voice_messages: 3,
        tasks_created: 1,
        tasks_updated: 0,
        error: null,
      }),
    ).toMatchObject({
      id: 'run_18',
      sessionsScanned: 5,
      sessionsFailed: 1,
      sessionsDeferred: 2,
      skippedVoiceMessages: 3,
    });

    // camelCase aliases and defaults are tolerated.
    expect(normalizeSyncRun({ id: 'run_alias', sessionsDeferred: 4, skippedVoiceMessages: 2 })).toMatchObject({
      sessionsDeferred: 4,
      skippedVoiceMessages: 2,
    });
    expect(normalizeSyncRun({ id: 'run_plain' })).toMatchObject({
      sessionsFailed: 0,
      sessionsDeferred: 0,
      skippedVoiceMessages: 0,
    });

    expect(
      normalizeSyncCompleted({
        run_id: 'run_done',
        status: 'completed',
        sessions_scanned: 4,
        sessions_failed: 0,
        sessions_deferred: 2,
        skipped_voice_messages: 3,
        total_new_messages: 12,
        tasks_created: 1,
        tasks_updated: 0,
        error: null,
      }),
    ).toMatchObject({
      runId: 'run_done',
      sessionsScanned: 4,
      sessionsFailed: 0,
      sessionsDeferred: 2,
      skippedVoiceMessages: 3,
      totalNewMessages: 12,
      tasksCreated: 1,
    });
    expect(
      normalizeSyncCompleted({
        run_id: 'run_done_alias',
        sessionsDeferred: 1,
        skippedVoiceMessages: 5,
      }),
    ).toMatchObject({ sessionsDeferred: 1, skippedVoiceMessages: 5 });
    expect(normalizeSyncCompleted({ run_id: 'run_plain' })).toMatchObject({
      sessionsFailed: 0,
      sessionsDeferred: 0,
      skippedVoiceMessages: 0,
    });
  });

  it('normalizes health deferred fields only when provided', () => {
    expect(
      normalizeHealth({
        ok: true,
        version: '1.8.1',
        deferred_sessions: 3,
        last_run_sessions_deferred: 2,
      }),
    ).toMatchObject({ deferredSessions: 3, lastRunSessionsDeferred: 2 });

    expect(
      normalizeHealth({
        ok: true,
        deferredSessions: '4',
        lastRunSessionsDeferred: 1,
      }),
    ).toMatchObject({ deferredSessions: 4, lastRunSessionsDeferred: 1 });

    const legacy = normalizeHealth({ ok: true, version: '1.7.0' });
    expect(legacy.deferredSessions).toBeUndefined();
    expect(legacy.lastRunSessionsDeferred).toBeUndefined();
  });

  it('normalizes GET /v1/sync/coverage snapshots and exposes the client helper', async () => {
    expect(
      normalizeSyncCoverage({
        account: ' wxid_dm****mock ',
        deferred_sessions: 2,
        failed_sessions: 1,
        oldest_deferred_at: '2026-12-23T02:00:00Z',
        skipped_voice_total: 5,
        last_run_sessions_deferred: 2,
        last_run_skipped_voice: 1,
      }),
    ).toEqual({
      account: 'wxid_dm****mock',
      deferredSessions: 2,
      failedSessions: 1,
      oldestDeferredAt: '2026-12-23T02:00:00.000Z',
      skippedVoiceTotal: 5,
      lastRunSessionsDeferred: 2,
      lastRunSkippedVoice: 1,
    });

    expect(
      normalizeSyncCoverage({
        account: 'wxid_alias',
        deferredSessions: 3,
        failedSessions: -2,
        oldestDeferredAt: 1798020000,
        skippedVoiceTotal: 4,
        lastRunSessionsDeferred: 1,
        lastRunSkippedVoice: 4,
        skipped_voice_messages: 99,
      }),
    ).toMatchObject({
      account: 'wxid_alias',
      deferredSessions: 3,
      failedSessions: 0,
      oldestDeferredAt: new Date(1798020000 * 1000).toISOString(),
      skippedVoiceTotal: 4,
      lastRunSessionsDeferred: 1,
      lastRunSkippedVoice: 4,
    });

    // Cumulative skipped voice total never falls back to per-run counters.
    expect(
      normalizeSyncCoverage({ skipped_voice_messages: 12, skippedVoiceMessages: 7 }).skippedVoiceTotal,
    ).toBe(0);
    expect(normalizeSyncCoverage({ skipped_voice_total: 9 }).skippedVoiceTotal).toBe(9);

    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      return {
        account: 'wxid_dm****mock',
        deferred_sessions: 2,
        failed_sessions: 1,
        oldest_deferred_at: '2026-12-23T02:00:00Z',
        skipped_voice_total: 6,
        last_run_sessions_deferred: 2,
        last_run_skipped_voice: 3,
      } as T;
    };
    const client = new TauriCoreClient(invoke);
    const coverage = await client.getSyncCoverage();
    expect(calls).toEqual([{ cmd: 'core_request', args: { method: 'GET', path: '/v1/sync/coverage', body: null } }]);
    expect(coverage).toEqual({
      account: 'wxid_dm****mock',
      deferredSessions: 2,
      failedSessions: 1,
      oldestDeferredAt: '2026-12-23T02:00:00.000Z',
      skippedVoiceTotal: 6,
      lastRunSessionsDeferred: 2,
      lastRunSkippedVoice: 3,
    });
  });

  it('MockCoreClient implements getSyncCoverage from its read-only run state', async () => {
    const mock = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
    expect(await mock.getSyncCoverage()).toEqual({
      account: 'wxid_dm****mock',
      deferredSessions: 0,
      failedSessions: 0,
      oldestDeferredAt: null,
      skippedVoiceTotal: 0,
      lastRunSessionsDeferred: 0,
      lastRunSkippedVoice: 0,
    });

    const runs = (mock as unknown as { runs: SyncRun[] }).runs;
    runs[0] = {
      ...runs[0]!,
      sessionsFailed: 1,
      sessionsDeferred: 2,
      skippedVoiceMessages: 3,
    };
    runs[1] = {
      ...runs[1]!,
      skippedVoiceMessages: 1,
    };
    expect(await mock.getSyncCoverage()).toMatchObject({
      account: 'wxid_dm****mock',
      deferredSessions: 2,
      failedSessions: 1,
      oldestDeferredAt: runs[0]!.finishedAt ?? runs[0]!.startedAt,
      skippedVoiceTotal: 4,
      lastRunSessionsDeferred: 2,
      lastRunSkippedVoice: 3,
    });
    mock.dispose();
  });
});

describe('v1.8 sync.completed SSE feedback', () => {
  it('surfaces accurate clean, partial, deferred, combined and hard-failure toasts', async () => {
    await bootMock();

    // (a) clean success
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_sse_clean',
        status: 'completed',
        sessions_scanned: 6,
        sessions_failed: 0,
        sessions_deferred: 0,
        skipped_voice_messages: 0,
        total_new_messages: 12,
        tasks_created: 3,
        tasks_updated: 1,
      },
    });
    expect(lastToast()).toMatchObject({ kind: 'success', text: '同步完成 · 新增 3 条待办' });
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_sse_clean',
      status: 'completed',
      sessionsScanned: 6,
      sessionsFailed: 0,
      sessionsDeferred: 0,
      skippedVoiceMessages: 0,
    });
    expect(useAppStore.getState().deferredSessions).toBe(0);

    // (b) partial failure with zero new tasks is a warning, never a green success
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_sse_partial',
        status: 'completed',
        sessions_scanned: 5,
        sessions_failed: 2,
        sessions_deferred: 0,
        total_new_messages: 9,
        tasks_created: 0,
      },
    });
    expect(lastToast()).toMatchObject({
      kind: 'warn',
      text: '同步完成 · 新增 0 条待办 · 2 个会话失败',
    });
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_sse_partial',
      sessionsFailed: 2,
      sessionsDeferred: 0,
    });

    // (c) deferred active sessions are surfaced accurately on an info/warning toast
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_sse_deferred',
        status: 'completed',
        sessions_scanned: 4,
        sessions_failed: 0,
        sessions_deferred: 2,
        skipped_voice_messages: 3,
        total_new_messages: 6,
        tasks_created: 0,
      },
    });
    const deferredToast = lastToast();
    expect(['info', 'warn']).toContain(deferredToast?.kind);
    expect(deferredToast?.text).toContain('已扫描 4 个会话');
    expect(deferredToast?.text).toContain('2 个活跃会话待后续补扫');
    expect(deferredToast?.text).not.toBe('同步完成 · 新增 0 条待办');
    expectNoOverpromise(deferredToast?.text ?? '');
    expect(useAppStore.getState().deferredSessions).toBe(2);
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_sse_deferred',
      sessionsScanned: 4,
      sessionsDeferred: 2,
      skippedVoiceMessages: 3,
    });

    // (d) partial failure + deferred sessions carries both exact counts
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_sse_combined',
        status: 'completed',
        sessions_scanned: 3,
        sessions_failed: 2,
        sessions_deferred: 1,
        total_new_messages: 4,
        tasks_created: 1,
      },
    });
    const combinedToast = lastToast();
    expect(combinedToast?.kind).toBe('warn');
    expect(combinedToast?.text).toContain('2 个会话失败');
    expect(combinedToast?.text).toContain('1 个待后续补扫');
    expect(combinedToast?.text).not.toBe('同步完成 · 新增 1 条待办');
    expectNoOverpromise(combinedToast?.text ?? '');
    expect(useAppStore.getState().deferredSessions).toBe(1);

    // Hard failure (status or error) is always an error toast.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_sse_failed', status: 'failed', error: '模型限流', tasks_created: 0 },
    });
    expect(lastToast()).toMatchObject({ kind: 'error', text: '同步失败：模型限流' });

    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: { run_id: 'run_sse_error_field', status: 'completed', error: '模型超时', tasks_created: 0 },
    });
    expect(lastToast()).toMatchObject({ kind: 'error', text: '同步失败：模型超时' });
  });
});

describe('v1.8 polling & health reconciliation feedback', () => {
  async function runPolledRun(run: SyncRun): Promise<void> {
    const client = await bootLiveMock();
    client.startSync = async () => ({ runId: run.id, mode: run.mode, status: 'running' });
    client.listSyncRuns = async () => [run];
    const started = await useAppStore.getState().runSync(run.mode === 'rescan' ? 'rescan' : 'incremental');
    expect(started).toBe(true);
    await waitFor(() => expect(useAppStore.getState().syncing).toBe(false), { timeout: 4000 });
  }

  it('polls (a) clean success', async () => {
    await runPolledRun(makeRun({ id: 'run_poll_clean', sessionsScanned: 6, tasksCreated: 3 }));
    expect(lastToast()).toMatchObject({ kind: 'success', text: '同步完成 · 新增 3 条待办' });
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_poll_clean',
      status: 'completed',
      tasksCreated: 3,
      sessionsFailed: 0,
      sessionsDeferred: 0,
    });
    expect(useAppStore.getState().deferredSessions).toBe(0);
  });

  it('polls (b) partial failure', async () => {
    await runPolledRun(makeRun({ id: 'run_poll_partial', sessionsFailed: 2, tasksCreated: 0 }));
    expect(lastToast()).toMatchObject({
      kind: 'warn',
      text: '同步完成 · 新增 0 条待办 · 2 个会话失败',
    });
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_poll_partial',
      sessionsFailed: 2,
      sessionsDeferred: 0,
    });
  });

  it('polls (c) deferred sessions without masking or over-promising', async () => {
    await runPolledRun(
      makeRun({
        id: 'run_poll_deferred',
        sessionsScanned: 4,
        sessionsDeferred: 2,
        skippedVoiceMessages: 3,
        tasksCreated: 0,
      }),
    );
    const toast = lastToast();
    expect(['info', 'warn']).toContain(toast?.kind);
    expect(toast?.text).toContain('已扫描 4 个会话');
    expect(toast?.text).toContain('2 个活跃会话待后续补扫');
    expect(toast?.text).not.toBe('同步完成 · 新增 0 条待办');
    expectNoOverpromise(toast?.text ?? '');
    expect(useAppStore.getState().deferredSessions).toBe(2);
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_poll_deferred',
      sessionsScanned: 4,
      sessionsDeferred: 2,
      skippedVoiceMessages: 3,
    });
  });

  it('polls (d) partial failure + deferred sessions', async () => {
    await runPolledRun(
      makeRun({
        id: 'run_poll_combined',
        sessionsScanned: 3,
        sessionsFailed: 2,
        sessionsDeferred: 1,
        tasksCreated: 1,
      }),
    );
    const toast = lastToast();
    expect(toast?.kind).toBe('warn');
    expect(toast?.text).toContain('2 个会话失败');
    expect(toast?.text).toContain('1 个待后续补扫');
    expectNoOverpromise(toast?.text ?? '');
    expect(useAppStore.getState().deferredSessions).toBe(1);
  });

  it('polls hard failures as error toasts', async () => {
    await runPolledRun(makeRun({ id: 'run_poll_failed', status: 'failed', error: '模型限流', tasksCreated: 0 }));
    expect(lastToast()).toMatchObject({ kind: 'error', text: '同步失败：模型限流' });
  });

  it('reconciles a missed sync.completed through health sync_running=false and refreshes cumulative deferred counts', async () => {
    const client = await bootLiveMock();
    const run = makeRun({
      id: 'run_health_missed',
      sessionsScanned: 4,
      sessionsFailed: 1,
      sessionsDeferred: 2,
      skippedVoiceMessages: 2,
      tasksCreated: 0,
    });
    client.listSyncRuns = async () => [run];
    let healthCalls = 0;
    client.health = async (): Promise<HealthResponse> => {
      healthCalls += 1;
      return {
        ok: true,
        version: '1.8.1-mock',
        wechatReady: true,
        accountWxid: 'wxid_dm****mock',
        decryptedDbs: 4,
        keysCount: 6,
        lastSync: null,
        syncRunning: false,
        deferredSessions: 5,
        lastRunSessionsDeferred: 5,
      };
    };

    // Another window/scheduler started the run; SSE progress enters syncing.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.progress',
      payload: { run_id: run.id, phase: 'extract', sessions_done: 1, sessions_total: 4 },
    });
    expect(useAppStore.getState().syncing).toBe(true);

    await act(async () => {
      await useAppStore.getState().refreshHealth();
    });
    await waitFor(() => expect(useAppStore.getState().lastSyncSummary?.runId).toBe(run.id));

    const toast = lastToast();
    expect(toast?.kind).toBe('warn');
    expect(toast?.text).toContain('1 个会话失败');
    expect(toast?.text).toContain('2 个待后续补扫');
    expectNoOverpromise(toast?.text ?? '');
    // Reconcile re-reads /v1/health so the cumulative count wins over the single-run value.
    await waitFor(() => expect(useAppStore.getState().deferredSessions).toBe(5));
    expect(healthCalls).toBeGreaterThanOrEqual(2);
    expect(useAppStore.getState().syncing).toBe(false);
    expect(useAppStore.getState().health).toMatchObject({
      deferredSessions: 5,
      lastRunSessionsDeferred: 5,
    });
  });
});

describe('v1.8 status bar & compact deferred badge', () => {
  it('keeps status bar summaries honest for failed and deferred runs', () => {
    const now = new Date('2026-12-24T02:00:00.000Z');
    const base = { mode: 'incremental', tasksCreated: 0 };
    const failed = buildSyncText({
      syncing: false,
      lastSyncSummary: {
        ...base,
        at: '2026-12-24T01:59:00.000Z',
        status: 'failed',
        error: '模型限流',
        sessionsFailed: 1,
      },
      healthLastSync: null,
      now,
    });
    expect(failed).toContain('失败');
    expect(failed).not.toContain('新增 0 条');

    const partial = buildSyncText({
      syncing: false,
      lastSyncSummary: {
        ...base,
        at: '2026-12-24T01:59:00.000Z',
        status: 'completed',
        sessionsFailed: 2,
        sessionsDeferred: 1,
      },
      healthLastSync: null,
      now,
    });
    expect(partial).toContain('2 个会话失败');
    expect(partial).toContain('1 个待补扫');
    expect(partial).not.toContain('新增 0 条');
  });

  it('renders a compact actionable deferred pill only when deferred sessions exist and triggers an incremental sync', async () => {
    const client = installFastMock();
    const startRequests: Array<{ mode: string; lookback_hours?: number }> = [];
    const originalStartSync = client.startSync.bind(client);
    client.startSync = async (request) => {
      startRequests.push(request);
      return originalStartSync(request);
    };
    useAppStore.getState().setRoute('main');
    const { container } = render(<App />);
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    expect(container.querySelector('.qq-deferred-pill')).toBeNull();

    act(() => {
      useAppStore.getState().handleCoreEvent({
        type: 'sync.completed',
        payload: {
          run_id: 'run_badge_1',
          status: 'completed',
          sessions_scanned: 3,
          sessions_deferred: 2,
          tasks_created: 0,
        },
      });
    });
    await waitFor(() => expect(container.querySelector('.qq-deferred-pill')).toBeTruthy());
    const pill = container.querySelector('.qq-deferred-pill') as HTMLButtonElement;
    expect(pill.textContent).toContain('待补扫 2');
    expect(pill.getAttribute('title')).toContain('立即补扫 2 个活跃会话');
    expect(pill.disabled).toBe(false);
    expect(container.querySelector('.qq-paper__subhead')?.textContent).not.toMatch(/后续会|自动补扫|规则/);

    fireEvent.click(pill);
    await waitFor(() => expect(startRequests).toHaveLength(1));
    expect(startRequests[0]).toEqual({ mode: 'incremental' });
    await waitFor(() => expect(useAppStore.getState().syncing || useAppStore.getState().toasts.length > 0).toBe(true));

    act(() => {
      useAppStore.getState().handleCoreEvent({
        type: 'sync.completed',
        payload: {
          run_id: 'run_badge_2',
          status: 'completed',
          sessions_scanned: 4,
          sessions_deferred: 0,
          tasks_created: 1,
        },
      });
    });
    await waitFor(() => expect(container.querySelector('.qq-deferred-pill')).toBeNull());
    expect(within(container.querySelector('.qq-paper__subhead') as HTMLElement).queryByRole('button', { name: /待补扫/ })).toBeNull();
  });
});

describe('v1.8.1 merged media settings section', () => {
  it('replaces the standalone vision card with one compact media section and conditional vision fields', async () => {
    const client = installFastMock();
    useAppStore.getState().setRoute('main');
    const { container } = render(<App />);
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);

    expect(screen.queryByText('多模态识图提待办')).toBeNull();
    expect(screen.queryByText('启用识图提取')).toBeNull();
    expect(screen.queryByText('附件正文抽取')).toBeNull();
    expect(container.querySelectorAll('.qq-media-box')).toHaveLength(1);

    const media = container.querySelector('.qq-media-box') as HTMLElement;
    const compactText = (media.textContent ?? '').replace(/\s+/g, '');
    expect(compactText).toBe('媒体内容识别解析文档附件识别聊天图片');
    expect(media.querySelectorAll('p')).toHaveLength(0);

    const attachmentSwitch = screen.getByRole('switch', { name: '解析文档附件' });
    const visionSwitch = screen.getByRole('switch', { name: '识别聊天图片' });
    expect(attachmentSwitch.getAttribute('aria-checked')).toBe('true');
    expect(visionSwitch.getAttribute('aria-checked')).toBe('false');
    expect(screen.queryByLabelText('独立识图模型')).toBeNull();
    expect(screen.queryByLabelText('单次同步最多识图数')).toBeNull();

    fireEvent.click(visionSwitch);
    expect(visionSwitch.getAttribute('aria-checked')).toBe('true');
    const modelInput = screen.getByLabelText('独立识图模型') as HTMLInputElement;
    const maxInput = screen.getByLabelText('单次同步最多识图数') as HTMLInputElement;
    expect(modelInput.getAttribute('placeholder')).toBe('留空复用主模型');
    expect(modelInput.getAttribute('maxlength')).toBe('128');
    expect(modelInput.getAttribute('autocomplete')).toBe('off');
    expect(modelInput.getAttribute('spellcheck')).toBe('false');
    expect(maxInput.getAttribute('type')).toBe('number');
    expect(maxInput.getAttribute('min')).toBe('1');
    expect(maxInput.getAttribute('max')).toBe('20');
    expect(maxInput.value).toBe('6');

    // IME guards: native isComposing, compositionStart fallback and legacy keyCode 229.
    const composingEnter = new KeyboardEvent('keydown', {
      key: 'Enter',
      isComposing: true,
      bubbles: true,
      cancelable: true,
    });
    modelInput.dispatchEvent(composingEnter);
    expect(composingEnter.defaultPrevented).toBe(true);
    fireEvent.compositionStart(modelInput);
    const compositionEnter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
    modelInput.dispatchEvent(compositionEnter);
    expect(compositionEnter.defaultPrevented).toBe(true);
    fireEvent.compositionEnd(modelInput);
    const legacyImeEnter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
    Object.defineProperty(legacyImeEnter, 'keyCode', { value: 229 });
    modelInput.dispatchEvent(legacyImeEnter);
    expect(legacyImeEnter.defaultPrevented).toBe(true);

    fireEvent.change(modelInput, { target: { value: 'vision-only-model' } });
    fireEvent.change(maxInput, { target: { value: '8' } });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    await waitFor(() => expect(useAppStore.getState().config?.visionEnabled).toBe(true));
    expect(useAppStore.getState().config).toMatchObject({
      attachmentExtractEnabled: true,
      visionEnabled: true,
      visionModel: 'vision-only-model',
      visionMaxImagesPerSync: 8,
    });
    expect(await client.getConfig()).toMatchObject({
      attachmentExtractEnabled: true,
      visionEnabled: true,
      visionModel: 'vision-only-model',
      visionMaxImagesPerSync: 8,
    });
    await waitFor(() => expect(screen.queryByText('● 有未保存的修改')).toBeNull());

    // Turning 识别聊天图片 off hides the dependent inputs again and persists false.
    fireEvent.click(screen.getByRole('switch', { name: '识别聊天图片' }));
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.visionEnabled).toBe(false));
    await waitFor(() => expect(screen.queryByLabelText('独立识图模型')).toBeNull());
    expect(screen.queryByLabelText('单次同步最多识图数')).toBeNull();
    expect((await client.getConfig()).visionEnabled).toBe(false);
  });
});

describe('v1.8.1 vision_unsupported normalization & actionable toast', () => {
  const expectedToast = '当前模型不支持图片输入，请在「AI 引擎」关闭「识别聊天图片」或指定独立识图模型';

  it('normalizes vision_unsupported and error_code on sync runs and sync.completed', () => {
    expect(
      normalizeSyncRun({
        id: 'run_vision',
        status: 'failed',
        error: 'vision_unsupported',
        error_code: 'vision_unsupported',
        vision_unsupported: true,
      }),
    ).toMatchObject({ visionUnsupported: true, errorCode: 'vision_unsupported' });
    expect(
      normalizeSyncRun({
        id: 'run_vision_camel',
        visionUnsupported: 'true',
        errorCode: ' vision_unsupported ',
      }),
    ).toMatchObject({ visionUnsupported: true, errorCode: 'vision_unsupported' });
    expect(normalizeSyncRun({ id: 'run_plain' })).not.toHaveProperty('visionUnsupported');
    expect(normalizeSyncRun({ id: 'run_plain' })).not.toHaveProperty('errorCode');

    expect(
      normalizeSyncCompleted({
        run_id: 'run_completed_vision',
        status: 'completed',
        vision_unsupported: true,
        error_code: 'vision_unsupported',
        error: 'vision_unsupported',
        tasks_created: 0,
      }),
    ).toMatchObject({ visionUnsupported: true, errorCode: 'vision_unsupported' });
    expect(normalizeSyncCompleted({ run_id: 'plain' })).not.toHaveProperty('visionUnsupported');
    expect(normalizeSyncCompleted({ run_id: 'plain' })).not.toHaveProperty('errorCode');
  });

  it('surfaces the actionable toast on SSE sync.completed instead of green success or generic failure', async () => {
    await bootMock();

    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_vision_completed',
        status: 'completed',
        vision_unsupported: true,
        error_code: 'vision_unsupported',
        tasks_created: 0,
      },
    });
    expect(lastToast()).toMatchObject({ kind: 'error', text: expectedToast });
    expect(lastToast()?.text).not.toContain('同步完成');
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_vision_completed',
      visionUnsupported: true,
      errorCode: 'vision_unsupported',
    });

    // Error code alone (no boolean flag) still wins over a clean-looking completed status.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_vision_error_code_only',
        status: 'completed',
        error_code: 'vision_unsupported',
        tasks_created: 1,
      },
    });
    expect(lastToast()).toMatchObject({ kind: 'error', text: expectedToast });

    // Defensive fallback: legacy error text mentioning unsupported image input.
    useAppStore.getState().handleCoreEvent({
      type: 'sync.completed',
      payload: {
        run_id: 'run_vision_error_text',
        status: 'failed',
        error: '模型返回：当前模型不支持图片输入',
        tasks_created: 0,
      },
    });
    expect(lastToast()).toMatchObject({ kind: 'error', text: expectedToast });
    expect(lastToast()?.text).not.toContain('同步失败');
  });

  it('surfaces the actionable toast when polling reconciliation finishes a vision_unsupported run', async () => {
    const client = await bootLiveMock();
    const run = makeRun({
      id: 'run_poll_vision',
      status: 'completed',
      error: 'vision_unsupported',
      visionUnsupported: true,
      errorCode: 'vision_unsupported',
      tasksCreated: 0,
    });
    client.startSync = async () => ({ runId: run.id, mode: run.mode, status: 'running' });
    client.listSyncRuns = async () => [run];

    expect(await useAppStore.getState().runSync('incremental')).toBe(true);
    await waitFor(() => expect(useAppStore.getState().syncing).toBe(false), { timeout: 4000 });
    expect(lastToast()).toMatchObject({ kind: 'error', text: expectedToast });
    expect(lastToast()?.text).not.toContain('同步完成');
    expect(useAppStore.getState().lastSyncSummary).toMatchObject({
      runId: 'run_poll_vision',
      visionUnsupported: true,
      errorCode: 'vision_unsupported',
    });
  });
});
