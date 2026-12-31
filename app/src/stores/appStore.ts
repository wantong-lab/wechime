import { create } from 'zustand';
import { getCurrentWindow } from '@tauri-apps/api/window';
import { CoreApiError, TauriCoreClient, isTauriRuntime, parseCoreError } from '../api/client';
import { isRecord, normalizeConfig, normalizeSyncCompleted, normalizeSyncProgress } from '../api/normalize';
import {
  activateProvider,
  canTogglePreview,
  getActiveProvider,
  persistPreviewPreference,
  resolveInitialMode,
  setActiveProvider,
  type ApiMode,
} from '../api/runtime';
import type {
  BulkTaskAction,
  ConfigUpdate,
  CoreConfig,
  CoreEvent,
  CoreHostStatus,
  DismissContextMode,
  DismissFeedbackItem,
  DismissFeedbackRecapturePreview,
  DismissFeedbackRecaptureResult,
  DismissFeedbackTalk,
  DismissWithFeedbackResult,
  HealthResponse,
  LlmTestResult,
  QuickView,
  RemindersSyncOptions,
  RemindersSyncResult,
  SortMode,
  SyncAlertTask,
  SyncRun,
  Task,
  TaskPlatform,
  TaskPriority,
  TaskRestoreInput,
  TaskDismissContextPreview,
  TaskStatus,
  UpdateTaskInput,
  WechatSession,
  WechatStatus,
} from '../api/types';
import { callWindowCommand } from '../utils/windowCommands';
import { DEFAULT_TASK_FILTER, formatDailyDigestToast, taskToRestoreInput, type TaskFilter } from '../utils/tasks';
import { makeRequestId, supportsDismissFeedback } from '../utils/feedback';
import { buildSyncAlertNotification, notifyDesktop, setDesktopNotifier } from '../utils/notifications';
import { copyTextToClipboard } from '../utils/clipboard';

export type RouteName = 'main' | 'float' | 'pill';
export type ActiveView = 'tasks' | 'settings';
export type SettingsSection = 'wechat' | 'ai' | 'sync' | 'system';
export type ToastKind = 'info' | 'success' | 'warn' | 'error';

export interface Toast {
  id: string;
  kind: ToastKind;
  text: string;
}

export interface SyncProgressState {
  runId: string;
  phase: string;
  message: string;
  current: number;
  total: number;
  percent: number;
  sessionsDone: number;
  sessionsTotal: number;
  sessionsFailed: number;
  tasksCreated: number;
  totalNewMessages: number;
}

export interface LastSyncSummary {
  runId: string;
  mode: string;
  status: string;
  tasksCreated: number;
  tasksUpdated: number;
  sessionsScanned: number;
  messagesScanned: number;
  sessionsFailed: number;
  sessionsDeferred: number;
  skippedVoiceMessages: number;
  totalNewMessages: number;
  error: string | null;
  /** True when the model rejected image input during this run. */
  visionUnsupported?: boolean;
  /** Bounded error classification from core (e.g. `vision_unsupported`). */
  errorCode?: string;
  at: string;
}

export interface FloatPrefs {
  pinned: boolean;
  opacity: number;
  zoom: number;
}

export type UndoEntry =
  | {
      id: string;
      opId: string;
      label: string;
      kind: 'patch';
      taskId: string;
      patch: UpdateTaskInput;
      armedAt: number;
      expiresAt: number;
    }
  | {
      id: string;
      opId: string;
      label: string;
      kind: 'restore';
      snapshots: TaskRestoreInput[];
      armedAt: number;
      expiresAt: number;
    }
  | {
      id: string;
      opId: string;
      label: string;
      kind: 'bulk-status';
      previous: Array<{ id: string; status: TaskStatus }>;
      armedAt: number;
      expiresAt: number;
    }
  | {
      id: string;
      opId: string;
      label: string;
      kind: 'dismiss';
      operationId: string;
      taskId: string;
      feedbackId: string;
      feedbackRevision: number;
      armedAt: number;
      expiresAt: number;
      durationMs: number;
      /** True once the linked feedback was modified; undo requires explicit click. */
      conflict?: boolean;
    };

type UndoEntryInput =
  | { label: string; kind: 'patch'; taskId: string; patch: UpdateTaskInput }
  | { label: string; kind: 'restore'; snapshots: TaskRestoreInput[] }
  | { label: string; kind: 'bulk-status'; previous: Array<{ id: string; status: TaskStatus }> }
  | {
      label: string;
      kind: 'dismiss';
      operationId: string;
      taskId: string;
      feedbackId: string;
      feedbackRevision: number;
      armedAt?: number;
      expiresAt: number;
      durationMs: number;
    };

export interface DismissFeedbackSubmitInput {
  reason: string;
  contextMode: DismissContextMode;
  expectedTaskRevision: string;
  expectedContextDigest?: string;
  includeLegacyContext?: boolean;
  muteChat?: boolean;
  noiseKeyword?: string;
  requestId?: string;
  initialAccount?: string;
}

export interface DismissFeedbackSubmitOutcome {
  ok: boolean;
  operationState?: 'committed' | 'undone';
  result?: DismissWithFeedbackResult;
  error?: CoreApiError;
  code?: string;
  message?: string;
  requestId: string;
  rttMs?: number;
  durationMs?: number;
}

export interface DismissNoiseOptions {
  muteChat?: boolean;
  noiseKeyword?: string;
}

export interface ChatHistoryTarget {
  talker: string;
  talkerName: string;
  anchorSeq?: number;
  title?: string;
}

export interface AppStoreData {
  route: RouteName;
  providerMode: ApiMode;
  previewEnabled: boolean;
  previewToggleAllowed: boolean;
  hostStatus: CoreHostStatus | null;
  connected: boolean;
  connectionError: string | null;
  bootstrapped: boolean;
  loading: boolean;

  health: HealthResponse | null;
  config: CoreConfig | null;
  wechat: WechatStatus | null;
  tasks: Task[];
  /** Full-DB done count from `GET /v1/tasks` (`done_total`), or null when unavailable. */
  doneTotal: number | null;
  sort: SortMode;
  activeView: ActiveView;
  settingsSection: SettingsSection;
  filter: TaskFilter;
  syncRuns: SyncRun[];
  syncing: boolean;
  syncProgress: SyncProgressState | null;
  lastSyncSummary: LastSyncSummary | null;
  /** Active sessions deferred from the latest sync run / health snapshot. */
  deferredSessions: number;
  updatingIds: Record<string, boolean>;
  creatingTask: boolean;
  clearingDone: boolean;
  savingConfig: boolean;
  syncingReminders: boolean;
  testingLlm: boolean;
  llmTest: LlmTestResult | null;
  wechatBusy: boolean;
  bulkBusy: boolean;
  undoing: boolean;
  undoEntry: UndoEntry | null;
  /** Stable snapshot of the feedback list/count for the current account. */
  feedbackItems: DismissFeedbackItem[];
  feedbackTotal: number;
  feedbackTalks: DismissFeedbackTalk[];
  feedbackLoading: boolean;
  feedbackError: string | null;
  feedbackQuery: string;
  feedbackTalker: string;
  feedbackOffset: number;
  feedbackLimit: number;
  feedbackDetailId: string | null;
  feedbackDetail: DismissFeedbackItem | null;
  feedbackDetailLoading: boolean;
  feedbackDetailError: string | null;
  feedbackManagerOpen: boolean;
  feedbackAccountKey: string;
  /** Monotonic account generation; increments on every real account identity change (including A -> empty -> A). */
  feedbackAccountGen: number;
  /** Explicit cleared-account state: never fall back to stale health/previous account values. */
  feedbackAccountCleared: boolean;
  feedbackVersion: number;
  contextTask: Task | null;
  /** Read-only chat search modal (`查聊天`) visibility. */
  chatSearchOpen: boolean;
  /** Read-only chat history transcript target (dual-mode `TaskContextModal`). */
  contextHistoryTarget: ChatHistoryTarget | null;
  wechatSessions: WechatSession[];
  sessionsAvailable: boolean;
  sessionsLoading: boolean;
  sessionsError: string | null;
  sendingTestNotification: boolean;

  toasts: Toast[];
  offlineBannerDismissed: boolean;
  floatPinned: boolean;
  floatVisible: boolean;
  pillVisible: boolean;
  floatOpacity: number;
  floatZoom: number;
  composerFocusTick: number;
}

export interface AppStoreActions {
  bootstrap(force?: boolean): Promise<void>;
  refreshAll(): Promise<void>;
  refreshTasks(): Promise<void>;
  refreshHealth(): Promise<void>;
  refreshConfig(expectedAccount?: string): Promise<void>;
  refreshWechat(): Promise<void>;
  refreshSyncRuns(): Promise<void>;
  handleCoreEvent(event: CoreEvent): void;
  setPreviewMode(enabled: boolean): Promise<void>;
  setRoute(route: RouteName): void;
  setActiveView(view: ActiveView): void;
  setSettingsSection(section: SettingsSection): void;
  openSettings(section?: SettingsSection): void;
  focusComposer(): void;
  setSort(sort: SortMode): void;
  setQuickView(view: QuickView): void;
  setPlatform(platform: 'all' | TaskPlatform): void;
  setChatFilter(chat: string | null): void;
  setSearchQuery(q: string): void;
  resetFilter(): void;
  createTask(input: { title: string; detail?: string; priority?: TaskPriority; deadlineRaw?: string }): Promise<boolean>;
  updateTask(id: string, patch: UpdateTaskInput): Promise<boolean>;
  toggleTaskStatus(id: string): Promise<boolean>;
  setTaskPriority(id: string, priority: TaskPriority): Promise<boolean>;
  deleteTask(id: string): Promise<boolean>;
  clearDone(): Promise<number>;
  bulkTasks(ids: string[], action: BulkTaskAction): Promise<boolean>;
  dismissTaskAsNoise(id: string, options?: DismissNoiseOptions): Promise<boolean>;
  dismissTaskWithFeedback(id: string, input: DismissFeedbackSubmitInput): Promise<DismissFeedbackSubmitOutcome>;
  getTaskDismissContext(
    taskId: string,
    options?: { expectedAccount?: string },
  ): Promise<TaskDismissContextPreview>;
  openFeedbackManager(): void;
  closeFeedbackManager(): void;
  refreshFeedbackList(params?: { q?: string; talker?: string; offset?: number; limit?: number }): Promise<void>;
  openFeedbackDetail(id: string): Promise<void>;
  refreshFeedbackDetail(id?: string): Promise<DismissFeedbackItem | null>;
  closeFeedbackDetail(): void;
  updateDismissFeedback(id: string, input: { reason: string; revision: number }): Promise<DismissFeedbackItem>;
  deleteDismissFeedback(id: string, revision: number): Promise<{ ok: boolean; deleted: boolean; id: string }>;
  getDismissFeedbackRecapturePreview(id: string): Promise<DismissFeedbackRecapturePreview>;
  recaptureDismissFeedback(
    id: string,
    input: { revision: number; expected_context_digest: string; include_legacy_context?: boolean },
  ): Promise<DismissFeedbackRecaptureResult>;
  copyDailyDigest(): Promise<boolean>;
  undoLast(options?: { keepFeedback?: boolean }): Promise<boolean>;
  clearUndo(): void;
  runSync(mode: 'incremental' | 'rescan', lookbackHours?: number): Promise<boolean>;
  decryptWechat(force?: boolean): Promise<boolean>;
  importLegacyKeys(): Promise<boolean>;
  addWechatKey(keyHex: string, wxid?: string): Promise<{ ok: boolean; message: string }>;
  setWechatImageKey(aesKey: string, wxid?: string): Promise<{ ok: boolean; message: string }>;
  autoDeriveWechatImageKey(wxid?: string): Promise<{ ok: boolean; message: string }>;
  saveConfig(update: ConfigUpdate): Promise<CoreConfig | null>;
  syncReminders(options?: RemindersSyncOptions): Promise<RemindersSyncResult | false | null>;
  testLlm(): Promise<LlmTestResult | null>;
  refreshWechatSessions(params?: { limit?: number; q?: string; groupsOnly?: boolean }): Promise<void>;
  openTaskContext(task: Task): void;
  openChatSearch(): void;
  closeChatSearch(): void;
  openChatHistory(target: ChatHistoryTarget): void;
  closeTaskContext(): void;
  sendTestNotification(): Promise<boolean>;
  pushToast(kind: ToastKind, text: string): void;
  dismissToast(id: string): void;
  dismissOfflineBanner(): void;
  windowShow(label: RouteName): Promise<void>;
  windowHide(label: RouteName): Promise<void>;
  windowMinimize(label: RouteName): Promise<void>;
  windowToggleMaximize(label: RouteName): Promise<void>;
  windowCloseOrHide(label: RouteName): Promise<void>;
  openFloat(): Promise<void>;
  hideFloat(): Promise<void>;
  toggleFloat(): Promise<void>;
  togglePill(): Promise<void>;
  showPill(): Promise<void>;
  hidePill(): Promise<void>;
  openMain(): Promise<void>;
  restoreFromPill(): Promise<void>;
  setFloatPinned(pinned: boolean): Promise<void>;
  setFloatOpacity(opacity: number): void;
  setFloatZoom(zoom: number): void;
}

export type AppStore = AppStoreData & AppStoreActions;

const PREFS_KEY = 'wx-todo-studio:float-prefs';
const DEFAULT_PREFS: FloatPrefs = { pinned: true, opacity: 1, zoom: 1 };

export function parseRouteHash(hash: string): RouteName | null {
  const match = /^#\/?([a-zA-Z]+)/.exec(hash);
  const name = match?.[1]?.toLowerCase();
  if (name === 'main' || name === 'float' || name === 'pill') return name;
  return null;
}

export function detectInitialRoute(): RouteName {
  if (typeof window !== 'undefined') {
    const fromHash = parseRouteHash(window.location.hash);
    if (fromHash) return fromHash;
  }
  try {
    if (isTauriRuntime()) {
      const label = getCurrentWindow().label;
      if (label === 'main' || label === 'float' || label === 'pill') return label;
    }
  } catch {
    // ignore — fall back to main
  }
  return 'main';
}

export function clampOpacity(value: number): number {
  if (!Number.isFinite(value)) return 1;
  return Math.round(Math.min(1, Math.max(0.85, value)) * 100) / 100;
}

export function clampZoom(value: number): number {
  if (!Number.isFinite(value)) return 1;
  return Math.round(Math.min(1.25, Math.max(0.85, value)) * 100) / 100;
}

function loadFloatPrefs(): FloatPrefs {
  try {
    if (typeof localStorage === 'undefined') return { ...DEFAULT_PREFS };
    const raw = localStorage.getItem(PREFS_KEY);
    if (!raw) return { ...DEFAULT_PREFS };
    const parsed: unknown = JSON.parse(raw);
    if (!isRecord(parsed)) return { ...DEFAULT_PREFS };
    return {
      pinned: typeof parsed.pinned === 'boolean' ? parsed.pinned : DEFAULT_PREFS.pinned,
      opacity: typeof parsed.opacity === 'number' ? clampOpacity(parsed.opacity) : DEFAULT_PREFS.opacity,
      zoom: typeof parsed.zoom === 'number' ? clampZoom(parsed.zoom) : DEFAULT_PREFS.zoom,
    };
  } catch {
    return { ...DEFAULT_PREFS };
  }
}

function saveFloatPrefs(prefs: FloatPrefs): void {
  try {
    if (typeof localStorage !== 'undefined') localStorage.setItem(PREFS_KEY, JSON.stringify(prefs));
  } catch {
    // ignore storage failures
  }
}

function createInitialData(): AppStoreData {
  const prefs = loadFloatPrefs();
  const mode = resolveInitialMode();
  return {
    route: detectInitialRoute(),
    providerMode: mode,
    previewEnabled: mode === 'mock',
    previewToggleAllowed: canTogglePreview(),
    hostStatus: null,
    connected: false,
    connectionError: null,
    bootstrapped: false,
    loading: false,
    health: null,
    config: null,
    wechat: null,
    tasks: [],
    doneTotal: null,
    sort: 'smart',
    activeView: 'tasks',
    settingsSection: 'wechat',
    filter: { ...DEFAULT_TASK_FILTER },
    syncRuns: [],
    syncing: false,
    syncProgress: null,
    lastSyncSummary: null,
    deferredSessions: 0,
    updatingIds: {},
    creatingTask: false,
    clearingDone: false,
    savingConfig: false,
    syncingReminders: false,
    testingLlm: false,
    llmTest: null,
    wechatBusy: false,
    bulkBusy: false,
    undoing: false,
    undoEntry: null,
    feedbackItems: [],
    feedbackTotal: 0,
    feedbackTalks: [],
    feedbackLoading: false,
    feedbackError: null,
    feedbackQuery: '',
    feedbackTalker: '',
    feedbackOffset: 0,
    feedbackLimit: 10,
    feedbackDetailId: null,
    feedbackDetail: null,
    feedbackDetailLoading: false,
    feedbackDetailError: null,
    feedbackManagerOpen: false,
    feedbackAccountKey: '',
    feedbackAccountGen: 0,
    feedbackAccountCleared: false,
    feedbackVersion: 0,
    contextTask: null,
    chatSearchOpen: false,
    contextHistoryTarget: null,
    wechatSessions: [],
    sessionsAvailable: true,
    sessionsLoading: false,
    sessionsError: null,
    sendingTestNotification: false,
    toasts: [],
    offlineBannerDismissed: false,
    floatPinned: prefs.pinned,
    floatVisible: false,
    pillVisible: true,
    floatOpacity: prefs.opacity,
    floatZoom: prefs.zoom,
    composerFocusTick: 0,
  };
}

// Module-scoped runtime handles (never part of React state).
let unsubscribeEvents: (() => void) | null = null;
let bootstrapPromise: Promise<void> | null = null;
/**
 * Provider generation: incremented ONLY on a real provider switch or reset,
 * never by same-provider bootstrap() retries. Async mutations/fetches guard
 * against this so provider switches drop stale results.
 */
let providerGen = 0;
/**
 * Bootstrap generation: incremented on every bootstrap() run plus provider
 * switches/resets to guard overlapping bootstrap/refresh work.
 */
let bootstrapGen = 0;
/** Independent monotonic counter for refreshWechatSessions() requests. */
let sessionsReqGen = 0;
let pollTimer: ReturnType<typeof setTimeout> | null = null;
let toastSeq = 0;
/** Session-level dedupe memory: each alert task notifies at most once. */
const alertedTaskIds = new Set<string>();

function dispatchSyncAlerts(alertTasks: readonly SyncAlertTask[]): void {
  if (alertTasks.length === 0) return;
  const fresh: SyncAlertTask[] = [];
  for (const alert of alertTasks) {
    if (alertedTaskIds.has(alert.id)) continue;
    alertedTaskIds.add(alert.id);
    fresh.push(alert);
  }
  if (fresh.length === 0) return;
  const payload = buildSyncAlertNotification(fresh);
  if (!payload.title || !payload.body) return;
  void notifyDesktop(payload.title, payload.body);
}

let undoSeq = 0;
let undoTimer: ReturnType<typeof setTimeout> | null = null;
const UNDO_TTL_MS = 8_000;

/** Per-resource request versions: stale responses never overwrite newer state. */
const resourceVersions = { tasks: 0, config: 0, health: 0, wechat: 0, runs: 0, feedback: 0 };
/** Feedback query/detail/account generations guard stale responses. */
let feedbackListGen = 0;
let feedbackDetailGen = 0;
let feedbackAccountGen = 0;
let feedbackAccountKeyModule = '';
/** Monotonic authoritative config version; every applied SSE/GET/PUT refresh advances it. */
let configAuthorityVersion = 0;
/** Latest complete normalized config snapshot used to merge partial SSE payloads. */
let latestCompleteConfig: CoreConfig | null = null;
/** Monotonic epoch incremented only after a successful PUT /v1/config. */
let configEpoch = 0;
/** Shared monotonic initiation sequence across config GET and PUT operations. */
let configOpSeq = 0;
let configSaveSeq = 0;
type DeferredConfigRead = {
  pGen: number;
  generation: number;
  aGen: number;
  token: number;
  startedEpoch: number;
  seq: number;
  value: CoreConfig;
  expectedAccount?: string;
};
let pendingConfigSave: {
  pGen: number;
  seq: number;
  expectedAccount: string;
  update: ConfigUpdate;
  selfAccountGen: number | null;
  startAuthorityVersion: number;
  selfAuthorityVersion: number | null;
  observedSnapshot: CoreConfig | null;
  observedRawEvent: Record<string, unknown> | null;
  deferredRead: DeferredConfigRead | null;
} | null = null;
let tasksReloadAccountGen = -1;
let visibilityListenerBound = false;
let feedbackOpSeq = 0;
/** Terminal run IDs already toasted/recorded (SSE + polling reconciliation dedupe). */
const completedRunIds = new Set<string>();
let pollingRunId: string | null = null;

function bumpResourceVersion(resource: keyof typeof resourceVersions): number {
  resourceVersions[resource] += 1;
  return resourceVersions[resource];
}

function isLatestResourceVersion(resource: keyof typeof resourceVersions, version: number): boolean {
  return resourceVersions[resource] === version;
}

function bumpAllResourceVersions(): void {
  resourceVersions.tasks += 1;
  resourceVersions.config += 1;
  resourceVersions.health += 1;
  resourceVersions.wechat += 1;
  resourceVersions.runs += 1;
  resourceVersions.feedback += 1;
}

function bumpProviderGeneration(): number {
  providerGen += 1;
  return providerGen;
}

function bumpBootstrapGeneration(): number {
  bootstrapGen += 1;
  bootstrapPromise = null;
  return bootstrapGen;
}

function bumpProviderAndBootstrapGenerations(): number {
  const pGen = bumpProviderGeneration();
  bumpBootstrapGeneration();
  return pGen;
}

function isCurrentProviderGeneration(seq: number): boolean {
  return seq === providerGen;
}

function isCurrentBootstrapGeneration(seq: number): boolean {
  return seq === bootstrapGen;
}

function clearUndoTimer(): void {
  if (undoTimer !== null) {
    clearTimeout(undoTimer);
    undoTimer = null;
  }
}

function stopPolling(): void {
  if (pollTimer !== null) {
    clearTimeout(pollTimer);
    pollTimer = null;
  }
  pollingRunId = null;
}

function stopEventSubscription(): void {
  if (unsubscribeEvents) {
    try {
      unsubscribeEvents();
    } catch {
      // ignore
    }
    unsubscribeEvents = null;
  }
}

function strOf(value: unknown, fallback = ''): string {
  return typeof value === 'string' ? value : fallback;
}

function normalizeProgressPayload(payload: unknown): SyncProgressState {
  const info = normalizeSyncProgress(payload);
  return {
    runId: info.runId,
    phase: info.phase,
    message: info.message || progressMessageForPhase(info.phase),
    current: info.current,
    total: info.total,
    percent: info.percent,
    sessionsDone: info.sessionsDone,
    sessionsTotal: info.sessionsTotal,
    sessionsFailed: info.sessionsFailed,
    tasksCreated: info.tasksCreated,
    totalNewMessages: info.totalNewMessages,
  };
}

function makeProgress(
  runId: string,
  phase: string,
  message: string,
  percent = 0,
): SyncProgressState {
  return {
    runId,
    phase,
    message,
    current: 0,
    total: 0,
    percent,
    sessionsDone: 0,
    sessionsTotal: 0,
    sessionsFailed: 0,
    tasksCreated: 0,
    totalNewMessages: 0,
  };
}

const VISION_UNSUPPORTED_TOAST_TEXT =
  '当前模型不支持图片输入，请在「AI 引擎」关闭「识别聊天图片」或指定独立识图模型';

function visionErrorFlags(source: { visionUnsupported?: boolean; errorCode?: string }): {
  visionUnsupported?: boolean;
  errorCode?: string;
} {
  const flags: { visionUnsupported?: boolean; errorCode?: string } = {};
  if (source.visionUnsupported === true) flags.visionUnsupported = true;
  const code = source.errorCode?.trim();
  if (code) flags.errorCode = code;
  return flags;
}

function isVisionUnsupportedSummary(summary: LastSyncSummary): boolean {
  if (summary.visionUnsupported === true) return true;
  if ((summary.errorCode ?? '').trim().toLowerCase() === 'vision_unsupported') return true;
  const error = (summary.error ?? '').toLowerCase();
  return error.includes('vision_unsupported') || error.includes('不支持图片输入');
}

function summaryFromRun(run: SyncRun): LastSyncSummary {
  return {
    runId: run.id,
    mode: run.mode,
    status: run.status,
    tasksCreated: run.tasksCreated,
    tasksUpdated: run.tasksUpdated,
    sessionsScanned: run.sessionsScanned,
    messagesScanned: run.messagesScanned,
    sessionsFailed: run.sessionsFailed ?? 0,
    sessionsDeferred: run.sessionsDeferred ?? 0,
    skippedVoiceMessages: run.skippedVoiceMessages ?? 0,
    totalNewMessages: run.totalNewMessages ?? run.messagesScanned,
    error: run.error,
    ...visionErrorFlags(run),
    at: run.finishedAt ?? run.startedAt ?? new Date().toISOString(),
  };
}

function isFailedSyncStatus(status: string, error: string | null): boolean {
  const normalized = status.trim().toLowerCase();
  return normalized === 'failed' || normalized === 'error' || (error !== null && error.trim() !== '');
}

function syncToastFor(summary: LastSyncSummary, status = 'completed'): { kind: ToastKind; text: string } {
  if (isVisionUnsupportedSummary(summary)) {
    return { kind: 'error', text: VISION_UNSUPPORTED_TOAST_TEXT };
  }
  if (isFailedSyncStatus(status, summary.error)) {
    const detail =
      summary.error?.trim() ||
      (summary.sessionsFailed > 0 ? `${summary.sessionsFailed} 个会话处理失败` : '未知错误');
    return { kind: 'error', text: `同步失败：${detail}` };
  }
  if (summary.sessionsFailed > 0) {
    if (summary.sessionsDeferred > 0) {
      return {
        kind: 'warn',
        text: `同步完成：新增 ${summary.tasksCreated} 条待办（${summary.sessionsFailed} 个会话失败，${summary.sessionsDeferred} 个待后续补扫）`,
      };
    }
    return {
      kind: 'warn',
      text: `同步完成 · 新增 ${summary.tasksCreated} 条待办 · ${summary.sessionsFailed} 个会话失败`,
    };
  }
  if (summary.sessionsDeferred > 0) {
    return {
      kind: 'info',
      text: `同步完成：新增 ${summary.tasksCreated} 条待办，已扫描 ${summary.sessionsScanned} 个会话，另有 ${summary.sessionsDeferred} 个活跃会话待后续补扫`,
    };
  }
  return { kind: 'success', text: `同步完成 · 新增 ${summary.tasksCreated} 条待办` };
}

/** Adjust the known full-DB done count for local single-task mutations, clamped >= 0. */
function adjustDoneTotal(doneTotal: number | null, delta: number): number | null {
  if (typeof doneTotal !== 'number' || !Number.isFinite(doneTotal) || delta === 0) return doneTotal;
  return Math.max(0, doneTotal + delta);
}

function progressMessageForPhase(phase: string): string {
  switch (phase) {
    case 'discover':
      return '正在读取微信本地会话…';
    case 'extract':
      return '正在用 AI 提取待办与截止时间…';
    case 'merge':
      return '正在去重并写入待办清单…';
    case 'start':
      return '正在启动同步任务…';
    default:
      return '正在同步微信群消息…';
  }
}

function pickLatestFinishedRun(runs: SyncRun[]): SyncRun | null {
  const timestamp = (run: SyncRun): number => {
    const value = run.finishedAt ?? run.startedAt;
    if (!value) return 0;
    const parsed = new Date(value).getTime();
    return Number.isNaN(parsed) ? 0 : parsed;
  };
  const finished = runs.filter((run) => run.status === 'completed' || run.status === 'failed' || run.status === 'error');
  if (finished.length === 0) return runs[0] ?? null;
  return [...finished].sort((a, b) => timestamp(b) - timestamp(a))[0] ?? null;
}


const CONFIG_UPDATE_RAW_KEYS: Record<string, readonly string[]> = {
  enabled: ['enabled', 'sync_enabled'],
  backend: ['backend', 'llm_backend'],
  model: ['model', 'llm_model'],
  base_url: ['base_url', 'baseUrl', 'llmBaseUrl', 'llm_base_url'],
  interval_minutes: ['interval_minutes', 'intervalMinutes', 'sync_interval_minutes'],
  quiet_hours_start: ['quiet_hours_start', 'quietHoursStart'],
  quiet_hours_end: ['quiet_hours_end', 'quietHoursEnd'],
  max_sessions: ['max_sessions', 'maxSessions'],
  watch_sessions: ['watch_sessions', 'watchSessions'],
  ignore_sessions: ['ignore_sessions', 'ignoreSessions'],
  selfAliases: ['self_aliases', 'selfAliases'],
  mentionOnlySessions: ['mention_only_sessions', 'mentionOnlySessions'],
  notifications_enabled: ['notifications_enabled', 'notificationsEnabled'],
  extract_strictness: ['extract_strictness', 'extractStrictness'],
  noise_keywords: ['noise_keywords', 'noiseKeywords'],
  vision_enabled: ['vision_enabled', 'visionEnabled'],
  vision_model: ['vision_model', 'visionModel'],
  vision_max_images_per_sync: ['vision_max_images_per_sync', 'visionMaxImagesPerSync'],
  reminders_enabled: ['reminders_enabled', 'remindersEnabled'],
  reminders_list_name: ['reminders_list_name', 'remindersListName'],
  attachment_extract_enabled: ['attachment_extract_enabled', 'attachmentExtractEnabled'],
  selfRoleProfile: ['self_role_profile', 'selfRoleProfile'],
  wechat_account: ['wechat_account', 'wechatAccount'],
};

const CONFIG_SNAPSHOT_RAW_KEYS: ReadonlyArray<{
  raw: readonly string[];
  config: keyof CoreConfig;
  update?: string;
}> = [
  { raw: ['enabled', 'sync_enabled'], config: 'enabled', update: 'enabled' },
  { raw: ['backend', 'llm_backend'], config: 'backend', update: 'backend' },
  { raw: ['model', 'llm_model'], config: 'model', update: 'model' },
  { raw: ['base_url', 'baseUrl', 'llmBaseUrl', 'llm_base_url'], config: 'baseUrl', update: 'base_url' },
  { raw: ['interval_minutes', 'intervalMinutes', 'sync_interval_minutes'], config: 'intervalMinutes', update: 'interval_minutes' },
  { raw: ['quiet_hours_start', 'quietHoursStart'], config: 'quietHoursStart', update: 'quiet_hours_start' },
  { raw: ['quiet_hours_end', 'quietHoursEnd'], config: 'quietHoursEnd', update: 'quiet_hours_end' },
  { raw: ['max_sessions', 'maxSessions'], config: 'maxSessions', update: 'max_sessions' },
  { raw: ['watch_sessions', 'watchSessions'], config: 'watchSessions', update: 'watch_sessions' },
  { raw: ['ignore_sessions', 'ignoreSessions'], config: 'ignoreSessions', update: 'ignore_sessions' },
  { raw: ['self_aliases', 'selfAliases'], config: 'selfAliases', update: 'selfAliases' },
  { raw: ['mention_only_sessions', 'mentionOnlySessions'], config: 'mentionOnlySessions', update: 'mentionOnlySessions' },
  { raw: ['notifications_enabled', 'notificationsEnabled'], config: 'notificationsEnabled', update: 'notifications_enabled' },
  { raw: ['extract_strictness', 'extractStrictness'], config: 'extractStrictness', update: 'extract_strictness' },
  { raw: ['noise_keywords', 'noiseKeywords'], config: 'noiseKeywords', update: 'noise_keywords' },
  { raw: ['api_key_set', 'apiKeySet'], config: 'apiKeySet' },
  { raw: ['api_key_masked', 'apiKeyMasked'], config: 'apiKeyMasked' },
  { raw: ['vision_enabled', 'visionEnabled'], config: 'visionEnabled', update: 'vision_enabled' },
  { raw: ['vision_model', 'visionModel'], config: 'visionModel', update: 'vision_model' },
  { raw: ['vision_max_images_per_sync', 'visionMaxImagesPerSync'], config: 'visionMaxImagesPerSync', update: 'vision_max_images_per_sync' },
  { raw: ['reminders_enabled', 'remindersEnabled'], config: 'remindersEnabled', update: 'reminders_enabled' },
  { raw: ['reminders_list_name', 'remindersListName'], config: 'remindersListName', update: 'reminders_list_name' },
  { raw: ['attachment_extract_enabled', 'attachmentExtractEnabled'], config: 'attachmentExtractEnabled', update: 'attachment_extract_enabled' },
  { raw: ['self_role_profile', 'selfRoleProfile'], config: 'selfRoleProfile', update: 'selfRoleProfile' },
  { raw: ['wechat_account', 'wechatAccount'], config: 'wechatAccount', update: 'wechat_account' },
];

function configEventFieldCount(raw: Record<string, unknown>): number {
  let count = 0;
  for (const field of CONFIG_SNAPSHOT_RAW_KEYS) {
    if (field.raw.some((key) => key in raw)) count += 1;
  }
  return count;
}

function isFullConfigEventPayload(raw: Record<string, unknown>): boolean {
  const hasFullMarkers =
    ('llm_backend' in raw && 'llm_model' in raw) ||
    ('enabled' in raw && 'backend' in raw && 'model' in raw);
  const hasNoiseKeywords = 'noise_keywords' in raw || 'noiseKeywords' in raw;
  return hasFullMarkers && hasNoiseKeywords && configEventFieldCount(raw) >= 8;
}

/**
 * Normalize any config.changed payload through normalizeConfig. A partial SSE
 * payload (for example only wechat_account) is merged over the latest complete
 * normalized snapshot so existing fields such as noiseKeywords are preserved
 * and integer quiet hours become canonical HH:00 strings.
 */
function mergeConfigEventPayload(
  raw: Record<string, unknown>,
  base: CoreConfig | null,
): { config: CoreConfig | null; full: boolean; accountFieldPresent: boolean } {
  const full = isFullConfigEventPayload(raw);
  const accountFieldPresent = 'wechat_account' in raw || 'wechatAccount' in raw;
  const fieldPresent = configEventFieldCount(raw) > 0;
  if (!base) {
    return { config: full ? normalizeConfig(raw) : null, full, accountFieldPresent };
  }
  if (!fieldPresent && !full) {
    return { config: null, full, accountFieldPresent };
  }
  const normalizedRaw = normalizeConfig(raw);
  const merged: CoreConfig = {
    ...base,
    watchSessions: [...base.watchSessions],
    ignoreSessions: [...base.ignoreSessions],
    selfAliases: [...base.selfAliases],
    mentionOnlySessions: [...base.mentionOnlySessions],
    noiseKeywords: [...base.noiseKeywords],
  };
  for (const field of CONFIG_SNAPSHOT_RAW_KEYS) {
    if (!field.raw.some((key) => key in raw)) continue;
    if (field.config === 'wechatAccount') {
      if (normalizedRaw.wechatAccount !== undefined) merged.wechatAccount = normalizedRaw.wechatAccount;
      else delete merged.wechatAccount;
      continue;
    }
    (merged as unknown as Record<string, unknown>)[field.config] = normalizedRaw[field.config];
  }
  if (full && !accountFieldPresent) {
    delete merged.wechatAccount;
  }
  return { config: merged, full, accountFieldPresent };
}

/**
 * Hold a GET initiated before the active PUT (seq < pending.seq) so it cannot
 * advance the PUT's conflict baseline. It is restored only if that PUT fails
 * and discarded once the PUT succeeds.
 */
function bufferDeferredConfigRead(entry: DeferredConfigRead): void {
  const pending = pendingConfigSave;
  if (!pending || pending.pGen !== entry.pGen) return;
  if (entry.startedEpoch !== configEpoch || entry.seq >= pending.seq) return;
  if (pending.deferredRead === null || entry.seq > pending.deferredRead.seq) {
    pending.deferredRead = entry;
  }
}

/** Merge only the raw fields actually delivered by a partial config event. */
function mergeRawConfigEventFields(
  base: Record<string, unknown> | null,
  incoming: Record<string, unknown>,
): Record<string, unknown> {
  const merged: Record<string, unknown> = base ? { ...base } : {};
  const knownKeys = new Set<string>();
  for (const field of CONFIG_SNAPSHOT_RAW_KEYS) {
    for (const key of field.raw) knownKeys.add(key);
    if (!field.raw.some((key) => key in incoming)) continue;
    for (const key of field.raw) delete merged[key];
    for (const key of field.raw) {
      if (key in incoming) merged[key] = incoming[key];
    }
  }
  for (const [key, value] of Object.entries(incoming)) {
    if (!knownKeys.has(key)) merged[key] = value;
  }
  return merged;
}

function normalizeComparableList(value: unknown): string[] | null {
  if (Array.isArray(value)) {
    return value
      .map((item) => (typeof item === 'string' ? item.trim() : String(item).trim()))
      .filter((item) => item !== '');
  }
  if (typeof value === 'string') {
    return value
      .split(/[,，\n]/)
      .map((item) => item.trim())
      .filter((item) => item !== '');
  }
  return null;
}

function configFieldValuesAgree(actual: unknown, expected: unknown): boolean {
  if (Array.isArray(expected)) {
    const actualList = normalizeComparableList(actual);
    const expectedList = normalizeComparableList(expected);
    if (!actualList || !expectedList || actualList.length !== expectedList.length) return false;
    return actualList.every((item, index) => item === expectedList[index]);
  }
  if (typeof expected === 'string') {
    return typeof actual === 'string' && actual.trim() === expected.trim();
  }
  if (typeof expected === 'number') {
    const actualNum = typeof actual === 'number' ? actual : Number(actual);
    return Number.isFinite(actualNum) && actualNum === expected;
  }
  if (typeof expected === 'boolean') {
    if (typeof actual === 'boolean') return actual === expected;
    if (actual === 'true') return expected;
    if (actual === 'false') return !expected;
    return false;
  }
  return String(actual) === String(expected);
}

function normalizeConfigTimeField(field: string, value: unknown): string {
  if (field === 'quiet_hours_start') {
    return normalizeConfig({ quiet_hours_start: value }).quietHoursStart;
  }
  return normalizeConfig({ quiet_hours_end: value }).quietHoursEnd;
}

/** Compare every scalar/array field present in both a config payload and a pending save update. */
function configPayloadAgreesWithUpdate(raw: Record<string, unknown>, update: ConfigUpdate): boolean {
  for (const [field, keys] of Object.entries(CONFIG_UPDATE_RAW_KEYS)) {
    const expected = (update as Record<string, unknown>)[field];
    if (expected === undefined) continue;
    for (const key of keys) {
      if (!(key in raw)) continue;
      const actual = raw[key];
      if (field === 'quiet_hours_start' || field === 'quiet_hours_end') {
        if (actual === undefined || actual === null) return false;
        if (normalizeConfigTimeField(field, actual) !== normalizeConfigTimeField(field, expected)) {
          return false;
        }
        continue;
      }
      if (!configFieldValuesAgree(actual, expected)) return false;
    }
  }
  return true;
}

/** Compare fields present in an authoritative raw config payload against a normalized snapshot. */
function configPayloadAgreesWithConfig(raw: Record<string, unknown>, config: CoreConfig): boolean {
  for (const field of CONFIG_SNAPSHOT_RAW_KEYS) {
    let actual: unknown;
    let found = false;
    for (const key of field.raw) {
      if (key in raw) {
        actual = raw[key];
        found = true;
        break;
      }
    }
    if (!found) continue;
    if (field.config === 'wechatAccount') {
      const actualAccount = typeof actual === 'string' ? actual.trim() : '';
      const expectedAccount = (config.wechatAccount ?? '').trim();
      if (actualAccount !== expectedAccount) return false;
      continue;
    }
    if (field.config === 'quietHoursStart' || field.config === 'quietHoursEnd') {
      const timeField = field.config === 'quietHoursStart' ? 'quiet_hours_start' : 'quiet_hours_end';
      if (actual === undefined || actual === null) return false;
      if (normalizeConfigTimeField(timeField, actual) !== normalizeConfigTimeField(timeField, config[field.config])) {
        return false;
      }
      continue;
    }
    if (!configFieldValuesAgree(actual, config[field.config])) return false;
  }
  return true;
}

function configSnapshotsAgree(a: CoreConfig, b: CoreConfig): boolean {
  for (const field of CONFIG_SNAPSHOT_RAW_KEYS) {
    if (field.config === 'wechatAccount') {
      if ((a.wechatAccount ?? '').trim() !== (b.wechatAccount ?? '').trim()) return false;
      continue;
    }
    if (!configFieldValuesAgree(a[field.config], b[field.config])) return false;
  }
  return true;
}

/**
 * Advance the authoritative config version for every applied SSE/GET/PUT
 * refresh. When the snapshot matches the in-flight save update/account, record
 * it as that save's self-acknowledged version so its own response can still be
 * applied safely without letting a late response overwrite newer config.
 */
function recordConfigAuthorityRefresh(options: {
  pGen: number;
  account: string;
  value?: CoreConfig | null;
  raw?: Record<string, unknown> | null;
}): number {
  configAuthorityVersion += 1;
  const version = configAuthorityVersion;
  const pending = pendingConfigSave;
  if (!pending || pending.pGen !== options.pGen) return version;
  if (pending.expectedAccount !== options.account.trim()) return version;
  const agrees =
    options.value !== undefined && options.value !== null
      ? configPayloadAgreesWithUpdate(options.value as unknown as Record<string, unknown>, pending.update)
      : options.raw
        ? configPayloadAgreesWithUpdate(options.raw, pending.update)
        : false;
  // Record only fields actually delivered by the server. The latest full
  // snapshot (or accumulated partial fields) constrains any later PUT response
  // even when a partial SSE temporarily makes the latest authority self-ack.
  if (options.value !== undefined && options.value !== null) {
    pending.observedSnapshot = options.value;
    pending.observedRawEvent = null;
  } else if (options.raw) {
    if (pending.observedSnapshot !== null) {
      const mergedEvidence = mergeConfigEventPayload(options.raw, pending.observedSnapshot).config;
      if (mergedEvidence) pending.observedSnapshot = mergedEvidence;
    } else {
      pending.observedRawEvent = mergeRawConfigEventFields(pending.observedRawEvent, options.raw);
    }
  }
  if (agrees) {
    pending.selfAuthorityVersion = version;
  }
  return version;
}

/** Canonical account key currently used for all feedback caches and writes. */
export function resolveFeedbackAccount(
  state: Pick<AppStoreData, 'config' | 'feedbackAccountKey' | 'feedbackAccountCleared'>,
): string {
  // Explicit cleared-account state wins over every fallback: never resurrect an
  // old health/wechat/previous account after the configured account is cleared.
  if (state.feedbackAccountCleared) return '';
  // Once config is loaded it is authoritative, including an explicitly empty
  // wechatAccount. Before config loads, only an explicitly synced config key is
  // usable — never fall back to a stale health account on first config failure.
  if (state.config !== null && state.config !== undefined) {
    return (state.config.wechatAccount ?? '').trim();
  }
  return (state.feedbackAccountKey ?? '').trim();
}

function currentFeedbackAccount(): string {
  return resolveFeedbackAccount(useAppStore.getState());
}

function supportsFeedbackForState(state: Pick<AppStoreData, 'health'>): boolean {
  return supportsDismissFeedback(state.health);
}

export const useAppStore = create<AppStore>()((set, get) => {
  async function safeRefresh<T>(
    fn: () => Promise<T>,
    apply: (value: T) => void,
    generation: number = bootstrapGen,
  ): Promise<boolean> {
    try {
      const value = await fn();
      if (!isCurrentBootstrapGeneration(generation)) return false;
      apply(value);
      return true;
    } catch (error) {
      if (!isCurrentBootstrapGeneration(generation)) return false;
      const parsed = parseCoreError(error);
      const state = get();
      if (state.providerMode === 'live' && (parsed.code === 'CORE_UNAVAILABLE' || parsed.code === 'CORE_TIMEOUT' || parsed.status === null)) {
        set({ connected: false, connectionError: parsed.message });
      }
      return false;
    }
  }

  function applyConfigRefreshValue(
    pGen: number,
    value: CoreConfig,
    expectedAccount?: string,
  ): void {
    const valueAccount = (value.wechatAccount ?? '').trim();
    // A config.changed event with an authoritative account is newer than
    // any GET that still carries the old account; never resurrect it.
    if (expectedAccount !== undefined && valueAccount !== expectedAccount) {
      return;
    }
    latestCompleteConfig = value;
    recordConfigAuthorityRefresh({ pGen, account: valueAccount, value });
    set({ config: value, feedbackAccountCleared: valueAccount === '' });
    const accountChanged = syncFeedbackAccount();
    if (accountChanged && currentFeedbackAccount() && supportsFeedbackForState(get())) {
      void get().refreshFeedbackList({ q: '', talker: '', offset: 0 });
    }
  }

  function armUndo(input: UndoEntryInput): boolean {
    clearUndoTimer();
    undoSeq += 1;
    const now = Date.now();
    const opId = `undo_${now}_${undoSeq}`;
    let entry: UndoEntry;
    if (input.kind === 'restore') {
      const snapshots = input.snapshots.map((snapshot) => ({
        ...snapshot,
        request_id: snapshot.request_id?.trim() || makeRequestId('restore'),
      }));
      entry = {
        ...input,
        snapshots,
        id: opId,
        opId,
        armedAt: now,
        expiresAt: now + UNDO_TTL_MS,
      };
    } else if (input.kind === 'dismiss') {
      const armedAt =
        typeof input.armedAt === 'number' && Number.isFinite(input.armedAt) ? input.armedAt : input.expiresAt - input.durationMs;
      entry = {
        ...input,
        armedAt,
        id: opId,
        opId,
      };
    } else {
      entry = {
        ...input,
        id: opId,
        opId,
        armedAt: now,
        expiresAt: now + UNDO_TTL_MS,
      };
    }
    const delay = Math.max(0, entry.expiresAt - now);
    if (delay <= 0) {
      set({ undoEntry: null });
      return false;
    }
    set({ undoEntry: entry });
    undoTimer = setTimeout(() => {
      undoTimer = null;
      if (get().undoEntry?.opId === opId) set({ undoEntry: null });
    }, delay);
    if (typeof undoTimer === 'object' && undoTimer !== null && 'unref' in undoTimer && typeof undoTimer.unref === 'function') {
      undoTimer.unref();
    }
    return true;
  }

  /** Clear feedback caches and invalidate in-flight requests when the account changes, including clearing to empty. */
  function syncFeedbackAccount(explicitAccount?: string): boolean {
    const current = get();
    const resolved =
      explicitAccount !== undefined ? explicitAccount : resolveFeedbackAccount(current);
    const next = resolved.trim();
    const cleared =
      next === ''
        ? explicitAccount !== undefined ||
          current.feedbackAccountCleared ||
          (current.config !== null &&
            current.config !== undefined &&
            (current.config.wechatAccount ?? '').trim() === '')
        : false;
    if (feedbackAccountKeyModule === next) {
      const patch: Partial<AppStoreData> = {};
      if (current.feedbackAccountKey !== next) patch.feedbackAccountKey = next;
      if (current.feedbackAccountCleared !== cleared) patch.feedbackAccountCleared = cleared;
      if (current.feedbackAccountGen !== feedbackAccountGen) patch.feedbackAccountGen = feedbackAccountGen;
      if (Object.keys(patch).length > 0) set(patch);
      return false;
    }
    feedbackAccountKeyModule = next;
    feedbackAccountGen += 1;
    feedbackListGen += 1;
    feedbackDetailGen += 1;
    resourceVersions.feedback += 1;
    clearUndoTimer();
    const state = get();
    set({
      feedbackAccountKey: next,
      feedbackAccountGen,
      feedbackAccountCleared: cleared,
      feedbackItems: [],
      feedbackTotal: 0,
      feedbackTalks: [],
      feedbackLoading: false,
      feedbackError: null,
      feedbackQuery: '',
      feedbackTalker: '',
      feedbackOffset: 0,
      feedbackDetailId: null,
      feedbackDetail: null,
      feedbackDetailLoading: false,
      feedbackDetailError: null,
      feedbackVersion: resourceVersions.feedback,
      undoing: false,
      ...(state.undoEntry ? { undoEntry: null } : {}),
    });
    return true;
  }

  function reloadTasksAfterAccountChange(pGen: number, generation: number): void {
    if (!isCurrentProviderGeneration(pGen) || !isCurrentBootstrapGeneration(generation)) return;
    if (tasksReloadAccountGen === feedbackAccountGen) return;
    tasksReloadAccountGen = feedbackAccountGen;
    void get().refreshTasks();
  }

  async function refreshTasksInternal(options: {
    verifyTaskId?: string;
    verifyOwner?: string;
  } = {}): Promise<{ ok: boolean; ownershipRejected: boolean }> {
    const pGen = providerGen;
    const generation = bootstrapGen;
    const aGen = feedbackAccountGen;
    const token = bumpResourceVersion('tasks');
    let ownershipRejected = false;
    let applied = false;
    const ok = await safeRefresh(
      () => getActiveProvider().client.listTasks({ sort: 'smart' }),
      (value) => {
        if (
          !isCurrentProviderGeneration(pGen) ||
          !isLatestResourceVersion('tasks', token) ||
          aGen !== feedbackAccountGen
        ) {
          return;
        }
        if (options.verifyOwner !== undefined) {
          const verifyId = options.verifyTaskId?.trim() ?? '';
          if (!verifyId) {
            ownershipRejected = true;
            return;
          }
          const target = value.tasks.find((task) => task.id === verifyId);
          if (!target) {
            ownershipRejected = true;
            return;
          }
          const owner = (target.sourceAccount ?? '').trim();
          if (options.verifyOwner.trim() === '' || owner !== options.verifyOwner.trim()) {
            ownershipRejected = true;
            return;
          }
        }
        applied = true;
        set({ tasks: value.tasks, doneTotal: value.doneTotal ?? null });
      },
      generation,
    );
    if (aGen !== feedbackAccountGen) {
      reloadTasksAfterAccountChange(pGen, generation);
      return { ok: false, ownershipRejected: false };
    }
    return { ok: ok && applied, ownershipRejected };
  }

  function markUndoFeedbackChanged(feedbackId: string, revision?: number): void {
    const entry = get().undoEntry;
    if (!entry || entry.kind !== 'dismiss' || entry.feedbackId !== feedbackId) return;
    if (typeof revision === 'number' && revision > 0 && revision <= entry.feedbackRevision) return;
    if (entry.conflict) return;
    set({
      undoEntry: {
        ...entry,
        conflict: true,
        label: '记录已修改，将保留',
      },
    });
  }

  function invalidateFeedbackDetailIf(id: string, hadDetail: boolean): void {
    const state = get();
    if (state.feedbackDetailId !== id && !hadDetail) return;
    feedbackDetailGen += 1;
    set({
      ...(state.feedbackDetailId === id
        ? {
            feedbackDetailId: null,
            feedbackDetail: null,
            feedbackDetailLoading: false,
            feedbackDetailError: null,
          }
        : {}),
      ...(hadDetail && state.feedbackDetail?.id === id ? { feedbackDetail: null } : {}),
    });
  }

  function bumpFeedbackVersion(): number {
    resourceVersions.feedback += 1;
    set({ feedbackVersion: resourceVersions.feedback });
    return resourceVersions.feedback;
  }

  function ensureVisibilityListener(): void {
    if (visibilityListenerBound || typeof document === 'undefined') return;
    visibilityListenerBound = true;
    document.addEventListener('visibilitychange', () => {
      if (typeof document.visibilityState === 'string' && document.visibilityState !== 'visible') return;
      const state = get();
      if (!state.bootstrapped) return;
      void state.refreshTasks();
      void state.refreshHealth();
      if (supportsFeedbackForState(state)) {
        void state.refreshFeedbackList();
        if (state.feedbackManagerOpen && state.feedbackDetailId) {
          void state.refreshFeedbackDetail(state.feedbackDetailId);
        }
      }
    });
  }

  /**
   * Reconcile `syncing` with `GET /v1/health` `sync_running`:
   * - false clears stuck "同步中…" state (e.g., after SSE reconnect / window re-show);
   * - true enters reconciling state when another window/scheduler/MCP owns the run.
   */
  function reconcileSyncWithHealth(health: HealthResponse): void {
    const running = health.syncRunning === true;
    const current = get();
    if (!running) {
      if (current.syncing) {
        const expectedRunId = pollingRunId ?? current.syncProgress?.runId ?? '';
        const trackedRun = pollingRunId !== null || expectedRunId !== '';
        stopPolling();
        set({ syncing: false, syncProgress: null });
        void get().refreshTasks();
        if (trackedRun) void reconcileFinishedRun(expectedRunId);
        else void get().refreshSyncRuns();
      }
      return;
    }
    if (!current.syncing) {
      set({ syncing: true, syncProgress: makeProgress('', 'working', '正在同步微信群消息…') });
      scheduleSyncPolling('');
    }
  }

  /**
   * Reconcile a finished run that was observed via health (`sync_running:false`)
   * instead of SSE `sync.completed` or the polling loop. Uses the same summary
   * and toast semantics, and never overwrites or re-toasts a handled run.
   */
  async function reconcileFinishedRun(expectedRunId: string): Promise<void> {
    const pGen = providerGen;
    try {
      const runs = await getActiveProvider().client.listSyncRuns();
      if (!isCurrentProviderGeneration(pGen)) return;
      if (get().syncing) return;
      set({ syncRuns: runs });
      const run = expectedRunId
        ? runs.find((item) => item.id === expectedRunId)
        : pickLatestFinishedRun(runs);
      if (!run || !run.id) return;
      const status = run.status.trim().toLowerCase();
      if (status !== 'completed' && status !== 'failed' && status !== 'error') return;
      if (completedRunIds.has(run.id)) return;
      completedRunIds.add(run.id);
      if (get().lastSyncSummary?.runId !== run.id) {
        const summary = summaryFromRun(run);
        set({ lastSyncSummary: summary, deferredSessions: summary.sessionsDeferred });
        const toast = syncToastFor(summary, run.status);
        get().pushToast(toast.kind, toast.text);
      }
      // Re-read cumulative deferred counts from /v1/health (same as SSE/polling).
      void get().refreshHealth();
    } catch {
      // transient errors: leave state as-is; next refresh reconciles
    }
  }

  /** Start run reconciliation when a sync was started by another window/scheduler/MCP. */
  function startSyncReconciliation(runId: string): void {
    scheduleSyncPolling(runId);
  }

  function attachProviderSubscription(generation: number = bootstrapGen): void {
    stopEventSubscription();
    const provider = getActiveProvider();
    unsubscribeEvents = provider.subscribe((event) => {
      if (!isCurrentBootstrapGeneration(generation)) return;
      get().handleCoreEvent(event);
    });
  }

  function enterProvider(mode: ApiMode): number {
    // Real provider switch: invalidate all provider-scoped and bootstrap-scoped
    // work, then reset transient busy state before bootstrapping the new provider.
    // Synchronous so callers cannot observe a microtask gap where resetAppStore()
    // interleaves stale toasts or a stray bootstrap.
    const pGen = bumpProviderAndBootstrapGenerations();
    stopPolling();
    stopEventSubscription();
    clearUndoTimer();
    feedbackAccountGen += 1;
    configAuthorityVersion += 1;
    latestCompleteConfig = null;
    configEpoch = 0;
    configOpSeq = 0;
    configSaveSeq += 1;
    pendingConfigSave = null;
    tasksReloadAccountGen = -1;
    feedbackListGen += 1;
    feedbackDetailGen += 1;
    feedbackAccountKeyModule = '';
    setActiveProvider(null);
    bumpAllResourceVersions();
    completedRunIds.clear();
    activateProvider(mode);
    set({
      providerMode: mode,
      previewEnabled: mode === 'mock',
      connected: false,
      connectionError: null,
      hostStatus: null,
      loading: false,
      health: null,
      config: null,
      wechat: null,
      tasks: [],
      doneTotal: null,
      syncRuns: [],
      syncProgress: null,
      lastSyncSummary: null,
      deferredSessions: 0,
      syncing: false,
      syncingReminders: false,
      llmTest: null,
      updatingIds: {},
      creatingTask: false,
      clearingDone: false,
      savingConfig: false,
      testingLlm: false,
      wechatBusy: false,
      bulkBusy: false,
      undoing: false,
      undoEntry: null,
      feedbackItems: [],
      feedbackTotal: 0,
      feedbackTalks: [],
      feedbackLoading: false,
      feedbackError: null,
      feedbackQuery: '',
      feedbackTalker: '',
      feedbackOffset: 0,
      feedbackLimit: 10,
      feedbackDetailId: null,
      feedbackDetail: null,
      feedbackDetailLoading: false,
      feedbackDetailError: null,
      feedbackManagerOpen: false,
      feedbackAccountKey: '',
      feedbackAccountGen,
      feedbackAccountCleared: false,
      feedbackVersion: resourceVersions.feedback,
      offlineBannerDismissed: false,
      contextTask: null,
      chatSearchOpen: false,
      contextHistoryTarget: null,
      wechatSessions: [],
      sessionsAvailable: true,
      sessionsLoading: false,
      sessionsError: null,
      sendingTestNotification: false,
      bootstrapped: false,
    });
    attachProviderSubscription();
    return pGen;
  }

  async function performBootstrap(generation: number): Promise<void> {
    ensureVisibilityListener();
    const state = get();
    if (!isCurrentBootstrapGeneration(generation)) return;
    set({ loading: true });

    if (state.providerMode === 'live') {
      const client = getActiveProvider().client;
      if (client instanceof TauriCoreClient) {
        try {
          const status = await client.coreStatus();
          if (!isCurrentBootstrapGeneration(generation)) return;
          set({ hostStatus: status });
          if (status.socketReachable) {
            set({ connected: true, connectionError: null });
          } else {
            set({
              connected: false,
              connectionError:
                status.sidecarState === 'missing'
                  ? '核心服务未启动：未找到 core-daemon（可设置 WX_TODO_CORE_BIN 或先运行 core）'
                  : '核心服务未连接：core.sock 不可达，正在自动重连…',
            });
          }
        } catch (error) {
          if (!isCurrentBootstrapGeneration(generation)) return;
          set({ connectionError: parseCoreError(error).message });
        }
      } else {
        set({ connected: true });
      }
    } else {
      // Mock mode reads its deterministic status from the active mock client
      // and never touches the live Tauri host status command.
      const client = getActiveProvider().client;
      if (client.kind === 'mock') {
        try {
          const status = await client.coreStatus();
          if (!isCurrentBootstrapGeneration(generation)) return;
          set({ hostStatus: status });
        } catch {
          if (!isCurrentBootstrapGeneration(generation)) return;
          // Host status is best-effort in mock preview mode.
        }
      }
      if (!isCurrentBootstrapGeneration(generation)) return;
      set({ connected: true, connectionError: null });
    }

    await get().refreshAll();
    if (!isCurrentBootstrapGeneration(generation)) return;
    // Re-evaluate connection after data refresh.
    const after = get();
    if (after.providerMode === 'mock') set({ connected: true, connectionError: null });
    set({ bootstrapped: true, loading: false });
  }

  async function refreshTrayFriendly(): Promise<void> {
    await get().refreshAll();
  }

  return {
    ...createInitialData(),

    async bootstrap(force = false): Promise<void> {
      if (get().bootstrapped && !force) return;
      if (bootstrapPromise) return bootstrapPromise;
      const current = getActiveProvider();
      const desired = get().providerMode;
      if (current.mode !== desired) {
        enterProvider(desired);
      }
      const generation = bumpBootstrapGeneration();
      attachProviderSubscription(generation);
      const run = performBootstrap(generation);
      let tracked: Promise<void>;
      tracked = run.finally(() => {
        if (bootstrapPromise === tracked) bootstrapPromise = null;
      });
      bootstrapPromise = tracked;
      return tracked;
    },

    async refreshAll(): Promise<void> {
      const pGen = providerGen;
      const generation = bootstrapGen;
      const aGen = feedbackAccountGen;
      const startedEpoch = configEpoch;
      const seq = ++configOpSeq;
      const client = getActiveProvider().client;
      const state = get();
      const hadConfiguredAccount =
        state.config !== null || feedbackAccountKeyModule !== '' || state.feedbackAccountCleared;
      let batchAccountGen = aGen;
      const tokens = {
        tasks: bumpResourceVersion('tasks'),
        config: bumpResourceVersion('config'),
        health: bumpResourceVersion('health'),
        wechat: bumpResourceVersion('wechat'),
        runs: bumpResourceVersion('runs'),
      };
      set({ loading: state.bootstrapped ? state.loading : true });

      // Apply the config read as soon as it resolves instead of waiting for the
      // rest of the batch (listTasks/listSyncRuns may still be pending).
      const applyConfigResult = (value: CoreConfig): void => {
        if (
          !isCurrentBootstrapGeneration(generation) ||
          !isCurrentProviderGeneration(pGen) ||
          aGen !== feedbackAccountGen ||
          startedEpoch !== configEpoch ||
          !isLatestResourceVersion('config', tokens.config)
        ) {
          return;
        }
        const pending = pendingConfigSave;
        if (pending !== null && pending.pGen === pGen) {
          if (seq < pending.seq) {
            bufferDeferredConfigRead({
              pGen,
              generation,
              aGen,
              token: tokens.config,
              startedEpoch,
              seq,
              value,
            });
            return;
          }
          pending.deferredRead = null;
        }
        const valueAccount = (value.wechatAccount ?? '').trim();
        latestCompleteConfig = value;
        recordConfigAuthorityRefresh({ pGen, account: valueAccount, value });
        set({ config: value, feedbackAccountCleared: valueAccount === '' });
        const accountChanged = syncFeedbackAccount();
        if (accountChanged) {
          if (!hadConfiguredAccount) {
            // Initial acquisition is not an account switch: the in-flight
            // batch already belongs to the newly loaded account.
            batchAccountGen = feedbackAccountGen;
          } else {
            reloadTasksAfterAccountChange(pGen, generation);
            if (currentFeedbackAccount() && supportsFeedbackForState(get())) {
              void get().refreshFeedbackList({ q: '', talker: '', offset: 0 });
            }
          }
        }
      };

      const healthRequest = client.health();
      const configRequest = client.getConfig();
      const configResult = configRequest.then(
        (value) => {
          applyConfigResult(value);
        },
        () => undefined,
      );
      const tasksRequest = client.listTasks({ sort: 'smart' });
      const wechatRequest = client.wechatStatus();
      const runsRequest = client.listSyncRuns();
      const [healthR, , tasksR, wechatR, runsR] = await Promise.allSettled([
        healthRequest,
        configResult,
        tasksRequest,
        wechatRequest,
        runsRequest,
      ]);
      if (!isCurrentBootstrapGeneration(generation) || !isCurrentProviderGeneration(pGen)) return;
      const patch: Partial<AppStoreData> = {};
      let appliedHealth: HealthResponse | null = null;
      const sameAccount = batchAccountGen === feedbackAccountGen;
      const healthFresh =
        healthR.status === 'fulfilled' &&
        isLatestResourceVersion('health', tokens.health) &&
        sameAccount;
      if (healthFresh) {
        patch.health = healthR.value;
        appliedHealth = healthR.value;
        const healthDeferred = healthR.value.deferredSessions ?? healthR.value.lastRunSessionsDeferred;
        if (typeof healthDeferred === 'number') patch.deferredSessions = healthDeferred;
      }
      const tasksInvalidatedByAccount =
        !sameAccount && isLatestResourceVersion('tasks', tokens.tasks);
      if (tasksR.status === 'fulfilled' && isLatestResourceVersion('tasks', tokens.tasks) && sameAccount) {
        patch.tasks = tasksR.value.tasks;
        patch.doneTotal = tasksR.value.doneTotal ?? null;
      }
      if (
        wechatR.status === 'fulfilled' &&
        isLatestResourceVersion('wechat', tokens.wechat) &&
        sameAccount
      ) {
        patch.wechat = wechatR.value;
      }
      if (runsR.status === 'fulfilled' && isLatestResourceVersion('runs', tokens.runs) && sameAccount) {
        patch.syncRuns = runsR.value;
        if (runsR.value.length > 0) {
          const latest = pickLatestFinishedRun(runsR.value);
          if (latest) {
            patch.lastSyncSummary = summaryFromRun(latest);
            if (patch.deferredSessions === undefined) {
              patch.deferredSessions = latest.sessionsDeferred ?? 0;
            }
          }
        }
      }
      if (get().providerMode === 'mock') {
        patch.connected = true;
        patch.connectionError = null;
      } else if (healthFresh) {
        patch.connected = true;
        patch.connectionError = null;
      } else if (
        healthR.status === 'rejected' &&
        isLatestResourceVersion('health', tokens.health) &&
        sameAccount
      ) {
        patch.connected = false;
        patch.connectionError = parseCoreError(healthR.reason).message;
      }
      set({ ...patch, loading: false });
      if (aGen === feedbackAccountGen) {
        syncFeedbackAccount();
      }
      if (tasksInvalidatedByAccount) {
        reloadTasksAfterAccountChange(pGen, generation);
      }
      if (appliedHealth) reconcileSyncWithHealth(appliedHealth);
      if (currentFeedbackAccount() && supportsFeedbackForState(get())) {
        void get().refreshFeedbackList();
      }
    },

    async refreshTasks(): Promise<void> {
      const pGen = providerGen;
      const generation = bootstrapGen;
      const { ok } = await refreshTasksInternal();
      if (
        ok &&
        isCurrentProviderGeneration(pGen) &&
        isCurrentBootstrapGeneration(generation) &&
        get().providerMode === 'live' &&
        get().connected
      ) {
        set({ connectionError: null });
      }
    },

    async refreshHealth(): Promise<void> {
      const pGen = providerGen;
      const generation = bootstrapGen;
      const token = bumpResourceVersion('health');
      let applied: HealthResponse | null = null;
      const ok = await safeRefresh(
        () => getActiveProvider().client.health(),
        (value) => {
          if (!isCurrentProviderGeneration(pGen) || !isLatestResourceVersion('health', token)) return;
          applied = value;
          const healthDeferred = value.deferredSessions ?? value.lastRunSessionsDeferred;
          set({
            health: value,
            ...(typeof healthDeferred === 'number' ? { deferredSessions: healthDeferred } : {}),
          });
          const accountChanged = syncFeedbackAccount();
          if (accountChanged && currentFeedbackAccount() && supportsFeedbackForState(get())) {
            void get().refreshFeedbackList({ q: '', talker: '', offset: 0 });
          }
        },
        generation,
      );
      if (
        ok &&
        isCurrentProviderGeneration(pGen) &&
        isCurrentBootstrapGeneration(generation) &&
        get().providerMode === 'live'
      ) {
        set({ connected: true, connectionError: null });
      }
      if (applied && isCurrentProviderGeneration(pGen) && isCurrentBootstrapGeneration(generation)) {
        reconcileSyncWithHealth(applied);
      }
    },

    async refreshConfig(expectedAccount?: string): Promise<void> {
      const pGen = providerGen;
      const generation = bootstrapGen;
      const aGen = feedbackAccountGen;
      const startedEpoch = configEpoch;
      const seq = ++configOpSeq;
      const token = bumpResourceVersion('config');
      await safeRefresh(
        () => getActiveProvider().client.getConfig(),
        (value) => {
          if (
            !isCurrentProviderGeneration(pGen) ||
            aGen !== feedbackAccountGen ||
            startedEpoch !== configEpoch ||
            !isLatestResourceVersion('config', token)
          ) {
            return;
          }
          const valueAccount = (value.wechatAccount ?? '').trim();
          if (expectedAccount !== undefined && valueAccount !== expectedAccount) return;
          const pending = pendingConfigSave;
          if (pending !== null && pending.pGen === pGen) {
            if (seq < pending.seq) {
              bufferDeferredConfigRead({
                pGen,
                generation,
                aGen,
                token,
                startedEpoch,
                seq,
                value,
                expectedAccount,
              });
              return;
            }
            pending.deferredRead = null;
          }
          applyConfigRefreshValue(pGen, value, expectedAccount);
        },
        generation,
      );
    },

    async refreshWechat(): Promise<void> {
      const pGen = providerGen;
      const generation = bootstrapGen;
      const token = bumpResourceVersion('wechat');
      await safeRefresh(
        () => getActiveProvider().client.wechatStatus(),
        (value) => {
          if (!isCurrentProviderGeneration(pGen) || !isLatestResourceVersion('wechat', token)) return;
          set({ wechat: value });
        },
        generation,
      );
    },

    async refreshSyncRuns(): Promise<void> {
      const pGen = providerGen;
      const generation = bootstrapGen;
      const token = bumpResourceVersion('runs');
      await safeRefresh(
        () => getActiveProvider().client.listSyncRuns(),
        (value) => {
          if (!isCurrentProviderGeneration(pGen) || !isLatestResourceVersion('runs', token)) return;
          set({ syncRuns: value });
        },
        generation,
      );
    },

    handleCoreEvent(event: CoreEvent): void {
      const state = get();
      switch (event.type) {
        case 'connection': {
          const raw = isRecord(event.payload) ? event.payload : {};
          const connected = raw.connected === true;
          if (connected) {
            const wasDisconnected = !state.connected;
            set({ connected: true, connectionError: null, offlineBannerDismissed: false });
            if (state.hostStatus) set({ hostStatus: { ...state.hostStatus, socketReachable: true } });
            if (wasDisconnected || !state.bootstrapped) {
              void refreshTrayFriendly();
              const stateNow = get();
              if (supportsFeedbackForState(stateNow)) void stateNow.refreshFeedbackList();
              if (stateNow.feedbackManagerOpen && stateNow.feedbackDetailId) {
                void stateNow.refreshFeedbackDetail(stateNow.feedbackDetailId);
              }
            } else {
              void get().refreshHealth();
              if (supportsFeedbackForState(get())) void get().refreshFeedbackList();
              const stateNow = get();
              if (stateNow.feedbackManagerOpen && stateNow.feedbackDetailId) {
                void stateNow.refreshFeedbackDetail(stateNow.feedbackDetailId);
              }
            }
          } else {
            const reason = strOf(raw.reason, '与核心服务的连接已断开，正在自动重连…');
            set({ connected: false, connectionError: reason });
          }
          break;
        }
        case 'sync.progress': {
          const progress = normalizeProgressPayload(event.payload);
          const wasSyncing = state.syncing;
          set({ syncing: true, syncProgress: progress });
          if (!wasSyncing) {
            // Another window / scheduler / MCP started this run: reconcile to completion.
            startSyncReconciliation(progress.runId);
          }
          break;
        }
        case 'sync.completed': {
          const completed = normalizeSyncCompleted(event.payload);
          const summary: LastSyncSummary = {
            runId: completed.runId,
            mode: completed.mode,
            status: completed.status,
            tasksCreated: completed.tasksCreated,
            tasksUpdated: completed.tasksUpdated,
            sessionsScanned: completed.sessionsScanned,
            messagesScanned: completed.totalNewMessages,
            sessionsFailed: completed.sessionsFailed,
            sessionsDeferred: completed.sessionsDeferred ?? 0,
            skippedVoiceMessages: completed.skippedVoiceMessages ?? 0,
            totalNewMessages: completed.totalNewMessages,
            error: completed.error,
            ...visionErrorFlags(completed),
            at: new Date().toISOString(),
          };
          stopPolling();
          set({
            syncing: false,
            syncProgress: null,
            lastSyncSummary: summary,
            deferredSessions: summary.sessionsDeferred,
          });
          const alreadyHandled = completed.runId !== '' && completedRunIds.has(completed.runId);
          if (!alreadyHandled) {
            if (completed.runId !== '') completedRunIds.add(completed.runId);
            const toast = syncToastFor(summary, completed.status);
            get().pushToast(toast.kind, toast.text);
          }
          // Main owns native alerts: all three windows receive the SSE event,
          // so gating here prevents duplicate notifications per sync burst.
          if (get().route === 'main' && get().config?.notificationsEnabled === true) {
            dispatchSyncAlerts(completed.alertTasks);
          }
          void get().refreshTasks();
          void get().refreshSyncRuns();
          void get().refreshHealth();
          break;
        }
        case 'task.changed': {
          void get().refreshTasks();
          break;
        }
        case 'config.changed': {
          const raw = isRecord(event.payload) ? event.payload : {};
          const hasAccountField = 'wechat_account' in raw || 'wechatAccount' in raw;
          const fullConfigPayload = isFullConfigEventPayload(raw);
          const hasConfigPayload = hasAccountField || fullConfigPayload || configEventFieldCount(raw) > 0;
          // Core config views publish the full config and omit an empty
          // wechat_account; mock/local payloads use camelCase full config keys.
          // Partial payloads are merged over the latest complete normalized
          // snapshot so existing fields such as noiseKeywords are preserved.
          const baseConfig = latestCompleteConfig ?? get().config;
          const mergedEvent = hasConfigPayload ? mergeConfigEventPayload(raw, baseConfig) : null;
          const mergedConfig = mergedEvent?.config ?? null;
          const configAccountAuthoritative =
            hasAccountField ||
            fullConfigPayload ||
            raw.ok === true ||
            ('llm_backend' in raw && 'llm_model' in raw) ||
            ('enabled' in raw && 'backend' in raw && 'model' in raw);
          const eventAccount = (
            mergedConfig
              ? (mergedConfig.wechatAccount ?? '')
              : strOf(raw.wechat_account) || strOf(raw.wechatAccount)
          ).trim();
          if (hasConfigPayload) {
            if (mergedConfig !== null || configAccountAuthoritative) {
              const activePending =
                pendingConfigSave !== null && pendingConfigSave.pGen === providerGen
                  ? pendingConfigSave
                  : null;
              const selfConfigEvent =
                activePending !== null &&
                eventAccount === activePending.expectedAccount &&
                configPayloadAgreesWithUpdate(raw, activePending.update);
              bumpResourceVersion('config');
              recordConfigAuthorityRefresh({
                pGen: providerGen,
                account: eventAccount,
                raw,
              });
              if (mergedConfig) {
                latestCompleteConfig = mergedConfig;
                set({ config: mergedConfig, feedbackAccountCleared: eventAccount === '' });
              } else {
                const currentConfig = get().config;
                if (currentConfig) {
                  const currentAccount = (currentConfig.wechatAccount ?? '').trim();
                  if (currentAccount !== eventAccount) {
                    if (eventAccount) {
                      const nextConfig = { ...currentConfig, wechatAccount: eventAccount };
                      latestCompleteConfig = nextConfig;
                      set({ config: nextConfig });
                    } else {
                      const { wechatAccount: _omitted, ...rest } = currentConfig;
                      latestCompleteConfig = rest;
                      set({ config: rest });
                    }
                  } else {
                    latestCompleteConfig = currentConfig;
                  }
                }
              }
              const accountChanged = syncFeedbackAccount(eventAccount);
              if (selfConfigEvent && activePending) {
                activePending.selfAccountGen = feedbackAccountGen;
              }
              if (accountChanged && eventAccount && supportsFeedbackForState(get())) {
                void get().refreshFeedbackList({ q: '', talker: '', offset: 0 });
              }
              if (get().feedbackManagerOpen && !accountChanged && eventAccount) {
                const detailId = get().feedbackDetailId;
                if (detailId) void get().refreshFeedbackDetail(detailId);
              }
            }
          }
          void get().refreshConfig(configAccountAuthoritative ? eventAccount : undefined);
          break;
        }
        case 'feedback.changed': {
          const raw = isRecord(event.payload) ? event.payload : {};
          const action = strOf(raw.action);
          const feedbackId = strOf(raw.id);
          const revisionNum = Number(raw.revision);
          const revision = Number.isFinite(revisionNum) && revisionNum > 0 ? Math.round(revisionNum) : undefined;
          bumpFeedbackVersion();
          if (action === 'updated') {
            if (feedbackId) markUndoFeedbackChanged(feedbackId, revision);
            if (currentFeedbackAccount() && supportsFeedbackForState(get())) void get().refreshFeedbackList();
            const stateNow = get();
            if (
              stateNow.feedbackManagerOpen &&
              feedbackId &&
              stateNow.feedbackDetailId === feedbackId
            ) {
              void get().refreshFeedbackDetail(feedbackId);
            }
          } else if (action === 'deleted') {
            const stateNow = get();
            if (feedbackId && (stateNow.feedbackDetailId === feedbackId || stateNow.feedbackDetail?.id === feedbackId)) {
              invalidateFeedbackDetailIf(feedbackId, stateNow.feedbackDetail?.id === feedbackId);
            }
            if (currentFeedbackAccount() && supportsFeedbackForState(stateNow)) void get().refreshFeedbackList();
          } else {
            if (currentFeedbackAccount() && supportsFeedbackForState(get())) void get().refreshFeedbackList();
          }
          break;
        }
        case 'wechat.status': {
          void get().refreshWechat();
          void get().refreshHealth();
          break;
        }
        case 'window.visibility': {
          const raw = isRecord(event.payload) ? event.payload : {};
          const label = strOf(raw.label);
          const visible = raw.visible === true;
          if (label === 'float') set({ floatVisible: visible });
          if (label === 'pill') set({ pillVisible: visible });
          // A window just revealed from hidden state may have missed SSE
          // events while its webview was suspended; refresh on show.
          if (visible && label === state.route) {
            void get().refreshTasks();
            void get().refreshHealth();
            if (supportsFeedbackForState(get())) void get().refreshFeedbackList();
            const stateNow = get();
            if (stateNow.feedbackManagerOpen && stateNow.feedbackDetailId) {
              void get().refreshFeedbackDetail(stateNow.feedbackDetailId);
            }
          }
          break;
        }
        default:
          break;
      }
    },

    async setPreviewMode(enabled: boolean): Promise<void> {
      if (!get().previewToggleAllowed) return;
      const desired: ApiMode = enabled ? 'mock' : 'live';
      if (get().providerMode === desired) return;
      persistPreviewPreference(desired);
      // enterProvider bumps providerGen/bootstrapGen and resets transient busy
      // states (hostStatus/loading/sessionsLoading) synchronously before any
      // await, so a synchronous resetAppStore() cannot be raced by stale UI work.
      const pGen = enterProvider(desired);
      if (!isCurrentProviderGeneration(pGen)) return;
      get().pushToast('info', enabled ? '已切换到离线预览模式（Mock 数据）' : '已切换到实时核心');
      if (!isCurrentProviderGeneration(pGen)) return;
      await get().bootstrap(true);
    },

    setRoute(route: RouteName): void {
      set({ route });
    },

    setActiveView(view: ActiveView): void {
      set({ activeView: view });
    },

    setSettingsSection(section: SettingsSection): void {
      set({ settingsSection: section });
    },

    openSettings(section?: SettingsSection): void {
      if (section) {
        set({ activeView: 'settings', settingsSection: section });
      } else {
        set({ activeView: 'settings' });
      }
    },

    focusComposer(): void {
      set((state) => ({ activeView: 'tasks', composerFocusTick: state.composerFocusTick + 1 }));
    },

    setSort(sort: SortMode): void {
      set({ sort });
    },

    setQuickView(view: QuickView): void {
      set((state) => ({ filter: { ...state.filter, quickView: view, chat: null }, activeView: 'tasks' }));
    },

    setPlatform(platform: 'all' | TaskPlatform): void {
      set((state) => ({ filter: { ...state.filter, platform, chat: null } }));
    },

    setChatFilter(chat: string | null): void {
      set((state) => ({ filter: { ...state.filter, chat, platform: 'wechat' } }));
    },

    setSearchQuery(q: string): void {
      set((state) => ({ filter: { ...state.filter, q } }));
    },

    resetFilter(): void {
      set({ filter: { ...DEFAULT_TASK_FILTER } });
    },

    async createTask(input): Promise<boolean> {
      const title = input.title.trim();
      if (!title) {
        get().pushToast('warn', '请先输入待办内容');
        return false;
      }
      if (get().creatingTask) return false;
      const pGen = providerGen;
      set({ creatingTask: true });
      try {
        const created = await getActiveProvider().client.createTask({
          title,
          detail: input.detail?.trim() ? input.detail.trim() : undefined,
          priority: input.priority,
          deadline_raw: input.deadlineRaw?.trim() ? input.deadlineRaw.trim() : undefined,
        });
        if (!isCurrentProviderGeneration(pGen)) return false;
        bumpResourceVersion('tasks');
        set((state) => ({
          tasks: [created, ...state.tasks.filter((task) => task.id !== created.id)],
          creatingTask: false,
        }));
        get().pushToast('success', '已添加待办');
        return true;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        const parsed = parseCoreError(error);
        set({ creatingTask: false });
        get().pushToast('error', `添加失败：${parsed.message}`);
        return false;
      }
    },

    async updateTask(id, patch): Promise<boolean> {
      if (get().updatingIds[id]) return false;
      const pGen = providerGen;
      const previous = get().tasks.find((task) => task.id === id) ?? null;
      const keys = Object.keys(patch);
      const statusOnly = keys.length === 1 && patch.status !== undefined;
      const deadlineOnly = keys.length === 1 && patch.deadline_raw !== undefined;
      set((state) => ({ updatingIds: { ...state.updatingIds, [id]: true } }));
      try {
        const updated = await getActiveProvider().client.updateTask(id, patch);
        if (!isCurrentProviderGeneration(pGen)) return false;
        let doneDelta = 0;
        if (previous?.status === 'todo' && updated.status === 'done') doneDelta = 1;
        else if (previous?.status === 'done' && updated.status === 'todo') doneDelta = -1;
        bumpResourceVersion('tasks');
        set((state) => ({
          tasks: state.tasks.map((task) => (task.id === id ? updated : task)),
          updatingIds: { ...state.updatingIds, [id]: false },
          ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
        }));
        if (previous) {
          if (statusOnly && patch.status !== undefined) {
            armUndo({
              kind: 'patch',
              label: patch.status === 'done' ? '已完成待办' : '已恢复为待办',
              taskId: id,
              patch: { status: previous.status },
            });
          } else if (deadlineOnly && patch.deadline_raw !== undefined) {
            armUndo({
              kind: 'patch',
              label: patch.deadline_raw === '' ? '已清除截止时间' : '已顺延截止时间',
              taskId: id,
              patch: { deadline_raw: previous.deadlineRaw ?? '' },
            });
          }
        }
        return true;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        const parsed = parseCoreError(error);
        set((state) => ({ updatingIds: { ...state.updatingIds, [id]: false } }));
        get().pushToast('error', `更新失败：${parsed.message}`);
        return false;
      }
    },

    async toggleTaskStatus(id): Promise<boolean> {
      const task = get().tasks.find((item) => item.id === id);
      if (!task) return false;
      const nextStatus = task.status === 'done' ? 'todo' : 'done';
      const ok = await get().updateTask(id, { status: nextStatus });
      if (ok) get().pushToast('info', nextStatus === 'done' ? '已完成一条待办' : '已恢复为待办');
      return ok;
    },

    async setTaskPriority(id, priority): Promise<boolean> {
      const ok = await get().updateTask(id, { priority });
      if (ok) get().pushToast('info', '已更新优先级');
      return ok;
    },

    async deleteTask(id): Promise<boolean> {
      if (get().updatingIds[id]) return false;
      const pGen = providerGen;
      const previous = get().tasks.find((task) => task.id === id) ?? null;
      set((state) => ({ updatingIds: { ...state.updatingIds, [id]: true } }));
      try {
        await getActiveProvider().client.deleteTask(id);
        if (!isCurrentProviderGeneration(pGen)) return false;
        const doneDelta = previous?.status === 'done' ? -1 : 0;
        bumpResourceVersion('tasks');
        set((state) => {
          const nextUpdating = { ...state.updatingIds };
          delete nextUpdating[id];
          return {
            tasks: state.tasks.filter((task) => task.id !== id),
            updatingIds: nextUpdating,
            ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
          };
        });
        if (previous) {
          armUndo({ kind: 'restore', label: '已删除待办', snapshots: [taskToRestoreInput(previous)] });
        }
        get().pushToast('info', '已删除待办');
        return true;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        const parsed = parseCoreError(error);
        set((state) => ({ updatingIds: { ...state.updatingIds, [id]: false } }));
        get().pushToast('error', `删除失败：${parsed.message}`);
        return false;
      }
    },

    async clearDone(): Promise<number> {
      if (get().clearingDone) return 0;
      const localDoneCount = get().tasks.filter((task) => task.status === 'done').length;
      const knownDoneCount = get().doneTotal ?? localDoneCount;
      if (knownDoneCount === 0) {
        get().pushToast('info', '没有已完成的待办');
        return 0;
      }
      const pGen = providerGen;
      set({ clearingDone: true });
      try {
        const result = await getActiveProvider().client.clearDone();
        if (!isCurrentProviderGeneration(pGen)) return 0;
        const cleared = Math.max(0, Math.round(result.cleared));
        if (cleared > 0) {
          bumpResourceVersion('tasks');
          set((state) => ({
            tasks: state.tasks.filter((task) => task.status !== 'done'),
            doneTotal: 0,
            clearingDone: false,
          }));
          get().pushToast('success', `已清除 ${cleared} 条已完成待办`);
        } else {
          set({ clearingDone: false });
          get().pushToast('info', '没有已完成的待办');
        }
        return cleared;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return 0;
        const parsed = parseCoreError(error);
        set({ clearingDone: false });
        get().pushToast('error', `清除失败：${parsed.message}`);
        return 0;
      }
    },

    async bulkTasks(ids, action): Promise<boolean> {
      const uniqueIds: string[] = [];
      const seen = new Set<string>();
      for (const id of ids) {
        if (!id || seen.has(id)) continue;
        seen.add(id);
        uniqueIds.push(id);
      }
      if (uniqueIds.length === 0) {
        get().pushToast('info', '请先选择要操作的待办');
        return false;
      }
      if (get().bulkBusy) return false;
      const pGen = providerGen;
      const current = get().tasks;
      const selected = uniqueIds
        .map((id) => current.find((task) => task.id === id))
        .filter((task): task is Task => Boolean(task));

      set({ bulkBusy: true });
      try {
        const result = await getActiveProvider().client.bulkTasks(uniqueIds, action);
        if (!isCurrentProviderGeneration(pGen)) return false;
        // Respect the server's exact affected count; never substitute the requested count.
        const affected = Math.max(0, Math.round(result.affected));
        const hasAffectedIds = Array.isArray(result.affectedIds);
        const affectedIdList = hasAffectedIds ? result.affectedIds! : affected === 0 ? [] : uniqueIds;
        const affectedSet = new Set(affectedIdList);
        const affectedSelected = selected.filter((task) => affectedSet.has(task.id));
        const previous = affectedSelected.map((task) => ({ id: task.id, status: task.status }));

        bumpResourceVersion('tasks');
        if (affected === 0) {
          set({ bulkBusy: false });
          get().pushToast('info', '没有可操作的待办');
          await get().refreshTasks();
          return true;
        }

        if (action === 'delete') {
          const doneDelta = -affectedSelected.filter((task) => task.status === 'done').length;
          set((state) => ({
            tasks: state.tasks.filter((task) => !affectedSet.has(task.id)),
            bulkBusy: false,
            ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
          }));
          const snapshots = affectedSelected.map(taskToRestoreInput);
          if (snapshots.length > 0) {
            armUndo({ kind: 'restore', label: `已批量删除 ${snapshots.length} 项`, snapshots });
          }
          get().pushToast('info', `已批量删除 ${affected} 项待办`);
        } else {
          const nextStatus: TaskStatus = action === 'done' ? 'done' : 'todo';
          const doneDelta =
            nextStatus === 'done'
              ? affectedSelected.filter((task) => task.status === 'todo').length
              : -affectedSelected.filter((task) => task.status === 'done').length;
          set((state) => ({
            tasks: state.tasks.map((task) =>
              affectedSet.has(task.id)
                ? { ...task, status: nextStatus, completedAt: nextStatus === 'done' ? new Date().toISOString() : null }
                : task,
            ),
            bulkBusy: false,
            ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
          }));
          if (previous.length > 0) {
            armUndo({
              kind: 'bulk-status',
              label: action === 'done' ? `已批量完成 ${affected} 项` : `已批量设为待办 ${affected} 项`,
              previous,
            });
          }
          get().pushToast('info', action === 'done' ? `已批量完成 ${affected} 项待办` : `已批量恢复 ${affected} 项待办`);
        }
        await get().refreshTasks();
        return true;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        set({ bulkBusy: false });
        get().pushToast('error', `批量操作失败：${parseCoreError(error).message}`);
        return false;
      }
    },

    async dismissTaskAsNoise(id, options = {}): Promise<boolean> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const account = currentFeedbackAccount();
      const task = get().tasks.find((item) => item.id === id) ?? null;
      const muteChat = options.muteChat === true;
      const noiseKeyword = options.noiseKeyword?.trim() ?? '';
      const isStale = (): boolean =>
        pGen !== providerGen || aGen !== feedbackAccountGen || currentFeedbackAccount() !== account;
      try {
        const result = await getActiveProvider().client.dismissTask(id, {
          mute_chat: muteChat,
          noise_keyword: noiseKeyword || undefined,
        });
        if (isStale()) return false;
        const needsConfigRefresh = Boolean(
          result.mutedChat || result.addedKeyword || (muteChat && task?.chatName) || noiseKeyword,
        );
        if (needsConfigRefresh) {
          await get().refreshConfig();
          if (isStale()) return false;
        }
        const doneDelta = task?.status === 'done' ? -1 : 0;
        bumpResourceVersion('tasks');
        set((state) => ({
          tasks: state.tasks.filter((item) => item.id !== id),
          ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
        }));
        const mutedChat = result.mutedChat ?? (muteChat && task?.chatName ? task.chatName : null);
        const addedKeyword = result.addedKeyword ?? (noiseKeyword || null);
        let undoArmed = false;
        if (task) {
          undoArmed = armUndo({
            kind: 'restore',
            label: mutedChat || addedKeyword ? '已标记为非待办（撤销仅恢复待办）' : '已标记为非待办',
            snapshots: [taskToRestoreInput(task)],
          });
        }
        if (!undoArmed) {
          const extras: string[] = [];
          if (mutedChat) extras.push(`已屏蔽会话「${mutedChat}」`);
          if (addedKeyword) extras.push(`已添加降噪关键词「${addedKeyword}」`);
          get().pushToast('info', `已标记为非待办${extras.length > 0 ? ` · ${extras.join(' · ')}` : ''}`);
        }
        return true;
      } catch (error) {
        if (isStale()) return false;
        get().pushToast('error', `标记非待办失败：${parseCoreError(error).message}`);
        return false;
      }
    },

    async dismissTaskWithFeedback(id, input): Promise<DismissFeedbackSubmitOutcome> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const requestId = input.requestId?.trim() || makeRequestId('dismiss');
      const account = currentFeedbackAccount();
      const initialAccount = input.initialAccount?.trim() ?? '';
      const accountChangedOutcome = (): DismissFeedbackSubmitOutcome => ({
        ok: false,
        requestId,
        code: 'ACCOUNT_CHANGED',
        message: '当前微信账号已切换，请关闭后重新核对',
        error: new CoreApiError('当前微信账号已切换，请关闭后重新核对', null, 'ACCOUNT_CHANGED'),
      });
      const isStale = (): boolean => {
        const current = currentFeedbackAccount();
        return (
          pGen !== providerGen ||
          aGen !== feedbackAccountGen ||
          current !== account ||
          (initialAccount !== '' && current !== initialAccount)
        );
      };
      if (initialAccount !== '' && account !== initialAccount) {
        return accountChangedOutcome();
      }
      const task = get().tasks.find((item) => item.id === id) ?? null;
      const expectedRevision = input.expectedTaskRevision.trim();
      if (!expectedRevision) {
        return {
          ok: false,
          requestId,
          code: 'TASK_CHANGED',
          message: '待办版本已更新，请重新打开后再试',
          error: new CoreApiError('待办版本已更新，请重新打开后再试', null, 'TASK_CHANGED'),
        };
      }
      const client = getActiveProvider().client;
      const sentAt = Date.now();
      try {
        const result = await client.dismissTaskWithFeedback(id, {
          request_id: requestId,
          expected_task_revision: expectedRevision,
          reason: input.reason.trim(),
          context_mode: input.contextMode,
          ...(input.includeLegacyContext !== undefined ? { include_legacy_context: input.includeLegacyContext } : {}),
          ...(input.expectedContextDigest?.trim()
            ? { expected_context_digest: input.expectedContextDigest.trim() }
            : {}),
          mute_chat: input.muteChat === true,
          ...(input.noiseKeyword?.trim() ? { noise_keyword: input.noiseKeyword.trim() } : {}),
        });
        const receivedAt = Date.now();
        if (isStale()) {
          void get().refreshTasks();
          return accountChangedOutcome();
        }
        if (
          !result ||
          (result.operationState !== 'committed' && result.operationState !== 'undone') ||
          result.ok !== true ||
          (result.operationState === 'committed' &&
            (result.dismissed !== true ||
              !result.undo?.operationId ||
              !Number.isFinite(result.undo.expiresAt) ||
              result.undo.expiresAt <= 0 ||
              !result.feedback?.id ||
              !Number.isFinite(result.serverNow) ||
              result.serverNow <= 0)) ||
          (result.operationState === 'undone' &&
            (result.alreadyUndone !== true || result.dismissed !== false || !result.operationId))
        ) {
          await Promise.all([get().refreshTasks(), get().refreshFeedbackList()]);
          if (isStale()) return accountChangedOutcome();
          const protocolErr = new CoreApiError('核心服务响应异常，请稍后重试', null, 'PROTOCOL_ERROR');
          return { ok: false, requestId, code: protocolErr.code, message: protocolErr.message, error: protocolErr };
        }
        const rttMs = Math.max(0, receivedAt - sentAt);
        if (result.operationState === 'undone') {
          // Replay of an already-undone request: no undo bar, refresh authoritative state.
          await Promise.all([get().refreshTasks(), get().refreshFeedbackList()]);
          if (isStale()) return accountChangedOutcome();
          bumpFeedbackVersion();
          return { ok: true, operationState: 'undone', result, requestId, rttMs };
        }
        const committed = result;
        const windowMs = Math.max(0, committed.undo.expiresAt - committed.serverNow) * 1000;
        const deadlineAt = receivedAt + Math.max(0, windowMs - rttMs);
        const doneDelta = task?.status === 'done' ? -1 : 0;
        bumpResourceVersion('tasks');
        set((state) => ({
          tasks: state.tasks.filter((item) => item.id !== id),
          ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
        }));
        const hasConfigExtras = Boolean(committed.mutedChat || committed.addedKeyword || committed.configChanged);
        if (hasConfigExtras) {
          const current = get().config;
          if (current) {
            const nextIgnore =
              committed.mutedChat && !current.ignoreSessions.some((entry) => entry.toLowerCase() === committed.mutedChat!.toLowerCase())
                ? [...current.ignoreSessions, committed.mutedChat]
                : current.ignoreSessions;
            const nextKeywords =
              committed.addedKeyword && !current.noiseKeywords.some((entry) => entry.toLowerCase() === committed.addedKeyword!.toLowerCase())
                ? [...current.noiseKeywords, committed.addedKeyword]
                : current.noiseKeywords;
            bumpResourceVersion('config');
            const nextConfig = { ...current, ignoreSessions: nextIgnore, noiseKeywords: nextKeywords };
            latestCompleteConfig = nextConfig;
            set({ config: nextConfig });
          }
          void get().refreshConfig();
        }
        await get().refreshFeedbackList();
        if (isStale()) {
          void get().refreshTasks();
          return accountChangedOutcome();
        }
        bumpFeedbackVersion();
        const armNow = Date.now();
        const remainingMs = Math.max(0, deadlineAt - armNow);
        const durationMs = Math.min(8000, remainingMs);
        const label =
          committed.mutedChat ||
          committed.addedKeyword ||
          committed.configChanged ||
          input.muteChat ||
          input.noiseKeyword?.trim()
            ? '已标记为非待办（撤销仅恢复待办）'
            : '已标记为非待办';
        let undoArmed = false;
        if (durationMs > 0) {
          undoArmed = armUndo({
            kind: 'dismiss',
            label,
            operationId: committed.undo.operationId || committed.operationId,
            taskId: committed.taskId || id,
            feedbackId: committed.feedback.id,
            feedbackRevision: committed.feedback.revision,
            armedAt: armNow,
            expiresAt: armNow + durationMs,
            durationMs,
          });
        }
        if (!undoArmed) {
          clearUndoTimer();
          set({ undoEntry: null });
          // No usable undo window: show exactly one compact status notice.
          get().pushToast('info', '已标记为非待办');
        }
        return { ok: true, operationState: 'committed', result: committed, requestId, rttMs, durationMs };
      } catch (error) {
        if (isStale()) return accountChangedOutcome();
        const parsed = parseCoreError(error);
        if (parsed.code === 'PROTOCOL_ERROR') {
          // Protocol anomaly: never treat as success; refresh authoritative state.
          await Promise.all([get().refreshTasks(), get().refreshFeedbackList()]);
          if (isStale()) return accountChangedOutcome();
        } else if (parsed.code === 'CONFIG_APPLIED_DISMISS_FAILED') {
          void get().refreshConfig();
          void get().refreshFeedbackList();
        } else if (parsed.code === 'CONTEXT_CHANGED' || parsed.code === 'TASK_CHANGED') {
          void get().refreshTasks();
        }
        return { ok: false, requestId, error: parsed, code: parsed.code, message: parsed.message };
      }
    },

    async getTaskDismissContext(taskId, options = {}): Promise<TaskDismissContextPreview> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const locked = options.expectedAccount?.trim() ?? '';
      const account = currentFeedbackAccount();
      if ((locked && locked !== account) || (!account && locked)) {
        throw new CoreApiError('当前微信账号已切换，请关闭后重新核对', null, 'ACCOUNT_CHANGED');
      }
      const preview = await getActiveProvider().client.getTaskDismissContext(taskId);
      if (
        pGen !== providerGen ||
        aGen !== feedbackAccountGen ||
        (locked && currentFeedbackAccount() !== locked) ||
        currentFeedbackAccount() !== account
      ) {
        throw new CoreApiError('当前微信账号已切换，请关闭后重新核对', null, 'ACCOUNT_CHANGED');
      }
      return preview;
    },

    openFeedbackManager(): void {
      set({
        feedbackManagerOpen: true,
        feedbackQuery: '',
        feedbackTalker: '',
        feedbackOffset: 0,
        feedbackDetailId: null,
        feedbackDetail: null,
        feedbackDetailLoading: false,
        feedbackDetailError: null,
      });
      void get().refreshFeedbackList({ q: '', talker: '', offset: 0 });
    },

    closeFeedbackManager(): void {
      feedbackDetailGen += 1;
      set({
        feedbackManagerOpen: false,
        feedbackDetailId: null,
        feedbackDetail: null,
        feedbackDetailLoading: false,
        feedbackDetailError: null,
      });
      // Restore the unfiltered total shown on the Settings entry row.
      if (get().feedbackQuery || get().feedbackTalker || get().feedbackOffset > 0) {
        void get().refreshFeedbackList({ q: '', talker: '', offset: 0 });
      }
    },

    async refreshFeedbackList(params = {}): Promise<void> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const accountKey = currentFeedbackAccount();
      const gen = ++feedbackListGen;
      const state = get();
      const query = params.q !== undefined ? params.q : state.feedbackQuery;
      const talker = params.talker !== undefined ? params.talker : state.feedbackTalker;
      const offset = Math.max(0, Math.round(params.offset ?? state.feedbackOffset));
      const limit = Math.min(50, Math.max(1, Math.round(params.limit ?? state.feedbackLimit)));
      if (params.q !== undefined || params.talker !== undefined || params.offset !== undefined || params.limit !== undefined) {
        set({ feedbackQuery: query, feedbackTalker: talker, feedbackOffset: offset, feedbackLimit: limit });
      }
      if (!accountKey) {
        set({ feedbackLoading: false, feedbackError: null });
        return;
      }
      set({ feedbackLoading: true, feedbackError: null });
      try {
        const res = await getActiveProvider().client.listDismissFeedback({
          limit,
          offset,
          ...(query.trim() ? { q: query.trim() } : {}),
          ...(talker.trim() ? { talker: talker.trim() } : {}),
        });
        if (
          pGen !== providerGen ||
          aGen !== feedbackAccountGen ||
          gen !== feedbackListGen ||
          accountKey !== currentFeedbackAccount()
        ) {
          return;
        }
        set({
          feedbackItems: res.items,
          feedbackTotal: res.total,
          feedbackTalks: res.talks,
          feedbackLimit: res.limit || limit,
          feedbackOffset: res.offset ?? offset,
          feedbackLoading: false,
          feedbackError: null,
        });
      } catch (error) {
        if (
          pGen !== providerGen ||
          aGen !== feedbackAccountGen ||
          gen !== feedbackListGen ||
          accountKey !== currentFeedbackAccount()
        ) {
          return;
        }
        set({ feedbackLoading: false, feedbackError: parseCoreError(error).message });
      }
    },

    async openFeedbackDetail(id): Promise<void> {
      const cached = get().feedbackItems.find((item) => item.id === id) ?? null;
      set({
        feedbackDetailId: id,
        feedbackDetail: cached,
        feedbackDetailLoading: true,
        feedbackDetailError: null,
      });
      await get().refreshFeedbackDetail(id);
    },

    async refreshFeedbackDetail(id): Promise<DismissFeedbackItem | null> {
      const targetId = (id ?? get().feedbackDetailId ?? '').trim();
      if (!targetId) return null;
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const accountKey = currentFeedbackAccount();
      if (!accountKey) {
        set({ feedbackDetail: null, feedbackDetailId: null, feedbackDetailLoading: false, feedbackDetailError: null });
        return null;
      }
      const gen = ++feedbackDetailGen;
      set({ feedbackDetailLoading: true, feedbackDetailError: null });
      try {
        const item = await getActiveProvider().client.getDismissFeedback(targetId);
        if (
          pGen !== providerGen ||
          aGen !== feedbackAccountGen ||
          gen !== feedbackDetailGen ||
          accountKey !== currentFeedbackAccount()
        ) {
          return null;
        }
        if (get().feedbackDetailId !== targetId) return null;
        set({ feedbackDetail: item, feedbackDetailLoading: false, feedbackDetailError: null });
        return item;
      } catch (error) {
        if (
          pGen !== providerGen ||
          aGen !== feedbackAccountGen ||
          gen !== feedbackDetailGen ||
          accountKey !== currentFeedbackAccount()
        ) {
          return null;
        }
        if (get().feedbackDetailId !== targetId) return null;
        const parsed = parseCoreError(error);
        const isNotFound = parsed.status === 404 || parsed.code === 'NOT_FOUND';
        if (isNotFound) {
          const state = get();
          const existed = state.feedbackItems.some((entry) => entry.id === targetId);
          feedbackDetailGen += 1;
          set({
            feedbackDetailId: null,
            feedbackDetail: null,
            feedbackDetailLoading: false,
            feedbackDetailError: '记录已被删除',
            ...(existed
              ? {
                  feedbackItems: state.feedbackItems.filter((entry) => entry.id !== targetId),
                  feedbackTotal: Math.max(0, state.feedbackTotal - 1),
                }
              : {}),
          });
          return null;
        }
        set({
          feedbackDetailLoading: false,
          feedbackDetailError: parsed.message,
        });
        return null;
      }
    },

    closeFeedbackDetail(): void {
      feedbackDetailGen += 1;
      set({
        feedbackDetailId: null,
        feedbackDetail: null,
        feedbackDetailLoading: false,
        feedbackDetailError: null,
      });
    },

    async updateDismissFeedback(id, input): Promise<DismissFeedbackItem> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const accountKey = currentFeedbackAccount();
      const isStale = (): boolean =>
        pGen !== providerGen ||
        aGen !== feedbackAccountGen ||
        accountKey === '' ||
        currentFeedbackAccount() !== accountKey;
      const accountChangedError = (): CoreApiError =>
        new CoreApiError('当前微信账号已切换', null, 'ACCOUNT_CHANGED');
      if (!accountKey) throw accountChangedError();
      feedbackOpSeq += 1;
      const opId = feedbackOpSeq;
      try {
        const updated = await getActiveProvider().client.updateDismissFeedback(id, {
          reason: input.reason,
          revision: input.revision,
        });
        if (isStale()) throw accountChangedError();
        bumpFeedbackVersion();
        markUndoFeedbackChanged(id, updated.revision);
        set((state) => ({
          feedbackItems: state.feedbackItems.map((item) => (item.id === id ? updated : item)),
          ...(state.feedbackDetailId === id ? { feedbackDetail: updated } : {}),
          ...(feedbackOpSeq === opId ? { feedbackDetailError: null } : {}),
        }));
        await get().refreshFeedbackList();
        if (isStale()) throw accountChangedError();
        const stateNow = get();
        if (stateNow.feedbackManagerOpen && stateNow.feedbackDetailId === id) {
          await get().refreshFeedbackDetail(id);
          if (isStale()) throw accountChangedError();
        }
        return updated;
      } catch (error) {
        if (isStale()) throw accountChangedError();
        const parsed = parseCoreError(error);
        if (parsed.code === 'FEEDBACK_CHANGED') markUndoFeedbackChanged(id);
        if (parsed.code === 'FEEDBACK_CHANGED' || parsed.status === 404) {
          void get().refreshFeedbackList();
          if (get().feedbackDetailId === id) void get().refreshFeedbackDetail(id);
        }
        throw parsed;
      }
    },

    async deleteDismissFeedback(id, revision): Promise<{ ok: boolean; deleted: boolean; id: string }> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const accountKey = currentFeedbackAccount();
      const isStale = (): boolean =>
        pGen !== providerGen ||
        aGen !== feedbackAccountGen ||
        accountKey === '' ||
        currentFeedbackAccount() !== accountKey;
      const accountChangedError = (): CoreApiError =>
        new CoreApiError('当前微信账号已切换', null, 'ACCOUNT_CHANGED');
      if (!accountKey) throw accountChangedError();
      try {
        const result = await getActiveProvider().client.deleteDismissFeedback(id, revision);
        if (isStale()) throw accountChangedError();
        bumpFeedbackVersion();
        const stateNow = get();
        if (stateNow.feedbackDetailId === id || stateNow.feedbackDetail?.id === id) {
          invalidateFeedbackDetailIf(id, stateNow.feedbackDetail?.id === id);
        }
        set((state) => ({
          feedbackItems: state.feedbackItems.filter((item) => item.id !== id),
          feedbackTotal: Math.max(0, state.feedbackTotal - 1),
          feedbackDetail: state.feedbackDetail?.id === id ? null : state.feedbackDetail,
        }));
        await get().refreshFeedbackList();
        if (isStale()) throw accountChangedError();
        return result;
      } catch (error) {
        if (isStale()) throw accountChangedError();
        const parsed = parseCoreError(error);
        if (parsed.code === 'FEEDBACK_CHANGED') markUndoFeedbackChanged(id);
        if (parsed.code === 'FEEDBACK_CHANGED' || parsed.status === 404) {
          void get().refreshFeedbackList();
          if (get().feedbackDetailId === id) void get().refreshFeedbackDetail(id);
        }
        throw parsed;
      }
    },

    async getDismissFeedbackRecapturePreview(id): Promise<DismissFeedbackRecapturePreview> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const accountKey = currentFeedbackAccount();
      if (!accountKey) throw new CoreApiError('当前微信账号已切换', null, 'ACCOUNT_CHANGED');
      const preview = await getActiveProvider().client.getDismissFeedbackRecapturePreview(id);
      if (
        pGen !== providerGen ||
        aGen !== feedbackAccountGen ||
        accountKey === '' ||
        currentFeedbackAccount() !== accountKey
      ) {
        throw new CoreApiError('当前微信账号已切换', null, 'ACCOUNT_CHANGED');
      }
      return preview;
    },

    async recaptureDismissFeedback(id, input): Promise<DismissFeedbackRecaptureResult> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const accountKey = currentFeedbackAccount();
      const isStale = (): boolean =>
        pGen !== providerGen ||
        aGen !== feedbackAccountGen ||
        accountKey === '' ||
        currentFeedbackAccount() !== accountKey;
      const accountChangedError = (): CoreApiError =>
        new CoreApiError('当前微信账号已切换', null, 'ACCOUNT_CHANGED');
      if (!accountKey) throw accountChangedError();
      try {
        const result = await getActiveProvider().client.recaptureDismissFeedback(id, {
          revision: input.revision,
          expected_context_digest: input.expected_context_digest,
          ...(input.include_legacy_context !== undefined
            ? { include_legacy_context: input.include_legacy_context }
            : {}),
        });
        if (isStale()) throw accountChangedError();
        bumpFeedbackVersion();
        markUndoFeedbackChanged(id, result.revision);
        set((state) => ({
          feedbackItems: state.feedbackItems.map((item) => (item.id === id ? result.item : item)),
          ...(state.feedbackDetailId === id ? { feedbackDetail: result.item } : {}),
        }));
        await get().refreshFeedbackList();
        if (isStale()) throw accountChangedError();
        const stateNow = get();
        if (stateNow.feedbackManagerOpen && stateNow.feedbackDetailId === id) {
          await get().refreshFeedbackDetail(id);
          if (isStale()) throw accountChangedError();
        }
        return result;
      } catch (error) {
        if (isStale()) throw accountChangedError();
        const parsed = parseCoreError(error);
        if (parsed.code === 'FEEDBACK_CHANGED') markUndoFeedbackChanged(id);
        if (parsed.code === 'CONTEXT_CHANGED' || parsed.code === 'FEEDBACK_CHANGED' || parsed.status === 404) {
          void get().refreshFeedbackList();
          if (get().feedbackDetailId === id) void get().refreshFeedbackDetail(id);
        }
        throw parsed;
      }
    },

    async copyDailyDigest(): Promise<boolean> {
      const pGen = providerGen;
      try {
        const digest = await getActiveProvider().client.getDailyDigest();
        if (!isCurrentProviderGeneration(pGen)) return false;
        const copied = await copyTextToClipboard(digest.markdown);
        if (!isCurrentProviderGeneration(pGen)) return false;
        if (!copied) {
          get().pushToast('warn', '已生成全部待办简报，但系统剪贴板不可用');
          return false;
        }
        get().pushToast('success', formatDailyDigestToast(digest.counts));
        return true;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        get().pushToast('error', `复制简报失败：${parseCoreError(error).message}`);
        return false;
      }
    },

    async undoLast(options = {}): Promise<boolean> {
      const entry = get().undoEntry;
      if (!entry) return false;
      if (get().undoing) return false;
      if (Date.now() > entry.expiresAt) {
        get().clearUndo();
        return false;
      }
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const account = currentFeedbackAccount();
      const opId = entry.opId;
      const isStale = (): boolean => {
        if (pGen !== providerGen || aGen !== feedbackAccountGen) return true;
        return currentFeedbackAccount() !== account;
      };
      const staleReturn = (): false => {
        // A real account/provider switch already cleared `undoing`; this only
        // guards an out-of-band account key change without a sync event.
        if (pGen === providerGen && aGen === feedbackAccountGen && get().undoing) {
          set({ undoing: false });
        }
        return false;
      };
      const isCurrentEntry = (): boolean => get().undoEntry?.opId === opId;
      set({ undoing: true });
      const client = getActiveProvider().client;
      try {
        if (entry.kind === 'dismiss') {
          const result = await client.undoDismissOperation(
            entry.operationId,
            entry.conflict && options.keepFeedback === true ? { keep_feedback: true } : {},
          );
          if (isStale()) return staleReturn();
          const expectedTaskId = entry.taskId.trim();
          const responseTaskIds = [result.taskId, result.task?.id]
            .map((id) => (typeof id === 'string' ? id.trim() : ''))
            .filter((id) => id !== '');
          if (responseTaskIds.some((id) => id !== expectedTaskId)) {
            set({ undoing: false });
            return false;
          }
          if (result.restored && result.task) {
            const restored = result.task;
            const restoredAccount = restored.sourceAccount?.trim() ?? '';
            if (account === '' || restoredAccount !== account) {
              // Never merge a restored task belonging to a different or cleared account.
              void get().refreshTasks();
              set({ undoing: false });
              return false;
            }
            if (isStale()) return staleReturn();
            const exists = get().tasks.some((task) => task.id === restored.id);
            const doneDelta = !exists && restored.status === 'done' ? 1 : 0;
            bumpResourceVersion('tasks');
            set((state) => ({
              tasks: exists
                ? state.tasks.map((task) => (task.id === restored.id ? restored : task))
                : [restored, ...state.tasks],
              ...(doneDelta > 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
            }));
          } else {
            // Idempotent undo supplement: fetch tasks guarded by account
            // generation AND verify the target task's owning account before
            // writing tasks/doneTotal. A same-generation different-owner
            // target must never be merged and must fail the undo.
            // Always verify the original target task, never a response-supplied
            // taskId that could bypass ownership evidence for entry.taskId.
            const targetTaskId = entry.taskId.trim();
            if (!targetTaskId || !account) {
              set({ undoing: false });
              return false;
            }
            const refreshed = await refreshTasksInternal({
              verifyTaskId: targetTaskId,
              verifyOwner: account,
            });
            if (isStale()) return staleReturn();
            if (!refreshed.ok || refreshed.ownershipRejected) {
              set({ undoing: false });
              return false;
            }
          }
          if (isStale()) return staleReturn();
          const keepFeedback = options.keepFeedback === true;
          if (result.feedbackRemoved || (result.alreadyUndone && !keepFeedback)) {
            const current = get();
            const ids = Array.from(new Set([entry.feedbackId, result.feedbackId].filter((id) => Boolean(id))));
            for (const feedbackId of ids) {
              if (current.feedbackDetailId === feedbackId || current.feedbackDetail?.id === feedbackId) {
                invalidateFeedbackDetailIf(feedbackId, current.feedbackDetail?.id === feedbackId);
              }
            }
          }
          bumpFeedbackVersion();
          await get().refreshFeedbackList();
          if (isStale()) return staleReturn();
          if (isCurrentEntry()) {
            clearUndoTimer();
            set({ undoEntry: null, undoing: false });
          } else {
            set({ undoing: false });
          }
          get().pushToast('info', '已撤销上一步操作');
          return true;
        }
        if (entry.kind === 'patch') {
          const beforeStatus = get().tasks.find((task) => task.id === entry.taskId)?.status;
          const updated = await client.updateTask(entry.taskId, entry.patch);
          if (isStale()) return staleReturn();
          let doneDelta = 0;
          if (beforeStatus === 'todo' && updated.status === 'done') doneDelta = 1;
          else if (beforeStatus === 'done' && updated.status === 'todo') doneDelta = -1;
          bumpResourceVersion('tasks');
          set((state) => ({
            tasks: state.tasks.map((task) => (task.id === entry.taskId ? updated : task)),
            ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
          }));
        } else if (entry.kind === 'bulk-status') {
          const todoIds = entry.previous.filter((item) => item.status === 'todo').map((item) => item.id);
          const doneIds = entry.previous.filter((item) => item.status === 'done').map((item) => item.id);
          if (todoIds.length > 0) {
            await client.bulkTasks(todoIds, 'todo');
            if (isStale()) return staleReturn();
            bumpResourceVersion('tasks');
            const todoIdSet = new Set(todoIds);
            set((state) => {
              let doneDelta = 0;
              const tasks = state.tasks.map((task) => {
                if (!todoIdSet.has(task.id)) return task;
                if (task.status === 'done') doneDelta -= 1;
                return { ...task, status: 'todo' as const, completedAt: null };
              });
              return {
                tasks,
                ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
              };
            });
            if (doneIds.length > 0) {
              // Todo items are restored now; shrink the pending Undo entry to
              // the remaining done items so a retry never replays finished work.
              const remaining = entry.previous.filter((item) => item.status === 'done');
              set((state) => {
                if (state.undoEntry?.opId !== opId) return {};
                return { undoEntry: { ...entry, previous: remaining } };
              });
            }
          }
          if (doneIds.length > 0) {
            await client.bulkTasks(doneIds, 'done');
            if (isStale()) return staleReturn();
            bumpResourceVersion('tasks');
            const doneIdSet = new Set(doneIds);
            set((state) => {
              let doneDelta = 0;
              const tasks = state.tasks.map((task) => {
                if (!doneIdSet.has(task.id)) return task;
                if (task.status !== 'done') doneDelta += 1;
                return {
                  ...task,
                  status: 'done' as const,
                  completedAt: task.completedAt ?? new Date().toISOString(),
                };
              });
              return {
                tasks,
                ...(doneDelta !== 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
              };
            });
          }
          await get().refreshTasks();
          if (isStale()) return staleReturn();
        } else if (entry.kind === 'restore') {
          const restored: Task[] = [];
          for (let index = 0; index < entry.snapshots.length; index += 1) {
            let task: Task;
            try {
              task = await client.restoreTask(entry.snapshots[index]!);
            } catch (error) {
              if (isStale()) return staleReturn();
              if (restored.length > 0) {
                // Merge the tasks already restored and shrink the pending
                // entry so retrying Undo never duplicates them.
                const restoredIds = new Set(restored.map((item) => item.id));
                const doneDelta = restored.filter((item) => item.status === 'done').length;
                set((state) => ({
                  tasks: [...restored, ...state.tasks.filter((item) => !restoredIds.has(item.id))],
                  ...(state.undoEntry?.opId === opId
                    ? { undoEntry: { ...entry, snapshots: entry.snapshots.slice(index) } }
                    : {}),
                  ...(doneDelta > 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
                }));
              }
              throw error;
            }
            if (isStale()) return staleReturn();
            const restoredAccount = task.sourceAccount?.trim() ?? '';
            if (restoredAccount !== '' && restoredAccount !== account) {
              void get().refreshTasks();
              set({ undoing: false });
              return false;
            }
            restored.push(task);
          }
          if (isStale()) return staleReturn();
          bumpResourceVersion('tasks');
          const doneDelta = restored.filter((task) => task.status === 'done').length;
          set((state) => {
            const restoredIds = new Set(restored.map((task) => task.id));
            const remaining = state.tasks.filter((task) => !restoredIds.has(task.id));
            return {
              tasks: [...restored, ...remaining],
              ...(doneDelta > 0 ? { doneTotal: adjustDoneTotal(state.doneTotal, doneDelta) } : {}),
            };
          });
        }
        if (isStale()) return staleReturn();
        if (isCurrentEntry()) {
          clearUndoTimer();
          set({ undoEntry: null, undoing: false });
        } else {
          // A newer Undo entry (opId) was armed while this undo was in flight;
          // never clear or overwrite it with this operation's fallback.
          set({ undoing: false });
        }
        get().pushToast('info', '已撤销上一步操作');
        return true;
      } catch (error) {
        if (isStale()) return staleReturn();
        set({ undoing: false });
        const parsed = parseCoreError(error);
        if (entry.kind === 'dismiss') {
          if (parsed.code === 'FEEDBACK_CHANGED') {
            // Never auto-confirm a modified feedback record: surface the
            // conflict in the UndoBar and wait for an explicit click.
            markUndoFeedbackChanged(entry.feedbackId);
            void get().refreshFeedbackList();
            return false;
          }
          if (
            parsed.code === 'UNDO_EXPIRED' ||
            parsed.code === 'NOT_FOUND' ||
            parsed.code === 'ACCOUNT_UNAVAILABLE' ||
            parsed.status === 404 ||
            parsed.status === 410
          ) {
            if (isCurrentEntry()) {
              clearUndoTimer();
              set({ undoEntry: null });
            }
            void get().refreshTasks();
            const message = parsed.code === 'UNDO_EXPIRED' || parsed.status === 410 ? '撤销窗口已过期' : parsed.message;
            get().pushToast('error', `撤销失败：${message}`);
            return false;
          }
        }
        get().pushToast('error', `撤销失败：${parsed.message}`);
        return false;
      }
    },

    clearUndo(): void {
      clearUndoTimer();
      set({ undoEntry: null });
    },

    async runSync(mode, lookbackHours): Promise<boolean> {
      if (get().syncing) {
        get().pushToast('info', '已有同步任务进行中，请稍候');
        return false;
      }
      const pGen = providerGen;
      const initialMessage = mode === 'rescan' ? `正在补扫最近 ${lookbackHours ?? 3} 小时的消息…` : '正在启动增量同步…';
      set({
        syncing: true,
        syncProgress: makeProgress('', 'start', initialMessage, 4),
      });
      try {
        const request = mode === 'rescan' ? { mode, lookback_hours: lookbackHours ?? 3 } : { mode };
        const started = await getActiveProvider().client.startSync(request);
        if (!isCurrentProviderGeneration(pGen)) return false;
        set((state) => ({
          syncProgress: state.syncProgress
            ? { ...state.syncProgress, runId: started.runId, message: '同步任务已启动，正在读取本地数据库…', percent: 10 }
            : makeProgress(started.runId, 'start', '同步任务已启动…', 10),
        }));
        if (get().providerMode === 'live') scheduleSyncPolling(started.runId);
        return true;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        const parsed = parseCoreError(error);
        set({ syncing: false, syncProgress: null });
        get().pushToast('error', `同步失败：${parsed.message}`);
        return false;
      }
    },

    async decryptWechat(force = false): Promise<boolean> {
      if (get().wechatBusy) return false;
      const pGen = providerGen;
      set({ wechatBusy: true });
      try {
        const result = await getActiveProvider().client.decryptWechat(force);
        if (!isCurrentProviderGeneration(pGen)) return false;
        set({ wechatBusy: false });
        const parts = [`已解密 ${result.decrypted} 个数据库`];
        if (result.skipped > 0) parts.push(`跳过 ${result.skipped} 个未变化`);
        if (result.failed > 0) parts.push(`失败 ${result.failed} 个`);
        get().pushToast(result.failed > 0 ? 'warn' : 'success', result.message ? `${result.message}（${parts.join('，')}）` : parts.join('，'));
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return result.failed === 0;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        const parsed = parseCoreError(error);
        set({ wechatBusy: false });
        get().pushToast('error', `解密失败：${parsed.message}`);
        return false;
      }
    },

    async importLegacyKeys(): Promise<boolean> {
      if (get().wechatBusy) return false;
      const pGen = providerGen;
      set({ wechatBusy: true });
      try {
        const result = await getActiveProvider().client.importLegacyKeys();
        if (!isCurrentProviderGeneration(pGen)) return false;
        set({ wechatBusy: false });
        get().pushToast(
          result.imported > 0 ? 'success' : 'info',
          `旧版密钥迁移完成 · 导入 ${result.imported} 把，校验通过 ${result.verified} 把` + (result.skipped > 0 ? `，跳过 ${result.skipped} 把` : ''),
        );
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return result.imported >= 0;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return false;
        const parsed = parseCoreError(error);
        set({ wechatBusy: false });
        get().pushToast('error', `导入旧版密钥失败：${parsed.message}`);
        return false;
      }
    },

    async addWechatKey(keyHex, wxid): Promise<{ ok: boolean; message: string }> {
      const pGen = providerGen;
      try {
        const result = await getActiveProvider().client.addWechatKey(keyHex, wxid);
        if (!isCurrentProviderGeneration(pGen)) return { ok: false, message: '' };
        get().pushToast(result.ok ? 'success' : 'error', result.message ?? (result.ok ? '密钥已保存' : '密钥校验失败'));
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return { ok: result.ok, message: result.message ?? '' };
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return { ok: false, message: '' };
        const parsed = parseCoreError(error);
        get().pushToast('error', `保存密钥失败：${parsed.message}`);
        return { ok: false, message: parsed.message };
      }
    },

    async setWechatImageKey(aesKey, wxid): Promise<{ ok: boolean; message: string }> {
      const pGen = providerGen;
      try {
        const result = await getActiveProvider().client.setWechatImageKey(aesKey, wxid);
        if (!isCurrentProviderGeneration(pGen)) return { ok: false, message: '' };
        const masked = result.imageKeyMasked ? ` · ${result.imageKeyMasked}` : '';
        const message = result.ok
          ? result.verified
            ? `图片密钥校验通过并已保存到钥匙串${masked}${result.sampleCount > 0 ? `（校验样本 ${result.sampleCount} 个）` : ''}`
            : `图片密钥已保存到钥匙串${masked}（暂无可校验的本机样本）`
          : '图片密钥校验失败';
        get().pushToast(result.ok ? (result.verified ? 'success' : 'warn') : 'error', message);
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return { ok: result.ok, message };
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return { ok: false, message: '' };
        const parsed = parseCoreError(error);
        get().pushToast('error', `保存图片密钥失败：${parsed.message}`);
        return { ok: false, message: parsed.message };
      }
    },

    async autoDeriveWechatImageKey(wxid): Promise<{ ok: boolean; message: string }> {
      const pGen = providerGen;
      try {
        const result = await getActiveProvider().client.autoDeriveWechatImageKey(wxid);
        if (!isCurrentProviderGeneration(pGen)) return { ok: false, message: '' };
        const masked = result.imageKeyMasked ? ` · ${result.imageKeyMasked}` : '';
        const message = result.ok
          ? `已离线自动识别并保存 V2 图片密钥${masked}${result.sampleCount > 0 ? `（通过 ${result.sampleCount} 个样本校验）` : ''}`
          : '未能自动识别 V2 图片密钥';
        get().pushToast(result.ok ? 'success' : 'warn', message);
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return { ok: result.ok, message };
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return { ok: false, message: '' };
        const parsed = parseCoreError(error);
        get().pushToast('error', `自动识别图片密钥失败：${parsed.message}`);
        return { ok: false, message: parsed.message };
      }
    },

    async saveConfig(update): Promise<CoreConfig | null> {
      const pGen = providerGen;
      const aGen = feedbackAccountGen;
      const seq = ++configOpSeq;
      const expectedAccount =
        update.wechat_account !== undefined
          ? update.wechat_account.trim()
          : currentFeedbackAccount();
      const saveSeq = ++configSaveSeq;
      pendingConfigSave = {
        pGen,
        seq,
        expectedAccount,
        update,
        selfAccountGen: null,
        startAuthorityVersion: configAuthorityVersion,
        selfAuthorityVersion: null,
        observedSnapshot: null,
        observedRawEvent: null,
        deferredRead: null,
      };
      set({ savingConfig: true });
      try {
        const saved = await getActiveProvider().client.updateConfig(update);
        if (!isCurrentProviderGeneration(pGen)) return null;
        const savedAccount = (saved.wechatAccount ?? '').trim();
        const stateNow = get();
        const currentAccountNow = resolveFeedbackAccount(stateNow).trim();
        const pending =
          configSaveSeq === saveSeq && pendingConfigSave?.pGen === pGen
            ? pendingConfigSave
            : null;
        const selfAccountGenAcknowledged =
          pending !== null &&
          pending.selfAccountGen !== null &&
          feedbackAccountGen === pending.selfAccountGen;
        const accountGenUnchanged = feedbackAccountGen === aGen;
        const accountStateCompatible =
          currentAccountNow === savedAccount &&
          stateNow.feedbackAccountCleared === (savedAccount === '');
        // A proactive account switch/clear may resolve before its config.changed
        // SSE event; as long as no concurrent account generation changed, apply
        // it to the expected target. Otherwise only an acknowledged own event
        // may have advanced the account generation.
        const accountSafe =
          pending !== null &&
          savedAccount === pending.expectedAccount &&
          (accountGenUnchanged || (selfAccountGenAcknowledged && accountStateCompatible));
        let authoritySafe =
          pending !== null && configAuthorityVersion === pending.startAuthorityVersion;
        if (
          pending !== null &&
          !authoritySafe &&
          pending.selfAuthorityVersion === configAuthorityVersion
        ) {
          let agreesLatest = true;
          if (pending.observedSnapshot !== null) {
            agreesLatest = configSnapshotsAgree(saved, pending.observedSnapshot);
          }
          if (agreesLatest && pending.observedRawEvent !== null) {
            agreesLatest = configPayloadAgreesWithConfig(pending.observedRawEvent, saved);
          }
          authoritySafe = agreesLatest;
        }
        const stale =
          configSaveSeq !== saveSeq ||
          pending === null ||
          !accountSafe ||
          !authoritySafe;
        if (stale) {
          if (configSaveSeq === saveSeq) {
            pendingConfigSave = null;
            set({ savingConfig: false });
          }
          return null;
        }
        pendingConfigSave = null;
        configEpoch += 1;
        configAuthorityVersion += 1;
        latestCompleteConfig = saved;
        set({
          config: saved,
          savingConfig: false,
          feedbackAccountCleared: savedAccount === '',
        });
        const accountChanged = syncFeedbackAccount(savedAccount);
        if (accountChanged && currentFeedbackAccount() && supportsFeedbackForState(get())) {
          void get().refreshFeedbackList({ q: '', talker: '', offset: 0 });
        }
        get().pushToast('success', '配置已保存');
        return saved;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return null;
        if (configSaveSeq === saveSeq) {
          const failedPending = pendingConfigSave;
          pendingConfigSave = null;
          const parsed = parseCoreError(error);
          set({ savingConfig: false });
          get().pushToast('error', `保存配置失败：${parsed.message}`);
          const deferred = failedPending?.deferredRead ?? null;
          if (
            deferred &&
            deferred.pGen === pGen &&
            isCurrentProviderGeneration(deferred.pGen) &&
            isCurrentBootstrapGeneration(deferred.generation) &&
            deferred.aGen === feedbackAccountGen &&
            deferred.startedEpoch === configEpoch &&
            isLatestResourceVersion('config', deferred.token)
          ) {
            applyConfigRefreshValue(deferred.pGen, deferred.value, deferred.expectedAccount);
          }
        }
        return null;
      }
    },

    async syncReminders(options = {}): Promise<RemindersSyncResult | false | null> {
      if (get().syncingReminders) return null;
      const pGen = providerGen;
      set({ syncingReminders: true });
      try {
        const result = await getActiveProvider().client.syncReminders({
          force: options.force,
          listName: options.listName?.trim() || undefined,
        });
        if (!isCurrentProviderGeneration(pGen)) return null;
        set({ syncingReminders: false });
        if (!result.ok) {
          const detail =
            result.errors.length > 0
              ? result.errors[0]
              : '请检查 macOS 自动化权限（系统设置 → 隐私与安全性 → 自动化）';
          get().pushToast('error', `同步 Apple 提醒事项失败：${detail}`);
          return false;
        }
        const summary = `已同步 Apple 提醒事项「${result.listName}」：新增 ${result.created} · 更新 ${result.updated} · 完成 ${result.completed}`;
        if (result.errors.length > 0) {
          // Partial success: surface the counts together with the first error.
          get().pushToast('warn', `${summary} · 部分失败：${result.errors[0]}`);
          return result;
        }
        const total = result.created + result.updated + result.completed + result.skipped;
        if (!result.enabled && total === 0) {
          get().pushToast('warn', 'Apple 提醒事项同步未开启：请先开启开关并点击「保存配置」');
          return result;
        }
        get().pushToast('success', summary);
        return result;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return null;
        const parsed = parseCoreError(error);
        set({ syncingReminders: false });
        get().pushToast('error', `同步 Apple 提醒事项失败：${parsed.message}`);
        return null;
      }
    },

    async testLlm(): Promise<LlmTestResult | null> {
      if (get().testingLlm) return null;
      const pGen = providerGen;
      set({ testingLlm: true, llmTest: null });
      try {
        const result = await getActiveProvider().client.testLlm();
        if (!isCurrentProviderGeneration(pGen)) return null;
        set({ testingLlm: false, llmTest: result });
        if (result.ok) {
          get().pushToast('success', result.message ?? 'AI 引擎连接正常');
        } else {
          get().pushToast('warn', result.error ?? 'AI 引擎连接失败');
        }
        return result;
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen)) return null;
        const parsed = parseCoreError(error);
        const failure: LlmTestResult = { ok: false, latencyMs: null, model: null, message: null, error: parsed.message };
        set({ testingLlm: false, llmTest: failure });
        get().pushToast('error', `测试连接失败：${parsed.message}`);
        return failure;
      }
    },

    async refreshWechatSessions(params = {}): Promise<void> {
      if (get().sessionsLoading) return;
      const pGen = providerGen;
      const sGen = ++sessionsReqGen;
      set({ sessionsLoading: true, sessionsError: null });
      try {
        const result = await getActiveProvider().client.listWechatSessions({ limit: 80, ...params });
        // Only the current provider + newest session request may settle state.
        // Same-provider bootstrap retries bump bootstrapGen, never providerGen.
        if (!isCurrentProviderGeneration(pGen) || sGen !== sessionsReqGen) return;
        set({
          wechatSessions: result.sessions,
          sessionsAvailable: result.available,
          sessionsLoading: false,
        });
      } catch (error) {
        if (!isCurrentProviderGeneration(pGen) || sGen !== sessionsReqGen) return;
        const parsed = parseCoreError(error);
        set({ sessionsLoading: false, sessionsError: parsed.message });
      }
    },

    openTaskContext(task): void {
      set({ contextTask: task, contextHistoryTarget: null });
    },

    openChatSearch(): void {
      set({ chatSearchOpen: true });
    },

    closeChatSearch(): void {
      set({ chatSearchOpen: false });
    },

    openChatHistory(target): void {
      set({ contextTask: null, contextHistoryTarget: target, chatSearchOpen: false });
    },

    closeTaskContext(): void {
      set({ contextTask: null, contextHistoryTarget: null });
    },

    async sendTestNotification(): Promise<boolean> {
      if (get().sendingTestNotification) return false;
      const pGen = providerGen;
      set({ sendingTestNotification: true });
      const ok = await notifyDesktop(
        '待办小蓝 · 系统通知测试',
        '系统通知已开启：发现高优 / 临期微信待办时会在这里提醒你。',
      );
      if (!isCurrentProviderGeneration(pGen)) return false;
      set({ sendingTestNotification: false });
      if (ok) get().pushToast('success', '已发送测试系统通知');
      else get().pushToast('info', '当前环境无法发送系统通知（仅 macOS 桌面端可用）');
      return ok;
    },

    pushToast(kind, text): void {
      toastSeq += 1;
      const id = `toast_${Date.now()}_${toastSeq}`;
      set((state) => ({ toasts: [...state.toasts.slice(-3), { id, kind, text }] }));
      const timer = setTimeout(() => {
        get().dismissToast(id);
      }, 3800);
      // Do not keep Node processes alive because of UI toasts.
      if (typeof timer === 'object' && timer !== null && 'unref' in timer && typeof timer.unref === 'function') {
        timer.unref();
      }
    },

    dismissToast(id): void {
      set((state) => ({ toasts: state.toasts.filter((toast) => toast.id !== id) }));
    },

    dismissOfflineBanner(): void {
      set({ offlineBannerDismissed: true });
    },

    async windowShow(label): Promise<void> {
      set(label === 'float' ? { floatVisible: true } : label === 'pill' ? { pillVisible: true } : {});
      await callWindowCommand('window_show', { label });
    },

    async windowHide(label): Promise<void> {
      set(label === 'float' ? { floatVisible: false } : label === 'pill' ? { pillVisible: false } : {});
      await callWindowCommand('window_hide', { label });
    },

    async windowMinimize(label): Promise<void> {
      const handled = await callWindowCommand('window_minimize', { label });
      if (!handled) get().pushToast('info', '预览模式下无法最小化窗口');
    },

    async windowToggleMaximize(label): Promise<void> {
      const handled = await callWindowCommand('window_toggle_maximize', { label });
      if (!handled) get().pushToast('info', '预览模式下无法切换窗口大小');
    },

    async windowCloseOrHide(label): Promise<void> {
      if (label === 'float') set({ floatVisible: false });
      if (label === 'pill') set({ pillVisible: false });
      const handled = await callWindowCommand('window_close_or_hide', { label });
      if (!handled) {
        if (label === 'float') get().pushToast('info', '预览模式：浮窗已隐藏');
        else if (label === 'pill') get().pushToast('info', '预览模式：悬浮球已隐藏');
        else get().pushToast('info', '预览模式：关闭按钮在桌面端会隐藏主窗口到菜单栏');
      }
    },

    async openFloat(): Promise<void> {
      await get().windowShow('float');
    },

    async hideFloat(): Promise<void> {
      await get().windowHide('float');
    },

    async toggleFloat(): Promise<void> {
      if (get().floatVisible) await get().hideFloat();
      else await get().openFloat();
    },

    async showPill(): Promise<void> {
      await get().windowShow('pill');
    },

    async hidePill(): Promise<void> {
      await get().windowHide('pill');
    },

    async togglePill(): Promise<void> {
      if (get().pillVisible) await get().hidePill();
      else await get().showPill();
    },

    async openMain(): Promise<void> {
      const handled = await callWindowCommand('window_show', { label: 'main' });
      if (!handled) get().pushToast('info', '预览模式：主窗口已是最前');
    },

    async restoreFromPill(): Promise<void> {
      await get().openFloat();
      await get().hidePill();
    },

    async setFloatPinned(pinned): Promise<void> {
      set({ floatPinned: pinned });
      saveFloatPrefs({ pinned, opacity: get().floatOpacity, zoom: get().floatZoom });
      await callWindowCommand('window_toggle_pin', { label: 'float', pinned });
    },

    setFloatOpacity(opacity): void {
      const next = clampOpacity(opacity);
      set({ floatOpacity: next });
      saveFloatPrefs({ pinned: get().floatPinned, opacity: next, zoom: get().floatZoom });
    },

    setFloatZoom(zoom): void {
      const next = clampZoom(zoom);
      set({ floatZoom: next });
      saveFloatPrefs({ pinned: get().floatPinned, opacity: get().floatOpacity, zoom: next });
    },
  };

  function scheduleSyncPolling(runId: string): void {
    stopPolling();
    pollingRunId = runId;
    const startedAt = Date.now();
    const poll = async (): Promise<void> => {
      const pGen = providerGen;
      const state = get();
      if (!state.syncing || !isCurrentProviderGeneration(pGen)) {
        stopPolling();
        return;
      }
      if (Date.now() - startedAt > 120_000) {
        // Give up waiting; leave the user a hint instead of spinning forever.
        stopPolling();
        set({ syncing: false, syncProgress: null });
        get().pushToast('warn', '同步仍在后台运行，可稍后在同步记录中查看结果');
        return;
      }
      try {
        const runs = await getActiveProvider().client.listSyncRuns();
        if (!isCurrentProviderGeneration(pGen) || pollingRunId !== runId) return;
        const run = (runId ? runs.find((item) => item.id === runId) : undefined) ?? runs[0];
        const runStatus = run?.status.trim().toLowerCase() ?? '';
        if (run && (runStatus === 'completed' || runStatus === 'failed' || runStatus === 'error')) {
          stopPolling();
          const summary = summaryFromRun(run);
          set({
            syncing: false,
            syncProgress: null,
            syncRuns: runs,
            lastSyncSummary: summary,
            deferredSessions: summary.sessionsDeferred,
          });
          if (!completedRunIds.has(run.id)) {
            completedRunIds.add(run.id);
            const toast = syncToastFor(summary, runStatus);
            get().pushToast(toast.kind, toast.text);
          }
          void get().refreshTasks();
          void get().refreshHealth();
          return;
        }
        if (run) set({ syncRuns: runs });
      } catch {
        // transient errors — keep polling until timeout
      }
      if (!isCurrentProviderGeneration(pGen) || pollingRunId !== runId) return;
      pollTimer = setTimeout(() => {
        void poll();
      }, 1500);
    };
    pollTimer = setTimeout(() => {
      void poll();
    }, 1500);
  }
});

/** Clear transient runtime state (tests / preview toggle). */
export function resetAppStore(): void {
  bumpProviderGeneration();
  bumpBootstrapGeneration();
  stopPolling();
  stopEventSubscription();
  clearUndoTimer();
  feedbackListGen = 0;
  feedbackDetailGen = 0;
  feedbackAccountGen = 0;
  feedbackAccountKeyModule = '';
  configAuthorityVersion = 0;
  latestCompleteConfig = null;
  configEpoch = 0;
  configOpSeq = 0;
  configSaveSeq = 0;
  pendingConfigSave = null;
  tasksReloadAccountGen = -1;
  feedbackOpSeq = 0;
  resourceVersions.feedback = 0;
  bumpAllResourceVersions();
  completedRunIds.clear();
  setActiveProvider(null);
  toastSeq = 0;
  undoSeq = 0;
  alertedTaskIds.clear();
  setDesktopNotifier(null);
  useAppStore.setState(createInitialData(), false);
}
