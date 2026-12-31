import type {
  BulkTaskResult,
  ChatHistoryResponse,
  ChatSearchResponse,
  ChatSearchResultItem,
  ContextAttachment,
  ContextCard,
  ContextCardKind,
  ContextQuote,
  CoreConfig,
  CoreHostStatus,
  DailyDigest,
  DecryptResult,
  DismissContextMessage,
  DismissFeedbackItem,
  DismissFeedbackListResponse,
  DismissFeedbackRecapturePreview,
  DismissFeedbackRecaptureResult,
  DismissFeedbackTalk,
  DismissTaskResult,
  TaskDismissContextPreview,
  DeleteDismissFeedbackResult,
  ExtractStrictness,
  HealthResponse,
  ImportLegacyResult,
  LlmTestResult,
  AddKeyResult,
  RemindersSyncResult,
  WechatImage,
  WechatImageKeyResult,
  Task,
  TaskListResponse,
  UndoDismissOperationResult,
  TaskPriority,
  TaskStats,
  TaskStatus,
  TaskUrgency,
  WechatKeyInfo,
  WechatStatus,
  WechatSession,
  WechatSessionsResponse,
  SyncRun,
  SyncCompletedPayload,
  SyncCoverage,
  SyncStartResponse,
  SyncAlertTask,
  TaskContextMessage,
  TaskContextResponse,
} from './types';
import { isSafeMcpPath } from '../utils/mcpPrompt';

export const DEFAULT_REMINDERS_LIST_NAME = '微信待办';

type Raw = Record<string, unknown>;

export function isRecord(value: unknown): value is Raw {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function asRecord(value: unknown): Raw {
  return isRecord(value) ? value : {};
}

function pick(raw: Raw, ...keys: string[]): unknown {
  for (const key of keys) {
    const value = raw[key];
    if (value !== undefined && value !== null && value !== '') return value;
  }
  return undefined;
}

function str(value: unknown, fallback = ''): string {
  if (typeof value === 'string') return value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  return fallback;
}

function nullableStr(value: unknown): string | null {
  if (value === undefined || value === null) return null;
  if (typeof value === 'string') return value.trim() === '' ? null : value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  return null;
}

function num(value: unknown, fallback = 0): number {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value);
    if (Number.isFinite(parsed)) return parsed;
  }
  return fallback;
}

function nullableNum(value: unknown): number | null {
  if (value === undefined || value === null || value === '') return null;
  const parsed = num(value, Number.NaN);
  return Number.isFinite(parsed) ? parsed : null;
}

/** Preserve a source timestamp scalar as-is (epoch seconds/millis or ISO string). */
function nullableScalar(value: unknown): string | number | null {
  if (typeof value === 'number') return Number.isFinite(value) ? value : null;
  if (typeof value === 'string') {
    const trimmed = value.trim();
    return trimmed === '' ? null : trimmed;
  }
  return null;
}

function bool(value: unknown, fallback = false): boolean {
  if (typeof value === 'boolean') return value;
  if (typeof value === 'number') return value !== 0;
  if (typeof value === 'string') {
    const lowered = value.toLowerCase();
    if (['true', '1', 'yes', 'on'].includes(lowered)) return true;
    if (['false', '0', 'no', 'off'].includes(lowered)) return false;
  }
  return fallback;
}

/** Accepts RFC3339 / ISO dates or epoch seconds/millis; returns ISO string or null. */
export function normalizeIso(value: unknown): string | null {
  if (value === undefined || value === null || value === '') return null;
  if (typeof value === 'number' && Number.isFinite(value)) {
    const ms = value < 1e12 ? value * 1000 : value;
    const date = new Date(ms);
    return Number.isNaN(date.getTime()) ? null : date.toISOString();
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (/^\d{10}$/.test(trimmed)) {
      const date = new Date(Number(trimmed) * 1000);
      return Number.isNaN(date.getTime()) ? null : date.toISOString();
    }
    if (/^\d{13}$/.test(trimmed)) {
      const date = new Date(Number(trimmed));
      return Number.isNaN(date.getTime()) ? null : date.toISOString();
    }
    // Go zero time "0001-01-01T00:00:00Z" or SQLite zero -> treat as null.
    if (trimmed.startsWith('0001-01-01') || trimmed.startsWith('0000-00-00')) return null;
    const date = new Date(trimmed);
    return Number.isNaN(date.getTime()) ? null : date.toISOString();
  }
  return null;
}

export function normalizeStatus(value: unknown): TaskStatus {
  const raw = str(value, 'todo').trim().toLowerCase();
  if (raw === 'done' || raw === 'completed' || raw === 'complete' || raw === 'finished') return 'done';
  if (raw === 'dismissed' || raw === 'ignored' || raw === 'archived' || raw === 'cancelled') return 'dismissed';
  return 'todo';
}

export function normalizePriority(value: unknown): TaskPriority {
  const raw = str(value, 'normal').trim().toLowerCase();
  if (raw === 'high' || raw === 'urgent' || raw === 'p0' || raw === 'p1' || raw === 'important') return 'high';
  if (raw === 'low' || raw === 'p3' || raw === 'minor') return 'low';
  return 'normal';
}

function normalizeUrgency(value: unknown): TaskUrgency | null {
  const raw = str(value, '').trim().toLowerCase();
  if (raw === 'expired' || raw === 'overdue') return 'expired';
  if (raw === 'advance_pin' || raw === 'advance' || raw === 'advancepin' || raw === 'pinned' || raw === 'warning') {
    return 'advance_pin';
  }
  if (raw === 'normal' || raw === 'none') return 'normal';
  return null;
}

const PLATFORM_KEYWORDS = new Set(['wechat', 'weixin', 'wx', 'manual', 'user', 'local', 'manual_add', 'manual-add']);

function normalizePlatform(raw: Raw): { platform: 'wechat' | 'manual'; legacySourceName: string | null } {
  const sourceType = str(pick(raw, 'source_type', 'sourceType', 'origin'), '').trim().toLowerCase();
  if (sourceType) {
    return {
      platform: sourceType === 'manual' || sourceType === 'user' || sourceType === 'local' ? 'manual' : 'wechat',
      legacySourceName: null,
    };
  }
  const platformRaw = str(pick(raw, 'platform', 'platform_type'), '').trim().toLowerCase();
  if (platformRaw && PLATFORM_KEYWORDS.has(platformRaw)) {
    return {
      platform: platformRaw === 'manual' || platformRaw === 'user' || platformRaw === 'local' ? 'manual' : 'wechat',
      legacySourceName: null,
    };
  }
  const sourceRaw = str(raw.source, '').trim();
  if (sourceRaw) {
    if (PLATFORM_KEYWORDS.has(sourceRaw.toLowerCase())) {
      return { platform: sourceRaw.toLowerCase() === 'manual' || sourceRaw.toLowerCase() === 'user' ? 'manual' : 'wechat', legacySourceName: null };
    }
    // Older wire shapes used `source` for the chat/group name.
    return { platform: 'wechat', legacySourceName: sourceRaw };
  }
  if (str(pick(raw, 'source_talker', 'source_talker_name', 'chat_id', 'chat_name'), '').trim() !== '') {
    return { platform: 'wechat', legacySourceName: null };
  }
  return { platform: 'manual', legacySourceName: null };
}

export function normalizeTask(rawInput: unknown): Task {
  const raw = asRecord(rawInput);
  const { platform, legacySourceName } = normalizePlatform(raw);
  const rawDeadlineStr = nullableStr(raw.deadline);
  const deadlineRaw =
    nullableStr(pick(raw, 'deadline_raw', 'deadlineRaw', 'deadline_text', 'due_text', 'raw_deadline')) ?? rawDeadlineStr;
  const deadline = normalizeIso(pick(raw, 'deadline_at', 'deadlineAt', 'deadline', 'due_at', 'dueAt', 'due'));
  const title = str(pick(raw, 'title', 'summary', 'name', 'text'), '').trim();
  const explicitUrgency = normalizeUrgency(
    pick(raw, 'urgency', 'urgency_bucket', 'urgencyBucket', 'advance_bucket', 'advanceBucket', 'bucket', 'state'),
  );
  const urgency: TaskUrgency | null =
    explicitUrgency ??
    (bool(raw.is_expired, false) ? 'expired' : bool(raw.is_in_advance_window, false) ? 'advance_pin' : null);
  const rawChatName =
    nullableStr(
      pick(
        raw,
        'chat_name',
        'chatName',
        'source_talker_name',
        'source_chat_name',
        'group_name',
        'groupName',
        'session_name',
        'sessionName',
        'talker_name',
        'chat',
        'source_name',
      ),
    ) ?? legacySourceName;
  const displayChatName = nullableStr(pick(raw, 'source_talker_display_name', 'sourceTalkerDisplayName'));

  return {
    id: str(pick(raw, 'id', 'task_id', 'taskId'), ''),
    title: title || '（未命名待办）',
    detail: str(pick(raw, 'detail', 'description', 'content', 'body'), ''),
    status: normalizeStatus(raw.status),
    priority: normalizePriority(raw.priority),
    platform,
    chatId: nullableStr(pick(raw, 'chat_id', 'chatId', 'source_talker', 'talker_id', 'talkerId', 'session_id', 'sessionId')),
    chatName: displayChatName ?? rawChatName,
    rawChatName,
    senderName: nullableStr(pick(raw, 'sender_name', 'senderName', 'source_sender', 'sender', 'from_name')),
    deadline,
    deadlineRaw,
    leadDays: num(pick(raw, 'lead_days', 'leadDays', 'advance_days', 'advanceDays'), 0),
    leadDeadline: normalizeIso(pick(raw, 'lead_deadline', 'leadDeadline', 'early_start_date', 'lead_start', 'leadStart', 'advance_at')),
    urgency,
    sourceMsgSeq: nullableNum(pick(raw, 'source_msg_seq', 'sourceMsgSeq', 'source_seq', 'sourceSeq')),
    sourceTime: nullableScalar(pick(raw, 'source_time', 'sourceTime')),
    sourceAccount: nullableStr(pick(raw, 'source_account', 'sourceAccount')),
    deadlineDate: nullableStr(pick(raw, 'deadline_date', 'deadlineDate')),
    originSourceSeq: Math.max(0, Math.round(num(pick(raw, 'origin_source_seq', 'originSourceSeq'), 0))),
    originSourceTime: Math.max(0, Math.round(num(pick(raw, 'origin_source_time', 'originSourceTime'), 0))),
    taskRevision: str(pick(raw, 'task_revision', 'taskRevision'), ''),
    createdAt: normalizeIso(pick(raw, 'created_at', 'createdAt', 'created')),
    updatedAt: normalizeIso(pick(raw, 'updated_at', 'updatedAt', 'updated')),
    completedAt: normalizeIso(pick(raw, 'completed_at', 'completedAt', 'done_at', 'finished_at')),
  };
}

export function normalizeStats(rawInput: unknown): TaskStats {
  const raw = asRecord(rawInput);
  return {
    todo: num(pick(raw, 'todo', 'pending', 'open'), 0),
    high: num(pick(raw, 'high', 'high_priority'), 0),
    done: num(pick(raw, 'done', 'completed'), 0),
    total: num(pick(raw, 'total', 'all'), 0),
  };
}

export function normalizeTaskList(rawInput: unknown): TaskListResponse {
  const raw = asRecord(rawInput);
  const list = Array.isArray(raw.tasks) ? raw.tasks : Array.isArray(rawInput) ? rawInput : [];
  const tasks = list.map(normalizeTask).filter((task) => task.id !== '');
  const doneTotalRaw = pick(raw, 'done_total', 'doneTotal');
  const doneTotal =
    doneTotalRaw === undefined || doneTotalRaw === null ? undefined : Math.max(0, Math.round(num(doneTotalRaw, 0)));
  if (raw.stats) {
    return {
      tasks,
      stats: normalizeStats(raw.stats),
      ...(doneTotal !== undefined ? { doneTotal } : {}),
    };
  }
  const todo = tasks.filter((t) => t.status === 'todo').length;
  const high = tasks.filter((t) => t.status === 'todo' && t.priority === 'high').length;
  const done = tasks.filter((t) => t.status === 'done').length;
  return {
    tasks,
    stats: { todo, high, done, total: num(raw.total, tasks.length) },
    ...(doneTotal !== undefined ? { doneTotal } : {}),
  };
}

export function normalizeCapabilities(value: unknown): Record<string, number> {
  const raw = asRecord(value);
  const out: Record<string, number> = {};
  for (const [key, entry] of Object.entries(raw)) {
    const n = num(entry, Number.NaN);
    if (Number.isFinite(n)) out[key] = n;
  }
  return out;
}

export function normalizeHealth(rawInput: unknown): HealthResponse {
  const raw = asRecord(rawInput);
  const deferredRaw = pick(raw, 'deferred_sessions', 'deferredSessions');
  const lastRunDeferredRaw = pick(raw, 'last_run_sessions_deferred', 'lastRunSessionsDeferred');
  return {
    ok: bool(raw.ok, true),
    version: str(pick(raw, 'version', 'core_version'), ''),
    wechatReady: bool(pick(raw, 'wechat_ready', 'wechatReady'), false),
    accountWxid: str(pick(raw, 'account_wxid', 'accountWxid', 'wxid'), ''),
    decryptedDbs: num(pick(raw, 'decrypted_dbs', 'decryptedDbs', 'decrypted'), 0),
    keysCount: num(pick(raw, 'keys_count', 'keysCount', 'keys'), 0),
    lastSync: normalizeIso(pick(raw, 'last_sync', 'lastSync')),
    capabilities: normalizeCapabilities(raw.capabilities),
    syncRunning: bool(pick(raw, 'sync_running', 'syncRunning'), false),
    ...(deferredRaw !== undefined
      ? { deferredSessions: Math.max(0, Math.round(num(deferredRaw, 0))) }
      : {}),
    ...(lastRunDeferredRaw !== undefined
      ? { lastRunSessionsDeferred: Math.max(0, Math.round(num(lastRunDeferredRaw, 0))) }
      : {}),
  };
}

function normalizeTimeString(value: unknown, fallback: string): string {
  if (typeof value === 'number' && Number.isFinite(value)) {
    const hours = Math.max(0, Math.min(23, Math.trunc(value)));
    return `${String(hours).padStart(2, '0')}:00`;
  }
  const text = str(value, '').trim();
  if (!text) return fallback;
  const match = /^(\d{1,2})(?::(\d{1,2}))?$/.exec(text);
  if (!match) return fallback;
  const hours = Math.max(0, Math.min(23, Number(match[1])));
  const minutes = Math.max(0, Math.min(59, Number(match[2] ?? '0')));
  return `${String(hours).padStart(2, '0')}:${String(minutes).padStart(2, '0')}`;
}

function normalizeWatchSessions(value: unknown): string[] {
  const dedupe = (items: string[]): string[] => {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const item of items) {
      if (!item || seen.has(item)) continue;
      seen.add(item);
      out.push(item);
    }
    return out;
  };
  if (Array.isArray(value)) {
    return dedupe(value.map((item) => str(item, '').trim()));
  }
  if (typeof value === 'string') {
    return dedupe(
      value
        .split(/[\n,，]/)
        .map((item) => item.trim()),
    );
  }
  return [];
}

export function normalizeExtractStrictness(value: unknown): ExtractStrictness {
  const raw = str(value, 'balanced').trim().toLowerCase();
  if (raw === 'strict' || raw === 'conservative' || raw === 'high') return 'strict';
  if (raw === 'relaxed' || raw === 'loose' || raw === 'aggressive' || raw === 'low') return 'relaxed';
  return 'balanced';
}

function cleanStringList(value: unknown): string[] {
  const dedupe = (items: string[]): string[] => {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const item of items) {
      if (!item || seen.has(item)) continue;
      seen.add(item);
      out.push(item);
    }
    return out;
  };
  if (Array.isArray(value)) return dedupe(value.map((item) => str(item, '').trim()));
  if (typeof value === 'string') {
    return dedupe(
      value
        .split(/[\n,，]/)
        .map((item) => item.trim()),
    );
  }
  return [];
}

const SELF_ALIASES_MAX = 16;
const SELF_ALIAS_MAX_RUNES = 32;
const MENTION_ONLY_SESSIONS_MAX = 200;
export const SELF_ROLE_PROFILE_MAX_RUNES = 300;

/** Trim, collapse control characters and clamp to 300 Unicode runes. */
export function normalizeSelfRoleProfile(value: unknown): string {
  const text = str(value, '')
    .replace(/\r\n?/g, '\n')
    // eslint-disable-next-line no-control-regex
    .replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F]/g, '')
    .trim();
  if (!text) return '';
  return Array.from(text).slice(0, SELF_ROLE_PROFILE_MAX_RUNES).join('').trim();
}

function splitStringList(value: unknown): string[] {
  if (Array.isArray(value)) return value.map((item) => str(item, '').trim());
  if (typeof value === 'string') {
    return value
      .split(/[\n,，]/)
      .map((item) => item.trim());
  }
  return [];
}

/** Trim, clamp each entry to 32 runes, dedupe and cap at 16 local self-aliases. */
export function normalizeSelfAliases(value: unknown): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of splitStringList(value)) {
    if (!raw) continue;
    const alias = Array.from(raw).slice(0, SELF_ALIAS_MAX_RUNES).join('').trim();
    if (!alias || seen.has(alias)) continue;
    seen.add(alias);
    out.push(alias);
    if (out.length >= SELF_ALIASES_MAX) break;
  }
  return out;
}

/** Trim, dedupe and cap at 200 exact group `talker` IDs for @me-only extraction. */
export function normalizeMentionOnlySessions(value: unknown): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of splitStringList(value)) {
    if (!raw || seen.has(raw)) continue;
    seen.add(raw);
    out.push(raw);
    if (out.length >= MENTION_ONLY_SESSIONS_MAX) break;
  }
  return out;
}

export function normalizeConfig(rawInput: unknown): CoreConfig {
  const raw = asRecord(rawInput);
  return {
    enabled: bool(pick(raw, 'sync_enabled', 'enabled'), true),
    backend: str(pick(raw, 'llm_backend', 'backend'), 'ollama').trim() || 'ollama',
    model: str(pick(raw, 'llm_model', 'model'), 'qwen2.5:14b'),
    baseUrl: str(pick(raw, 'llm_base_url', 'base_url', 'baseUrl'), ''),
    intervalMinutes: Math.max(1, num(pick(raw, 'sync_interval_minutes', 'interval_minutes', 'intervalMinutes'), 15)),
    quietHoursStart: normalizeTimeString(pick(raw, 'quiet_hours_start', 'quietHoursStart'), '23:00'),
    quietHoursEnd: normalizeTimeString(pick(raw, 'quiet_hours_end', 'quietHoursEnd'), '08:00'),
    maxSessions: Math.max(1, num(pick(raw, 'max_sessions', 'maxSessions'), 30)),
    watchSessions: normalizeWatchSessions(pick(raw, 'watch_sessions', 'watchSessions')),
    ignoreSessions: normalizeWatchSessions(pick(raw, 'ignore_sessions', 'ignoreSessions')),
    selfAliases: normalizeSelfAliases(pick(raw, 'self_aliases', 'selfAliases')),
    mentionOnlySessions: normalizeMentionOnlySessions(pick(raw, 'mention_only_sessions', 'mentionOnlySessions')),
    notificationsEnabled: bool(pick(raw, 'notifications_enabled', 'notificationsEnabled'), true),
    extractStrictness: normalizeExtractStrictness(pick(raw, 'extract_strictness', 'extractStrictness')),
    noiseKeywords: cleanStringList(pick(raw, 'noise_keywords', 'noiseKeywords')),
    apiKeySet: bool(pick(raw, 'api_key_set', 'apiKeySet'), false),
    apiKeyMasked: str(pick(raw, 'api_key_masked', 'apiKeyMasked'), ''),
    visionEnabled: bool(pick(raw, 'vision_enabled', 'visionEnabled'), false),
    visionModel: str(pick(raw, 'vision_model', 'visionModel'), '').trim(),
    visionMaxImagesPerSync: clampVisionImageLimit(pick(raw, 'vision_max_images_per_sync', 'visionMaxImagesPerSync')),
    remindersEnabled: bool(pick(raw, 'reminders_enabled', 'remindersEnabled'), false),
    remindersListName:
      str(pick(raw, 'reminders_list_name', 'remindersListName'), '').trim().slice(0, 64) ||
      DEFAULT_REMINDERS_LIST_NAME,
    attachmentExtractEnabled: bool(pick(raw, 'attachment_extract_enabled', 'attachmentExtractEnabled'), true),
    selfRoleProfile: normalizeSelfRoleProfile(pick(raw, 'self_role_profile', 'selfRoleProfile')),
    ...(str(pick(raw, 'wechat_account', 'wechatAccount'), '').trim()
      ? { wechatAccount: str(pick(raw, 'wechat_account', 'wechatAccount'), '').trim() }
      : {}),
  };
}

function clampVisionImageLimit(value: unknown): number {
  const parsed = num(value, 6);
  return Math.min(20, Math.max(1, Math.round(parsed)));
}

export function normalizeBulkResult(rawInput: unknown): BulkTaskResult {
  const raw = asRecord(rawInput);
  const rawIds = pick(raw, 'affected_ids', 'affectedIds');
  const affectedIds = Array.isArray(rawIds)
    ? rawIds.map((item) => str(item, '').trim()).filter((id) => id !== '')
    : undefined;
  return {
    ok: bool(raw.ok, true),
    affected: Math.max(0, Math.round(num(pick(raw, 'affected', 'count', 'updated', 'deleted'), 0))),
    action: str(raw.action, ''),
    ...(affectedIds !== undefined ? { affectedIds } : {}),
  };
}

export function normalizeDismissResult(rawInput: unknown): DismissTaskResult {
  const raw = asRecord(rawInput);
  return {
    ok: bool(raw.ok, true),
    dismissed: bool(raw.dismissed, true),
    id: str(pick(raw, 'id', 'task_id', 'taskId'), ''),
    mutedChat: nullableStr(pick(raw, 'muted_chat', 'mutedChat')),
    addedKeyword: nullableStr(pick(raw, 'added_keyword', 'addedKeyword')),
  };
}

export function normalizeDailyDigest(rawInput: unknown): DailyDigest {
  const raw = asRecord(rawInput);
  const counts = asRecord(raw.counts);
  return {
    ok: bool(raw.ok, true),
    generatedAt: normalizeIso(pick(raw, 'generated_at', 'generatedAt')) ?? '',
    counts: {
      overdue: num(pick(counts, 'overdue', 'expired'), 0),
      today: num(counts.today, 0),
      upcoming: num(pick(counts, 'upcoming', 'advance'), 0),
      later: num(counts.later, 0),
      doneToday: num(pick(counts, 'done_today', 'doneToday'), 0),
    },
    markdown: str(pick(raw, 'markdown', 'text', 'content'), ''),
  };
}

function normalizeContextQuote(value: unknown): ContextQuote | null {
  if (!isRecord(value)) return null;
  const referSender = str(pick(value, 'refer_sender', 'referSender', 'sender', 'from', 'refer_name'), '').trim();
  const referContent = str(pick(value, 'refer_content', 'referContent', 'content', 'text'), '').trim();
  if (!referSender && !referContent) return null;
  return { referSender, referContent };
}

function normalizeContextAttachment(value: unknown): ContextAttachment | null {
  if (!isRecord(value)) return null;
  const fileName = str(pick(value, 'file_name', 'fileName', 'name', 'title'), '').trim();
  const rawExt = str(pick(value, 'file_ext', 'fileExt', 'ext', 'extension'), '').trim();
  const fileExt = rawExt.replace(/^\.+/, '');
  const rawSize = nullableNum(pick(value, 'file_size', 'fileSize', 'size', 'bytes'));
  const fileSize = rawSize !== null && rawSize >= 0 ? Math.round(rawSize) : undefined;
  if (!fileName && !fileExt && fileSize === undefined) return null;
  const attachment: ContextAttachment = { fileName };
  if (fileExt) attachment.fileExt = fileExt;
  if (fileSize !== undefined) attachment.fileSize = fileSize;
  return attachment;
}

function normalizeContextCardKind(value: unknown): ContextCardKind {
  const raw = str(value, 'link').trim().toLowerCase().replace(/[\s-]+/g, '_');
  if (raw === 'miniprogram' || raw === 'mini_program' || raw === 'mini' || raw === 'weapp') return 'miniprogram';
  if (raw === 'forward' || raw === 'merged_forward' || raw === 'merged' || raw === 'chat_history') return 'forward';
  return 'link';
}

function normalizeContextCard(value: unknown): ContextCard | null {
  if (!isRecord(value)) return null;
  const title = str(pick(value, 'title', 'name', 'headline'), '').trim();
  const description = str(pick(value, 'description', 'desc', 'summary'), '').trim();
  const appName = str(pick(value, 'app_name', 'appName', 'source', 'app'), '').trim();
  if (!title && !description && !appName) return null;
  const card: ContextCard = {
    kind: normalizeContextCardKind(pick(value, 'kind', 'type', 'card_kind', 'cardKind')),
    title,
  };
  if (description) card.description = description;
  if (appName) card.appName = appName;
  return card;
}

function normalizeSenderContent(raw: Raw): TaskContextMessage {
  const rawTime = pick(raw, 'time', 'timestamp', 'ts', 'time_sec');
  const time = nullableNum(rawTime);
  let timeIso = normalizeIso(pick(raw, 'time_iso', 'timeIso', 'iso'));
  if (!timeIso && time !== null) timeIso = normalizeIso(time);
  const sender = str(pick(raw, 'sender', 'sender_id', 'senderId', 'from'), '');
  const message: TaskContextMessage = {
    seq: num(raw.seq, 0),
    time,
    timeIso,
    sender,
    senderName: str(pick(raw, 'sender_name', 'senderName', 'from_name'), ''),
    isSelf: bool(pick(raw, 'is_self', 'isSelf', 'self'), false),
    content: str(pick(raw, 'content', 'text', 'body'), ''),
    isAnchor: bool(pick(raw, 'is_anchor', 'isAnchor', 'anchor'), false),
  };
  const rawMsgType = pick(raw, 'msg_type', 'msgType');
  if (rawMsgType !== undefined) {
    const parsedType = num(rawMsgType, -1);
    if (Number.isFinite(parsedType) && parsedType >= 0) message.msgType = Math.round(parsedType);
  }
  const rawAppMsgType = pick(raw, 'app_msg_type', 'appMsgType');
  if (rawAppMsgType !== undefined) {
    const parsedSubType = num(rawAppMsgType, -1);
    if (Number.isFinite(parsedSubType) && parsedSubType >= 0) message.appMsgType = Math.round(parsedSubType);
  }
  const imageId = str(pick(raw, 'image_id', 'imageId'), '').trim();
  if (imageId !== '') message.imageId = imageId;
  const rawImageAvailable = pick(raw, 'image_available', 'imageAvailable');
  if (rawImageAvailable !== undefined) {
    message.imageAvailable = bool(rawImageAvailable, false);
  }
  const quote = normalizeContextQuote(raw.quote);
  if (quote) message.quote = quote;
  const attachment = normalizeContextAttachment(raw.attachment);
  if (attachment) message.attachment = attachment;
  const card = normalizeContextCard(raw.card);
  if (card) message.card = card;
  return message;
}

export function normalizeTaskContext(rawInput: unknown): TaskContextResponse {
  const raw = asRecord(rawInput);
  const list = Array.isArray(raw.messages) ? raw.messages : [];
  const availableRaw = pick(raw, 'available');
  return {
    available: availableRaw === undefined ? true : bool(availableRaw, true),
    reason: str(pick(raw, 'reason', 'message', 'detail'), ''),
    taskId: str(pick(raw, 'task_id', 'taskId', 'id'), ''),
    talker: str(pick(raw, 'talker', 'chat_id', 'chatId'), ''),
    talkerName: str(pick(raw, 'talker_name', 'talkerName', 'chat_name', 'chatName'), ''),
    messages: list.map((item) => normalizeSenderContent(asRecord(item))),
  };
}

function normalizeChatSearchResultItem(raw: Raw): ChatSearchResultItem {
  const base = normalizeSenderContent(raw);
  const talker = str(pick(raw, 'talker', 'talker_id', 'talkerId', 'chat_id', 'chatId', 'username'), '').trim();
  const talkerName = str(
    pick(raw, 'talker_name', 'talkerName', 'chat_name', 'chatName', 'session_name', 'sessionName', 'group_name', 'groupName', 'name'),
    '',
  ).trim();
  const explicitGroup = pick(raw, 'is_group', 'isGroup', 'group');
  const item: ChatSearchResultItem = {
    talker,
    talkerName,
    isGroup: explicitGroup === undefined ? talker.endsWith('@chatroom') : bool(explicitGroup, false),
    seq: base.seq,
    time: base.time,
    timeIso: base.timeIso,
    sender: base.sender,
    senderName: base.senderName,
    isSelf: base.isSelf,
    content: base.content,
  };
  if (base.msgType !== undefined) item.msgType = base.msgType;
  if (base.appMsgType !== undefined) item.appMsgType = base.appMsgType;
  if (base.imageId !== undefined) item.imageId = base.imageId;
  if (base.imageAvailable !== undefined) item.imageAvailable = base.imageAvailable;
  if (base.quote) item.quote = base.quote;
  if (base.attachment) item.attachment = base.attachment;
  if (base.card) item.card = base.card;
  return item;
}

export function normalizeChatSearch(rawInput: unknown): ChatSearchResponse {
  const raw = asRecord(rawInput);
  const list = Array.isArray(raw.results)
    ? raw.results
    : Array.isArray(raw.items)
      ? raw.items
      : Array.isArray(rawInput)
        ? rawInput
        : [];
  const results = list.map((item) => normalizeChatSearchResultItem(asRecord(item)));
  const availableRaw = pick(raw, 'available');
  const totalRaw = pick(raw, 'total_matched', 'totalMatched', 'total');
  return {
    available: availableRaw === undefined ? true : bool(availableRaw, true),
    reason: str(pick(raw, 'reason', 'message', 'detail'), ''),
    totalMatched: Math.max(0, Math.round(totalRaw === undefined ? results.length : num(totalRaw, results.length))),
    truncated: bool(pick(raw, 'truncated', 'is_truncated', 'isTruncated'), false),
    results,
  };
}

export function normalizeChatHistory(rawInput: unknown): ChatHistoryResponse {
  const raw = asRecord(rawInput);
  const list = Array.isArray(raw.messages) ? raw.messages : [];
  const talker = str(pick(raw, 'talker', 'talker_id', 'talkerId', 'chat_id', 'chatId'), '').trim();
  const explicitGroup = pick(raw, 'is_group', 'isGroup', 'group');
  const availableRaw = pick(raw, 'available');
  return {
    available: availableRaw === undefined ? true : bool(availableRaw, true),
    reason: str(pick(raw, 'reason', 'message', 'detail'), ''),
    talker,
    talkerName: str(pick(raw, 'talker_name', 'talkerName', 'chat_name', 'chatName', 'name'), '').trim(),
    isGroup: explicitGroup === undefined ? talker.endsWith('@chatroom') : bool(explicitGroup, false),
    messages: list.map((item) => normalizeSenderContent(asRecord(item))),
  };
}

function normalizeSession(raw: Raw): WechatSession {
  const talker = str(pick(raw, 'talker', 'username', 'talker_id', 'talkerId', 'chat_id', 'chatId', 'id'), '').trim();
  const rawLastTime = pick(raw, 'last_time', 'lastTime', 'last_msg_time', 'timestamp');
  const lastTime = nullableNum(rawLastTime);
  let lastTimeIso = normalizeIso(pick(raw, 'last_time_iso', 'lastTimeIso'));
  if (!lastTimeIso && lastTime !== null) lastTimeIso = normalizeIso(lastTime);
  const explicitGroup = pick(raw, 'is_group', 'isGroup', 'group');
  const nameSynthesized = bool(pick(raw, 'name_synthesized', 'nameSynthesized'), false);
  return {
    talker,
    name: str(pick(raw, 'name', 'nickname', 'display_name', 'displayName', 'chat_name', 'chatName', 'talker_name'), '').trim(),
    ...(nameSynthesized ? { nameSynthesized: true } : {}),
    isGroup: explicitGroup === undefined ? talker.endsWith('@chatroom') : bool(explicitGroup, false),
    unread: Math.max(0, Math.round(num(pick(raw, 'unread', 'unread_count', 'unreadCount'), 0))),
    lastTime,
    lastTimeIso,
  };
}

export function normalizeWechatSessions(rawInput: unknown): WechatSessionsResponse {
  const raw = asRecord(rawInput);
  const list = Array.isArray(raw.sessions) ? raw.sessions : Array.isArray(rawInput) ? rawInput : [];
  const availableRaw = pick(raw, 'available');
  return {
    available: availableRaw === undefined ? true : bool(availableRaw, true),
    sessions: list
      .map((item) => normalizeSession(asRecord(item)))
      .filter((session) => session.talker !== ''),
  };
}

export function normalizeAlertTasks(value: unknown): SyncAlertTask[] {
  if (!Array.isArray(value)) return [];
  return value
    .map((item) => {
      const raw = asRecord(item);
      return {
        id: str(pick(raw, 'id', 'task_id', 'taskId'), '').trim(),
        title: str(pick(raw, 'title', 'summary'), '').trim(),
        priority: normalizePriority(raw.priority),
        deadline: str(pick(raw, 'deadline', 'deadline_raw', 'deadlineRaw'), '').trim(),
        advanceBucket: str(pick(raw, 'advance_bucket', 'advanceBucket'), '').trim(),
        advanceBadge: str(pick(raw, 'advance_badge', 'advanceBadge'), '').trim(),
        sourceTalkerName: str(pick(raw, 'source_talker_name', 'sourceTalkerName'), '').trim(),
      };
    })
    .filter((alert) => alert.id !== '' && alert.title !== '');
}

function normalizeVisionErrorFlags(raw: Raw): { visionUnsupported?: boolean; errorCode?: string } {
  const flags: { visionUnsupported?: boolean; errorCode?: string } = {};
  const visionRaw = pick(raw, 'vision_unsupported', 'visionUnsupported');
  if (visionRaw !== undefined) flags.visionUnsupported = bool(visionRaw, false);
  const errorCodeRaw = pick(raw, 'error_code', 'errorCode');
  if (errorCodeRaw !== undefined) {
    const errorCode = str(errorCodeRaw, '').trim();
    if (errorCode !== '') flags.errorCode = errorCode;
  }
  return flags;
}

export function normalizeSyncRun(rawInput: unknown): SyncRun {
  const raw = asRecord(rawInput);
  return {
    id: str(pick(raw, 'id', 'run_id', 'runId'), ''),
    mode: str(raw.mode, 'incremental'),
    status: str(raw.status, 'unknown'),
    startedAt: normalizeIso(pick(raw, 'started_at', 'startedAt', 'start_time')),
    finishedAt: normalizeIso(pick(raw, 'finished_at', 'finishedAt', 'end_time', 'completed_at')),
    lookbackHours: nullableNum(pick(raw, 'lookback_hours', 'lookbackHours')),
    sessionsScanned: num(pick(raw, 'sessions_scanned', 'sessionsScanned', 'sessions'), 0),
    messagesScanned: num(pick(raw, 'messages_scanned', 'messagesScanned', 'messages', 'total_new_messages', 'totalNewMessages'), 0),
    sessionsFailed: num(pick(raw, 'sessions_failed', 'sessionsFailed'), 0),
    sessionsDeferred: Math.max(0, Math.round(num(pick(raw, 'sessions_deferred', 'sessionsDeferred'), 0))),
    skippedVoiceMessages: Math.max(
      0,
      Math.round(num(pick(raw, 'skipped_voice_messages', 'skippedVoiceMessages', 'skipped_voice'), 0)),
    ),
    totalNewMessages: num(pick(raw, 'total_new_messages', 'totalNewMessages', 'messages_scanned', 'messagesScanned', 'messages'), 0),
    tasksCreated: num(pick(raw, 'tasks_created', 'tasksCreated', 'created'), 0),
    tasksUpdated: num(pick(raw, 'tasks_updated', 'tasksUpdated', 'updated'), 0),
    ...normalizeVisionErrorFlags(raw),
    error: nullableStr(pick(raw, 'error', 'error_message', 'last_error')),
  };
}

export interface NormalizedSyncProgress {
  runId: string;
  phase: string;
  sessionsDone: number;
  sessionsTotal: number;
  sessionsFailed: number;
  tasksCreated: number;
  totalNewMessages: number;
  current: number;
  total: number;
  percent: number;
  message: string;
}

/**
 * Canonicalize SSE `sync.progress` payloads: `sessions_done`, `sessions_total`,
 * `sessions_failed`, `tasks_created`, `total_new_messages` plus legacy
 * `current` / `total` / `done` aliases.
 */
export function normalizeSyncProgress(rawInput: unknown): NormalizedSyncProgress {
  const raw = asRecord(rawInput);
  const sessionsDone = Math.max(0, Math.round(num(pick(raw, 'sessions_done', 'sessionsDone', 'current', 'done'), 0)));
  const sessionsTotal = Math.max(0, Math.round(num(pick(raw, 'sessions_total', 'sessionsTotal', 'total'), 0)));
  const sessionsFailed = Math.max(0, Math.round(num(pick(raw, 'sessions_failed', 'sessionsFailed'), 0)));
  const tasksCreated = Math.max(0, Math.round(num(pick(raw, 'tasks_created', 'tasksCreated', 'created'), 0)));
  const totalNewMessages = Math.max(
    0,
    Math.round(num(pick(raw, 'total_new_messages', 'totalNewMessages', 'messages_scanned', 'messagesScanned', 'messages'), 0)),
  );
  let percent = nullableNum(pick(raw, 'percent', 'progress', 'pct'));
  if (percent === null) {
    percent = sessionsTotal > 0 ? Math.round((sessionsDone / sessionsTotal) * 100) : 0;
  }
  const phase = str(pick(raw, 'phase', 'stage'), 'working');
  return {
    runId: str(pick(raw, 'run_id', 'runId'), ''),
    phase,
    sessionsDone,
    sessionsTotal,
    sessionsFailed,
    tasksCreated,
    totalNewMessages,
    current: sessionsDone,
    total: sessionsTotal,
    percent: Math.max(0, Math.min(100, Math.round(percent))),
    message: str(pick(raw, 'message', 'detail'), ''),
  };
}

export type NormalizedSyncCompleted = SyncCompletedPayload;

/** Canonicalize SSE `sync.completed` payloads with legacy aliases. */
export function normalizeSyncCompleted(rawInput: unknown): NormalizedSyncCompleted {
  const raw = asRecord(rawInput);
  const sessionsScanned = Math.max(
    0,
    Math.round(num(pick(raw, 'sessions_scanned', 'sessionsScanned', 'sessions_total', 'sessionsTotal', 'sessions_done', 'sessionsDone'), 0)),
  );
  return {
    runId: str(pick(raw, 'run_id', 'runId'), ''),
    mode: str(raw.mode, 'incremental'),
    status: str(raw.status, 'completed').trim().toLowerCase(),
    sessionsScanned,
    sessionsFailed: Math.max(0, Math.round(num(pick(raw, 'sessions_failed', 'sessionsFailed'), 0))),
    sessionsDeferred: Math.max(0, Math.round(num(pick(raw, 'sessions_deferred', 'sessionsDeferred'), 0))),
    skippedVoiceMessages: Math.max(
      0,
      Math.round(num(pick(raw, 'skipped_voice_messages', 'skippedVoiceMessages', 'skipped_voice'), 0)),
    ),
    totalNewMessages: Math.max(
      0,
      Math.round(num(pick(raw, 'total_new_messages', 'totalNewMessages', 'messages_scanned', 'messagesScanned', 'messages'), 0)),
    ),
    tasksCreated: Math.max(0, Math.round(num(pick(raw, 'tasks_created', 'tasksCreated', 'created'), 0))),
    tasksUpdated: Math.max(0, Math.round(num(pick(raw, 'tasks_updated', 'tasksUpdated', 'updated'), 0))),
    ...normalizeVisionErrorFlags(raw),
    error: nullableStr(pick(raw, 'error', 'error_message', 'last_error')),
    alertTasks: normalizeAlertTasks(raw.alert_tasks ?? raw.alertTasks),
  };
}

/** Canonicalize the read-only `GET /v1/sync/coverage` snapshot. */
export function normalizeSyncCoverage(rawInput: unknown): SyncCoverage {
  const outer = asRecord(rawInput);
  const raw = isRecord(outer.coverage) ? outer.coverage : outer;
  const count = (value: unknown): number => Math.max(0, Math.round(num(value, 0)));
  const deferredRaw = pick(raw, 'deferred_sessions', 'deferredSessions');
  return {
    account: str(pick(raw, 'account', 'account_wxid', 'accountWxid', 'wxid'), '').trim(),
    deferredSessions: count(deferredRaw),
    failedSessions: count(pick(raw, 'failed_sessions', 'failedSessions', 'sessions_failed', 'sessionsFailed')),
    oldestDeferredAt: normalizeIso(pick(raw, 'oldest_deferred_at', 'oldestDeferredAt', 'oldest_deferred_time')),
    skippedVoiceTotal: count(pick(raw, 'skipped_voice_total', 'skippedVoiceTotal')),
    lastRunSessionsDeferred: count(pick(raw, 'last_run_sessions_deferred', 'lastRunSessionsDeferred')),
    lastRunSkippedVoice: count(
      pick(
        raw,
        'last_run_skipped_voice',
        'lastRunSkippedVoice',
        'last_run_skipped_voice_total',
        'lastRunSkippedVoiceTotal',
        'last_run_skipped_voice_messages',
        'lastRunSkippedVoiceMessages',
      ),
    ),
  };
}

export function normalizeSyncRuns(rawInput: unknown): SyncRun[] {
  if (Array.isArray(rawInput)) return rawInput.map(normalizeSyncRun);
  const raw = asRecord(rawInput);
  const list = Array.isArray(raw.runs) ? raw.runs : Array.isArray(raw.sync_runs) ? raw.sync_runs : [];
  return list.map(normalizeSyncRun);
}

export function normalizeSyncStart(rawInput: unknown): SyncStartResponse {
  const raw = asRecord(rawInput);
  return {
    runId: str(pick(raw, 'run_id', 'runId', 'id'), ''),
    mode: str(raw.mode, 'incremental'),
    status: str(raw.status, 'queued'),
  };
}

export function normalizeRemindersSync(rawInput: unknown): RemindersSyncResult {
  const raw = asRecord(rawInput);
  const errorsRaw = raw.errors;
  const errors = Array.isArray(errorsRaw)
    ? errorsRaw.map((item) => str(item, '').trim()).filter((item) => item !== '')
    : [];
  const clampCount = (value: unknown): number => Math.max(0, Math.round(num(value, 0)));
  return {
    ok: bool(raw.ok, true),
    enabled: bool(raw.enabled, true),
    listName: str(pick(raw, 'list_name', 'listName'), '').trim() || DEFAULT_REMINDERS_LIST_NAME,
    created: clampCount(raw.created),
    updated: clampCount(raw.updated),
    completed: clampCount(raw.completed),
    skipped: clampCount(raw.skipped),
    errors,
  };
}

export function normalizeLlmTest(rawInput: unknown): LlmTestResult {
  const raw = asRecord(rawInput);
  const ok = bool(raw.ok, false);
  const message = nullableStr(pick(raw, 'message', 'reply', 'text'));
  let error = nullableStr(pick(raw, 'error', 'error_message'));
  if (!ok && !error) error = message;
  return {
    ok,
    latencyMs: nullableNum(pick(raw, 'latency_ms', 'latencyMs', 'latency')),
    model: nullableStr(pick(raw, 'model')),
    message,
    error: ok ? error : error ?? '连接失败',
  };
}

export function normalizeWechatStatus(rawInput: unknown): WechatStatus {
  const raw = asRecord(rawInput);
  const entryFrom = (db: string, value: unknown): { db: string; preview: string } => {
    if (isRecord(value)) {
      return {
        db: str(pick(value, 'db', 'name', 'path', 'database'), db),
        preview: str(pick(value, 'preview', 'masked', 'key_masked', 'key_preview', 'masked_key'), ''),
      };
    }
    return { db, preview: typeof value === 'string' ? value : '' };
  };
  let keys: WechatKeyInfo[] = [];
  if (Array.isArray(raw.keys)) {
    keys = raw.keys.map((item) => entryFrom('', item));
  } else if (Array.isArray(raw.databases)) {
    keys = raw.databases.map((item) => entryFrom('', item));
  } else if (isRecord(raw.keys)) {
    keys = Object.entries(raw.keys).map(([db, value]) => entryFrom(db, value));
  } else if (isRecord(raw.key_previews)) {
    keys = Object.entries(raw.key_previews).map(([db, value]) => entryFrom(db, value));
  }
  keys = keys.filter((entry) => entry.db !== '');
  const accounts = Array.isArray(raw.accounts) ? raw.accounts.filter(isRecord) : [];
  const activeAccount =
    accounts.find((acc) => str(acc.wxid, '') === str(raw.account, '')) ?? accounts[0] ?? null;
  const countRaw =
    pick(raw, 'keys_count', 'keysCount', 'key_count', 'keyCount') ??
    (activeAccount ? pick(activeAccount, 'key_count', 'keys_count') : undefined);
  const decryptedRaw =
    pick(raw, 'decrypted_dbs', 'decryptedDbs', 'decrypted', 'decrypted_count') ??
    (activeAccount ? pick(activeAccount, 'decrypted_dbs', 'decrypted_count') : undefined);
  const decryptedCount = Array.isArray(decryptedRaw) ? decryptedRaw.length : num(decryptedRaw, 0);
  const ready = bool(
    pick(raw, 'wechat_ready', 'wechatReady', 'decrypted_ready', 'ready'),
    activeAccount ? bool(activeAccount.decrypted_ready, false) : false,
  );
  const installed =
    raw.installed !== undefined
      ? bool(raw.installed, false)
      : raw.available !== undefined
        ? bool(raw.available, false)
        : null;
  return {
    wechatReady: ready,
    installed,
    accountWxid: str(pick(raw, 'account_wxid', 'accountWxid', 'wxid', 'account'), activeAccount ? str(activeAccount.wxid, '') : ''),
    dbDir: nullableStr(pick(raw, 'db_dir', 'dbDir', 'path', 'account_dir')),
    keysCount: countRaw === undefined ? keys.length : num(countRaw, keys.length),
    decryptedDbs: decryptedCount,
    keys: keys.map(({ db, preview }) => ({ db, preview })),
    imageKeySet: bool(pick(raw, 'image_key_set', 'imageKeySet'), false),
    imageKeyMasked: nullableStr(pick(raw, 'image_key_masked', 'imageKeyMasked')),
    attachDirPresent: bool(pick(raw, 'attach_dir_present', 'attachDirPresent'), false),
  };
}

function countOf(value: unknown): number {
  if (Array.isArray(value)) return value.length;
  return num(value, 0);
}

export function normalizeDecryptResult(rawInput: unknown): DecryptResult {
  const raw = asRecord(rawInput);
  return {
    decrypted: countOf(pick(raw, 'decrypted', 'decrypted_count', 'decrypted_files', 'count')),
    failed: countOf(pick(raw, 'failed', 'failed_count', 'errors')),
    skipped: countOf(pick(raw, 'skipped', 'unchanged', 'up_to_date')),
    message: nullableStr(pick(raw, 'message', 'detail')),
  };
}

export function normalizeImportLegacyResult(rawInput: unknown): ImportLegacyResult {
  const raw = asRecord(rawInput);
  return {
    imported: countOf(pick(raw, 'imported', 'imported_keys', 'keys_saved', 'count')),
    verified: countOf(pick(raw, 'verified', 'verified_keys', 'valid')),
    skipped: countOf(pick(raw, 'skipped', 'invalid', 'failed')),
    message: nullableStr(pick(raw, 'message', 'detail')),
  };
}

export function normalizeAddKeyResult(rawInput: unknown): AddKeyResult {
  const raw = asRecord(rawInput);
  return {
    ok: bool(raw.ok, true),
    verified: bool(pick(raw, 'verified', 'valid'), true),
    message: nullableStr(pick(raw, 'message', 'detail')),
  };
}

export function normalizeWechatImageKeyResult(rawInput: unknown): WechatImageKeyResult {
  const raw = asRecord(rawInput);
  return {
    ok: bool(raw.ok, true),
    wxid: str(pick(raw, 'wxid', 'account_wxid', 'accountWxid'), ''),
    verified: bool(pick(raw, 'verified', 'valid'), false),
    sampleCount: num(pick(raw, 'sample_count', 'sampleCount', 'samples'), 0),
    imageKeyMasked: str(pick(raw, 'image_key_masked', 'imageKeyMasked', 'masked'), ''),
  };
}

const SAFE_IMAGE_MIME_RE = /^image\/(jpeg|png|webp|gif|bmp)$/;
const BASE64_RE = /^[A-Za-z0-9+/]+={0,2}$/;

/**
 * Build a renderable data URL only from an allowlisted image MIME and valid
 * base64 payload; anything else (HTML/SVG/JS/remote URLs) is rejected.
 */
export function buildImageDataUrl(mime: unknown, base64: unknown): string | null {
  const normalizedMime = str(mime, '').trim().toLowerCase();
  if (!SAFE_IMAGE_MIME_RE.test(normalizedMime)) return null;
  const normalizedBase64 = str(base64, '').replace(/\s+/g, '');
  if (normalizedBase64 === '') return null;
  if (normalizedBase64.length % 4 === 1) return null;
  if (!BASE64_RE.test(normalizedBase64)) return null;
  return `data:${normalizedMime};base64,${normalizedBase64}`;
}

export function normalizeWechatImage(rawInput: unknown): WechatImage {
  const raw = asRecord(rawInput);
  const mime = str(pick(raw, 'mime', 'content_type', 'contentType'), '').trim().toLowerCase();
  const dataBase64 = str(pick(raw, 'data_base64', 'dataBase64', 'base64'), '').replace(/\s+/g, '');
  return {
    ok: bool(raw.ok, true),
    id: str(pick(raw, 'id', 'image_id', 'imageId'), ''),
    format: str(pick(raw, 'format', 'ext'), '').trim().toLowerCase(),
    mime,
    size: Math.max(0, Math.round(num(pick(raw, 'size', 'bytes', 'byte_size'), 0))),
    encryption: str(pick(raw, 'encryption', 'encrypted'), '').trim(),
    dataBase64,
    dataUrl: buildImageDataUrl(mime, dataBase64),
  };
}

export function normalizeHostStatus(rawInput: unknown): CoreHostStatus {
  const raw = asRecord(rawInput);
  const rawMcpPath = pick(raw, 'mcpBinaryPath', 'mcp_binary_path');
  const mcpBinaryPath =
    typeof rawMcpPath === 'string' && isSafeMcpPath(rawMcpPath) ? rawMcpPath : null;
  const rawAvailable = pick(raw, 'mcpBinaryAvailable', 'mcp_binary_available');
  // Availability requires a valid path; a wire flag is only allowed to
  // downgrade to false (missing flag inherits path presence).
  const mcpBinaryAvailable = Boolean(mcpBinaryPath) && (rawAvailable === undefined || bool(rawAvailable, true));
  const rawSocketArg = pick(raw, 'mcpSocketArg', 'mcp_socket_arg');
  const mcpSocketArg =
    typeof rawSocketArg === 'string' && isSafeMcpPath(rawSocketArg) ? rawSocketArg : null;
  return {
    socketPath: str(pick(raw, 'socketPath', 'socket_path'), ''),
    socketReachable: bool(pick(raw, 'socketReachable', 'socket_reachable'), false),
    sidecarState: str(pick(raw, 'sidecarState', 'sidecar_state'), 'unknown'),
    appVersion: str(pick(raw, 'appVersion', 'app_version'), '1.9.0'),
    coreVersion: nullableStr(pick(raw, 'coreVersion', 'core_version')),
    home: nullableStr(pick(raw, 'home')),
    mcpBinaryPath,
    mcpBinaryAvailable,
    mcpSocketArg,
  };
}

function normalizeDismissContextMessage(rawInput: unknown): DismissContextMessage {
  const raw = asRecord(rawInput);
  const role = str(pick(raw, 'role', 'sender', 'sender_id', 'senderId'), '').trim();
  const sender = str(pick(raw, 'sender', 'role'), role).trim();
  const senderName = str(pick(raw, 'sender_name', 'senderName'), sender).trim();
  const isSelfRaw = pick(raw, 'is_self', 'isSelf');
  const isSelf = isSelfRaw !== undefined ? bool(isSelfRaw, role === 'self') : role === 'self';
  const time = num(pick(raw, 'time', 'timestamp', 'ts'), 0);
  const timeIso = normalizeIso(pick(raw, 'time_iso', 'timeIso')) ?? (time > 0 ? normalizeIso(time) : null);
  const message: DismissContextMessage = {
    role: role || (isSelf ? 'self' : 'other_1'),
    sender: sender || role,
    senderName: senderName || sender || role,
    isSelf,
    isAnchor: bool(pick(raw, 'is_anchor', 'isAnchor', 'anchor'), false),
    content: str(pick(raw, 'content', 'text', 'body'), ''),
    seq: num(pick(raw, 'seq', 'source_seq'), 0),
    time: Number.isFinite(time) ? time : 0,
    msgType: num(pick(raw, 'msg_type', 'msgType'), 1),
  };
  if (timeIso) message.timeIso = timeIso;
  const appMsgType = pick(raw, 'app_msg_type', 'appMsgType');
  if (appMsgType !== undefined && appMsgType !== null && appMsgType !== '') {
    const n = num(appMsgType, 0);
    if (Number.isFinite(n)) message.appMsgType = n;
  }
  return message;
}

export function normalizeDismissContextMessages(value: unknown): DismissContextMessage[] {
  if (!Array.isArray(value)) return [];
  return value.map((item) => normalizeDismissContextMessage(item));
}

export function normalizeTaskDismissContext(rawInput: unknown): TaskDismissContextPreview {
  const raw = asRecord(rawInput);
  return {
    taskRevision: str(pick(raw, 'task_revision', 'taskRevision'), ''),
    contextStatus: str(pick(raw, 'context_status', 'contextStatus'), 'unavailable'),
    contextDigest: str(pick(raw, 'context_digest', 'contextDigest'), ''),
    messages: normalizeDismissContextMessages(raw.messages),
  };
}

export function normalizeDismissFeedbackItem(rawInput: unknown): DismissFeedbackItem {
  const raw = asRecord(rawInput);
  return {
    id: str(raw.id, ''),
    operationId: str(pick(raw, 'operation_id', 'operationId'), ''),
    sourceTaskId: str(pick(raw, 'source_task_id', 'sourceTaskId'), ''),
    sourceAccount: str(pick(raw, 'source_account', 'sourceAccount'), ''),
    sourceTalker: str(pick(raw, 'source_talker', 'sourceTalker'), ''),
    sourceTalkerName: str(pick(raw, 'source_talker_name', 'sourceTalkerName'), ''),
    sourceSeq: num(pick(raw, 'source_seq', 'sourceSeq'), 0),
    sourceTime: num(pick(raw, 'source_time', 'sourceTime'), 0),
    taskTitle: str(pick(raw, 'task_title', 'taskTitle'), ''),
    reason: str(raw.reason, ''),
    scope: str(raw.scope, 'same_chat'),
    contextStatus: str(pick(raw, 'context_status', 'contextStatus'), 'unavailable'),
    contextVersion: num(pick(raw, 'context_version', 'contextVersion'), 0),
    createdAt: num(pick(raw, 'created_at', 'createdAt'), 0),
    updatedAt: num(pick(raw, 'updated_at', 'updatedAt'), 0),
    expiresAt: num(pick(raw, 'expires_at', 'expiresAt'), 0),
    revision: Math.max(1, Math.round(num(raw.revision, 1))),
    messages: normalizeDismissContextMessages(raw.messages),
    contextDigest: str(pick(raw, 'context_digest', 'contextDigest'), ''),
  };
}

export function normalizeDismissFeedbackTalk(rawInput: unknown): DismissFeedbackTalk {
  const raw = asRecord(rawInput);
  return {
    talker: str(pick(raw, 'talker', 'source_talker'), ''),
    talkerName: str(pick(raw, 'talker_name', 'talkerName', 'source_talker_name'), ''),
    count: Math.max(0, Math.round(num(raw.count, 0))),
  };
}

export function normalizeDismissFeedbackList(rawInput: unknown): DismissFeedbackListResponse {
  const raw = asRecord(rawInput);
  const items = Array.isArray(raw.items) ? raw.items.map(normalizeDismissFeedbackItem) : [];
  const talks = Array.isArray(raw.talks) ? raw.talks.map(normalizeDismissFeedbackTalk) : [];
  return {
    items,
    total: Math.max(0, Math.round(num(raw.total, items.length))),
    talks: talks.filter((talk) => talk.talker !== ''),
    limit: Math.max(1, Math.round(num(raw.limit, 20))),
    offset: Math.max(0, Math.round(num(raw.offset, 0))),
  };
}

export function normalizeDismissFeedbackItemResponse(rawInput: unknown): DismissFeedbackItem {
  const raw = asRecord(rawInput);
  const item = isRecord(raw.item) ? raw.item : raw;
  return normalizeDismissFeedbackItem(item);
}

export function normalizeDismissFeedbackRecapturePreview(rawInput: unknown): DismissFeedbackRecapturePreview {
  const raw = asRecord(rawInput);
  const source = isRecord(raw.preview) ? raw.preview : raw;
  return {
    ok: bool(raw.ok, true),
    revision: Math.max(1, Math.round(num(source.revision ?? raw.revision, 1))),
    contextStatus: str(pick(source, 'context_status', 'contextStatus'), 'unavailable'),
    contextDigest: str(pick(source, 'context_digest', 'contextDigest'), ''),
    messages: normalizeDismissContextMessages(source.messages),
  };
}

export function normalizeDismissFeedbackRecaptureResult(rawInput: unknown): DismissFeedbackRecaptureResult {
  const raw = asRecord(rawInput);
  const item = normalizeDismissFeedbackItem(isRecord(raw.item) ? raw.item : raw);
  return {
    ok: bool(raw.ok, true),
    item,
    revision: Math.max(1, Math.round(num(raw.revision ?? item.revision, item.revision))),
    contextStatus: str(pick(raw, 'context_status', 'contextStatus'), item.contextStatus),
    contextDigest: str(pick(raw, 'context_digest', 'contextDigest'), item.contextDigest),
    messages: raw.messages !== undefined ? normalizeDismissContextMessages(raw.messages) : item.messages,
  };
}

export function normalizeDeleteDismissFeedbackResult(rawInput: unknown): DeleteDismissFeedbackResult {
  const raw = asRecord(rawInput);
  return {
    ok: bool(raw.ok, true),
    deleted: bool(raw.deleted, true),
    id: str(raw.id, ''),
  };
}

export function normalizeUndoDismissOperationResult(rawInput: unknown): UndoDismissOperationResult {
  const raw = asRecord(rawInput);
  const taskRaw = isRecord(raw.task) ? raw.task : null;
  const taskRevision = str(pick(raw, 'task_revision', 'taskRevision'), '');
  const task = taskRaw ? normalizeTask(taskRaw) : undefined;
  if (task && !task.taskRevision && taskRevision) task.taskRevision = taskRevision;
  return {
    ok: bool(raw.ok, true),
    operationState: 'undone',
    alreadyUndone: bool(pick(raw, 'already_undone', 'alreadyUndone'), false),
    restored: bool(raw.restored, false),
    feedbackRemoved: bool(pick(raw, 'feedback_removed', 'feedbackRemoved'), false),
    operationId: str(pick(raw, 'operation_id', 'operationId'), ''),
    taskId: str(pick(raw, 'task_id', 'taskId'), ''),
    feedbackId: str(pick(raw, 'feedback_id', 'feedbackId'), ''),
    ...(task ? { task } : {}),
    ...(taskRevision ? { taskRevision } : {}),
    serverNow: num(pick(raw, 'server_now', 'serverNow'), 0),
  };
}
