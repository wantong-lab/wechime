import { invoke as tauriInvoke } from '@tauri-apps/api/core';
import type {
  AddKeyResult,
  BulkTaskAction,
  BulkTaskResult,
  ChatHistoryParams,
  ChatHistoryResponse,
  ChatSearchParams,
  ChatSearchResponse,
  ConfigUpdate,
  CoreConfig,
  CoreHostStatus,
  CreateTaskInput,
  DailyDigest,
  DecryptResult,
  DismissFeedbackItem,
  DismissFeedbackListResponse,
  DismissFeedbackRecaptureInput,
  DismissFeedbackRecapturePreview,
  DismissFeedbackRecaptureResult,
  DismissTaskInput,
  DismissTaskResult,
  DismissWithFeedbackInput,
  DismissWithFeedbackResult,
  DeleteDismissFeedbackResult,
  HealthResponse,
  ImportLegacyResult,
  InvokeFn,
  LlmTestResult,
  RemindersSyncOptions,
  RemindersSyncResult,
  SortMode,
  SyncCoverage,
  SyncRequest,
  SyncRun,
  SyncStartResponse,
  Task,
  TaskContextResponse,
  TaskDismissContextPreview,
  TaskListResponse,
  TaskRestoreInput,
  UndoDismissOperationInput,
  UndoDismissOperationResult,
  UpdateTaskInput,
  WechatImage,
  WechatImageKeyResult,
  WechatSessionsResponse,
  WechatStatus,
} from './types';
import {
  isRecord,
  normalizeAddKeyResult,
  normalizeBulkResult,
  normalizeChatHistory,
  normalizeChatSearch,
  normalizeConfig,
  normalizeDailyDigest,
  normalizeDecryptResult,
  normalizeDeleteDismissFeedbackResult,
  normalizeDismissFeedbackItemResponse,
  normalizeDismissFeedbackList,
  normalizeDismissFeedbackRecapturePreview,
  normalizeDismissFeedbackRecaptureResult,
  normalizeDismissResult,
  normalizeHealth,
  normalizeHostStatus,
  normalizeImportLegacyResult,
  normalizeLlmTest,
  normalizeRemindersSync,
  normalizeSyncCoverage,
  normalizeSyncRuns,
  normalizeSyncStart,
  normalizeTask,
  normalizeTaskContext,
  normalizeTaskDismissContext,
  normalizeUndoDismissOperationResult,
  normalizeTaskList,
  normalizeWechatImage,
  normalizeWechatImageKeyResult,
  normalizeWechatSessions,
  normalizeWechatStatus,
} from './normalize';

export class CoreApiError extends Error {
  readonly status: number | null;
  readonly code: string;
  /** Parsed backend error body (e.g. CONTEXT_CHANGED preview) when present. */
  readonly details: Record<string, unknown> | null;

  constructor(
    message: string,
    status: number | null = null,
    code = 'CORE_ERROR',
    details: Record<string, unknown> | null = null,
  ) {
    super(message);
    this.name = 'CoreApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

const INTERNAL_PROTOCOL_FIELD_RE =
  /(?:^|[^A-Za-z0-9_])(?:undo[._-])?(?:operation[_-]?id|operation[_-]?state|feedback[._-]?(?:id|revision)|server[_-]?now|already[_-]?undone|expected[_-]?context[_-]?digest|context[_-]?digest|expected[_-]?task[_-]?revision|task[_-]?revision|expires[_-]?at|request[_-]?id|noise[_-]?keywords?|keep[_-]?feedback|wechat[_-]?account|source[_-]?account|api[_-]?key|include[_-]?legacy[_-]?context|context[_-]?mode|preview[_-]?matched)(?:$|[^A-Za-z0-9_])|\b(?:undo|feedback|config|task)\.[A-Za-z_][A-Za-z0-9_]*\b/i;

/** Never surface internal request/field names in user-facing prompts. */
export function sanitizeCoreErrorMessage(message: string, code = ''): string {
  if (!message) return message;
  const hasInternalField =
    INTERNAL_PROTOCOL_FIELD_RE.test(message) ||
    /request[_\s-]?id/i.test(message) ||
    /\b[a-z][a-z0-9]*_[a-z0-9_]+\b/i.test(message);
  if (!hasInternalField) return message;
  if (/noise[_-]?keywords?/i.test(message)) {
    if (/100|entries|at most 100|上限|最多\s*100/i.test(message)) {
      return '降噪关键词已达上限，请先清理部分关键词';
    }
    if (/64|at most 64|too long|过长/i.test(message)) {
      return '降噪关键词最多 64 个字';
    }
  }
  if (code === 'IDEMPOTENCY_CONFLICT' || /already\s+used|already\s+exists|已用于|冲突|conflict/i.test(message)) {
    return '请求冲突，请刷新后重试';
  }
  if (code === 'CONFIG_APPLIED_DISMISS_FAILED' || /config\s+applied|已经保存|已保存/i.test(message)) {
    return '设置已保存，但标记失败，请重试';
  }
  if (
    code === 'EXPECTED_CONTEXT_DIGEST_REQUIRED' ||
    code === 'INVALID_CONTEXT_MODE' ||
    /expected[_-]?context[_-]?digest|include[_-]?legacy[_-]?context|preview[_-]?matched/i.test(message)
  ) {
    return '关联聊天上下文已失效，请重新打开后重试';
  }
  if (code === 'BAD_REQUEST' || /must not be empty|required|不能为空|too long|过长/i.test(message)) {
    return '请求参数不合法';
  }
  if (code === 'PROTOCOL_ERROR') return '核心服务响应异常，请稍后重试';
  return '核心服务响应异常，请刷新重试';
}

/**
 * Parse an error string coming from the Rust thin proxy (or a network error)
 * into a structured CoreApiError. Never logs or mutates the message content.
 */
export function parseCoreError(input: unknown): CoreApiError {
  if (input instanceof CoreApiError) {
    const cleaned = sanitizeCoreErrorMessage(input.message, input.code);
    if (cleaned === input.message) return input;
    return new CoreApiError(cleaned, input.status, input.code, input.details);
  }
  const raw = typeof input === 'string' ? input : input instanceof Error ? input.message : String(input ?? '未知错误');
  const text = raw.trim();
  const httpMatch = /^HTTP\s+(\d{3})\s*:\s*([\s\S]*)$/.exec(text);
  if (httpMatch) {
    const status = Number(httpMatch[1]);
    let message = httpMatch[2].trim();
    let code = statusToCode(status);
    let details: Record<string, unknown> | null = null;
    try {
      const parsed: unknown = JSON.parse(message);
      if (isRecord(parsed)) {
        details = parsed;
        const errText = parsed.error ?? parsed.message ?? parsed.detail;
        if (typeof errText === 'string' && errText.trim()) message = errText.trim();
        const businessCode = parsed.code;
        if (typeof businessCode === 'string' && businessCode.trim()) code = businessCode.trim();
      }
    } catch {
      // keep plain text body
    }
    const cleaned = sanitizeCoreErrorMessage(message, code);
    return new CoreApiError(cleaned || `请求失败（HTTP ${status}）`, status, code, details);
  }
  if (/^CORE_UNAVAILABLE\b/i.test(text)) {
    const message = sanitizeCoreErrorMessage(text.replace(/^CORE_UNAVAILABLE:?\s*/i, ''), 'CORE_UNAVAILABLE');
    return new CoreApiError(message || '核心服务未启动或无法连接', null, 'CORE_UNAVAILABLE');
  }
  if (/^CORE_TIMEOUT\b/i.test(text)) {
    const message = sanitizeCoreErrorMessage(text.replace(/^CORE_TIMEOUT:?\s*/i, ''), 'CORE_TIMEOUT');
    return new CoreApiError(message || '核心服务响应超时', null, 'CORE_TIMEOUT');
  }
  if (/^CORE_BAD_REQUEST\b/i.test(text)) {
    const message = sanitizeCoreErrorMessage(text.replace(/^CORE_BAD_REQUEST:?\s*/i, ''), 'BAD_REQUEST');
    return new CoreApiError(message || '请求参数不合法', 400, 'BAD_REQUEST');
  }
  return new CoreApiError(sanitizeCoreErrorMessage(text, 'CORE_ERROR') || '未知错误', null, 'CORE_ERROR');
}

function statusToCode(status: number): string {
  if (status === 400) return 'BAD_REQUEST';
  if (status === 401 || status === 403) return 'FORBIDDEN';
  if (status === 404) return 'NOT_FOUND';
  if (status === 409) return 'CONFLICT';
  if (status === 410) return 'GONE';
  if (status === 429) return 'RATE_LIMITED';
  if (status === 503) return 'UNAVAILABLE';
  if (status >= 500) return 'CORE_ERROR';
  return 'CORE_ERROR';
}


function normalizeTaskWithEnvelopeRevision(raw: unknown): Task {
  const wrapped = isRecord(raw) && isRecord(raw.task) ? raw.task : raw;
  const envelopeRevision = isRecord(raw)
    ? raw.task_revision ?? raw.taskRevision ?? (isRecord(raw.task) ? raw.task.task_revision ?? raw.task.taskRevision : undefined)
    : undefined;
  if (
    isRecord(wrapped) &&
    typeof envelopeRevision === 'string' &&
    envelopeRevision.trim() &&
    !wrapped.task_revision &&
    !wrapped.taskRevision
  ) {
    return normalizeTask({ ...wrapped, task_revision: envelopeRevision });
  }
  return normalizeTask(wrapped);
}

function protocolError(_detail: string): CoreApiError {
  // Keep protocol anomaly copy strictly user-facing: never expose internal
  // response field names (operation_id, server_now, undo.expires_at, ...).
  return new CoreApiError('核心服务响应异常，请稍后重试', null, 'PROTOCOL_ERROR');
}

function rawString(raw: Record<string, unknown>, ...keys: string[]): string {
  for (const key of keys) {
    const value = raw[key];
    if (typeof value === 'string' && value.trim()) return value.trim();
  }
  return '';
}

function rawFiniteNumber(raw: Record<string, unknown>, ...keys: string[]): number | null {
  for (const key of keys) {
    const value = raw[key];
    if (typeof value === 'number' && Number.isFinite(value)) return value;
  }
  return null;
}

/** Strictly validate the versioned `dismiss-with-feedback` branch response. */
export function normalizeDismissWithFeedbackResult(raw: unknown): DismissWithFeedbackResult {
  if (!isRecord(raw)) throw protocolError('响应不是对象');
  const state = rawString(raw, 'operation_state', 'operationState');
  if (state === 'committed') {
    if (raw.ok !== true) throw protocolError('committed 缺少 ok=true');
    if (raw.dismissed !== true) throw protocolError('committed 缺少 dismissed=true');
    const undo = isRecord(raw.undo) ? raw.undo : null;
    if (!undo) throw protocolError('committed 缺少 undo');
    const undoOpId = rawString(undo, 'operation_id', 'operationId');
    if (!undoOpId) throw protocolError('committed 缺少 undo.operation_id');
    const expiresAt = rawFiniteNumber(undo, 'expires_at', 'expiresAt');
    if (expiresAt === null || expiresAt <= 0) throw protocolError('committed undo.expires_at 非法');
    const feedback = isRecord(raw.feedback) ? raw.feedback : null;
    if (!feedback) throw protocolError('committed 缺少 feedback');
    const feedbackId = rawString(feedback, 'id');
    if (!feedbackId) throw protocolError('committed 缺少 feedback.id');
    const serverNow = rawFiniteNumber(raw, 'server_now', 'serverNow');
    if (serverNow === null || serverNow <= 0) throw protocolError('committed server_now 非法');
    const feedbackRevisionNum = rawFiniteNumber(feedback, 'revision') ?? 1;
    const feedbackRevision = feedbackRevisionNum >= 1 ? Math.round(feedbackRevisionNum) : 1;
    const operationId = rawString(raw, 'operation_id', 'operationId') || undoOpId;
    const taskId = rawString(raw, 'task_id', 'taskId');
    const contextStatus = rawString(raw, 'context_status', 'contextStatus') || 'unavailable';
    const contextCount = rawFiniteNumber(raw, 'context_count', 'contextCount') ?? 0;
    const feedbackIdTop = rawString(raw, 'feedback_id', 'feedbackId') || feedbackId;
    const mutedChat = raw.muted_chat;
    const addedKeyword = raw.added_keyword;
    return {
      operationState: 'committed',
      ok: true,
      dismissed: true,
      operationId,
      taskId,
      feedbackId: feedbackIdTop,
      feedback: { id: feedbackId, revision: feedbackRevision },
      contextStatus,
      contextCount: Math.max(0, Math.round(contextCount)),
      mutedChat: typeof mutedChat === 'string' && mutedChat.trim() ? mutedChat : null,
      addedKeyword: typeof addedKeyword === 'string' && addedKeyword.trim() ? addedKeyword : null,
      configChanged: raw.config_changed === true || raw.configChanged === true,
      undo: {
        operationId: undoOpId,
        expiresAt,
        feedbackId: rawString(undo, 'feedback_id', 'feedbackId') || feedbackId,
        feedbackRevision: (() => {
          const v = rawFiniteNumber(undo, 'feedback_revision', 'feedbackRevision');
          return v !== null && v >= 1 ? Math.round(v) : feedbackRevision;
        })(),
      },
      serverNow,
    };
  }
  if (state === 'undone') {
    if (raw.ok !== true) throw protocolError('undone 缺少 ok=true');
    if (raw.already_undone !== true && raw.alreadyUndone !== true) {
      throw protocolError('undone 缺少 already_undone=true');
    }
    if (raw.dismissed !== false) throw protocolError('undone 缺少 dismissed=false');
    const operationId = rawString(raw, 'operation_id', 'operationId');
    if (!operationId) throw protocolError('undone 缺少 operation_id');
    return {
      operationState: 'undone',
      ok: true,
      alreadyUndone: true,
      dismissed: false,
      restored: false,
      feedbackRemoved: false,
      operationId,
      taskId: rawString(raw, 'task_id', 'taskId'),
      feedbackId: rawString(raw, 'feedback_id', 'feedbackId'),
      serverNow: rawFiniteNumber(raw, 'server_now', 'serverNow') ?? 0,
    };
  }
  throw protocolError('未知 operation_state');
}

function normalizeUndoDismissOperationStrict(raw: unknown): UndoDismissOperationResult {
  if (!isRecord(raw)) throw protocolError('撤销响应不是对象');
  if (raw.ok !== true) throw protocolError('撤销响应缺少 ok=true');
  const state = rawString(raw, 'operation_state', 'operationState');
  if (state !== 'undone') throw protocolError('撤销响应 operation_state 非法');
  const operationId = rawString(raw, 'operation_id', 'operationId');
  if (!operationId) throw protocolError('撤销响应缺少 operation_id');
  return normalizeUndoDismissOperationResult(raw);
}

export function isTauriRuntime(): boolean {
  if (typeof window === 'undefined') return false;
  const candidate = window as unknown as Record<string, unknown>;
  return typeof candidate.__TAURI_INTERNALS__ === 'object' || typeof candidate.__TAURI__ === 'object';
}

export interface CoreClient {
  readonly kind: 'live' | 'mock';
  coreStatus(): Promise<CoreHostStatus>;
  health(): Promise<HealthResponse>;
  listTasks(params?: { sort?: SortMode; status?: string; priority?: string; platform?: string; q?: string }): Promise<TaskListResponse>;
  createTask(input: CreateTaskInput): Promise<Task>;
  updateTask(id: string, patch: UpdateTaskInput): Promise<Task>;
  deleteTask(id: string): Promise<void>;
  clearDone(): Promise<{ cleared: number }>;
  startSync(request: SyncRequest): Promise<SyncStartResponse>;
  listSyncRuns(): Promise<SyncRun[]>;
  /** Read-only coverage snapshot (`GET /v1/sync/coverage`). */
  getSyncCoverage(): Promise<SyncCoverage>;
  wechatStatus(): Promise<WechatStatus>;
  decryptWechat(force?: boolean): Promise<DecryptResult>;
  importLegacyKeys(): Promise<ImportLegacyResult>;
  addWechatKey(keyHex: string, wxid?: string): Promise<AddKeyResult>;
  setWechatImageKey(aesKey: string, wxid?: string): Promise<WechatImageKeyResult>;
  autoDeriveWechatImageKey(wxid?: string): Promise<WechatImageKeyResult>;
  getWechatImage(id: string, params?: { talker?: string; ts?: number | string }): Promise<WechatImage>;
  getConfig(): Promise<CoreConfig>;
  updateConfig(update: ConfigUpdate): Promise<CoreConfig>;
  syncReminders(options?: RemindersSyncOptions): Promise<RemindersSyncResult>;
  testLlm(): Promise<LlmTestResult>;
  getTaskContext(id: string, options?: { before?: number; after?: number }): Promise<TaskContextResponse>;
  searchChat(params: ChatSearchParams): Promise<ChatSearchResponse>;
  getChatHistory(params: ChatHistoryParams): Promise<ChatHistoryResponse>;
  listWechatSessions(params?: { limit?: number; q?: string; groupsOnly?: boolean }): Promise<WechatSessionsResponse>;
  bulkTasks(ids: string[], action: BulkTaskAction): Promise<BulkTaskResult>;
  dismissTask(id: string, input?: DismissTaskInput): Promise<DismissTaskResult>;
  dismissTaskWithFeedback(id: string, input: DismissWithFeedbackInput): Promise<DismissWithFeedbackResult>;
  undoDismissOperation(operationId: string, input?: UndoDismissOperationInput): Promise<UndoDismissOperationResult>;
  getTaskDismissContext(id: string): Promise<TaskDismissContextPreview>;
  listDismissFeedback(params?: {
    limit?: number;
    offset?: number;
    talker?: string;
    q?: string;
  }): Promise<DismissFeedbackListResponse>;
  getDismissFeedback(id: string): Promise<DismissFeedbackItem>;
  updateDismissFeedback(id: string, input: { reason: string; revision: number }): Promise<DismissFeedbackItem>;
  deleteDismissFeedback(id: string, revision: number): Promise<DeleteDismissFeedbackResult>;
  getDismissFeedbackRecapturePreview(id: string): Promise<DismissFeedbackRecapturePreview>;
  recaptureDismissFeedback(id: string, input: DismissFeedbackRecaptureInput): Promise<DismissFeedbackRecaptureResult>;
  restoreTask(snapshot: TaskRestoreInput): Promise<Task>;
  getDailyDigest(): Promise<DailyDigest>;
}

/** Tauri thin-proxy client: every call is one `core_request` invoke over the 0600 UDS. */
export class TauriCoreClient implements CoreClient {
  readonly kind = 'live' as const;
  private readonly invokeFn: InvokeFn;
  private readonly customTransport: boolean;

  constructor(invokeFn?: InvokeFn) {
    if (invokeFn) {
      this.invokeFn = invokeFn;
      this.customTransport = true;
    } else {
      this.invokeFn = tauriInvoke as unknown as InvokeFn;
      this.customTransport = false;
    }
  }

  /** Friendly error when someone forces live mode in a plain browser preview. */
  private ensureTransport(): void {
    if (!this.customTransport && !isTauriRuntime()) {
      throw new CoreApiError(
        '当前不在 Tauri 桌面环境中，无法直连本地核心服务（core.sock）；请切换到 Mock 离线预览模式',
        null,
        'CORE_UNAVAILABLE',
      );
    }
  }

  async coreStatus(): Promise<CoreHostStatus> {
    try {
      this.ensureTransport();
      const raw = await this.invokeFn<unknown>('core_status');
      return normalizeHostStatus(raw);
    } catch (error) {
      throw parseCoreError(error);
    }
  }

  private async request<T>(method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE', path: string, body?: unknown): Promise<T> {
    try {
      this.ensureTransport();
      const raw = await this.invokeFn<unknown>('core_request', {
        method,
        path,
        body: body === undefined ? null : body,
      });
      return raw as T;
    } catch (error) {
      throw parseCoreError(error);
    }
  }

  async health(): Promise<HealthResponse> {
    return normalizeHealth(await this.request('GET', '/v1/health'));
  }

  async listTasks(params: { sort?: SortMode; status?: string; priority?: string; platform?: string; q?: string } = {}): Promise<TaskListResponse> {
    const query = new URLSearchParams();
    for (const [key, value] of Object.entries(params)) {
      if (value !== undefined && value !== null && value !== '') query.set(key, value);
    }
    const qs = query.toString();
    const raw = await this.request('GET', `/v1/tasks${qs ? `?${qs}` : ''}`);
    return normalizeTaskList(raw);
  }

  async createTask(input: CreateTaskInput): Promise<Task> {
    const raw = await this.request('POST', '/v1/tasks', input);
    return normalizeTaskWithEnvelopeRevision(raw);
  }

  async updateTask(id: string, patch: UpdateTaskInput): Promise<Task> {
    const raw = await this.request('PATCH', `/v1/tasks/${encodeURIComponent(id)}`, patch);
    return normalizeTaskWithEnvelopeRevision(raw);
  }

  async deleteTask(id: string): Promise<void> {
    await this.request('DELETE', `/v1/tasks/${encodeURIComponent(id)}`);
  }

  async clearDone(): Promise<{ cleared: number }> {
    const raw = await this.request('POST', '/v1/tasks/clear-done', {});
    if (isRecord(raw)) {
      const value = raw.cleared ?? raw.deleted ?? raw.count;
      return { cleared: typeof value === 'number' ? value : 0 };
    }
    return { cleared: 0 };
  }

  async startSync(request: SyncRequest): Promise<SyncStartResponse> {
    return normalizeSyncStart(await this.request('POST', '/v1/sync', request));
  }

  async listSyncRuns(): Promise<SyncRun[]> {
    return normalizeSyncRuns(await this.request('GET', '/v1/sync/runs'));
  }

  async getSyncCoverage(): Promise<SyncCoverage> {
    return normalizeSyncCoverage(await this.request('GET', '/v1/sync/coverage'));
  }

  async wechatStatus(): Promise<WechatStatus> {
    return normalizeWechatStatus(await this.request('GET', '/v1/wechat/status'));
  }

  async decryptWechat(force = false): Promise<DecryptResult> {
    return normalizeDecryptResult(await this.request('POST', '/v1/wechat/decrypt', { force }));
  }

  async importLegacyKeys(): Promise<ImportLegacyResult> {
    return normalizeImportLegacyResult(await this.request('POST', '/v1/wechat/keys/import-legacy', {}));
  }

  async addWechatKey(keyHex: string, wxid?: string): Promise<AddKeyResult> {
    const body: Record<string, unknown> = { key_hex: keyHex.trim() };
    if (wxid && wxid.trim()) body.wxid = wxid.trim();
    return normalizeAddKeyResult(await this.request('POST', '/v1/wechat/keys', body));
  }

  async setWechatImageKey(aesKey: string, wxid?: string): Promise<WechatImageKeyResult> {
    const body: Record<string, unknown> = { aes_key: aesKey.trim() };
    if (wxid && wxid.trim()) body.wxid = wxid.trim();
    return normalizeWechatImageKeyResult(await this.request('POST', '/v1/wechat/image-key', body));
  }

  async autoDeriveWechatImageKey(wxid?: string): Promise<WechatImageKeyResult> {
    const body: Record<string, unknown> = {};
    if (wxid && wxid.trim()) body.wxid = wxid.trim();
    return normalizeWechatImageKeyResult(await this.request('POST', '/v1/wechat/image-key/auto', body));
  }

  async getWechatImage(id: string, params: { talker?: string; ts?: number | string } = {}): Promise<WechatImage> {
    const query = new URLSearchParams();
    const talker = params.talker?.trim();
    if (talker) query.set('talker', talker);
    if (params.ts !== undefined && params.ts !== null && params.ts !== '') query.set('ts', String(params.ts));
    const qs = query.toString();
    const raw = await this.request('GET', `/v1/wechat/images/${encodeURIComponent(id)}${qs ? `?${qs}` : ''}`);
    return normalizeWechatImage(raw);
  }

  async getConfig(): Promise<CoreConfig> {
    return normalizeConfig(await this.request('GET', '/v1/config'));
  }

  async updateConfig(update: ConfigUpdate): Promise<CoreConfig> {
    const body: Record<string, unknown> = { ...update };
    if (update.selfAliases !== undefined) {
      body.self_aliases = update.selfAliases;
      delete body.selfAliases;
    }
    if (update.mentionOnlySessions !== undefined) {
      body.mention_only_sessions = update.mentionOnlySessions;
      delete body.mentionOnlySessions;
    }
    if (update.selfRoleProfile !== undefined) {
      body.self_role_profile = update.selfRoleProfile;
      delete body.selfRoleProfile;
    }
    return normalizeConfig(await this.request('PUT', '/v1/config', body));
  }

  async syncReminders(options: RemindersSyncOptions = {}): Promise<RemindersSyncResult> {
    const body: Record<string, unknown> = {};
    if (options.force !== undefined) body.force = options.force;
    const listName = options.listName?.trim();
    if (listName) body.list_name = listName;
    const raw = await this.request('POST', '/v1/reminders/sync', body);
    return normalizeRemindersSync(raw);
  }

  async testLlm(): Promise<LlmTestResult> {
    return normalizeLlmTest(await this.request('POST', '/v1/llm/test', {}));
  }

  async getTaskContext(id: string, options: { before?: number; after?: number } = {}): Promise<TaskContextResponse> {
    const query = new URLSearchParams();
    query.set('before', String(Math.max(0, Math.round(options.before ?? 5))));
    query.set('after', String(Math.max(0, Math.round(options.after ?? 3))));
    const raw = await this.request('GET', `/v1/tasks/${encodeURIComponent(id)}/context?${query.toString()}`);
    return normalizeTaskContext(raw);
  }

  async searchChat(params: ChatSearchParams = {}): Promise<ChatSearchResponse> {
    const query = new URLSearchParams();
    const q = params.q?.trim();
    if (q) query.set('q', q);
    const talker = params.talker?.trim();
    if (talker) query.set('talker', talker);
    const sender = params.sender?.trim();
    if (sender) query.set('sender', sender);
    const start = params.start?.trim();
    if (start) query.set('start', start);
    const end = params.end?.trim();
    if (end) query.set('end', end);
    if (params.limit !== undefined && Number.isFinite(params.limit)) {
      query.set('limit', String(Math.min(200, Math.max(1, Math.round(params.limit)))));
    }
    const qs = query.toString();
    const raw = await this.request('GET', `/v1/chat/search${qs ? `?${qs}` : ''}`);
    return normalizeChatSearch(raw);
  }

  async getChatHistory(params: ChatHistoryParams): Promise<ChatHistoryResponse> {
    const query = new URLSearchParams();
    const talker = params.talker?.trim();
    if (talker) query.set('talker', talker);
    if (params.anchorSeq !== undefined && Number.isFinite(params.anchorSeq)) {
      query.set('anchor_seq', String(Math.round(params.anchorSeq)));
    }
    if (params.before !== undefined && Number.isFinite(params.before)) {
      query.set('before', String(Math.max(0, Math.round(params.before))));
    }
    if (params.after !== undefined && Number.isFinite(params.after)) {
      query.set('after', String(Math.max(0, Math.round(params.after))));
    }
    const start = params.start?.trim();
    if (start) query.set('start', start);
    const end = params.end?.trim();
    if (end) query.set('end', end);
    if (params.limit !== undefined && Number.isFinite(params.limit)) {
      query.set('limit', String(Math.min(200, Math.max(1, Math.round(params.limit)))));
    }
    const qs = query.toString();
    const raw = await this.request('GET', `/v1/chat/history${qs ? `?${qs}` : ''}`);
    return normalizeChatHistory(raw);
  }

  async listWechatSessions(params: { limit?: number; q?: string; groupsOnly?: boolean } = {}): Promise<WechatSessionsResponse> {
    const query = new URLSearchParams();
    query.set('limit', String(Math.max(1, Math.round(params.limit ?? 50))));
    const q = params.q?.trim();
    if (q) query.set('q', q);
    if (params.groupsOnly) query.set('groups_only', 'true');
    const raw = await this.request('GET', `/v1/wechat/sessions?${query.toString()}`);
    return normalizeWechatSessions(raw);
  }

  async bulkTasks(ids: string[], action: BulkTaskAction): Promise<BulkTaskResult> {
    const raw = await this.request('POST', '/v1/tasks/bulk', { ids, action });
    const result = normalizeBulkResult(raw);
    return { ...result, action: result.action || action };
  }

  async dismissTask(id: string, input: DismissTaskInput = {}): Promise<DismissTaskResult> {
    const body: Record<string, unknown> = {};
    if (input.mute_chat !== undefined) body.mute_chat = input.mute_chat;
    const keyword = input.noise_keyword?.trim();
    if (keyword) body.noise_keyword = keyword;
    const raw = await this.request('POST', `/v1/tasks/${encodeURIComponent(id)}/dismiss`, body);
    const result = normalizeDismissResult(raw);
    return { ...result, id: result.id || id };
  }

  async dismissTaskWithFeedback(id: string, input: DismissWithFeedbackInput): Promise<DismissWithFeedbackResult> {
    const body: Record<string, unknown> = {
      request_id: input.request_id,
      expected_task_revision: input.expected_task_revision,
      reason: input.reason,
      context_mode: input.context_mode,
    };
    if (input.include_legacy_context !== undefined) body.include_legacy_context = input.include_legacy_context;
    if (input.expected_context_digest) body.expected_context_digest = input.expected_context_digest;
    if (input.mute_chat !== undefined) body.mute_chat = input.mute_chat;
    const keyword = input.noise_keyword?.trim();
    if (keyword) body.noise_keyword = keyword;
    const raw = await this.request('POST', `/v1/tasks/${encodeURIComponent(id)}/dismiss-with-feedback`, body);
    return normalizeDismissWithFeedbackResult(raw);
  }

  async undoDismissOperation(
    operationId: string,
    input: UndoDismissOperationInput = {},
  ): Promise<UndoDismissOperationResult> {
    const body: Record<string, unknown> = {};
    if (input.keep_feedback !== undefined) body.keep_feedback = input.keep_feedback;
    const raw = await this.request(
      'POST',
      `/v1/dismiss-operations/${encodeURIComponent(operationId)}/undo`,
      body,
    );
    return normalizeUndoDismissOperationStrict(raw);
  }

  async getTaskDismissContext(id: string): Promise<TaskDismissContextPreview> {
    const raw = await this.request('GET', `/v1/tasks/${encodeURIComponent(id)}/dismiss-context`);
    return normalizeTaskDismissContext(raw);
  }

  async listDismissFeedback(
    params: { limit?: number; offset?: number; talker?: string; q?: string } = {},
  ): Promise<DismissFeedbackListResponse> {
    const query = new URLSearchParams();
    if (params.limit !== undefined && Number.isFinite(params.limit)) {
      query.set('limit', String(Math.min(50, Math.max(1, Math.round(params.limit)))));
    }
    if (params.offset !== undefined && Number.isFinite(params.offset)) {
      query.set('offset', String(Math.max(0, Math.round(params.offset))));
    }
    const talker = params.talker?.trim();
    if (talker) query.set('talker', talker);
    const q = params.q?.trim();
    if (q) query.set('q', q);
    const qs = query.toString();
    const raw = await this.request('GET', `/v1/dismiss-feedback${qs ? `?${qs}` : ''}`);
    return normalizeDismissFeedbackList(raw);
  }

  async getDismissFeedback(id: string): Promise<DismissFeedbackItem> {
    const raw = await this.request('GET', `/v1/dismiss-feedback/${encodeURIComponent(id)}`);
    return normalizeDismissFeedbackItemResponse(raw);
  }

  async updateDismissFeedback(
    id: string,
    input: { reason: string; revision: number },
  ): Promise<DismissFeedbackItem> {
    const raw = await this.request('PATCH', `/v1/dismiss-feedback/${encodeURIComponent(id)}`, {
      reason: input.reason,
      revision: input.revision,
    });
    return normalizeDismissFeedbackItemResponse(raw);
  }

  async deleteDismissFeedback(id: string, revision: number): Promise<DeleteDismissFeedbackResult> {
    const raw = await this.request('DELETE', `/v1/dismiss-feedback/${encodeURIComponent(id)}`, { revision });
    return normalizeDeleteDismissFeedbackResult(raw);
  }

  async getDismissFeedbackRecapturePreview(id: string): Promise<DismissFeedbackRecapturePreview> {
    const raw = await this.request('GET', `/v1/dismiss-feedback/${encodeURIComponent(id)}/recapture-preview`);
    return normalizeDismissFeedbackRecapturePreview(raw);
  }

  async recaptureDismissFeedback(
    id: string,
    input: DismissFeedbackRecaptureInput,
  ): Promise<DismissFeedbackRecaptureResult> {
    const body: Record<string, unknown> = {
      revision: input.revision,
      expected_context_digest: input.expected_context_digest,
    };
    if (input.include_legacy_context !== undefined) body.include_legacy_context = input.include_legacy_context;
    const raw = await this.request('POST', `/v1/dismiss-feedback/${encodeURIComponent(id)}/recapture`, body);
    return normalizeDismissFeedbackRecaptureResult(raw);
  }

  async restoreTask(snapshot: TaskRestoreInput): Promise<Task> {
    const raw = await this.request('POST', '/v1/tasks/restore', snapshot);
    return normalizeTaskWithEnvelopeRevision(raw);
  }

  async getDailyDigest(): Promise<DailyDigest> {
    return normalizeDailyDigest(await this.request('GET', '/v1/tasks/digest'));
  }
}
