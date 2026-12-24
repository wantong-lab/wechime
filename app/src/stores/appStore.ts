import { create } from 'zustand';
import { getCurrentWindow } from '@tauri-apps/api/window';
import { TauriCoreClient, isTauriRuntime, parseCoreError } from '../api/client';
import { isRecord, normalizeAlertTasks } from '../api/normalize';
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
  TaskStatus,
  UpdateTaskInput,
  WechatSession,
  WechatStatus,
} from '../api/types';
import { callWindowCommand } from '../utils/windowCommands';
import { DEFAULT_TASK_FILTER, taskToRestoreInput, type TaskFilter } from '../utils/tasks';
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
}

export interface LastSyncSummary {
  runId: string;
  mode: string;
  tasksCreated: number;
  sessionsScanned: number;
  messagesScanned: number;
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
      label: string;
      kind: 'patch';
      taskId: string;
      patch: UpdateTaskInput;
      expiresAt: number;
    }
  | {
      id: string;
      label: string;
      kind: 'restore';
      snapshots: TaskRestoreInput[];
      expiresAt: number;
    }
  | {
      id: string;
      label: string;
      kind: 'bulk-status';
      previous: Array<{ id: string; status: TaskStatus }>;
      expiresAt: number;
    };

type UndoEntryInput =
  | { label: string; kind: 'patch'; taskId: string; patch: UpdateTaskInput }
  | { label: string; kind: 'restore'; snapshots: TaskRestoreInput[] }
  | { label: string; kind: 'bulk-status'; previous: Array<{ id: string; status: TaskStatus }> };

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
  sort: SortMode;
  activeView: ActiveView;
  settingsSection: SettingsSection;
  filter: TaskFilter;
  syncRuns: SyncRun[];
  syncing: boolean;
  syncProgress: SyncProgressState | null;
  lastSyncSummary: LastSyncSummary | null;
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
  refreshConfig(): Promise<void>;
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
  copyDailyDigest(): Promise<boolean>;
  undoLast(): Promise<boolean>;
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
    sort: 'smart',
    activeView: 'tasks',
    settingsSection: 'wechat',
    filter: { ...DEFAULT_TASK_FILTER },
    syncRuns: [],
    syncing: false,
    syncProgress: null,
    lastSyncSummary: null,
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

function numOf(value: unknown, fallback = 0): number {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '' && Number.isFinite(Number(value))) return Number(value);
  return fallback;
}

function normalizeProgressPayload(payload: unknown): SyncProgressState {
  const raw = isRecord(payload) ? payload : {};
  const current = numOf(raw.current ?? raw.done, 0);
  const total = numOf(raw.total, 0);
  let percent = numOf(raw.percent ?? raw.progress ?? raw.pct, Number.NaN);
  if (!Number.isFinite(percent)) percent = total > 0 ? Math.round((current / total) * 100) : 0;
  const phase = strOf(raw.phase ?? raw.stage, 'working');
  const message = strOf(raw.message ?? raw.detail, '') || progressMessageForPhase(phase);
  return {
    runId: strOf(raw.run_id ?? raw.runId),
    phase,
    message,
    current,
    total,
    percent: Math.max(0, Math.min(100, Math.round(percent))),
  };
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

export const useAppStore = create<AppStore>()((set, get) => {
  async function safeRefresh<T>(fn: () => Promise<T>, apply: (value: T) => void): Promise<boolean> {
    try {
      const value = await fn();
      apply(value);
      return true;
    } catch (error) {
      const parsed = parseCoreError(error);
      const state = get();
      if (state.providerMode === 'live' && (parsed.code === 'CORE_UNAVAILABLE' || parsed.code === 'CORE_TIMEOUT' || parsed.status === null)) {
        set({ connected: false, connectionError: parsed.message });
      }
      return false;
    }
  }

  function armUndo(input: UndoEntryInput): void {
    clearUndoTimer();
    undoSeq += 1;
    const entry = {
      ...input,
      id: `undo_${Date.now()}_${undoSeq}`,
      expiresAt: Date.now() + UNDO_TTL_MS,
    } as UndoEntry;
    set({ undoEntry: entry });
    undoTimer = setTimeout(() => {
      undoTimer = null;
      const current = get().undoEntry;
      if (current && current.id === entry.id) set({ undoEntry: null });
    }, UNDO_TTL_MS);
    if (typeof undoTimer === 'object' && undoTimer !== null && 'unref' in undoTimer && typeof undoTimer.unref === 'function') {
      undoTimer.unref();
    }
  }

  function attachProviderSubscription(): void {
    stopEventSubscription();
    const provider = getActiveProvider();
    unsubscribeEvents = provider.subscribe((event) => {
      get().handleCoreEvent(event);
    });
  }

  async function enterProvider(mode: ApiMode): Promise<void> {
    stopPolling();
    stopEventSubscription();
    clearUndoTimer();
    setActiveProvider(null);
    activateProvider(mode);
    set({
      providerMode: mode,
      previewEnabled: mode === 'mock',
      connected: false,
      connectionError: null,
      hostStatus: null,
      health: null,
      config: null,
      wechat: null,
      tasks: [],
      syncRuns: [],
      syncProgress: null,
      lastSyncSummary: null,
      syncing: false,
      syncingReminders: false,
      llmTest: null,
      updatingIds: {},
      bulkBusy: false,
      undoing: false,
      undoEntry: null,
      offlineBannerDismissed: false,
      contextTask: null,
      chatSearchOpen: false,
      contextHistoryTarget: null,
      wechatSessions: [],
      sessionsAvailable: true,
      sessionsLoading: false,
      sessionsError: null,
      bootstrapped: false,
    });
    attachProviderSubscription();
  }

  async function performBootstrap(): Promise<void> {
    const state = get();
    set({ loading: true });

    if (state.providerMode === 'live') {
      const client = getActiveProvider().client;
      if (client instanceof TauriCoreClient) {
        try {
          const status = await client.coreStatus();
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
          set({ connectionError: parseCoreError(error).message });
        }
      } else {
        set({ connected: true });
      }
    } else {
      set({ connected: true, connectionError: null });
    }

    await get().refreshAll();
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
        await enterProvider(desired);
      } else {
        attachProviderSubscription();
      }
      bootstrapPromise = performBootstrap().finally(() => {
        bootstrapPromise = null;
      });
      return bootstrapPromise;
    },

    async refreshAll(): Promise<void> {
      const client = getActiveProvider().client;
      const state = get();
      set({ loading: state.bootstrapped ? state.loading : true });
      const [healthR, configR, tasksR, wechatR, runsR] = await Promise.allSettled([
        client.health(),
        client.getConfig(),
        client.listTasks({ sort: 'smart' }),
        client.wechatStatus(),
        client.listSyncRuns(),
      ]);
      const patch: Partial<AppStoreData> = {};
      if (healthR.status === 'fulfilled') patch.health = healthR.value;
      if (configR.status === 'fulfilled') patch.config = configR.value;
      if (tasksR.status === 'fulfilled') patch.tasks = tasksR.value.tasks;
      if (wechatR.status === 'fulfilled') patch.wechat = wechatR.value;
      if (runsR.status === 'fulfilled') {
        patch.syncRuns = runsR.value;
        if (!patch.lastSyncSummary && runsR.value.length > 0) {
          const latest = pickLatestFinishedRun(runsR.value);
          if (latest) {
            patch.lastSyncSummary = {
              runId: latest.id,
              mode: latest.mode,
              tasksCreated: latest.tasksCreated,
              sessionsScanned: latest.sessionsScanned,
              messagesScanned: latest.messagesScanned,
              at: latest.finishedAt ?? latest.startedAt ?? new Date().toISOString(),
            };
          }
        }
      }
      if (get().providerMode === 'mock') {
        patch.connected = true;
        patch.connectionError = null;
      } else if (healthR.status === 'fulfilled') {
        patch.connected = true;
        patch.connectionError = null;
      } else {
        patch.connected = false;
        if (healthR.status === 'rejected') patch.connectionError = parseCoreError(healthR.reason).message;
      }
      set({ ...patch, loading: false });
    },

    async refreshTasks(): Promise<void> {
      const ok = await safeRefresh(
        () => getActiveProvider().client.listTasks({ sort: 'smart' }),
        (value) => set({ tasks: value.tasks }),
      );
      if (ok && get().providerMode === 'live' && get().connected) set({ connectionError: null });
    },

    async refreshHealth(): Promise<void> {
      const ok = await safeRefresh(
        () => getActiveProvider().client.health(),
        (value) => set({ health: value }),
      );
      if (ok && get().providerMode === 'live') set({ connected: true, connectionError: null });
    },

    async refreshConfig(): Promise<void> {
      await safeRefresh(
        () => getActiveProvider().client.getConfig(),
        (value) => set({ config: value }),
      );
    },

    async refreshWechat(): Promise<void> {
      await safeRefresh(
        () => getActiveProvider().client.wechatStatus(),
        (value) => set({ wechat: value }),
      );
    },

    async refreshSyncRuns(): Promise<void> {
      await safeRefresh(
        () => getActiveProvider().client.listSyncRuns(),
        (value) => set({ syncRuns: value }),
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
            if (wasDisconnected || !state.bootstrapped) void refreshTrayFriendly();
          } else {
            const reason = strOf(raw.reason, '与核心服务的连接已断开，正在自动重连…');
            set({ connected: false, connectionError: reason });
          }
          break;
        }
        case 'sync.progress': {
          set({ syncing: true, syncProgress: normalizeProgressPayload(event.payload) });
          break;
        }
        case 'sync.completed': {
          const raw = isRecord(event.payload) ? event.payload : {};
          const summary: LastSyncSummary = {
            runId: strOf(raw.run_id ?? raw.runId),
            mode: strOf(raw.mode, 'incremental'),
            tasksCreated: numOf(raw.tasks_created ?? raw.tasksCreated ?? raw.created, 0),
            sessionsScanned: numOf(raw.sessions_scanned ?? raw.sessionsScanned, 0),
            messagesScanned: numOf(raw.messages_scanned ?? raw.messagesScanned, 0),
            at: new Date().toISOString(),
          };
          stopPolling();
          set({ syncing: false, syncProgress: null, lastSyncSummary: summary });
          get().pushToast('success', `同步完成 · 新增 ${summary.tasksCreated} 条待办`);
          // Main owns native alerts: all three windows receive the SSE event,
          // so gating here prevents duplicate notifications per sync burst.
          if (get().route === 'main' && get().config?.notificationsEnabled === true) {
            dispatchSyncAlerts(normalizeAlertTasks(raw.alert_tasks ?? raw.alertTasks));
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
          void get().refreshConfig();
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
      await enterProvider(desired);
      get().pushToast('info', enabled ? '已切换到离线预览模式（Mock 数据）' : '已切换到实时核心');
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
      set({ creatingTask: true });
      try {
        const created = await getActiveProvider().client.createTask({
          title,
          detail: input.detail?.trim() ? input.detail.trim() : undefined,
          priority: input.priority,
          deadline_raw: input.deadlineRaw?.trim() ? input.deadlineRaw.trim() : undefined,
        });
        set((state) => ({
          tasks: [created, ...state.tasks.filter((task) => task.id !== created.id)],
          creatingTask: false,
        }));
        get().pushToast('success', '已添加待办');
        return true;
      } catch (error) {
        const parsed = parseCoreError(error);
        set({ creatingTask: false });
        get().pushToast('error', `添加失败：${parsed.message}`);
        return false;
      }
    },

    async updateTask(id, patch): Promise<boolean> {
      if (get().updatingIds[id]) return false;
      const previous = get().tasks.find((task) => task.id === id) ?? null;
      const keys = Object.keys(patch);
      const statusOnly = keys.length === 1 && patch.status !== undefined;
      const deadlineOnly = keys.length === 1 && patch.deadline_raw !== undefined;
      set((state) => ({ updatingIds: { ...state.updatingIds, [id]: true } }));
      try {
        const updated = await getActiveProvider().client.updateTask(id, patch);
        set((state) => ({
          tasks: state.tasks.map((task) => (task.id === id ? updated : task)),
          updatingIds: { ...state.updatingIds, [id]: false },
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
      const previous = get().tasks.find((task) => task.id === id) ?? null;
      set((state) => ({ updatingIds: { ...state.updatingIds, [id]: true } }));
      try {
        await getActiveProvider().client.deleteTask(id);
        set((state) => {
          const nextUpdating = { ...state.updatingIds };
          delete nextUpdating[id];
          return { tasks: state.tasks.filter((task) => task.id !== id), updatingIds: nextUpdating };
        });
        if (previous) {
          armUndo({ kind: 'restore', label: '已删除待办', snapshots: [taskToRestoreInput(previous)] });
        }
        get().pushToast('info', '已删除待办');
        return true;
      } catch (error) {
        const parsed = parseCoreError(error);
        set((state) => ({ updatingIds: { ...state.updatingIds, [id]: false } }));
        get().pushToast('error', `删除失败：${parsed.message}`);
        return false;
      }
    },

    async clearDone(): Promise<number> {
      if (get().clearingDone) return 0;
      const doneCount = get().tasks.filter((task) => task.status === 'done').length;
      if (doneCount === 0) {
        get().pushToast('info', '没有已完成的待办');
        return 0;
      }
      set({ clearingDone: true });
      try {
        const result = await getActiveProvider().client.clearDone();
        set((state) => ({ tasks: state.tasks.filter((task) => task.status !== 'done'), clearingDone: false }));
        const cleared = result.cleared || doneCount;
        get().pushToast('success', `已清除 ${cleared} 条已完成待办`);
        return cleared;
      } catch (error) {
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
      const current = get().tasks;
      const selected = uniqueIds
        .map((id) => current.find((task) => task.id === id))
        .filter((task): task is Task => Boolean(task));
      const snapshots = action === 'delete' ? selected.map(taskToRestoreInput) : [];
      const previous = selected.map((task) => ({ id: task.id, status: task.status }));
      const idSet = new Set(uniqueIds);

      set({ bulkBusy: true });
      try {
        const result = await getActiveProvider().client.bulkTasks(uniqueIds, action);
        const affected = result.affected || uniqueIds.length;
        if (action === 'delete') {
          set((state) => ({ tasks: state.tasks.filter((task) => !idSet.has(task.id)), bulkBusy: false }));
          if (snapshots.length > 0) {
            armUndo({ kind: 'restore', label: `已批量删除 ${snapshots.length} 项`, snapshots });
          }
          get().pushToast('info', `已批量删除 ${affected} 项待办`);
        } else {
          const nextStatus: TaskStatus = action === 'done' ? 'done' : 'todo';
          set((state) => ({
            tasks: state.tasks.map((task) =>
              idSet.has(task.id)
                ? { ...task, status: nextStatus, completedAt: nextStatus === 'done' ? new Date().toISOString() : null }
                : task,
            ),
            bulkBusy: false,
          }));
          if (previous.length > 0) {
            armUndo({
              kind: 'bulk-status',
              label: action === 'done' ? `已批量完成 ${previous.length} 项` : `已批量设为待办 ${previous.length} 项`,
              previous,
            });
          }
          get().pushToast('info', action === 'done' ? `已批量完成 ${affected} 项待办` : `已批量恢复 ${affected} 项待办`);
        }
        await get().refreshTasks();
        return true;
      } catch (error) {
        set({ bulkBusy: false });
        get().pushToast('error', `批量操作失败：${parseCoreError(error).message}`);
        return false;
      }
    },

    async dismissTaskAsNoise(id, options = {}): Promise<boolean> {
      const task = get().tasks.find((item) => item.id === id) ?? null;
      const muteChat = options.muteChat === true;
      const noiseKeyword = options.noiseKeyword?.trim() ?? '';
      try {
        const result = await getActiveProvider().client.dismissTask(id, {
          mute_chat: muteChat,
          noise_keyword: noiseKeyword || undefined,
        });
        set((state) => ({ tasks: state.tasks.filter((item) => item.id !== id) }));
        const mutedChat = result.mutedChat ?? (muteChat && task?.chatName ? task.chatName : null);
        const addedKeyword = result.addedKeyword ?? (noiseKeyword || null);
        if (task) {
          armUndo({
            kind: 'restore',
            label: mutedChat || addedKeyword ? '已标记为非待办（撤销仅恢复待办）' : '已标记为非待办',
            snapshots: [taskToRestoreInput(task)],
          });
        }
        if (result.mutedChat || result.addedKeyword || (muteChat && task?.chatName) || noiseKeyword) {
          await get().refreshConfig();
        }
        const extras: string[] = [];
        if (mutedChat) extras.push(`已屏蔽会话「${mutedChat}」`);
        if (addedKeyword) extras.push(`已添加降噪关键词「${addedKeyword}」`);
        get().pushToast('info', `已标记为非待办${extras.length > 0 ? ` · ${extras.join(' · ')}` : ''}`);
        return true;
      } catch (error) {
        get().pushToast('error', `标记非待办失败：${parseCoreError(error).message}`);
        return false;
      }
    },

    async copyDailyDigest(): Promise<boolean> {
      try {
        const digest = await getActiveProvider().client.getDailyDigest();
        const copied = await copyTextToClipboard(digest.markdown);
        if (!copied) {
          get().pushToast('warn', '已生成今日待办简报，但系统剪贴板不可用');
          return false;
        }
        const { overdue, today, upcoming } = digest.counts;
        get().pushToast('success', `已复制今日待办简报（过期 ${overdue} · 今日 ${today} · 临期 ${upcoming}）`);
        return true;
      } catch (error) {
        get().pushToast('error', `复制简报失败：${parseCoreError(error).message}`);
        return false;
      }
    },

    async undoLast(): Promise<boolean> {
      const entry = get().undoEntry;
      if (!entry) return false;
      if (get().undoing) return false;
      if (Date.now() > entry.expiresAt) {
        get().clearUndo();
        return false;
      }
      set({ undoing: true });
      const client = getActiveProvider().client;
      try {
        if (entry.kind === 'patch') {
          const updated = await client.updateTask(entry.taskId, entry.patch);
          set((state) => ({
            tasks: state.tasks.map((task) => (task.id === entry.taskId ? updated : task)),
          }));
        } else if (entry.kind === 'bulk-status') {
          const todoIds = entry.previous.filter((item) => item.status === 'todo').map((item) => item.id);
          const doneIds = entry.previous.filter((item) => item.status === 'done').map((item) => item.id);
          if (todoIds.length > 0) {
            await client.bulkTasks(todoIds, 'todo');
            const todoIdSet = new Set(todoIds);
            set((state) => ({
              tasks: state.tasks.map((task) =>
                todoIdSet.has(task.id) ? { ...task, status: 'todo', completedAt: null } : task,
              ),
            }));
            if (doneIds.length > 0) {
              // Todo items are restored now; shrink the pending Undo entry to
              // the remaining done items so a retry never replays finished work.
              const remaining = entry.previous.filter((item) => item.status === 'done');
              set({ undoEntry: { ...entry, previous: remaining } });
            }
          }
          if (doneIds.length > 0) {
            await client.bulkTasks(doneIds, 'done');
            const doneIdSet = new Set(doneIds);
            set((state) => ({
              tasks: state.tasks.map((task) =>
                doneIdSet.has(task.id)
                  ? { ...task, status: 'done', completedAt: task.completedAt ?? new Date().toISOString() }
                  : task,
              ),
            }));
          }
          await get().refreshTasks();
        } else if (entry.kind === 'restore') {
          const restored: Task[] = [];
          for (let index = 0; index < entry.snapshots.length; index += 1) {
            try {
              const task = await client.restoreTask(entry.snapshots[index]!);
              restored.push(task);
            } catch (error) {
              if (restored.length > 0) {
                // Merge the tasks already restored and shrink the pending
                // entry so retrying Undo never duplicates them.
                const restoredIds = new Set(restored.map((task) => task.id));
                set((state) => ({
                  tasks: [...restored, ...state.tasks.filter((task) => !restoredIds.has(task.id))],
                  undoEntry: { ...entry, snapshots: entry.snapshots.slice(index) },
                }));
              }
              throw error;
            }
          }
          set((state) => {
            const restoredIds = new Set(restored.map((task) => task.id));
            const remaining = state.tasks.filter((task) => !restoredIds.has(task.id));
            return { tasks: [...restored, ...remaining] };
          });
        }
        clearUndoTimer();
        set({ undoEntry: null, undoing: false });
        get().pushToast('info', '已撤销上一步操作');
        return true;
      } catch (error) {
        set({ undoing: false });
        get().pushToast('error', `撤销失败：${parseCoreError(error).message}`);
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
      const initialMessage = mode === 'rescan' ? `正在补扫最近 ${lookbackHours ?? 3} 小时的消息…` : '正在启动增量同步…';
      set({
        syncing: true,
        syncProgress: { runId: '', phase: 'start', message: initialMessage, current: 0, total: 0, percent: 4 },
      });
      try {
        const request = mode === 'rescan' ? { mode, lookback_hours: lookbackHours ?? 3 } : { mode };
        const started = await getActiveProvider().client.startSync(request);
        set((state) => ({
          syncProgress: state.syncProgress
            ? { ...state.syncProgress, runId: started.runId, message: '同步任务已启动，正在读取本地数据库…', percent: 10 }
            : { runId: started.runId, phase: 'start', message: '同步任务已启动…', current: 0, total: 0, percent: 10 },
        }));
        if (get().providerMode === 'live') scheduleSyncPolling(started.runId);
        return true;
      } catch (error) {
        const parsed = parseCoreError(error);
        set({ syncing: false, syncProgress: null });
        get().pushToast('error', `同步失败：${parsed.message}`);
        return false;
      }
    },

    async decryptWechat(force = false): Promise<boolean> {
      if (get().wechatBusy) return false;
      set({ wechatBusy: true });
      try {
        const result = await getActiveProvider().client.decryptWechat(force);
        set({ wechatBusy: false });
        const parts = [`已解密 ${result.decrypted} 个数据库`];
        if (result.skipped > 0) parts.push(`跳过 ${result.skipped} 个未变化`);
        if (result.failed > 0) parts.push(`失败 ${result.failed} 个`);
        get().pushToast(result.failed > 0 ? 'warn' : 'success', result.message ? `${result.message}（${parts.join('，')}）` : parts.join('，'));
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return result.failed === 0;
      } catch (error) {
        const parsed = parseCoreError(error);
        set({ wechatBusy: false });
        get().pushToast('error', `解密失败：${parsed.message}`);
        return false;
      }
    },

    async importLegacyKeys(): Promise<boolean> {
      if (get().wechatBusy) return false;
      set({ wechatBusy: true });
      try {
        const result = await getActiveProvider().client.importLegacyKeys();
        set({ wechatBusy: false });
        get().pushToast(
          result.imported > 0 ? 'success' : 'info',
          `旧版密钥迁移完成 · 导入 ${result.imported} 把，校验通过 ${result.verified} 把` + (result.skipped > 0 ? `，跳过 ${result.skipped} 把` : ''),
        );
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return result.imported >= 0;
      } catch (error) {
        const parsed = parseCoreError(error);
        set({ wechatBusy: false });
        get().pushToast('error', `导入旧版密钥失败：${parsed.message}`);
        return false;
      }
    },

    async addWechatKey(keyHex, wxid): Promise<{ ok: boolean; message: string }> {
      try {
        const result = await getActiveProvider().client.addWechatKey(keyHex, wxid);
        get().pushToast(result.ok ? 'success' : 'error', result.message ?? (result.ok ? '密钥已保存' : '密钥校验失败'));
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return { ok: result.ok, message: result.message ?? '' };
      } catch (error) {
        const parsed = parseCoreError(error);
        get().pushToast('error', `保存密钥失败：${parsed.message}`);
        return { ok: false, message: parsed.message };
      }
    },

    async setWechatImageKey(aesKey, wxid): Promise<{ ok: boolean; message: string }> {
      try {
        const result = await getActiveProvider().client.setWechatImageKey(aesKey, wxid);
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
        const parsed = parseCoreError(error);
        get().pushToast('error', `保存图片密钥失败：${parsed.message}`);
        return { ok: false, message: parsed.message };
      }
    },

    async autoDeriveWechatImageKey(wxid): Promise<{ ok: boolean; message: string }> {
      try {
        const result = await getActiveProvider().client.autoDeriveWechatImageKey(wxid);
        const masked = result.imageKeyMasked ? ` · ${result.imageKeyMasked}` : '';
        const message = result.ok
          ? `已离线自动识别并保存 V2 图片密钥${masked}${result.sampleCount > 0 ? `（通过 ${result.sampleCount} 个样本校验）` : ''}`
          : '未能自动识别 V2 图片密钥';
        get().pushToast(result.ok ? 'success' : 'warn', message);
        await Promise.all([get().refreshWechat(), get().refreshHealth()]);
        return { ok: result.ok, message };
      } catch (error) {
        const parsed = parseCoreError(error);
        get().pushToast('error', `自动识别图片密钥失败：${parsed.message}`);
        return { ok: false, message: parsed.message };
      }
    },

    async saveConfig(update): Promise<CoreConfig | null> {
      set({ savingConfig: true });
      try {
        const saved = await getActiveProvider().client.updateConfig(update);
        set({ config: saved, savingConfig: false });
        get().pushToast('success', '配置已保存');
        return saved;
      } catch (error) {
        const parsed = parseCoreError(error);
        set({ savingConfig: false });
        get().pushToast('error', `保存配置失败：${parsed.message}`);
        return null;
      }
    },

    async syncReminders(options = {}): Promise<RemindersSyncResult | false | null> {
      if (get().syncingReminders) return null;
      set({ syncingReminders: true });
      try {
        const result = await getActiveProvider().client.syncReminders({
          force: options.force,
          listName: options.listName?.trim() || undefined,
        });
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
        const parsed = parseCoreError(error);
        set({ syncingReminders: false });
        get().pushToast('error', `同步 Apple 提醒事项失败：${parsed.message}`);
        return null;
      }
    },

    async testLlm(): Promise<LlmTestResult | null> {
      if (get().testingLlm) return null;
      set({ testingLlm: true, llmTest: null });
      try {
        const result = await getActiveProvider().client.testLlm();
        set({ testingLlm: false, llmTest: result });
        if (result.ok) {
          get().pushToast('success', result.message ?? 'AI 引擎连接正常');
        } else {
          get().pushToast('warn', result.error ?? 'AI 引擎连接失败');
        }
        return result;
      } catch (error) {
        const parsed = parseCoreError(error);
        const failure: LlmTestResult = { ok: false, latencyMs: null, model: null, message: null, error: parsed.message };
        set({ testingLlm: false, llmTest: failure });
        get().pushToast('error', `测试连接失败：${parsed.message}`);
        return failure;
      }
    },

    async refreshWechatSessions(params = {}): Promise<void> {
      if (get().sessionsLoading) return;
      set({ sessionsLoading: true, sessionsError: null });
      try {
        const result = await getActiveProvider().client.listWechatSessions({ limit: 80, ...params });
        set({
          wechatSessions: result.sessions,
          sessionsAvailable: result.available,
          sessionsLoading: false,
        });
      } catch (error) {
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
      set({ sendingTestNotification: true });
      const ok = await notifyDesktop(
        '待办小蓝 · 系统通知测试',
        '系统通知已开启：发现高优 / 临期微信待办时会在这里提醒你。',
      );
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
    const startedAt = Date.now();
    const poll = async (): Promise<void> => {
      const state = get();
      if (!state.syncing || state.providerMode !== 'live') {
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
        const run = runs.find((item) => item.id === runId) ?? runs[0];
        if (run && (run.status === 'completed' || run.status === 'failed' || run.status === 'error')) {
          stopPolling();
          const summary: LastSyncSummary = {
            runId: run.id,
            mode: run.mode,
            tasksCreated: run.tasksCreated,
            sessionsScanned: run.sessionsScanned,
            messagesScanned: run.messagesScanned,
            at: run.finishedAt ?? new Date().toISOString(),
          };
          set({ syncing: false, syncProgress: null, syncRuns: runs, lastSyncSummary: summary });
          if (run.status === 'failed' || run.status === 'error') {
            get().pushToast('error', `同步失败：${run.error ?? '未知错误'}`);
          } else {
            get().pushToast('success', `同步完成 · 新增 ${run.tasksCreated} 条待办`);
          }
          void get().refreshTasks();
          void get().refreshHealth();
          return;
        }
        if (run) set({ syncRuns: runs });
      } catch {
        // transient errors — keep polling until timeout
      }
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
  stopPolling();
  stopEventSubscription();
  clearUndoTimer();
  setActiveProvider(null);
  bootstrapPromise = null;
  toastSeq = 0;
  undoSeq = 0;
  alertedTaskIds.clear();
  setDesktopNotifier(null);
  useAppStore.setState(createInitialData(), false);
}
