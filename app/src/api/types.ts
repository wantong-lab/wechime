/**
 * Shared API contract types for the Go Core daemon (UDS HTTP+SSE).
 * The frontend uses canonical camelCase models; `normalize*` helpers in
 * `./normalize.ts` map the frozen snake_case wire schema (and common aliases)
 * into these models.
 */

export type TaskStatus = 'todo' | 'done' | 'dismissed';
export type TaskPriority = 'high' | 'normal' | 'low';
export type TaskPlatform = 'wechat' | 'manual';
export type TaskUrgency = 'expired' | 'advance_pin' | 'normal';
export type SortMode = 'smart' | 'deadline' | 'priority' | 'created';
export type QuickView = 'all' | 'todo' | 'high' | 'expired' | 'advance' | 'done';
export type ExtractStrictness = 'strict' | 'balanced' | 'relaxed';
export type BulkTaskAction = 'done' | 'todo' | 'delete';

export interface Task {
  id: string;
  title: string;
  detail: string;
  status: TaskStatus;
  priority: TaskPriority;
  platform: TaskPlatform;
  chatId: string | null;
  chatName: string | null;
  /** Untouched persisted source chat/talker name from the wire (never synthesized). */
  rawChatName?: string | null;
  senderName: string | null;
  /** ISO-8601 deadline, if a deadline could be parsed. */
  deadline: string | null;
  /** Original natural-language deadline text (e.g. "本周五 18:00"). */
  deadlineRaw: string | null;
  leadDays: number;
  /** ISO-8601 timestamp at which the advance reminder starts. */
  leadDeadline: string | null;
  /** Server-computed urgency; null means derive locally from timestamps. */
  urgency: TaskUrgency | null;
  /** WeChat source message anchor (preserved so delete-undo keeps 查看原话). */
  sourceMsgSeq?: number | null;
  sourceTime?: string | number | null;
  /** WeChat account that produced the source message (preserved for Undo). */
  sourceAccount?: string | null;
  /** Original calendar deadline date (`YYYY-MM-DD`) before relative re-parsing. */
  deadlineDate?: string | null;
  /** Immutable original WeChat message anchors (0 = legacy unknown). */
  originSourceSeq?: number | null;
  originSourceTime?: number | null;
  /** Server-computed task revision digest used for optimistic concurrency. */
  taskRevision?: string | null;
  createdAt: string | null;
  updatedAt: string | null;
  completedAt: string | null;
}

export type CoreCapabilities = Record<string, number>;

export interface HealthResponse {
  ok: boolean;
  version: string;
  wechatReady: boolean;
  accountWxid: string;
  decryptedDbs: number;
  keysCount: number;
  lastSync: string | null;
  /** True while the core reports an active sync run (`GET /v1/health`). */
  syncRunning?: boolean;
  /** Current count of active sessions deferred to a later scan. */
  deferredSessions?: number;
  /** Active sessions deferred by the most recent sync run. */
  lastRunSessionsDeferred?: number;
  /** Capability negotiation flags (e.g. dismiss_feedback / dismiss_undo). */
  capabilities?: CoreCapabilities;
}

/** Read-only `GET /v1/sync/coverage` snapshot. */
export interface SyncCoverage {
  account: string;
  deferredSessions: number;
  failedSessions: number;
  oldestDeferredAt: string | null;
  skippedVoiceTotal: number;
  lastRunSessionsDeferred: number;
  lastRunSkippedVoice: number;
}

export interface TaskStats {
  todo: number;
  high: number;
  done: number;
  total: number;
}

export interface TaskListResponse {
  tasks: Task[];
  stats: TaskStats;
  /** Full-DB count of done tasks, independent of the page limit. */
  doneTotal?: number;
}

export interface CreateTaskInput {
  title: string;
  detail?: string;
  priority?: TaskPriority;
  deadline_raw?: string;
}

export interface UpdateTaskInput {
  status?: TaskStatus;
  priority?: TaskPriority;
  title?: string;
  detail?: string;
  deadline_raw?: string;
}

export interface SyncRequest {
  mode: 'incremental' | 'rescan';
  lookback_hours?: number;
}

export interface BulkTaskResult {
  ok: boolean;
  affected: number;
  action: string;
  /** IDs actually modified/deleted by the server, when provided. */
  affectedIds?: string[];
}

export interface DismissTaskInput {
  mute_chat?: boolean;
  noise_keyword?: string;
}

export interface DismissTaskResult {
  ok: boolean;
  dismissed: boolean;
  id: string;
  mutedChat: string | null;
  addedKeyword: string | null;
}

export type DismissContextMode = 'fresh' | 'preview_matched' | 'reason_only';

export type DismissContextStatus =
  | 'captured'
  | 'anchor_missing'
  | 'unavailable'
  | 'unsupported'
  | 'legacy_unverified'
  | (string & {});

/** One anonymized strict-context snippet (roles are `self` / `other_N`). */
export interface DismissContextMessage {
  role: string;
  sender: string;
  senderName: string;
  isSelf: boolean;
  isAnchor: boolean;
  content: string;
  seq: number;
  time: number;
  timeIso?: string;
  msgType: number;
  appMsgType?: number;
}

export interface TaskDismissContextPreview {
  taskRevision: string;
  contextStatus: DismissContextStatus;
  contextDigest: string;
  messages: DismissContextMessage[];
}

export interface DismissWithFeedbackInput {
  request_id: string;
  expected_task_revision: string;
  reason: string;
  context_mode: DismissContextMode;
  include_legacy_context?: boolean;
  expected_context_digest?: string;
  mute_chat?: boolean;
  noise_keyword?: string;
}

export interface DismissFeedbackSummary {
  id: string;
  revision: number;
}

export interface DismissUndoReceipt {
  operationId: string;
  expiresAt: number;
  feedbackId: string;
  feedbackRevision: number;
}

export interface CommittedDismissResult {
  operationState: 'committed';
  ok: true;
  dismissed: true;
  operationId: string;
  taskId: string;
  feedbackId: string;
  feedback: DismissFeedbackSummary;
  contextStatus: DismissContextStatus;
  contextCount: number;
  mutedChat: string | null;
  addedKeyword: string | null;
  configChanged: boolean;
  undo: DismissUndoReceipt;
  serverNow: number;
}

export interface UndoneDismissReplayResult {
  operationState: 'undone';
  ok: true;
  alreadyUndone: true;
  dismissed: false;
  restored: false;
  feedbackRemoved: false;
  operationId: string;
  taskId: string;
  feedbackId: string;
  serverNow: number;
}

export type DismissWithFeedbackResult = CommittedDismissResult | UndoneDismissReplayResult;

export interface UndoDismissOperationInput {
  keep_feedback?: boolean;
}

export interface UndoDismissOperationResult {
  ok: boolean;
  operationState: 'undone';
  alreadyUndone: boolean;
  restored: boolean;
  feedbackRemoved: boolean;
  operationId: string;
  taskId: string;
  feedbackId: string;
  task?: Task;
  taskRevision?: string;
  serverNow: number;
}

export interface DismissFeedbackItem {
  id: string;
  operationId: string;
  sourceTaskId: string;
  sourceAccount: string;
  sourceTalker: string;
  sourceTalkerName: string;
  sourceSeq: number;
  sourceTime: number;
  taskTitle: string;
  reason: string;
  scope: string;
  contextStatus: DismissContextStatus;
  contextVersion: number;
  createdAt: number;
  updatedAt: number;
  expiresAt: number;
  revision: number;
  messages: DismissContextMessage[];
  contextDigest: string;
}

export interface DismissFeedbackTalk {
  talker: string;
  talkerName: string;
  count: number;
}

export interface DismissFeedbackListResponse {
  items: DismissFeedbackItem[];
  total: number;
  talks: DismissFeedbackTalk[];
  limit: number;
  offset: number;
}

export interface DismissFeedbackRecapturePreview {
  ok: boolean;
  revision: number;
  contextStatus: DismissContextStatus;
  contextDigest: string;
  messages: DismissContextMessage[];
}

export interface DismissFeedbackRecaptureInput {
  revision: number;
  expected_context_digest: string;
  include_legacy_context?: boolean;
}

export interface DismissFeedbackRecaptureResult {
  ok: boolean;
  item: DismissFeedbackItem;
  revision: number;
  contextStatus: DismissContextStatus;
  contextDigest: string;
  messages: DismissContextMessage[];
}

export interface DeleteDismissFeedbackResult {
  ok: boolean;
  deleted: boolean;
  id: string;
}

/** Frozen `POST /v1/tasks/restore` request snapshot (used by Undo). */
export interface TaskRestoreInput {
  title: string;
  detail?: string;
  deadline_raw?: string;
  priority?: TaskPriority;
  status?: TaskStatus;
  platform?: TaskPlatform;
  source_type?: string;
  source_chat_name?: string;
  source_sender?: string;
  source_talker?: string;
  source_account?: string;
  source_msg_seq?: number;
  /** Epoch seconds only (never an ISO string). */
  source_time?: number;
  /** Epoch seconds. */
  created_at?: number;
  /** Epoch seconds. */
  completed_at?: number;
  /** Original `YYYY-MM-DD` deadline date. */
  deadline_date?: string;
  /** Original snapshot task id (reused when free). */
  id?: string;
  /** Original immutable WeChat anchors. */
  origin_source_seq?: number;
  origin_source_time?: number;
  /** Stable idempotency key bound per snapshot by Undo. */
  request_id?: string;
}

export interface DailyDigestCounts {
  overdue: number;
  today: number;
  upcoming: number;
  later: number;
  doneToday: number;
}

export interface DailyDigest {
  ok: boolean;
  generatedAt: string;
  counts: DailyDigestCounts;
  markdown: string;
}

export interface SyncStartResponse {
  runId: string;
  mode: string;
  status: string;
}

export interface SyncRun {
  id: string;
  mode: string;
  status: string;
  startedAt: string | null;
  finishedAt: string | null;
  lookbackHours: number | null;
  sessionsScanned: number;
  messagesScanned: number;
  sessionsFailed?: number;
  /** Active sessions deferred to a follow-up scan. */
  sessionsDeferred?: number;
  /** Voice messages skipped during this run. */
  skippedVoiceMessages?: number;
  totalNewMessages?: number;
  tasksCreated: number;
  tasksUpdated: number;
  /** True when the run failed because the configured model rejects image input. */
  visionUnsupported?: boolean;
  /** Bounded error classification from core (e.g. `vision_unsupported`). */
  errorCode?: string;
  error: string | null;
}

export type LlmBackend = 'ollama' | 'deepseek' | 'openai_compatible' | (string & {});

export interface CoreConfig {
  enabled: boolean;
  backend: LlmBackend;
  model: string;
  baseUrl: string;
  intervalMinutes: number;
  quietHoursStart: string;
  quietHoursEnd: string;
  maxSessions: number;
  watchSessions: string[];
  ignoreSessions: string[];
  /** Local self-aliases used to recognise un-@ group mentions (max 16, each <= 32 runes). */
  selfAliases: string[];
  /** Exact `talker` IDs of group chats limited to @me / self / alias mentions (max 200). */
  mentionOnlySessions: string[];
  notificationsEnabled: boolean;
  extractStrictness: ExtractStrictness;
  noiseKeywords: string[];
  apiKeySet: boolean;
  apiKeyMasked: string;
  /** Opt-in multimodal vision extraction (default off). */
  visionEnabled: boolean;
  visionModel: string;
  visionMaxImagesPerSync: number;
  /** Opt-in one-way local Apple Reminders sync (default off). */
  remindersEnabled: boolean;
  /** Target Apple Reminders list name. */
  remindersListName: string;
  /** Extract excerpts from local DOCX / XLSX / text-PDF attachments (default on). */
  attachmentExtractEnabled: boolean;
  /** User role / work-perspective profile used as prompt background data (<= 300 runes). */
  selfRoleProfile: string;
  /** Canonical current WeChat account (present when the core exposes it). */
  wechatAccount?: string;
}

export interface ConfigUpdate {
  enabled?: boolean;
  backend?: string;
  model?: string;
  base_url?: string;
  interval_minutes?: number;
  quiet_hours_start?: string;
  quiet_hours_end?: string;
  max_sessions?: number;
  watch_sessions?: string[];
  ignore_sessions?: string[];
  notifications_enabled?: boolean;
  extract_strictness?: ExtractStrictness;
  noise_keywords?: string[];
  vision_enabled?: boolean;
  vision_model?: string;
  vision_max_images_per_sync?: number;
  reminders_enabled?: boolean;
  reminders_list_name?: string;
  attachment_extract_enabled?: boolean;
  /** Write-only secret; never echoed back by GET /v1/config. */
  api_key?: string;
  /** Serialized as `self_aliases` on the `PUT /v1/config` wire contract. */
  selfAliases?: string[];
  /** Serialized as `mention_only_sessions` on the `PUT /v1/config` wire contract. */
  mentionOnlySessions?: string[];
  /** Serialized as `self_role_profile` on the `PUT /v1/config` wire contract. */
  selfRoleProfile?: string;
  wechat_account?: string;
}

export interface ContextQuote {
  referSender: string;
  referContent: string;
}

export interface ContextAttachment {
  fileName: string;
  fileExt?: string;
  fileSize?: number;
}

export type ContextCardKind = 'link' | 'miniprogram' | 'forward';

export interface ContextCard {
  kind: ContextCardKind;
  title: string;
  description?: string;
  appName?: string;
}

export interface TaskContextMessage {
  seq: number;
  /** Epoch seconds as returned by the wire schema, when present. */
  time: number | null;
  timeIso: string | null;
  sender: string;
  senderName: string;
  isSelf: boolean;
  content: string;
  isAnchor: boolean;
  /** WeChat message type (`3` = image, `49` = app message). */
  msgType?: number;
  /** WeChat app-message subtype (`57` quote reply, `6` file, `5` link). */
  appMsgType?: number;
  /** 32-hex V2 image id when the message carries an image. */
  imageId?: string;
  /** Whether the local attachment cache can serve this image. */
  imageAvailable?: boolean;
  /** Structured quote-reply reference (subtype 57). */
  quote?: ContextQuote;
  /** Structured read-only file attachment (subtype 6). */
  attachment?: ContextAttachment;
  /** Structured read-only link / mini-program / merged-forward card (subtype 5). */
  card?: ContextCard;
}

export interface RemindersSyncOptions {
  force?: boolean;
  listName?: string;
}

export interface RemindersSyncResult {
  ok: boolean;
  enabled: boolean;
  listName: string;
  created: number;
  updated: number;
  completed: number;
  skipped: number;
  errors: string[];
}

export interface TaskContextResponse {
  available: boolean;
  reason: string;
  taskId: string;
  talker: string;
  talkerName: string;
  messages: TaskContextMessage[];
}

export interface ChatSearchParams {
  q?: string;
  talker?: string;
  sender?: string;
  start?: string;
  end?: string;
  limit?: number;
}

export interface ChatSearchResultItem {
  talker: string;
  talkerName: string;
  isGroup: boolean;
  seq: number;
  time: number | null;
  timeIso: string | null;
  sender: string;
  senderName: string;
  isSelf: boolean;
  msgType?: number;
  appMsgType?: number;
  content: string;
  imageId?: string;
  imageAvailable?: boolean;
  quote?: ContextQuote;
  attachment?: ContextAttachment;
  card?: ContextCard;
}

export interface ChatSearchResponse {
  available: boolean;
  reason: string;
  totalMatched: number;
  truncated: boolean;
  results: ChatSearchResultItem[];
}

export interface ChatHistoryParams {
  talker: string;
  anchorSeq?: number;
  before?: number;
  after?: number;
  start?: string;
  end?: string;
  limit?: number;
}

export interface ChatHistoryResponse {
  available: boolean;
  reason: string;
  talker: string;
  talkerName: string;
  isGroup: boolean;
  messages: TaskContextMessage[];
}

export interface WechatSession {
  talker: string;
  name: string;
  /** True when `name` was synthesized by Core rather than read from WeChat. */
  nameSynthesized?: boolean;
  isGroup: boolean;
  unread: number;
  lastTime: number | null;
  lastTimeIso: string | null;
}

export interface WechatSessionsResponse {
  available: boolean;
  sessions: WechatSession[];
}

export interface SyncAlertTask {
  id: string;
  title: string;
  priority: TaskPriority;
  deadline: string;
  advanceBucket: string;
  advanceBadge: string;
  sourceTalkerName: string;
}

/** SSE `sync.completed` payload normalized to the camelCase client model. */
export interface SyncCompletedPayload {
  runId: string;
  mode: string;
  status: string;
  sessionsScanned: number;
  sessionsFailed: number;
  sessionsDeferred?: number;
  skippedVoiceMessages?: number;
  totalNewMessages: number;
  tasksCreated: number;
  tasksUpdated: number;
  /** True when the run failed because the configured model rejects image input. */
  visionUnsupported?: boolean;
  /** Bounded error classification from core (e.g. `vision_unsupported`). */
  errorCode?: string;
  error: string | null;
  alertTasks: SyncAlertTask[];
}

export interface LlmTestResult {
  ok: boolean;
  latencyMs: number | null;
  model: string | null;
  message: string | null;
  error: string | null;
}

export interface WechatKeyInfo {
  db: string;
  preview: string;
}

export interface WechatStatus {
  wechatReady: boolean;
  installed: boolean | null;
  accountWxid: string;
  dbDir: string | null;
  keysCount: number;
  decryptedDbs: number;
  keys: WechatKeyInfo[];
  imageKeySet?: boolean;
  imageKeyMasked?: string | null;
  attachDirPresent?: boolean;
}

export interface DecryptResult {
  decrypted: number;
  failed: number;
  skipped: number;
  message: string | null;
}

export interface ImportLegacyResult {
  imported: number;
  verified: number;
  skipped: number;
  message: string | null;
}

export interface AddKeyResult {
  ok: boolean;
  verified: boolean;
  message: string | null;
}

export interface WechatImageKeyResult {
  ok: boolean;
  wxid: string;
  verified: boolean;
  sampleCount: number;
  imageKeyMasked: string;
}

export interface WechatImage {
  ok: boolean;
  id: string;
  format: string;
  mime: string;
  size: number;
  encryption: string;
  dataBase64: string;
  /** Validated `data:image/...;base64,...` URL, or null when rejected. */
  dataUrl: string | null;
}

export interface CoreHostStatus {
  socketPath: string;
  socketReachable: boolean;
  sidecarState: string;
  appVersion: string;
  coreVersion: string | null;
  home: string | null;
  mcpBinaryPath?: string | null;
  mcpBinaryAvailable?: boolean;
  mcpSocketArg?: string | null;
}

export type CoreEventType =
  | 'connection'
  | 'task.changed'
  | 'sync.progress'
  | 'sync.completed'
  | 'config.changed'
  | 'feedback.changed'
  | 'wechat.status'
  | 'window.visibility';

export interface CoreEvent {
  type: CoreEventType;
  payload: unknown;
}

export interface ConnectionPayload {
  connected: boolean;
  reason?: string;
  attempt?: number;
}

export interface SyncProgressPayload {
  runId?: string;
  phase?: string;
  message?: string;
  current?: number;
  total?: number;
  percent?: number;
  [key: string]: unknown;
}

export interface WindowVisibilityPayload {
  label: string;
  visible: boolean;
}

export interface FeedbackChangedPayload {
  action: 'created' | 'updated' | 'deleted' | (string & {});
  id: string;
  revision: number;
}

/** Minimal transport injected into the Tauri client (for tests and browser fallback). */
export type InvokeFn = <T = unknown>(cmd: string, args?: Record<string, unknown>) => Promise<T>;
