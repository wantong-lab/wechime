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
  DismissTaskInput,
  DismissTaskResult,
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
  TaskListResponse,
  TaskRestoreInput,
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
  normalizeTaskList,
  normalizeWechatImage,
  normalizeWechatImageKeyResult,
  normalizeWechatSessions,
  normalizeWechatStatus,
} from './normalize';

export class CoreApiError extends Error {
  readonly status: number | null;
  readonly code: string;

  constructor(message: string, status: number | null = null, code = 'CORE_ERROR') {
    super(message);
    this.name = 'CoreApiError';
    this.status = status;
    this.code = code;
  }
}

/**
 * Parse an error string coming from the Rust thin proxy (or a network error)
 * into a structured CoreApiError. Never logs or mutates the message content.
 */
export function parseCoreError(input: unknown): CoreApiError {
  if (input instanceof CoreApiError) return input;
  const raw = typeof input === 'string' ? input : input instanceof Error ? input.message : String(input ?? '未知错误');
  const text = raw.trim();
  const httpMatch = /^HTTP\s+(\d{3})\s*:\s*([\s\S]*)$/.exec(text);
  if (httpMatch) {
    const status = Number(httpMatch[1]);
    let message = httpMatch[2].trim();
    try {
      const parsed: unknown = JSON.parse(message);
      if (isRecord(parsed)) {
        const errText = parsed.error ?? parsed.message ?? parsed.detail;
        if (typeof errText === 'string' && errText.trim()) message = errText.trim();
      }
    } catch {
      // keep plain text body
    }
    return new CoreApiError(message || `请求失败（HTTP ${status}）`, status, statusToCode(status));
  }
  if (/^CORE_UNAVAILABLE\b/i.test(text)) {
    return new CoreApiError(text.replace(/^CORE_UNAVAILABLE:?\s*/i, '') || '核心服务未启动或无法连接', null, 'CORE_UNAVAILABLE');
  }
  if (/^CORE_TIMEOUT\b/i.test(text)) {
    return new CoreApiError(text.replace(/^CORE_TIMEOUT:?\s*/i, '') || '核心服务响应超时', null, 'CORE_TIMEOUT');
  }
  if (/^CORE_BAD_REQUEST\b/i.test(text)) {
    return new CoreApiError(text.replace(/^CORE_BAD_REQUEST:?\s*/i, '') || '请求参数不合法', 400, 'BAD_REQUEST');
  }
  return new CoreApiError(text || '未知错误', null, 'CORE_ERROR');
}

function statusToCode(status: number): string {
  if (status === 400) return 'BAD_REQUEST';
  if (status === 401 || status === 403) return 'FORBIDDEN';
  if (status === 404) return 'NOT_FOUND';
  if (status === 409) return 'CONFLICT';
  if (status === 429) return 'RATE_LIMITED';
  if (status >= 500) return 'CORE_ERROR';
  return 'CORE_ERROR';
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
    const wrapped = isRecord(raw) && isRecord(raw.task) ? raw.task : raw;
    return normalizeTask(wrapped);
  }

  async updateTask(id: string, patch: UpdateTaskInput): Promise<Task> {
    const raw = await this.request('PATCH', `/v1/tasks/${encodeURIComponent(id)}`, patch);
    const wrapped = isRecord(raw) && isRecord(raw.task) ? raw.task : raw;
    return normalizeTask(wrapped);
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

  async restoreTask(snapshot: TaskRestoreInput): Promise<Task> {
    const raw = await this.request('POST', '/v1/tasks/restore', snapshot);
    const wrapped = isRecord(raw) && isRecord(raw.task) ? raw.task : raw;
    return normalizeTask(wrapped);
  }

  async getDailyDigest(): Promise<DailyDigest> {
    return normalizeDailyDigest(await this.request('GET', '/v1/tasks/digest'));
  }
}
