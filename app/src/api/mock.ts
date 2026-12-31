import { CoreApiError, type CoreClient } from './client';
import {
  DEFAULT_REMINDERS_LIST_NAME,
  buildImageDataUrl,
  normalizeConfig,
  normalizeDismissFeedbackItem,
  normalizeMentionOnlySessions,
  normalizeSelfAliases,
  normalizeSelfRoleProfile,
  normalizeTask,
} from './normalize';
import type {
  AddKeyResult,
  BulkTaskAction,
  BulkTaskResult,
  ChatHistoryParams,
  ChatHistoryResponse,
  ChatSearchParams,
  ChatSearchResponse,
  ChatSearchResultItem,
  ConfigUpdate,
  ContextAttachment,
  ContextCard,
  ContextQuote,
  CoreConfig,
  CoreEvent,
  CoreHostStatus,
  CoreEventType,
  CreateTaskInput,
  DailyDigest,
  DailyDigestCounts,
  DecryptResult,
  DismissContextMessage,
  DismissFeedbackItem,
  DismissFeedbackListResponse,
  DismissFeedbackRecaptureInput,
  DismissFeedbackRecapturePreview,
  DismissFeedbackRecaptureResult,
  DismissFeedbackTalk,
  DismissTaskInput,
  DismissTaskResult,
  DismissWithFeedbackInput,
  DismissWithFeedbackResult,
  DeleteDismissFeedbackResult,
  HealthResponse,
  ImportLegacyResult,
  LlmTestResult,
  RemindersSyncOptions,
  RemindersSyncResult,
  SortMode,
  SyncCoverage,
  SyncRequest,
  SyncRun,
  SyncStartResponse,
  Task,
  TaskContextMessage,
  TaskContextResponse,
  TaskDismissContextPreview,
  TaskListResponse,
  TaskPriority,
  TaskRestoreInput,
  TaskUrgency,
  UndoDismissOperationInput,
  UndoDismissOperationResult,
  UpdateTaskInput,
  WechatImage,
  WechatImageKeyResult,
  WechatSession,
  WechatSessionsResponse,
  WechatStatus,
} from './types';
import {
  computeStats,
  sortTasks,
  filterTasks,
  resolveUrgency,
  groupTasksByBucket,
  DEFAULT_TASK_FILTER,
} from '../utils/tasks';
import { formatDeadline } from '../utils/format';

const STORAGE_KEY = 'wx-todo-studio:mock:v2';
const BROADCAST_CHANNEL = 'wx-todo-studio:mock-events';
const DAY_MS = 86_400_000;
const MOCK_ACCOUNT = 'wxid_dm****mock';
const FEEDBACK_EXPIRY_SECONDS = 180 * 24 * 60 * 60;
const UNDO_WINDOW_SECONDS = 12;
export const MOCK_MCP_BINARY_PATH = '/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp';
const MOCK_IMAGE_ID = 'a1b2c3d4e5f60718293a4b5c6d7e8f90';
/** Tiny valid 160×96 PNG (QQ-style chat screenshot preview) for offline image preview. */
const MOCK_IMAGE_BASE64 =
  'iVBORw0KGgoAAAANSUhEUgAAAKAAAABgCAIAAAAVRe7OAAACdklEQVR42u3dvXLTQBSG4VwRBSWTi6HiGiioqFNzDVTUXEIKSsY1g/xv2Za0SSiXgpHGcPyZ2F5pN6t3551TWho/ORo7M5ncvPowoYy74S0YBfCbu+Xrjz+YOc2/gHlH8ptsMBvMZIOZbDCTDWaywUw2mMkGs8FMNpjJBjPZYCYbzGSDmWwwG8wGj2CDf1beVuimuplurlvolrqVbi3a6ErdVrfT7XWVrtY1OmcCGGCAAQYYYIABBjgu8NfvFSVYSGDPSewADPAhcO1tRRvAiQLXvsuZAAYYYIA5AHNeOPCkfHmdPrfv7xMJYIABBhhggMcFnOOHrMbbijaAEwVufJczAQwwwAAfBfaTd4cBnBXwP7ppGgN8IfBR3QSNAQYY4HyBP335FiWAAb4Y2Hlb0cYjOtFHtPNdztQLMJ+i8wfme3CewG8/l/wmK3PgPwGcOXCyzIc3BvC1wEkx21tK82vSWV+ZkgCOzqxuBuCQwFGYT98Gj+jwwIMxP+cGxgf84G1FW0DgXpmff+lMgB98lzPFBA7OfO5FAR4COAjzZZcDeDjgi5mvuRDAQwOfxXz9JQCOA/xf5lAvDnBM4KPMYV8W4PjAnUcfPzcApwLc04Ph9Lm9mwcMYIAHAH70tqIN4ESBH32XMwEMMMAAAzwWYP58NMLXJIABDgDMAZgDMKdf4CdvK9oAThT4yXc5E8AAAwwwB2AOwJzowJTiP8YKBWyb6ma6uW6hW+pWurVooyt1W91Ot9dVulrX6AAGGOCcgX95W6Gb6ma6uW6hW+pWurVooyt1W91Ot9dVulrX6JwJYIABBhhggAEGGGCAAb4KmHIN4Mz7DZM543IvzTBiAAAAAElFTkSuQmCC';
const MOCK_IMAGE_BYTE_SIZE = Math.floor((MOCK_IMAGE_BASE64.replace(/=+$/, '').length * 3) / 4);

export interface MockOptions {
  now?: Date;
  /** Simulated latency for normal requests (ms). Tests pass 0. */
  latencyMs?: number;
  /** Simulated duration of a sync run (ms). Tests pass 0. */
  syncDurationMs?: number;
  /** Persist mock state to localStorage across windows / reloads. */
  persist?: boolean;
  /** Relay events across browser windows via BroadcastChannel. */
  broadcast?: boolean;
}

interface MockDismissOperationRecord {
  id: string;
  requestId: string;
  taskId: string;
  sourceAccount: string;
  requestFingerprint: string;
  taskSnapshot: Task | null;
  feedbackId: string;
  feedbackRevision: number;
  state: 'committed' | 'undone';
  createdAt: number;
  undoExpiresAt: number;
  result: Extract<DismissWithFeedbackResult, { operationState: 'committed' }> | null;
}

interface PersistedMockState {
  version: 2;
  tasks: Task[];
  config: CoreConfig;
  runs: SyncRun[];
  runSeq: number;
  lastSync: string | null;
  feedback?: DismissFeedbackItem[];
  operations?: MockDismissOperationRecord[];
  restoreRequests?: Record<string, string>;
  feedbackSeq?: number;
  opSeq?: number;
}

type MockListener = (event: CoreEvent) => void;
type MockTimer = ReturnType<typeof setTimeout>;

function atDay(base: Date, dayOffset: number, hour: number, minute = 0): Date {
  return new Date(base.getFullYear(), base.getMonth(), base.getDate() + dayOffset, hour, minute, 0, 0);
}

function iso(date: Date): string {
  return date.toISOString();
}

function keywordLeadDays(text: string): number {
  if (/(竞赛|项目|报告|论文|答辩)/.test(text)) return 7;
  if (/(考试|评审|报名|截止|会议|组会)/.test(text)) return 3;
  return 0;
}

function parseChineseTime(hourText: string | undefined, minuteText: string | undefined): { hour: number; minute: number } | null {
  if (!hourText) return null;
  const hour = Number(hourText);
  const minute = minuteText ? Number(minuteText) : 0;
  if (!Number.isFinite(hour) || !Number.isFinite(minute) || hour < 0 || hour > 23 || minute < 0 || minute > 59) return null;
  return { hour, minute };
}

/** Small deterministic deadline parser for mock-created tasks. */
export function parseMockDeadline(raw: string, now: Date): Date | null {
  const text = raw.trim();
  if (!text) return null;
  const absolute = /^(\d{4})-(\d{1,2})-(\d{1,2})(?:[ T](\d{1,2}):(\d{2}))?$/.exec(text);
  if (absolute) {
    const [, y, mo, d, h, mi] = absolute;
    const date = new Date(Number(y), Number(mo) - 1, Number(d), h ? Number(h) : 9, mi ? Number(mi) : 0, 0, 0);
    return Number.isNaN(date.getTime()) ? null : date;
  }
  const relative = /^(前天|昨天|今天|明天|后天)\s*(?:(\d{1,2})[:：点]?(\d{2})?)?/.exec(text);
  if (relative) {
    const dayOffset =
      relative[1] === '前天' ? -2 : relative[1] === '昨天' ? -1 : relative[1] === '今天' ? 0 : relative[1] === '明天' ? 1 : 2;
    const time = parseChineseTime(relative[2], relative[3]) ?? { hour: 18, minute: 0 };
    return atDay(now, dayOffset, time.hour, time.minute);
  }
  const monthDay = /^(\d{1,2})[-/月](\d{1,2})[日号]?\s*(?:(\d{1,2})[:：点]?(\d{2})?)?/.exec(text);
  if (monthDay) {
    const month = Number(monthDay[1]);
    const day = Number(monthDay[2]);
    const time = parseChineseTime(monthDay[3], monthDay[4]) ?? { hour: 18, minute: 0 };
    if (month >= 1 && month <= 12 && day >= 1 && day <= 31) {
      let date = new Date(now.getFullYear(), month - 1, day, time.hour, time.minute, 0, 0);
      if (date.getTime() < now.getTime() - DAY_MS) date = new Date(now.getFullYear() + 1, month - 1, day, time.hour, time.minute, 0, 0);
      return date;
    }
  }
  return null;
}

function deadlineFields(raw: string, title: string, now: Date): { deadline: string | null; deadlineRaw: string | null; leadDays: number; leadDeadline: string | null; urgency: TaskUrgency } {
  const trimmed = raw.trim();
  const parsed = parseMockDeadline(trimmed, now);
  const leadDays = keywordLeadDays(`${title} ${trimmed}`);
  if (!parsed) {
    return { deadline: null, deadlineRaw: trimmed || null, leadDays, leadDeadline: null, urgency: 'normal' };
  }
  const deadlineMs = parsed.getTime();
  const leadDeadlineMs = leadDays > 0 ? deadlineMs - leadDays * DAY_MS : null;
  const nowMs = now.getTime();
  const urgency: TaskUrgency = deadlineMs < nowMs ? 'expired' : leadDeadlineMs !== null && leadDeadlineMs <= nowMs ? 'advance_pin' : 'normal';
  return {
    deadline: iso(parsed),
    deadlineRaw: trimmed || null,
    leadDays,
    leadDeadline: leadDeadlineMs === null ? null : iso(new Date(leadDeadlineMs)),
    urgency,
  };
}

function localDateKey(date: Date): string {
  const pad = (value: number): string => String(value).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

function parseRestoreTime(value: string | number | undefined, fallback: Date): Date {
  if (typeof value === 'number' && Number.isFinite(value)) {
    const ms = value < 1e12 ? value * 1000 : value;
    const date = new Date(ms);
    return Number.isNaN(date.getTime()) ? fallback : date;
  }
  if (typeof value === 'string' && value.trim() !== '') {
    const trimmed = value.trim();
    if (/^\d{10}$/.test(trimmed)) return new Date(Number(trimmed) * 1000);
    if (/^\d{13}$/.test(trimmed)) return new Date(Number(trimmed));
    const date = new Date(trimmed);
    if (!Number.isNaN(date.getTime())) return date;
  }
  return fallback;
}

const DIGEST_HEX_KEY_RE = /\b(?:0x)?[0-9a-f]{64,96}\b/gi;
const DIGEST_API_KEY_RE = /\bsk-[A-Za-z0-9_-]{4,}\b/g;
const DIGEST_BEARER_RE = /\b(Bearer)[ \t]+[A-Za-z0-9._~+/=-]{6,}/gi;

/** Mirror core `redact.Scrub` for digest metadata leaving the mock client. */
function scrubDigestText(value: string): string {
  return value
    .replace(DIGEST_HEX_KEY_RE, '[REDACTED]')
    .replace(DIGEST_API_KEY_RE, 'sk-[REDACTED]')
    .replace(DIGEST_BEARER_RE, '$1 [REDACTED]');
}

function buildDigestMarkdown(tasks: readonly Task[], now: Date): { counts: DailyDigestCounts; markdown: string } {
  const buckets = groupTasksByBucket(tasks, now);
  const byKey = new Map(buckets.map((bucket) => [bucket.key, bucket.tasks] as const));
  const todayKey = localDateKey(now);
  const doneToday = tasks.filter((task) => {
    if (task.status !== 'done') return false;
    const doneRef = task.completedAt || task.updatedAt;
    return doneRef !== null && localDateKey(new Date(doneRef)) === todayKey;
  });
  const overdue = byKey.get('overdue') ?? [];
  const today = byKey.get('today') ?? [];
  const upcoming = byKey.get('upcoming') ?? [];
  const later = byKey.get('later') ?? [];
  const counts: DailyDigestCounts = {
    overdue: overdue.length,
    today: today.length,
    upcoming: upcoming.length,
    later: later.length,
    doneToday: doneToday.length,
  };

  const activeTotal = counts.overdue + counts.today + counts.upcoming + counts.later;
  const parts: string[] = [];
  if (counts.overdue > 0) parts.push(`逾期 ${counts.overdue}`);
  if (counts.today > 0) parts.push(`今日 ${counts.today}`);
  if (counts.upcoming > 0) parts.push(`临期 ${counts.upcoming}`);
  if (counts.later > 0) parts.push(`稍后 ${counts.later}`);
  const summary =
    activeTotal === 0
      ? `> 待办 0 · 今日完成 ${counts.doneToday}`
      : `> 待办 ${activeTotal}（${parts.join(' · ')}） · 今日完成 ${counts.doneToday}`;

  const lines: string[] = [`# 待办摘要（${todayKey}）`, '', summary];
  if (activeTotal === 0 && counts.doneToday === 0) {
    lines.push('', '暂无待办事项');
    return { counts, markdown: lines.join('\n') };
  }

  const taskLine = (task: Task): string => {
    const cleanTitle = scrubDigestText(task.title.trim().replace(/\s+/g, ' ')) || '（无标题）';
    const head = `${task.priority === 'high' ? '[高] ' : ''}${cleanTitle}`;
    const meta: string[] = [];
    const chat = task.chatName?.trim() || task.chatId?.trim() || '';
    if (chat) meta.push(scrubDigestText(chat));
    const due =
      task.deadlineRaw?.trim() ||
      task.deadlineDate?.trim() ||
      (task.deadline ? formatDeadline(task.deadline, now) : '');
    if (due) meta.push(`截止：${scrubDigestText(due)}`);
    return `- ${head}${meta.length ? ` — ${meta.join(' · ')}` : ''}`;
  };

  const sections: Array<{ title: string; items: readonly Task[] }> = [
    { title: '已逾期', items: overdue },
    { title: '今天截止', items: today },
    { title: '即将到期', items: upcoming },
    { title: '稍后', items: later },
    { title: '今日完成', items: doneToday },
  ];
  for (const section of sections) {
    if (section.items.length === 0) continue;
    lines.push('', `## ${section.title}（${section.items.length}）`);
    for (const task of section.items) lines.push(taskLine(task));
  }
  return { counts, markdown: lines.join('\n') };
}

function maskApiKey(key: string): string {
  const value = key.trim();
  if (value.length <= 8) return '****';
  return `${value.slice(0, 3)}****${value.slice(-4)}`;
}

function defaultConfig(): CoreConfig {
  return {
    enabled: true,
    backend: 'ollama',
    model: 'qwen2.5:14b',
    baseUrl: 'http://127.0.0.1:11434',
    intervalMinutes: 15,
    quietHoursStart: '23:00',
    quietHoursEnd: '08:00',
    maxSessions: 30,
    watchSessions: ['123456@chatroom', '234567@chatroom', '345678@chatroom'],
    ignoreSessions: [],
    selfAliases: [],
    mentionOnlySessions: [],
    notificationsEnabled: true,
    extractStrictness: 'balanced',
    noiseKeywords: [],
    apiKeySet: false,
    apiKeyMasked: '',
    visionEnabled: false,
    visionModel: '',
    visionMaxImagesPerSync: 6,
    remindersEnabled: false,
    remindersListName: DEFAULT_REMINDERS_LIST_NAME,
    attachmentExtractEnabled: true,
    selfRoleProfile: '',
    wechatAccount: MOCK_ACCOUNT,
  };
}

function cleanSessionList(list: readonly string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of list) {
    const name = raw.trim();
    if (!name || seen.has(name)) continue;
    seen.add(name);
    out.push(name);
  }
  return out;
}

const MOCK_SESSION_SEEDS: Array<{ talker: string; name: string; isGroup: boolean; unread: number; minutesAgo: number }> = [
  { talker: '123456@chatroom', name: '研究生通知群', isGroup: true, unread: 3, minutesAgo: 12 },
  { talker: '234567@chatroom', name: '项目交付群', isGroup: true, unread: 2, minutesAgo: 25 },
  { talker: '345678@chatroom', name: '实验室周会群', isGroup: true, unread: 0, minutesAgo: 64 },
  { talker: '456789@chatroom', name: '行政通知群', isGroup: true, unread: 5, minutesAgo: 130 },
  { talker: '567890@chatroom', name: '家庭群', isGroup: true, unread: 1, minutesAgo: 240 },
  { talker: 'wxid_zhang', name: '张师兄', isGroup: false, unread: 0, minutesAgo: 300 },
  { talker: 'wxid_chen', name: '陈经理', isGroup: false, unread: 0, minutesAgo: 420 },
  { talker: '678901@chatroom', name: '开题答辩筹备组', isGroup: true, unread: 0, minutesAgo: 610 },
];

function talkerForChatName(name: string | null | undefined): string | null {
  const target = (name ?? '').trim();
  if (!target) return null;
  return MOCK_SESSION_SEEDS.find((session) => session.name === target)?.talker ?? null;
}

const BEFORE_CONTEXT_LINES = [
  '大家上午好，同步一下本周的安排。',
  '收到，我这边先看一下～',
  '麻烦相关同学留意一下时间节点。',
  '好的，有变动我会在群里更新。',
  '谢谢提醒！',
  '我稍后把材料补齐。',
  '明白，按这个节奏推进。',
  '辛苦大家配合一下。',
];

const AFTER_CONTEXT_LINES = [
  '收到，我记到待办里了。',
  '好的，辛苦啦！',
  '有问题我随时在群里反馈。',
  '明白，按这个时间点来。',
  '赞，那就先这样推进。',
  '我需要再确认一下细节。',
];

const CONTEXT_MEMBER_NAMES = ['李同学', '王同学', '陈同学'];

interface MockTranscriptMessage {
  seq: number;
  time: Date;
  sender: string;
  senderName: string;
  isSelf: boolean;
  content: string;
  msgType?: number;
  appMsgType?: number;
  imageId?: string;
  imageAvailable?: boolean;
  quote?: ContextQuote;
  attachment?: ContextAttachment;
  card?: ContextCard;
}

interface MockTranscript {
  talker: string;
  talkerName: string;
  isGroup: boolean;
  messages: MockTranscriptMessage[];
}

interface MockTranscriptSeedMessage {
  dayOffset: number;
  hour: number;
  minute: number;
  sender: string;
  senderName: string;
  isSelf?: boolean;
  content: string;
  msgType?: number;
  appMsgType?: number;
  imageId?: string;
  imageAvailable?: boolean;
  quote?: ContextQuote;
  attachment?: ContextAttachment;
  card?: ContextCard;
}

interface MockTranscriptSeed {
  talker: string;
  talkerName: string;
  isGroup: boolean;
  messages: MockTranscriptSeedMessage[];
}

function atLocal(now: Date, dayOffset: number, hour: number, minute: number): Date {
  return new Date(now.getFullYear(), now.getMonth(), now.getDate() + dayOffset, hour, minute, 0, 0);
}

/**
 * Deterministic mock WeChat chat transcripts for offline chat search/history.
 * Times are anchored to local calendar days relative to `now` so the UI's
 * 今天 / 近 7 天 / 近 30 天 quick ranges behave predictably.
 */
const MOCK_TRANSCRIPT_SEEDS: MockTranscriptSeed[] = [
  {
    talker: '123456@chatroom',
    talkerName: '研究生通知群',
    isGroup: true,
    messages: [
      {
        dayOffset: -40,
        hour: 9,
        minute: 0,
        sender: 'wxid_jwc',
        senderName: '教务老师',
        content: '上学期开题动员会纪要已归档，可到教务系统查看。',
      },
      {
        dayOffset: -10,
        hour: 14,
        minute: 30,
        sender: 'wxid_jwc',
        senderName: '教务老师',
        content: '本学期课程安排已更新，请留意选课时间。',
      },
      {
        dayOffset: -5,
        hour: 10,
        minute: 0,
        sender: 'wxid_wang',
        senderName: '王同学',
        content: '研究生教务系统入口',
        msgType: 49,
        appMsgType: 5,
        card: {
          kind: 'link',
          title: '研究生教务系统入口',
          description: '开题报告提交与答辩安排查询入口',
          appName: '教务通知助手',
        },
      },
      {
        dayOffset: -3,
        hour: 15,
        minute: 0,
        sender: 'wxid_li',
        senderName: '李同学',
        content: '[图片]',
        msgType: 3,
        imageId: MOCK_IMAGE_ID,
        imageAvailable: true,
      },
      {
        dayOffset: -2,
        hour: 11,
        minute: 5,
        sender: 'wxid_jwc',
        senderName: '教务老师',
        content: '[文件] 开题报告模板.docx',
        msgType: 49,
        appMsgType: 6,
        attachment: { fileName: '开题报告模板.docx', fileExt: 'docx', fileSize: 482304 },
      },
      {
        dayOffset: -1,
        hour: 16,
        minute: 20,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '回复 教务老师：收到，我周五前把开题报告模板发群里。',
        msgType: 49,
        appMsgType: 57,
        quote: {
          referSender: '教务老师',
          referContent: '【教务通知】12 月 26 日前提交开题报告终稿',
        },
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 10,
        sender: 'wxid_jwc',
        senderName: '教务老师',
        content: '【教务通知】12 月 26 日前提交开题报告终稿，请将 PDF 终稿上传至教务系统。',
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 25,
        sender: 'wxid_li',
        senderName: '李同学',
        content: '收到，我今晚补齐开题报告材料。',
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 40,
        sender: 'self',
        senderName: '我',
        isSelf: true,
        content: '好的，我记到待办里了。',
      },
    ],
  },
  {
    talker: '234567@chatroom',
    talkerName: '项目交付群',
    isGroup: true,
    messages: [
      {
        dayOffset: -45,
        hour: 10,
        minute: 0,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '项目启动会：确认交付范围与里程碑。',
      },
      {
        dayOffset: -20,
        hour: 16,
        minute: 0,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '上阶段交付物已归档。',
      },
      {
        dayOffset: -8,
        hour: 10,
        minute: 0,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '项目周会改到周三下午三点。',
      },
      {
        dayOffset: -6,
        hour: 14,
        minute: 10,
        sender: 'wxid_wang',
        senderName: '王同学',
        content: '内网穿透已恢复，演示账号已重置。',
      },
      {
        dayOffset: -4,
        hour: 9,
        minute: 40,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '验收 Checklist 需要提前确认演示账号和降级方案。',
      },
      {
        dayOffset: -3,
        hour: 15,
        minute: 20,
        sender: 'wxid_li',
        senderName: '李同学',
        content: '验收演示环境已经部署完成，访问地址稍后发群里。',
      },
      {
        dayOffset: -2,
        hour: 11,
        minute: 15,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '客户验收流程与演示环境说明',
        msgType: 49,
        appMsgType: 5,
        card: {
          kind: 'link',
          title: '客户验收流程与演示环境说明',
          description: '包含内网穿透、演示账号分配和验收 Checklist 的完整流程，请提前核对。',
          appName: '项目交付助手',
        },
      },
      {
        dayOffset: -1,
        hour: 17,
        minute: 30,
        sender: 'wxid_li',
        senderName: '李同学',
        content: '[图片]',
        msgType: 3,
        imageId: MOCK_IMAGE_ID,
        imageAvailable: true,
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 50,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '客户验收评审：准备演示环境与验收 Checklist，周五 10:00 开始。',
      },
      {
        dayOffset: 0,
        hour: 10,
        minute: 5,
        sender: 'wxid_wang',
        senderName: '王同学',
        content: '回复 陈经理：好的，我今晚先检查演示账号与内网穿透，明早一起过验收清单。',
        msgType: 49,
        appMsgType: 57,
        quote: {
          referSender: '陈经理',
          referContent: '客户验收评审：准备演示环境与验收 Checklist',
        },
      },
      {
        dayOffset: 0,
        hour: 10,
        minute: 20,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '[文件] 验收演示环境Checklist.pdf',
        msgType: 49,
        appMsgType: 6,
        attachment: { fileName: '验收演示环境Checklist.pdf', fileExt: 'pdf', fileSize: 1258291 },
      },
    ],
  },
  {
    talker: '345678@chatroom',
    talkerName: '实验室周会群',
    isGroup: true,
    messages: [
      {
        dayOffset: -12,
        hour: 10,
        minute: 0,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '实验室服务器维护通知：周六停机两小时。',
      },
      {
        dayOffset: -5,
        hour: 16,
        minute: 40,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '组会汇报模板与实验数据看板',
        msgType: 49,
        appMsgType: 5,
        card: {
          kind: 'link',
          title: '组会汇报模板与实验数据看板',
          description: '包含本周消融实验指标汇总与汇报结构参考，请提前查阅。',
          appName: '实验室文档助手',
        },
      },
      {
        dayOffset: -2,
        hour: 13,
        minute: 20,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '组会改到周四晚上七点，请大家预留时间。',
      },
      {
        dayOffset: -1,
        hour: 19,
        minute: 0,
        sender: 'wxid_wang',
        senderName: '王同学',
        content: '[文件] 本周实验进展汇报.pptx',
        msgType: 49,
        appMsgType: 6,
        attachment: { fileName: '本周实验进展汇报.pptx', fileExt: 'pptx', fileSize: 2411724 },
      },
      {
        dayOffset: 0,
        hour: 8,
        minute: 40,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '组会汇报：整理本周实验进展 PPT，明天 15:00 前发群里。',
      },
      {
        dayOffset: 0,
        hour: 8,
        minute: 55,
        sender: 'wxid_li',
        senderName: '李同学',
        content: '收到，我把消融实验的指标变化补进去。',
      },
    ],
  },
  {
    talker: '456789@chatroom',
    talkerName: '行政通知群',
    isGroup: true,
    messages: [
      {
        dayOffset: -9,
        hour: 10,
        minute: 20,
        sender: 'wxid_admin',
        senderName: '行政小助手',
        content: '年度体检预约已开放，请在本月内确认。',
      },
      {
        dayOffset: -2,
        hour: 11,
        minute: 30,
        sender: 'wxid_li',
        senderName: '李同学',
        content: '团建大巴集合地点定在南门。',
      },
      {
        dayOffset: -1,
        hour: 14,
        minute: 0,
        sender: 'wxid_admin',
        senderName: '行政小助手',
        content: '行政通知：下周一上午停水检修。',
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 5,
        sender: 'wxid_admin',
        senderName: '行政小助手',
        content: '确认周五团建报名并填写饮食偏好，周四中午截止。',
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 30,
        sender: 'self',
        senderName: '我',
        isSelf: true,
        content: '收到，我记到待办里了。',
      },
    ],
  },
  {
    talker: '567890@chatroom',
    talkerName: '家庭群',
    isGroup: true,
    messages: [
      {
        dayOffset: -3,
        hour: 12,
        minute: 0,
        sender: 'wxid_sister',
        senderName: '姐姐',
        content: '生日蛋糕订「甜心坊」的芒果慕斯。',
      },
      {
        dayOffset: -1,
        hour: 20,
        minute: 30,
        sender: 'wxid_mom',
        senderName: '妈妈',
        content: '不用买太大的蛋糕，一家人吃饭就好。',
      },
      {
        dayOffset: 0,
        hour: 8,
        minute: 15,
        sender: 'wxid_sister',
        senderName: '姐姐',
        content: '周六记得给妈妈订生日蛋糕（少糖），提前一天确认取货时间。',
      },
    ],
  },
  {
    talker: 'wxid_zhang',
    talkerName: '张师兄',
    isGroup: false,
    messages: [
      {
        dayOffset: -4,
        hour: 18,
        minute: 0,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '论文实验数据我这边已经整理好了。',
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 0,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '下周组会改到周三下午，记得带实验记录本。',
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 10,
        sender: 'self',
        senderName: '我',
        isSelf: true,
        content: '收到，我今晚整理实验记录。',
      },
    ],
  },
  {
    talker: 'wxid_chen',
    talkerName: '陈经理',
    isGroup: false,
    messages: [
      {
        dayOffset: -6,
        hour: 11,
        minute: 0,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '客户那边确认周五上午进行验收评审。',
      },
      {
        dayOffset: -2,
        hour: 15,
        minute: 30,
        sender: 'self',
        senderName: '我',
        isSelf: true,
        content: '好的，我明早核对验收 Checklist。',
      },
      {
        dayOffset: 0,
        hour: 9,
        minute: 15,
        sender: 'wxid_chen',
        senderName: '陈经理',
        content: '验收演示账号已经发你邮箱了，注意查收。',
      },
    ],
  },
  {
    talker: '678901@chatroom',
    talkerName: '开题答辩筹备组',
    isGroup: true,
    messages: [
      {
        dayOffset: -15,
        hour: 16,
        minute: 0,
        sender: 'wxid_jwc',
        senderName: '教务老师',
        content: '开题答辩场地安排：信息楼 302。',
      },
      {
        dayOffset: -8,
        hour: 9,
        minute: 30,
        sender: 'wxid_li',
        senderName: '李同学',
        content: '答辩分组名单已经发到群里。',
      },
      {
        dayOffset: -3,
        hour: 14,
        minute: 0,
        sender: 'wxid_zhang',
        senderName: '张师兄',
        content: '开题报告终稿提交前请先给导师过一遍。',
      },
      {
        dayOffset: -1,
        hour: 10,
        minute: 0,
        sender: 'wxid_jwc',
        senderName: '教务老师',
        content: '开题答辩 PPT 请控制在 8 分钟以内。',
      },
    ],
  },
];

function buildMockTranscripts(now: Date): MockTranscript[] {
  return MOCK_TRANSCRIPT_SEEDS.map((seed, transcriptIndex) => {
    const ordered = seed.messages
      .map((message, order) => ({
        message,
        order,
        time: atLocal(now, message.dayOffset, message.hour, message.minute),
      }))
      .sort((a, b) => a.time.getTime() - b.time.getTime() || a.order - b.order);
    const baseSeq = 1000 + transcriptIndex * 100;
    const messages: MockTranscriptMessage[] = ordered.map(({ message, time }, index) => {
      const out: MockTranscriptMessage = {
        seq: baseSeq + index,
        time,
        sender: message.sender,
        senderName: message.senderName,
        isSelf: message.isSelf === true,
        content: message.content,
      };
      if (message.msgType !== undefined) out.msgType = message.msgType;
      if (message.appMsgType !== undefined) out.appMsgType = message.appMsgType;
      if (message.imageId !== undefined) out.imageId = message.imageId;
      if (message.imageAvailable !== undefined) out.imageAvailable = message.imageAvailable;
      if (message.quote) out.quote = { ...message.quote };
      if (message.attachment) out.attachment = { ...message.attachment };
      if (message.card) out.card = { ...message.card };
      return out;
    });
    return { talker: seed.talker, talkerName: seed.talkerName, isGroup: seed.isGroup, messages };
  });
}

function transcriptMessageSearchText(transcript: MockTranscript, message: MockTranscriptMessage): string {
  const parts = [transcript.talkerName, transcript.talker, message.content, message.sender, message.senderName];
  if (message.quote) parts.push(message.quote.referSender, message.quote.referContent);
  if (message.attachment) parts.push(message.attachment.fileName, message.attachment.fileExt ?? '');
  if (message.card) parts.push(message.card.title, message.card.description ?? '', message.card.appName ?? '');
  return parts.join('\n').toLowerCase();
}

function transcriptMessageToSearchResult(transcript: MockTranscript, message: MockTranscriptMessage): ChatSearchResultItem {
  const result: ChatSearchResultItem = {
    talker: transcript.talker,
    talkerName: transcript.talkerName,
    isGroup: transcript.isGroup,
    seq: message.seq,
    time: Math.floor(message.time.getTime() / 1000),
    timeIso: message.time.toISOString(),
    sender: message.sender,
    senderName: message.senderName,
    isSelf: message.isSelf,
    content: message.content,
  };
  if (message.msgType !== undefined) result.msgType = message.msgType;
  if (message.appMsgType !== undefined) result.appMsgType = message.appMsgType;
  if (message.imageId !== undefined) result.imageId = message.imageId;
  if (message.imageAvailable !== undefined) result.imageAvailable = message.imageAvailable;
  if (message.quote) result.quote = { ...message.quote };
  if (message.attachment) result.attachment = { ...message.attachment };
  if (message.card) result.card = { ...message.card };
  return result;
}

function transcriptMessageToContext(message: MockTranscriptMessage, isAnchor: boolean): TaskContextMessage {
  const out: TaskContextMessage = {
    seq: message.seq,
    time: Math.floor(message.time.getTime() / 1000),
    timeIso: message.time.toISOString(),
    sender: message.sender,
    senderName: message.senderName,
    isSelf: message.isSelf,
    content: message.content,
    isAnchor,
  };
  if (message.msgType !== undefined) out.msgType = message.msgType;
  if (message.appMsgType !== undefined) out.appMsgType = message.appMsgType;
  if (message.imageId !== undefined) out.imageId = message.imageId;
  if (message.imageAvailable !== undefined) out.imageAvailable = message.imageAvailable;
  if (message.quote) out.quote = { ...message.quote };
  if (message.attachment) out.attachment = { ...message.attachment };
  if (message.card) out.card = { ...message.card };
  return out;
}

const CHAT_DATE_ONLY_RE = /^(\d{4})-(\d{1,2})-(\d{1,2})$/;

function parseChatDateBound(value: string | undefined, edge: 'start' | 'end'): number | null {
  const text = value?.trim() ?? '';
  if (!text) return null;
  const match = CHAT_DATE_ONLY_RE.exec(text);
  if (match) {
    const year = Number(match[1]);
    const month = Number(match[2]);
    const day = Number(match[3]);
    if (month < 1 || month > 12 || day < 1 || day > 31) return null;
    const date =
      edge === 'start'
        ? new Date(year, month - 1, day, 0, 0, 0, 0)
        : new Date(year, month - 1, day, 23, 59, 59, 999);
    return Number.isNaN(date.getTime()) ? null : date.getTime();
  }
  const parsed = new Date(text);
  return Number.isNaN(parsed.getTime()) ? null : parsed.getTime();
}

function clampChatLimit(value: number | undefined, fallback: number): number {
  if (value === undefined || !Number.isFinite(value)) return fallback;
  return Math.min(200, Math.max(1, Math.round(value)));
}

function seedTasks(now: Date): Task[] {
  const base: Array<{
    id: string;
    title: string;
    detail: string;
    platform: 'wechat' | 'manual';
    chatName?: string;
    senderName?: string;
    priority: TaskPriority;
    deadlineRaw?: string;
    deadline?: Date | null;
    status?: 'todo' | 'done';
    createdAtOffset: number;
    completedOffset?: number;
  }> = [
    {
      id: 'tsk_mock_001',
      title: '【教务通知】12 月 26 日前提交开题报告终稿',
      detail: '请将 PDF 终稿上传至教务系统，并同步导师确认选题信息。',
      platform: 'wechat',
      chatName: '研究生通知群',
      senderName: '教务老师',
      priority: 'high',
      deadlineRaw: '明天 18:00',
      deadline: atDay(now, 1, 18, 0),
      createdAtOffset: -2,
    },
    {
      id: 'tsk_mock_002',
      title: '客户验收评审：准备演示环境与验收 Checklist',
      detail: '提前检查内网穿透、演示账号和降级方案，会上逐项过验收清单。',
      platform: 'wechat',
      chatName: '项目交付群',
      senderName: '陈经理',
      priority: 'high',
      deadlineRaw: '周五 10:00',
      deadline: atDay(now, 2, 10, 0),
      createdAtOffset: -1,
    },
    {
      id: 'tsk_mock_003',
      title: '组会汇报：整理本周实验进展 PPT',
      detail: '重点说明消融实验结论、指标变化与下一步排期。',
      platform: 'wechat',
      chatName: '实验室周会群',
      senderName: '张师兄',
      priority: 'normal',
      deadlineRaw: '明天 15:00',
      deadline: atDay(now, 1, 15, 0),
      createdAtOffset: -1,
    },
    {
      id: 'tsk_mock_004',
      title: '整理 12 月报销发票并提交财务',
      detail: '差旅发票、打车行程单按项目编号分类粘贴。',
      platform: 'manual',
      priority: 'high',
      deadlineRaw: '昨天 18:00',
      deadline: atDay(now, -1, 18, 0),
      createdAtOffset: -4,
    },
    {
      id: 'tsk_mock_005',
      title: '周六记得给妈妈订生日蛋糕（少糖）',
      detail: '提前一天确认取货时间，顺便订一束康乃馨。',
      platform: 'wechat',
      chatName: '家庭群',
      senderName: '姐姐',
      priority: 'normal',
      deadlineRaw: '周六 12:00',
      deadline: atDay(now, 4, 12, 0),
      createdAtOffset: -1,
    },
    {
      id: 'tsk_mock_006',
      title: '确认周五团建报名并填写饮食偏好',
      detail: '行政通知群里接龙报名，截止周四中午。',
      platform: 'wechat',
      chatName: '行政通知群',
      senderName: '行政小助手',
      priority: 'normal',
      deadlineRaw: '周四 12:00',
      deadline: atDay(now, 3, 12, 0),
      createdAtOffset: -1,
    },
    {
      id: 'tsk_mock_007',
      title: '归还图书馆借阅的《设计模式》',
      detail: '续借次数已用完，逾期会产生滞纳金。',
      platform: 'manual',
      priority: 'low',
      deadlineRaw: '3 天后 17:00',
      deadline: atDay(now, 3, 17, 0),
      createdAtOffset: -3,
    },
    {
      id: 'tsk_mock_008',
      title: '更新简历与作品集（年度复盘）',
      detail: '补充 WeChime 项目经历与架构图。',
      platform: 'manual',
      priority: 'normal',
      deadlineRaw: '2027-01-05 20:00',
      deadline: new Date(now.getFullYear() + 1, 0, 5, 20, 0, 0, 0),
      createdAtOffset: -5,
    },
    {
      id: 'tsk_mock_009',
      title: '整理 11 月项目周报并归档',
      detail: '已同步到团队知识库。',
      platform: 'manual',
      priority: 'normal',
      deadlineRaw: '昨天 18:00',
      deadline: atDay(now, -1, 18, 0),
      status: 'done',
      createdAtOffset: -6,
      completedOffset: -1,
    },
    {
      id: 'tsk_mock_010',
      title: '提交年度体检预约确认',
      detail: '在公众号里回复「确认预约」即可。',
      platform: 'wechat',
      chatName: '行政通知群',
      senderName: '行政小助手',
      priority: 'low',
      deadlineRaw: '前天 12:00',
      deadline: atDay(now, -2, 12, 0),
      status: 'done',
      createdAtOffset: -5,
      completedOffset: -2,
    },
  ];

  return base.map((item, index) => {
    const deadline = item.deadline ?? null;
    const leadDays = keywordLeadDays(`${item.title} ${item.deadlineRaw ?? ''}`);
    const leadDeadlineMs = deadline && leadDays > 0 ? deadline.getTime() - leadDays * DAY_MS : null;
    const nowMs = now.getTime();
    let urgency: TaskUrgency = 'normal';
    if (item.status !== 'done' && deadline) {
      if (deadline.getTime() < nowMs) urgency = 'expired';
      else if (leadDeadlineMs !== null && leadDeadlineMs <= nowMs) urgency = 'advance_pin';
    }
    const createdDate = atDay(now, item.createdAtOffset, 10, 30);
    const createdAt = iso(createdDate);
    const isWechat = item.platform === 'wechat';
    const sourceSeq = isWechat ? 5000 + index : null;
    const sourceTime = isWechat ? Math.floor(createdDate.getTime() / 1000) : null;
    return {
      id: item.id,
      title: item.title,
      detail: item.detail,
      status: item.status ?? 'todo',
      priority: item.priority,
      platform: item.platform,
      chatId: isWechat ? `mock_chat_${item.chatName ?? 'group'}` : null,
      chatName: item.chatName ?? null,
      rawChatName: item.chatName ?? null,
      senderName: item.senderName ?? null,
      deadline: deadline ? iso(deadline) : null,
      deadlineRaw: item.deadlineRaw ?? null,
      leadDays,
      leadDeadline: leadDeadlineMs === null ? null : iso(new Date(leadDeadlineMs)),
      urgency,
      sourceMsgSeq: sourceSeq,
      sourceTime,
      sourceAccount: isWechat ? MOCK_ACCOUNT : null,
      originSourceSeq: sourceSeq,
      originSourceTime: sourceTime,
      createdAt,
      updatedAt: createdAt,
      completedAt: item.completedOffset !== undefined ? iso(atDay(now, item.completedOffset, 16, 0)) : null,
      taskRevision: '',
    } satisfies Task;
  }).map((task) => withRevision(task));
}

function seedRuns(now: Date): SyncRun[] {
  return [
    {
      id: 'run_mock_002',
      mode: 'incremental',
      status: 'completed',
      startedAt: iso(new Date(now.getTime() - 42 * 60_000)),
      finishedAt: iso(new Date(now.getTime() - 41 * 60_000)),
      lookbackHours: null,
      sessionsScanned: 8,
      messagesScanned: 146,
      sessionsFailed: 0,
      sessionsDeferred: 0,
      skippedVoiceMessages: 0,
      tasksCreated: 2,
      tasksUpdated: 1,
      error: null,
    },
    {
      id: 'run_mock_001',
      mode: 'rescan',
      status: 'completed',
      startedAt: iso(new Date(now.getTime() - 3 * 3_600_000)),
      finishedAt: iso(new Date(now.getTime() - 3 * 3_600_000 + 58_000)),
      lookbackHours: 3,
      sessionsScanned: 6,
      messagesScanned: 92,
      sessionsFailed: 0,
      sessionsDeferred: 0,
      skippedVoiceMessages: 0,
      tasksCreated: 1,
      tasksUpdated: 0,
      error: null,
    },
  ];
}


function hashHex64(input: string): string {
  let out = '';
  for (let seed = 0; seed < 4; seed += 1) {
    let h1 = (0xdeadbeef ^ (seed * 0x9e3779b1)) >>> 0;
    let h2 = (0x41c6ce57 ^ (seed * 0x85ebca6b)) >>> 0;
    for (let i = 0; i < input.length; i += 1) {
      const ch = input.charCodeAt(i);
      h1 = Math.imul(h1 ^ ch, 2654435761);
      h2 = Math.imul(h2 ^ ch, 1597334677);
    }
    h1 = Math.imul(h1 ^ (h1 >>> 16), 2246822507) ^ Math.imul(h2 ^ (h2 >>> 13), 3266489909);
    h2 = Math.imul(h2 ^ (h2 >>> 16), 2246822507) ^ Math.imul(h1 ^ (h1 >>> 13), 3266489909);
    out += (h1 >>> 0).toString(16).padStart(8, '0');
    out += (h2 >>> 0).toString(16).padStart(8, '0');
  }
  return out.slice(0, 64);
}

function mockTaskRevision(task: Task): string {
  const payload = JSON.stringify([
    task.id,
    task.title,
    task.detail,
    task.status,
    task.priority,
    task.platform,
    task.chatId ?? null,
    task.chatName ?? null,
    task.senderName ?? null,
    task.deadline ?? null,
    task.deadlineRaw ?? null,
    task.leadDays,
    task.leadDeadline ?? null,
    task.urgency ?? null,
    task.sourceMsgSeq ?? null,
    task.sourceTime ?? null,
    task.sourceAccount ?? null,
    task.deadlineDate ?? null,
    task.originSourceSeq ?? 0,
    task.originSourceTime ?? 0,
    task.createdAt ?? null,
    task.updatedAt ?? null,
    task.completedAt ?? null,
  ]);
  return hashHex64(payload);
}

function withRevision(task: Task): Task {
  return { ...task, taskRevision: mockTaskRevision(task) };
}

function stripRevision(task: Task): Task {
  const copy = { ...task };
  delete copy.taskRevision;
  return copy;
}

function mockContextDigest(messages: readonly DismissContextMessage[]): string {
  const canonical = JSON.stringify(
    messages.map((message) => ({
      role: message.role,
      sender: message.sender,
      sender_name: message.senderName,
      is_self: message.isSelf,
      is_anchor: message.isAnchor,
      content: message.content,
      seq: message.seq,
      time: message.time,
      ...(message.timeIso ? { time_iso: message.timeIso } : {}),
      msg_type: message.msgType,
      ...(message.appMsgType !== undefined ? { app_msg_type: message.appMsgType } : {}),
    })),
  );
  return mockContextDigestFromString(canonical);
}

function mockContextDigestFromString(canonical: string): string {
  return hashHex64(canonical);
}

const EMPTY_CONTEXT_DIGEST = mockContextDigest([]);

function secondsOf(value: string | number | null | undefined, fallback: number): number {
  if (typeof value === 'number' && Number.isFinite(value) && value > 0) {
    return Math.floor(value > 1e12 ? value / 1000 : value);
  }
  if (typeof value === 'string' && value.trim()) {
    const trimmed = value.trim();
    if (/^\d{10}$/.test(trimmed)) return Number(trimmed);
    if (/^\d{13}$/.test(trimmed)) return Math.floor(Number(trimmed) / 1000);
    const parsed = Date.parse(trimmed);
    if (!Number.isNaN(parsed) && parsed > 0) return Math.floor(parsed / 1000);
  }
  return fallback;
}

function isMockGroupTalk(task: Task): boolean {
  if (task.platform !== 'wechat') return false;
  const talker = task.chatId?.trim() ?? '';
  if (!talker) return false;
  return talker.endsWith('@chatroom') || talker.startsWith('mock_chat_');
}

function buildStrictMockContext(task: Task, anchorSeq: number, anchorTime: number): DismissContextMessage[] {
  const anchorContent = [task.title.trim(), task.detail.trim()].filter(Boolean).join('：') || '群聊消息';
  const base = (offset: number, role: string, content: string, isAnchor: boolean): DismissContextMessage => {
    const at = anchorTime + offset;
    return {
      role,
      sender: role,
      senderName: role,
      isSelf: role === 'self',
      isAnchor,
      content,
      seq: anchorSeq + Math.round(offset / 60),
      time: at,
      timeIso: new Date(at * 1000).toISOString(),
      msgType: 1,
    };
  };
  return [
    base(-120, 'other_1', BEFORE_CONTEXT_LINES[0]!, false),
    base(-60, 'other_2', BEFORE_CONTEXT_LINES[2]!, false),
    base(0, 'other_1', anchorContent, true),
    base(60, 'self', AFTER_CONTEXT_LINES[0]!, false),
  ];
}

function isRecordOp(value: unknown): value is MockDismissOperationRecord {
  return typeof value === 'object' && value !== null && typeof (value as { id?: unknown }).id === 'string';
}

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

/**
 * Built-in Mock Core Adapter — mirrors the Go Core REST contract in memory.
 * Enabled automatically outside Tauri, with VITE_MOCK_CORE=1, or via the dev
 * preview toggle. Never stores or returns raw secrets.
 */
export class MockCoreClient implements CoreClient {
  readonly kind = 'mock' as const;

  private readonly now: () => Date;
  private readonly latencyMs: number;
  private readonly syncDurationMs: number;
  private readonly persist: boolean;
  private readonly listeners = new Set<MockListener>();
  private readonly channel: BroadcastChannel | null = null;
  private readonly timers = new Set<MockTimer>();
  private readonly pendingWaits = new Set<(error: Error) => void>();
  private readonly startedAt: Date;

  private tasks: Task[];
  private config: CoreConfig;
  private runs: SyncRun[];
  private runSeq: number;
  private lastSync: string | null;
  private keyCount: number;
  private decryptedDbs: number;
  private imageKeySet: boolean;
  private imageKeyMasked: string | null;
  private attachDirPresent: boolean;
  private syncing = false;
  private disposed = false;
  private feedbackItems: DismissFeedbackItem[] = [];
  private operations: MockDismissOperationRecord[] = [];
  private restoreRequests: Record<string, string> = {};
  private feedbackSeq = 0;
  private opSeq = 0;
  /** Lightweight in-memory mirror of last synced reminder states. */
  private readonly reminderMirror = new Map<string, 'active' | 'done'>();

  constructor(options: MockOptions = {}) {
    this.startedAt = options.now ?? new Date();
    this.now = () => (options.now ? new Date(options.now.getTime()) : new Date());
    this.latencyMs = options.latencyMs ?? 110;
    this.syncDurationMs = options.syncDurationMs ?? 1100;
    this.persist = options.persist ?? false;

    const restored = this.persist ? this.restore() : null;
    if (restored) {
      this.tasks = restored.tasks;
      this.config = restored.config;
      this.runs = restored.runs;
      this.runSeq = restored.runSeq;
      this.lastSync = restored.lastSync;
      this.feedbackItems = restored.feedback ?? [];
      this.operations = restored.operations ?? [];
      this.restoreRequests = restored.restoreRequests ?? {};
      this.feedbackSeq = restored.feedbackSeq ?? 0;
      this.opSeq = restored.opSeq ?? 0;
      this.keyCount = 6;
      this.decryptedDbs = 4;
      this.imageKeySet = false;
      this.imageKeyMasked = null;
      this.attachDirPresent = true;
    } else {
      this.tasks = seedTasks(this.startedAt);
      this.config = defaultConfig();
      this.runs = seedRuns(this.startedAt);
      this.runSeq = 2;
      this.lastSync = this.runs[0]?.finishedAt ?? null;
      this.feedbackItems = [];
      this.operations = [];
      this.restoreRequests = {};
      this.feedbackSeq = 0;
      this.opSeq = 0;
      this.keyCount = 6;
      this.decryptedDbs = 4;
      this.imageKeySet = false;
      this.imageKeyMasked = null;
      this.attachDirPresent = true;
      this.save();
    }

    if ((options.broadcast ?? true) && typeof BroadcastChannel !== 'undefined') {
      try {
        this.channel = new BroadcastChannel(BROADCAST_CHANNEL);
        this.channel.onmessage = (message: MessageEvent) => {
          const data = message.data as CoreEvent | undefined;
          if (!data || typeof data.type !== 'string') return;
          // Another window mutated the shared mock state — reload before notifying
          // local subscribers so their refresh reads the latest snapshot.
          if (this.persist) this.reloadFromStorage();
          this.notifyLocal(data, false);
        };
      } catch {
        this.channel = null;
      }
    }
  }

  /** Subscribe to mock SSE-style events (task.changed, sync.progress, ...). */
  subscribe(listener: MockListener): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /** Stop mock timers and broadcast channel (tests / preview toggle). */
  dispose(): void {
    this.disposed = true;
    for (const timer of this.timers) clearTimeout(timer);
    this.timers.clear();
    // Reject any in-flight `simulate()`/`wait()` promises immediately so
    // callers settle promptly and never run post-wait mutations or return
    // fake success payloads from a disposed client.
    const waiters = Array.from(this.pendingWaits);
    this.pendingWaits.clear();
    for (const abort of waiters) abort(new Error('Mock client disposed'));
    this.listeners.clear();
    try {
      this.channel?.close();
    } catch {
      // ignore
    }
  }

  /** Clear persisted mock state (next construction reseeds). */
  reset(): void {
    this.tasks = seedTasks(this.startedAt);
    this.config = defaultConfig();
    this.runs = seedRuns(this.startedAt);
    this.runSeq = 2;
    this.lastSync = this.runs[0]?.finishedAt ?? null;
    this.keyCount = 6;
    this.decryptedDbs = 4;
    this.imageKeySet = false;
    this.imageKeyMasked = null;
    this.attachDirPresent = true;
    this.reminderMirror.clear();
    this.feedbackItems = [];
    this.operations = [];
    this.restoreRequests = {};
    this.feedbackSeq = 0;
    this.opSeq = 0;
    this.save();
    try {
      if (typeof localStorage !== 'undefined') localStorage.removeItem(STORAGE_KEY);
    } catch {
      // ignore
    }
  }

  private currentAccount(): string {
    return (this.config.wechatAccount ?? '').trim();
  }

  private requireFeedbackAccount(): string {
    const account = this.currentAccount();
    if (!account) throw new CoreApiError('当前微信账号不可用', 400, 'ACCOUNT_UNAVAILABLE');
    return account;
  }

  private nextFeedbackId(): string {
    this.feedbackSeq += 1;
    return `fb_mock_${String(this.feedbackSeq).padStart(4, '0')}`;
  }

  private nextOperationId(): string {
    this.opSeq += 1;
    return `op_mock_${String(this.opSeq).padStart(4, '0')}`;
  }

  private getTaskOrThrow(id: string): Task {
    const task = this.tasks.find((item) => item.id === id);
    if (!task) throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    return task;
  }

  private previewForTask(task: Task, account: string): TaskDismissContextPreview {
    if (task.sourceAccount && task.sourceAccount.trim() !== account) {
      throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    }
    const revision = mockTaskRevision(task);
    if (!isMockGroupTalk(task)) {
      return { taskRevision: revision, contextStatus: 'unsupported', contextDigest: EMPTY_CONTEXT_DIGEST, messages: [] };
    }
    const originSeq = task.originSourceSeq ?? 0;
    const originTime = task.originSourceTime ?? 0;
    const legacy = originSeq === 0 && originTime === 0;
    if (legacy) {
      const oldSeq = typeof task.sourceMsgSeq === 'number' && Number.isFinite(task.sourceMsgSeq) ? task.sourceMsgSeq : 0;
      const oldTime = secondsOf(task.sourceTime, 0);
      if (oldSeq > 0 && oldTime > 0) {
        const messages = buildStrictMockContext(task, oldSeq, oldTime);
        return {
          taskRevision: revision,
          contextStatus: 'legacy_unverified',
          contextDigest: mockContextDigest(messages),
          messages,
        };
      }
      return {
        taskRevision: revision,
        contextStatus: 'legacy_unverified',
        contextDigest: EMPTY_CONTEXT_DIGEST,
        messages: [],
      };
    }
    const messages = buildStrictMockContext(task, originSeq, originTime);
    return {
      taskRevision: revision,
      contextStatus: 'captured',
      contextDigest: mockContextDigest(messages),
      messages,
    };
  }

  private feedbackView(item: DismissFeedbackItem): DismissFeedbackItem {
    const copy = clone(item);
    copy.contextDigest = copy.contextDigest || mockContextDigest(copy.messages);
    copy.messages = copy.messages.map((message) => ({ ...message }));
    return copy;
  }

  private activeFeedback(account: string): DismissFeedbackItem[] {
    const nowSec = Math.floor(this.now().getTime() / 1000);
    return this.feedbackItems.filter((item) => item.sourceAccount === account && item.expiresAt > nowSec);
  }

  private restore(): PersistedMockState | null {
    try {
      if (typeof localStorage === 'undefined') return null;
      const raw = localStorage.getItem(STORAGE_KEY);
      if (!raw) return null;
      const parsed = JSON.parse(raw) as Partial<PersistedMockState>;
      if (parsed.version !== 2 || !Array.isArray(parsed.tasks) || !parsed.config) return null;
      const feedback = Array.isArray(parsed.feedback)
        ? parsed.feedback.map((item) => normalizeDismissFeedbackItem(item)).filter((item) => item.id !== '')
        : [];
      const operations = Array.isArray(parsed.operations)
        ? parsed.operations
            .filter((op): op is MockDismissOperationRecord => isRecordOp(op))
            .map((op) => ({
              ...op,
              taskSnapshot: op.taskSnapshot ? normalizeTask(op.taskSnapshot) : null,
              result: op.result ?? null,
            }))
        : [];
      const restoreRequests: Record<string, string> = {};
      if (parsed.restoreRequests && typeof parsed.restoreRequests === 'object') {
        for (const [key, value] of Object.entries(parsed.restoreRequests)) {
          if (typeof value === 'string' && value.trim()) restoreRequests[key] = value;
        }
      }
      return {
        version: 2,
        tasks: parsed.tasks.map((task) => withRevision(normalizeTask(task))),
        config: normalizeConfig(parsed.config),
        runs: Array.isArray(parsed.runs) ? parsed.runs : [],
        runSeq: typeof parsed.runSeq === 'number' ? parsed.runSeq : 2,
        lastSync: typeof parsed.lastSync === 'string' ? parsed.lastSync : null,
        feedback,
        operations,
        restoreRequests,
        feedbackSeq: typeof parsed.feedbackSeq === 'number' ? parsed.feedbackSeq : feedback.length,
        opSeq: typeof parsed.opSeq === 'number' ? parsed.opSeq : operations.length,
      };
    } catch {
      return null;
    }
  }

  private reloadFromStorage(): void {
    const restored = this.restore();
    if (!restored) return;
    this.tasks = restored.tasks;
    this.config = restored.config;
    this.runs = restored.runs;
    this.runSeq = Math.max(this.runSeq, restored.runSeq);
    this.lastSync = restored.lastSync;
    this.feedbackItems = restored.feedback ?? this.feedbackItems;
    this.operations = restored.operations ?? this.operations;
    this.restoreRequests = restored.restoreRequests ?? this.restoreRequests;
    this.feedbackSeq = Math.max(this.feedbackSeq, restored.feedbackSeq ?? 0);
    this.opSeq = Math.max(this.opSeq, restored.opSeq ?? 0);
  }

  private save(): void {
    if (!this.persist) return;
    try {
      if (typeof localStorage === 'undefined') return;
      const state: PersistedMockState = {
        version: 2,
        tasks: this.tasks.map(stripRevision),
        config: this.config,
        runs: this.runs.slice(0, 30),
        runSeq: this.runSeq,
        lastSync: this.lastSync,
        feedback: this.feedbackItems,
        operations: this.operations,
        restoreRequests: this.restoreRequests,
        feedbackSeq: this.feedbackSeq,
        opSeq: this.opSeq,
      };
      localStorage.setItem(STORAGE_KEY, JSON.stringify(state));
    } catch {
      // storage may be unavailable / full — mock still works in memory
    }
  }

  private notifyLocal(event: CoreEvent, broadcast: boolean): void {
    for (const listener of this.listeners) {
      try {
        listener(event);
      } catch {
        // listener failure must not break the mock bus
      }
    }
    if (broadcast) {
      try {
        this.channel?.postMessage(event);
      } catch {
        // ignore cross-window relay failures
      }
    }
  }

  private emit(type: CoreEventType, payload: unknown): void {
    if (this.disposed) return;
    this.notifyLocal({ type, payload }, true);
  }

  private assertNotDisposed(): void {
    if (this.disposed) throw new Error('Mock client disposed');
  }

  private async wait(ms: number): Promise<void> {
    this.assertNotDisposed();
    if (ms > 0) {
      await new Promise<void>((resolve, reject) => {
        let settled = false;
        let abort: (error: Error) => void = () => undefined;
        const finish = (): void => {
          if (settled) return;
          settled = true;
          this.pendingWaits.delete(abort);
          resolve();
        };
        abort = (error: Error): void => {
          if (settled) return;
          settled = true;
          this.pendingWaits.delete(abort);
          reject(error);
        };
        const timer = setTimeout(() => {
          this.timers.delete(timer);
          finish();
        }, ms);
        this.timers.add(timer);
        this.pendingWaits.add(abort);
      });
    } else {
      // Yield at least one microtask even at zero latency so a synchronous
      // dispose() immediately after a call aborts before side effects run.
      await Promise.resolve();
    }
    this.assertNotDisposed();
  }

  private async simulate(): Promise<void> {
    await this.wait(this.latencyMs);
    this.assertNotDisposed();
  }

  /**
   * Call synchronously immediately after the simulated delay (before any
   * read/mutation) so a newer snapshot written by another window is never
   * missed and this instance cannot overwrite it with stale in-memory state.
   */
  private syncFromStorage(): void {
    if (this.persist) this.reloadFromStorage();
  }

  async coreStatus(): Promise<CoreHostStatus> {
    await this.simulate();
    this.syncFromStorage();
    return {
      socketPath: '/mock/core.sock',
      socketReachable: true,
      sidecarState: 'mock',
      appVersion: '1.9.0',
      coreVersion: null,
      home: null,
      mcpBinaryPath: MOCK_MCP_BINARY_PATH,
      mcpBinaryAvailable: true,
      mcpSocketArg: null,
    };
  }

  async health(): Promise<HealthResponse> {
    await this.simulate();
    this.syncFromStorage();
    return {
      ok: true,
      version: '1.9.0-mock',
      wechatReady: true,
      accountWxid: this.currentAccount(),
      decryptedDbs: this.decryptedDbs,
      keysCount: this.keyCount,
      lastSync: this.lastSync,
      syncRunning: this.syncing,
      capabilities: { dismiss_feedback: 1, dismiss_undo: 1 },
    };
  }

  async listTasks(params: { sort?: SortMode; status?: string; priority?: string; platform?: string; q?: string } = {}): Promise<TaskListResponse> {
    await this.simulate();
    this.syncFromStorage();
    let result = [...this.tasks];
    if (params.status) result = result.filter((task) => task.status === params.status);
    if (params.priority) result = result.filter((task) => task.priority === params.priority);
    if (params.platform) result = result.filter((task) => task.platform === params.platform);
    if (params.q) {
      result = filterTasks(result, { ...DEFAULT_TASK_FILTER, q: params.q }, this.now());
    }
    result = sortTasks(result, params.sort ?? 'smart', this.now());
    const doneTotal = this.tasks.filter((task) => task.status === 'done').length;
    return { tasks: result.map((task) => clone(withRevision(task))), stats: computeStats(this.tasks), doneTotal };
  }

  async createTask(input: CreateTaskInput): Promise<Task> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const title = input.title.trim();
    if (!title) throw new CoreApiError('待办标题不能为空', 400, 'BAD_REQUEST');
    const now = this.now();
    const priority: TaskPriority = input.priority === 'high' || input.priority === 'low' ? input.priority : 'normal';
    const fields = deadlineFields(input.deadline_raw ?? '', title, now);
    const createdAt = iso(now);
    const task: Task = {
      id: `tsk_mock_${String(Date.now()).slice(-6)}_${Math.random().toString(36).slice(2, 6)}`,
      title,
      detail: (input.detail ?? '').trim(),
      status: 'todo',
      priority,
      platform: 'manual',
      chatId: null,
      chatName: null,
      senderName: null,
      deadline: fields.deadline,
      deadlineRaw: fields.deadlineRaw,
      leadDays: fields.leadDays,
      leadDeadline: fields.leadDeadline,
      urgency: fields.urgency,
      originSourceSeq: 0,
      originSourceTime: 0,
      createdAt,
      updatedAt: createdAt,
      completedAt: null,
    };
    this.tasks = [stripRevision(task), ...this.tasks];
    this.save();
    const created = withRevision(task);
    this.emit('task.changed', { action: 'created', task: clone(created) });
    return clone(created);
  }

  async updateTask(id: string, patch: UpdateTaskInput): Promise<Task> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const index = this.tasks.findIndex((task) => task.id === id);
    if (index < 0) throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    const current = this.tasks[index]!;
    const now = this.now();
    const next: Task = { ...current };
    if (patch.title !== undefined) {
      const title = patch.title.trim();
      if (!title) throw new CoreApiError('待办标题不能为空', 400, 'BAD_REQUEST');
      next.title = title;
    }
    if (patch.detail !== undefined) next.detail = patch.detail.trim();
    if (patch.priority !== undefined) next.priority = patch.priority;
    if (patch.status !== undefined) {
      next.status = patch.status;
      if (patch.status === 'done') {
        next.completedAt = current.status === 'done' && current.completedAt ? current.completedAt : iso(now);
      } else {
        next.completedAt = null;
      }
    }
    if (patch.deadline_raw !== undefined) {
      const fields = deadlineFields(patch.deadline_raw, next.title, now);
      next.deadline = fields.deadline;
      next.deadlineRaw = fields.deadlineRaw;
      next.leadDays = fields.leadDays;
      next.leadDeadline = fields.leadDeadline;
      next.urgency = fields.urgency;
    }
    next.updatedAt = iso(now);
    const stored = stripRevision(next);
    this.tasks = this.tasks.map((task, i) => (i === index ? stored : task));
    this.save();
    const updated = withRevision(stored);
    this.emit('task.changed', { action: 'updated', task: clone(updated) });
    return clone(updated);
  }

  async deleteTask(id: string): Promise<void> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const exists = this.tasks.some((task) => task.id === id);
    if (!exists) throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    this.tasks = this.tasks.filter((task) => task.id !== id);
    this.save();
    this.emit('task.changed', { action: 'deleted', id });
  }

  async clearDone(): Promise<{ cleared: number }> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const before = this.tasks.length;
    this.tasks = this.tasks.filter((task) => task.status !== 'done');
    const cleared = before - this.tasks.length;
    if (cleared > 0) {
      this.save();
      this.emit('task.changed', { action: 'cleared', cleared });
    }
    return { cleared };
  }

  async bulkTasks(ids: string[], action: BulkTaskAction): Promise<BulkTaskResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    if (action !== 'done' && action !== 'todo' && action !== 'delete') {
      throw new CoreApiError('不支持的批量操作', 400, 'BAD_REQUEST');
    }
    const unique: string[] = [];
    const seen = new Set<string>();
    for (const raw of ids) {
      const id = typeof raw === 'string' ? raw.trim() : '';
      if (!id || seen.has(id)) continue;
      seen.add(id);
      unique.push(id);
    }
    if (unique.length === 0) return { ok: true, affected: 0, action, affectedIds: [] };
    const target = new Set(unique);
    const now = this.now();
    const affectedIds: string[] = [];
    if (action === 'delete') {
      for (const task of this.tasks) {
        if (target.has(task.id)) affectedIds.push(task.id);
      }
      this.tasks = this.tasks.filter((task) => !target.has(task.id));
    } else {
      this.tasks = this.tasks.map((task) => {
        if (!target.has(task.id)) return task;
        affectedIds.push(task.id);
        const completedAt =
          action === 'done' ? (task.status === 'done' && task.completedAt ? task.completedAt : iso(now)) : null;
        return {
          ...task,
          status: action,
          completedAt,
          updatedAt: iso(now),
        };
      });
    }
    const affected = affectedIds.length;
    if (affected > 0) {
      this.save();
      this.emit('task.changed', { action: 'bulk', bulk: action, ids: unique, affected });
    }
    return { ok: true, affected, action, affectedIds };
  }

  async dismissTask(id: string, input: DismissTaskInput = {}): Promise<DismissTaskResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const task = this.tasks.find((item) => item.id === id);
    if (!task) throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    this.tasks = this.tasks.filter((item) => item.id !== id);

    let mutedChat: string | null = null;
    let addedKeyword: string | null = null;
    let configChanged = false;
    const nextConfig: CoreConfig = { ...this.config };
    const dismissChatName = task.chatName?.trim() || '';
    const dismissChatId = task.chatId?.trim() || '';
    if (input.mute_chat && (dismissChatName || dismissChatId)) {
      mutedChat = dismissChatName || dismissChatId;
      const talker = talkerForChatName(dismissChatName) ?? (dismissChatName ? null : dismissChatId);
      const ignoreKey = talker ?? (dismissChatName || dismissChatId);
      if (!nextConfig.ignoreSessions.includes(ignoreKey)) {
        nextConfig.ignoreSessions = cleanSessionList([...nextConfig.ignoreSessions, ignoreKey]);
        configChanged = true;
      }
      const watchKeys = new Set([ignoreKey, dismissChatName, dismissChatId].filter(Boolean));
      const nextWatch = nextConfig.watchSessions.filter((entry) => !watchKeys.has(entry));
      if (nextWatch.length !== nextConfig.watchSessions.length) {
        nextConfig.watchSessions = nextWatch;
        configChanged = true;
      }
    }
    const keyword = input.noise_keyword?.trim() ?? '';
    if (keyword) {
      addedKeyword = keyword;
      if (!nextConfig.noiseKeywords.includes(keyword)) {
        nextConfig.noiseKeywords = cleanSessionList([...nextConfig.noiseKeywords, keyword]);
        configChanged = true;
      }
    }
    if (configChanged) this.config = nextConfig;
    this.save();
    this.emit('task.changed', { action: 'dismissed', id });
    if (configChanged) this.emit('config.changed', clone(this.config));
    return { ok: true, dismissed: true, id, mutedChat, addedKeyword };
  }


  async dismissTaskWithFeedback(id: string, input: DismissWithFeedbackInput): Promise<DismissWithFeedbackResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const requestId = (input.request_id ?? '').trim();
    const expectedRevision = (input.expected_task_revision ?? '').trim();
    const rawReason = (input.reason ?? '').trim();
    const contextMode = (input.context_mode ?? '').trim().toLowerCase();
    const expectedDigest = (input.expected_context_digest ?? '').trim();
    const keyword = (input.noise_keyword ?? '').trim();
    if (!requestId) throw new CoreApiError('请求参数不合法', 400, 'BAD_REQUEST');
    if (!expectedRevision) throw new CoreApiError('expected_task_revision 不能为空', 400, 'BAD_REQUEST');
    const reasonPoints = Array.from(rawReason);
    if (reasonPoints.length < 1 || reasonPoints.length > 160) {
      throw new CoreApiError('原因长度需为 1..160 个字符', 400, 'BAD_REQUEST');
    }
    const reason = scrubDigestText(rawReason);
    if (Array.from(reason).length > 160) throw new CoreApiError('原因长度需为 1..160 个字符', 400, 'BAD_REQUEST');
    if (contextMode !== 'fresh' && contextMode !== 'preview_matched' && contextMode !== 'reason_only') {
      throw new CoreApiError('context_mode 不合法', 400, 'INVALID_CONTEXT_MODE');
    }
    if (input.include_legacy_context === true && contextMode !== 'preview_matched') {
      throw new CoreApiError('include_legacy_context 仅支持 preview_matched', 400, 'INVALID_CONTEXT_MODE');
    }
    if (contextMode === 'preview_matched' && !expectedDigest) {
      throw new CoreApiError('preview_matched 需要 expected_context_digest', 400, 'INVALID_CONTEXT_MODE');
    }
    if (Array.from(keyword).length > 64) {
      throw new CoreApiError('降噪关键词最多 64 个字符', 400, 'BAD_REQUEST');
    }
    const account = this.requireFeedbackAccount();
    const fingerprint = JSON.stringify([
      account,
      id,
      expectedRevision,
      reason,
      contextMode,
      input.include_legacy_context === true,
      expectedDigest,
      input.mute_chat === true,
      keyword,
    ]);
    const existing = this.operations.find((op) => op.requestId === requestId);
    const nowSec = Math.floor(this.now().getTime() / 1000);
    if (existing) {
      if (existing.sourceAccount !== account || existing.requestFingerprint !== fingerprint) {
        throw new CoreApiError('请求冲突，请刷新后重试', 409, 'IDEMPOTENCY_CONFLICT');
      }
      if (existing.state === 'undone') {
        return {
          operationState: 'undone',
          ok: true,
          alreadyUndone: true,
          dismissed: false,
          restored: false,
          feedbackRemoved: false,
          operationId: existing.id,
          taskId: existing.taskId,
          feedbackId: existing.feedbackId,
          serverNow: nowSec,
        };
      }
      if (existing.result) {
        return { ...clone(existing.result), serverNow: nowSec };
      }
    }
    const task = this.getTaskOrThrow(id);
    if ((task.sourceAccount ?? '').trim() !== account) {
      throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    }
    if (!isMockGroupTalk(task)) {
      throw new CoreApiError('仅支持微信群聊待办', 400, 'UNSUPPORTED_TASK');
    }
    if (mockTaskRevision(task) !== expectedRevision) {
      throw new CoreApiError('待办已变化，请刷新后重试', 409, 'TASK_CHANGED');
    }
    const originSeq = task.originSourceSeq ?? 0;
    const originTime = task.originSourceTime ?? 0;
    const legacyTask = originSeq === 0 && originTime === 0;
    let contextStatus = 'unavailable';
    let contextMessages: DismissContextMessage[] = [];
    let sourceSeq = originSeq;
    let sourceTime = originTime;
    if (legacyTask) sourceSeq = 0;
    if (legacyTask) sourceTime = 0;
    if (contextMode === 'reason_only') {
      if (legacyTask) contextStatus = 'legacy_unverified';
    } else if (contextMode === 'fresh') {
      if (legacyTask) {
        contextStatus = 'legacy_unverified';
      } else {
        const preview = this.previewForTask(task, account);
        contextStatus = preview.contextStatus;
        contextMessages = preview.messages;
      }
    } else {
      const preview = this.previewForTask(task, account);
      if (preview.contextDigest !== expectedDigest) {
        throw new CoreApiError('关联聊天已变化，请重新确认', 409, 'CONTEXT_CHANGED', {
          preview: {
            task_revision: preview.taskRevision,
            context_status: preview.contextStatus,
            context_digest: preview.contextDigest,
            messages: preview.messages,
          },
          task_revision: preview.taskRevision,
          context_status: preview.contextStatus,
          context_digest: preview.contextDigest,
          messages: preview.messages,
        });
      }
      if (legacyTask) {
        contextStatus = 'legacy_unverified';
        if (input.include_legacy_context === true) {
          contextMessages = preview.messages;
          sourceSeq = typeof task.sourceMsgSeq === 'number' ? task.sourceMsgSeq : 0;
          sourceTime = secondsOf(task.sourceTime, 0);
        } else {
          contextMessages = [];
          sourceSeq = 0;
          sourceTime = 0;
        }
      } else {
        contextStatus = preview.contextStatus;
        contextMessages = preview.messages;
      }
    }
    const contextDigest = mockContextDigest(contextMessages);
    const nowMs = this.now().getTime();
    const nowSeconds = Math.floor(nowMs / 1000);
    const nextConfig: CoreConfig = { ...this.config };
    let mutedChat: string | null = null;
    let addedKeyword: string | null = null;
    let configChanged = false;
    if (input.mute_chat === true) {
      const chatName = task.chatName?.trim() || task.chatId?.trim() || '';
      if (chatName && !nextConfig.ignoreSessions.some((entry) => entry.trim().toLowerCase() === chatName.toLowerCase())) {
        nextConfig.ignoreSessions = [...nextConfig.ignoreSessions, chatName];
        mutedChat = chatName;
        configChanged = true;
      }
    }
    if (keyword) {
      if (!nextConfig.noiseKeywords.some((entry) => entry.trim().toLowerCase() === keyword.toLowerCase())) {
        nextConfig.noiseKeywords = [...nextConfig.noiseKeywords, keyword];
        addedKeyword = keyword;
        configChanged = true;
      }
    }
    const feedbackId = this.nextFeedbackId();
    const operationId = this.nextOperationId();
    const title = scrubDigestText(task.title).slice(0, 120) || '（未命名待办）';
    const item: DismissFeedbackItem = {
      id: feedbackId,
      operationId,
      sourceTaskId: task.id,
      sourceAccount: account,
      sourceTalker: task.chatId?.trim() ?? '',
      sourceTalkerName: task.chatName?.trim() ?? '',
      sourceSeq,
      sourceTime,
      taskTitle: title,
      reason,
      scope: 'same_chat',
      contextStatus,
      contextVersion: 1,
      createdAt: nowSeconds,
      updatedAt: nowSeconds,
      expiresAt: nowSeconds + FEEDBACK_EXPIRY_SECONDS,
      revision: 1,
      messages: clone(contextMessages),
      contextDigest,
    };
    const undoExpiresAt = nowSeconds + UNDO_WINDOW_SECONDS;
    const result: Extract<DismissWithFeedbackResult, { operationState: 'committed' }> = {
      operationState: 'committed',
      ok: true,
      dismissed: true,
      operationId,
      taskId: task.id,
      feedbackId,
      feedback: { id: feedbackId, revision: 1 },
      contextStatus,
      contextCount: contextMessages.length,
      mutedChat,
      addedKeyword,
      configChanged,
      undo: {
        operationId,
        expiresAt: undoExpiresAt,
        feedbackId,
        feedbackRevision: 1,
      },
      serverNow: nowSeconds,
    };
    const snapshot = stripRevision(task);
    this.tasks = this.tasks.filter((itemTask) => itemTask.id !== task.id);
    this.feedbackItems = [item, ...this.feedbackItems];
    this.operations = [
      {
        id: operationId,
        requestId,
        taskId: task.id,
        sourceAccount: account,
        requestFingerprint: fingerprint,
        taskSnapshot: snapshot,
        feedbackId,
        feedbackRevision: 1,
        state: 'committed',
        createdAt: nowSeconds,
        undoExpiresAt,
        result: clone(result),
      },
      ...this.operations,
    ];
    if (configChanged) this.config = nextConfig;
    this.save();
    this.emit('task.changed', { action: 'deleted', id: task.id, dismissed: true });
    if (configChanged) this.emit('config.changed', clone(this.config));
    this.emit('feedback.changed', { action: 'created', id: feedbackId, revision: 1 });
    return clone(result);
  }

  async undoDismissOperation(
    operationId: string,
    input: UndoDismissOperationInput = {},
  ): Promise<UndoDismissOperationResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const op = this.operations.find((item) => item.id === operationId);
    if (!op || op.sourceAccount !== account) {
      throw new CoreApiError('未找到撤销记录', 404, 'NOT_FOUND');
    }
    const nowSec = Math.floor(this.now().getTime() / 1000);
    if (op.state === 'undone') {
      return {
        ok: true,
        operationState: 'undone',
        alreadyUndone: true,
        restored: false,
        feedbackRemoved: false,
        operationId: op.id,
        taskId: op.taskId,
        feedbackId: op.feedbackId,
        serverNow: nowSec,
      };
    }
    if (nowSec >= op.undoExpiresAt) {
      throw new CoreApiError('撤销窗口已过期', 410, 'UNDO_EXPIRED');
    }
    if (this.tasks.some((task) => task.id === op.taskId)) {
      throw new CoreApiError('原待办 ID 已被占用', 409, 'TASK_CONFLICT');
    }
    if (!op.taskSnapshot) {
      throw new CoreApiError('撤销快照不可用', 500, 'INTERNAL_ERROR');
    }
    let feedbackRemoved = false;
    const fbIndex = this.feedbackItems.findIndex((item) => item.id === op.feedbackId);
    if (fbIndex >= 0) {
      const fb = this.feedbackItems[fbIndex]!;
      if (fb.revision !== op.feedbackRevision && input.keep_feedback !== true) {
        throw new CoreApiError('记录已修改', 409, 'FEEDBACK_CHANGED');
      }
      if (fb.revision === op.feedbackRevision) {
        this.feedbackItems = this.feedbackItems.filter((item) => item.id !== op.feedbackId);
        feedbackRemoved = true;
      }
    }
    const restoredTask: Task = { ...clone(op.taskSnapshot), id: op.taskId };
    this.tasks = [stripRevision(restoredTask), ...this.tasks];
    op.state = 'undone';
    op.taskSnapshot = null;
    op.result = null;
    this.save();
    const restored = withRevision({ ...restoredTask, id: op.taskId });
    this.emit('task.changed', { action: 'created', restored: true, task: clone(restored) });
    if (feedbackRemoved) {
      this.emit('feedback.changed', { action: 'deleted', id: op.feedbackId, revision: op.feedbackRevision });
    }
    return {
      ok: true,
      operationState: 'undone',
      alreadyUndone: false,
      restored: true,
      feedbackRemoved,
      operationId: op.id,
      taskId: op.taskId,
      feedbackId: op.feedbackId,
      task: clone(restored),
      taskRevision: restored.taskRevision ?? mockTaskRevision(restored),
      serverNow: nowSec,
    };
  }

  async getTaskDismissContext(id: string): Promise<TaskDismissContextPreview> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const task = this.getTaskOrThrow(id);
    if ((task.sourceAccount ?? '').trim() !== account) {
      throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    }
    return clone(this.previewForTask(task, account));
  }

  async listDismissFeedback(
    params: { limit?: number; offset?: number; talker?: string; q?: string } = {},
  ): Promise<DismissFeedbackListResponse> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const limit = Math.min(50, Math.max(1, Math.round(params.limit ?? 20)));
    const offset = Math.max(0, Math.round(params.offset ?? 0));
    const talker = (params.talker ?? '').trim();
    const q = (params.q ?? '').trim().toLowerCase();
    const active = this.activeFeedback(account).sort(
      (a, b) => b.updatedAt - a.updatedAt || a.id.localeCompare(b.id),
    );
    const talkMap = new Map<string, { talker: string; talkerName: string; count: number; seen: boolean }>();
    for (const item of active) {
      const key = item.sourceTalker.trim();
      if (!key) continue;
      let entry = talkMap.get(key);
      if (!entry) {
        entry = { talker: key, talkerName: item.sourceTalkerName.trim(), count: 0, seen: false };
        talkMap.set(key, entry);
      }
      if (!entry.seen && item.sourceTalkerName.trim()) {
        entry.talkerName = item.sourceTalkerName.trim();
        entry.seen = true;
      }
      entry.count += 1;
    }
    const talks: DismissFeedbackTalk[] = [...talkMap.values()]
      .map(({ talker: key, talkerName, count }) => ({ talker: key, talkerName, count }))
      .sort((a, b) => b.count - a.count || a.talker.localeCompare(b.talker));
    const filtered = active.filter((item) => {
      if (talker && item.sourceTalker !== talker) return false;
      if (q) {
        const haystack = `${item.taskTitle}\n${item.reason}\n${item.sourceTalkerName}`.toLowerCase();
        if (!haystack.includes(q)) return false;
      }
      return true;
    });
    return {
      items: filtered.slice(offset, offset + limit).map((item) => this.feedbackView(item)),
      total: filtered.length,
      talks,
      limit,
      offset,
    };
  }

  async getDismissFeedback(id: string): Promise<DismissFeedbackItem> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const item = this.activeFeedback(account).find((entry) => entry.id === id);
    if (!item) throw new CoreApiError('未找到该记录', 404, 'NOT_FOUND');
    return this.feedbackView(item);
  }

  async updateDismissFeedback(
    id: string,
    input: { reason: string; revision: number },
  ): Promise<DismissFeedbackItem> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const revision = Math.trunc(Number(input.revision));
    if (!Number.isFinite(revision) || revision < 1) {
      throw new CoreApiError('revision 不合法', 400, 'BAD_REQUEST');
    }
    const rawReason = (input.reason ?? '').trim();
    const points = Array.from(rawReason);
    if (points.length < 1 || points.length > 160) {
      throw new CoreApiError('原因长度需为 1..160 个字符', 400, 'BAD_REQUEST');
    }
    const reason = scrubDigestText(rawReason);
    if (Array.from(reason).length > 160) throw new CoreApiError('原因长度需为 1..160 个字符', 400, 'BAD_REQUEST');
    const index = this.feedbackItems.findIndex(
      (item) => item.id === id && item.sourceAccount === account && item.expiresAt > Math.floor(this.now().getTime() / 1000),
    );
    if (index < 0) throw new CoreApiError('未找到该记录', 404, 'NOT_FOUND');
    const current = this.feedbackItems[index]!;
    if (current.revision !== revision) throw new CoreApiError('记录已被修改', 409, 'FEEDBACK_CHANGED');
    const nowSec = Math.floor(this.now().getTime() / 1000);
    const updated: DismissFeedbackItem = {
      ...current,
      reason,
      updatedAt: nowSec,
      expiresAt: nowSec + FEEDBACK_EXPIRY_SECONDS,
      revision: current.revision + 1,
    };
    this.feedbackItems = this.feedbackItems.map((item, i) => (i === index ? updated : item));
    this.save();
    this.emit('feedback.changed', { action: 'updated', id: updated.id, revision: updated.revision });
    return this.feedbackView(updated);
  }

  async deleteDismissFeedback(id: string, revision: number): Promise<DeleteDismissFeedbackResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const rev = Math.trunc(Number(revision));
    if (!Number.isFinite(rev) || rev < 1) {
      throw new CoreApiError('revision 不合法', 400, 'BAD_REQUEST');
    }
    const item = this.activeFeedback(account).find((entry) => entry.id === id);
    if (!item) throw new CoreApiError('未找到该记录', 404, 'NOT_FOUND');
    if (item.revision !== rev) throw new CoreApiError('记录已被修改', 409, 'FEEDBACK_CHANGED');
    this.feedbackItems = this.feedbackItems.filter(
      (entry) => !(entry.id === id && entry.sourceAccount === account),
    );
    this.save();
    this.emit('feedback.changed', { action: 'deleted', id, revision: item.revision });
    return { ok: true, deleted: true, id };
  }

  private recapturePreviewFor(item: DismissFeedbackItem): DismissFeedbackRecapturePreview {
    if (Math.trunc(item.sourceSeq) === 0 && Math.trunc(item.sourceTime) === 0) {
      throw new CoreApiError('原消息锚点不可用', 400, 'ANCHOR_UNAVAILABLE');
    }
    const pseudoTask: Task = {
      id: item.sourceTaskId || 'feedback_task',
      title: item.taskTitle,
      detail: '',
      status: 'todo',
      priority: 'normal',
      platform: 'wechat',
      chatId: item.sourceTalker,
      chatName: item.sourceTalkerName,
      senderName: null,
      deadline: null,
      deadlineRaw: null,
      leadDays: 0,
      leadDeadline: null,
      urgency: null,
      sourceMsgSeq: item.sourceSeq,
      sourceTime: item.sourceTime,
      sourceAccount: item.sourceAccount,
      originSourceSeq: item.sourceSeq,
      originSourceTime: item.sourceTime,
      createdAt: null,
      updatedAt: null,
      completedAt: null,
    };
    const messages = buildStrictMockContext(pseudoTask, item.sourceSeq, item.sourceTime);
    const legacy = item.contextStatus === 'legacy_unverified';
    return {
      ok: true,
      revision: item.revision,
      contextStatus: legacy ? 'legacy_unverified' : 'captured',
      contextDigest: mockContextDigest(messages),
      messages,
    };
  }

  async getDismissFeedbackRecapturePreview(id: string): Promise<DismissFeedbackRecapturePreview> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const item = this.activeFeedback(account).find((entry) => entry.id === id);
    if (!item) throw new CoreApiError('未找到该记录', 404, 'NOT_FOUND');
    return clone(this.recapturePreviewFor(item));
  }

  async recaptureDismissFeedback(
    id: string,
    input: DismissFeedbackRecaptureInput,
  ): Promise<DismissFeedbackRecaptureResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const account = this.requireFeedbackAccount();
    const revision = Math.trunc(Number(input.revision));
    const expectedDigest = (input.expected_context_digest ?? '').trim();
    if (!Number.isFinite(revision) || revision < 1) {
      throw new CoreApiError('revision 不合法', 400, 'BAD_REQUEST');
    }
    if (!expectedDigest) {
      throw new CoreApiError('expected_context_digest 不能为空', 400, 'EXPECTED_CONTEXT_DIGEST_REQUIRED');
    }
    const index = this.feedbackItems.findIndex(
      (item) => item.id === id && item.sourceAccount === account && item.expiresAt > Math.floor(this.now().getTime() / 1000),
    );
    if (index < 0) throw new CoreApiError('未找到该记录', 404, 'NOT_FOUND');
    const item = this.feedbackItems[index]!;
    if (item.revision !== revision) throw new CoreApiError('记录已被修改', 409, 'FEEDBACK_CHANGED');
    const preview = this.recapturePreviewFor(item);
    const legacyRequired = item.contextStatus === 'legacy_unverified' || preview.contextStatus === 'legacy_unverified';
    if (legacyRequired && input.include_legacy_context !== true) {
      throw new CoreApiError('需要确认附带旧片段', 400, 'LEGACY_CONFIRM_REQUIRED');
    }
    if (preview.contextDigest !== expectedDigest) {
      throw new CoreApiError('关联聊天已变化，请重新确认', 409, 'CONTEXT_CHANGED', {
        preview: {
          revision: item.revision,
          context_status: preview.contextStatus,
          context_digest: preview.contextDigest,
          messages: preview.messages,
        },
        revision: item.revision,
        context_status: preview.contextStatus,
        context_digest: preview.contextDigest,
        messages: preview.messages,
      });
    }
    const nowSec = Math.floor(this.now().getTime() / 1000);
    const updated: DismissFeedbackItem = {
      ...item,
      contextStatus: preview.contextStatus,
      messages: clone(preview.messages),
      contextDigest: preview.contextDigest,
      updatedAt: nowSec,
      expiresAt: nowSec + FEEDBACK_EXPIRY_SECONDS,
      revision: item.revision + 1,
    };
    this.feedbackItems = this.feedbackItems.map((entry, i) => (i === index ? updated : entry));
    this.save();
    this.emit('feedback.changed', { action: 'updated', id: updated.id, revision: updated.revision });
    return {
      ok: true,
      item: this.feedbackView(updated),
      revision: updated.revision,
      contextStatus: updated.contextStatus,
      contextDigest: updated.contextDigest,
      messages: clone(updated.messages),
    };
  }

  async restoreTask(snapshot: TaskRestoreInput): Promise<Task> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const requestId = snapshot.request_id?.trim() ?? '';
    if (requestId) {
      const priorId = this.restoreRequests[requestId];
      if (priorId) {
        const existing = this.tasks.find((item) => item.id === priorId);
        if (existing) return clone(withRevision(existing));
        throw new CoreApiError('恢复请求已处理，但对应待办已不存在', 409, 'RESTORE_REQUEST_CONSUMED');
      }
    }
    const title = (snapshot?.title ?? '').trim();
    if (!title) throw new CoreApiError('待办标题不能为空', 400, 'BAD_REQUEST');
    const now = this.now();
    const priority: TaskPriority = snapshot.priority === 'high' || snapshot.priority === 'low' ? snapshot.priority : 'normal';
    const status = snapshot.status === 'done' ? 'done' : 'todo';
    const fields = deadlineFields(snapshot.deadline_raw ?? '', title, now);
    const sourceType = (snapshot.source_type ?? '').trim().toLowerCase();
    const platform =
      snapshot.platform === 'wechat' || sourceType === 'wechat' || sourceType === 'weixin' ? 'wechat' : 'manual';
    const chatName = snapshot.source_chat_name?.trim() || null;
    const senderName = snapshot.source_sender?.trim() || null;
    const talker =
      snapshot.source_talker?.trim() || (platform === 'wechat' && chatName ? `mock_chat_${chatName}` : null);
    const createdInput = snapshot.created_at ?? snapshot.source_time;
    const createdAt = iso(parseRestoreTime(createdInput, now));
    const sourceMsgSeq =
      typeof snapshot.source_msg_seq === 'number' && Number.isFinite(snapshot.source_msg_seq)
        ? snapshot.source_msg_seq
        : null;
    const sourceTime =
      typeof snapshot.source_time === 'number' && Number.isFinite(snapshot.source_time)
        ? snapshot.source_time
        : null;
    const originSourceSeq =
      typeof snapshot.origin_source_seq === 'number' && Number.isFinite(snapshot.origin_source_seq)
        ? Math.max(0, Math.round(snapshot.origin_source_seq))
        : 0;
    const originSourceTime =
      typeof snapshot.origin_source_time === 'number' && Number.isFinite(snapshot.origin_source_time)
        ? Math.max(0, Math.round(snapshot.origin_source_time))
        : 0;
    const completedAt =
      status === 'done'
        ? iso(
            typeof snapshot.completed_at === 'number' && Number.isFinite(snapshot.completed_at) && snapshot.completed_at > 0
              ? parseRestoreTime(snapshot.completed_at, now)
              : now,
          )
        : null;
    const sourceAccount = snapshot.source_account?.trim() || null;
    const deadlineDate = snapshot.deadline_date?.trim() || null;
    const requestedId = snapshot.id?.trim() ?? '';
    const requestedFree = requestedId !== '' && !this.tasks.some((item) => item.id === requestedId);
    const taskId = requestedFree
      ? requestedId
      : `tsk_mock_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`;
    const task: Task = {
      id: taskId,
      title,
      detail: (snapshot.detail ?? '').trim(),
      status,
      priority,
      platform,
      chatId: talker,
      chatName,
      rawChatName: chatName,
      senderName,
      deadline: fields.deadline,
      deadlineRaw: fields.deadlineRaw,
      leadDays: fields.leadDays,
      leadDeadline: fields.leadDeadline,
      urgency: status === 'done' ? 'normal' : fields.urgency,
      sourceMsgSeq,
      sourceTime,
      sourceAccount,
      deadlineDate,
      originSourceSeq,
      originSourceTime,
      createdAt,
      updatedAt: iso(now),
      completedAt,
    };
    const stored = stripRevision(task);
    this.tasks = [stored, ...this.tasks];
    if (requestId) this.restoreRequests[requestId] = taskId;
    this.save();
    const restored = withRevision(stored);
    this.emit('task.changed', { action: 'restored', task: clone(restored) });
    return clone(restored);
  }

  async getDailyDigest(): Promise<DailyDigest> {
    await this.simulate();
    this.syncFromStorage();
    const now = this.now();
    const { counts, markdown } = buildDigestMarkdown(this.tasks, now);
    return { ok: true, generatedAt: iso(now), counts, markdown };
  }

  async startSync(request: SyncRequest): Promise<SyncStartResponse> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    if (this.syncing) throw new CoreApiError('已有同步任务进行中', 409, 'CONFLICT');
    this.syncing = true;
    this.runSeq += 1;
    const runId = `run_mock_${String(this.runSeq).padStart(3, '0')}`;
    const startedAt = iso(this.now());
    const run: SyncRun = {
      id: runId,
      mode: request.mode,
      status: 'running',
      startedAt,
      finishedAt: null,
      lookbackHours: request.mode === 'rescan' ? request.lookback_hours ?? 3 : null,
      sessionsScanned: 0,
      messagesScanned: 0,
      sessionsFailed: 0,
      sessionsDeferred: 0,
      skippedVoiceMessages: 0,
      tasksCreated: 0,
      tasksUpdated: 0,
      error: null,
    };
    this.runs = [run, ...this.runs];
    this.save();

    const duration = this.syncDurationMs;
    const steps: Array<{ at: number; fraction: number; total: number; phase: string; message: string }> = [
      { at: 0.12, fraction: 0.25, total: 8, phase: 'discover', message: '正在读取微信本地会话…' },
      { at: 0.42, fraction: 0.6, total: 8, phase: 'extract', message: '正在用 AI 提取待办与截止时间…' },
      { at: 0.78, fraction: 0.85, total: 8, phase: 'merge', message: '正在去重并写入待办清单…' },
    ];
    for (const step of steps) {
      const delay = Math.max(0, Math.round(duration * step.at));
      const timer = setTimeout(() => {
        this.timers.delete(timer);
        if (this.disposed || !this.syncing) return;
        this.emit('sync.progress', {
          run_id: runId,
          runId,
          phase: step.phase,
          message: step.message,
          sessions_done: Math.round(step.fraction * step.total),
          sessions_total: step.total,
          sessions_failed: 0,
          tasks_created: 0,
          total_new_messages: 0,
          current: Math.round(step.fraction * step.total),
          total: step.total,
          percent: Math.round(step.fraction * 100),
          mode: request.mode,
        });
      }, delay);
      this.timers.add(timer);
    }

    const finishTimer = setTimeout(() => {
      this.timers.delete(finishTimer);
      if (this.disposed || !this.syncing) return;
      // Merge the latest persisted state (e.g. another window's new feedback)
      // before this sync completion rewrites localStorage, so an in-flight
      // sync finish can never clobber concurrent writes with stale memory.
      this.syncFromStorage();
      this.syncing = false;
      const finishedAt = iso(this.now());
      const created = this.maybeAddSyncedTask();
      const sessions = request.mode === 'rescan' ? 8 : 5;
      const messages = request.mode === 'rescan' ? 152 : 37;
      const completed: SyncRun = {
        ...run,
        status: 'completed',
        finishedAt,
        sessionsScanned: sessions,
        messagesScanned: messages,
        sessionsFailed: 0,
        sessionsDeferred: 0,
        skippedVoiceMessages: 0,
        totalNewMessages: messages,
        tasksCreated: created,
        tasksUpdated: 0,
      };
      this.runs = this.runs.map((item) => (item.id === runId ? completed : item));
      this.lastSync = finishedAt;
      this.save();
      this.emit('task.changed', { action: 'sync', runId });
      this.emit('sync.completed', {
        run_id: runId,
        runId,
        status: 'completed',
        mode: request.mode,
        sessions_scanned: sessions,
        sessions_failed: 0,
        sessions_deferred: 0,
        skipped_voice_messages: 0,
        total_new_messages: messages,
        messages_scanned: messages,
        tasks_created: created,
        tasks_updated: 0,
        duration_ms: duration,
        alert_tasks: this.buildAlertTasks(),
      });
    }, Math.max(0, duration));
    this.timers.add(finishTimer);

    return { runId, mode: request.mode, status: 'running' };
  }

  private maybeAddSyncedTask(): number {
    const title = '群通知：周五团建报名接龙，记得填写饮食偏好';
    if (this.tasks.some((task) => task.title === title)) return 0;
    const now = this.now();
    const deadline = atDay(now, 2, 12, 0);
    const leadDays = 3;
    const createdAt = iso(now);
    const task: Task = {
      id: `tsk_mock_${String(Date.now()).slice(-6)}_s`,
      title,
      detail: '来自「行政通知群」的新消息，已自动识别为待办。',
      status: 'todo',
      priority: 'normal',
      platform: 'wechat',
      chatId: 'mock_chat_行政通知群',
      chatName: '行政通知群',
      senderName: '行政小助手',
      deadline: iso(deadline),
      deadlineRaw: '后天 12:00',
      leadDays,
      leadDeadline: iso(new Date(deadline.getTime() - leadDays * DAY_MS)),
      urgency: 'normal',
      sourceMsgSeq: 6001,
      sourceTime: Math.floor(now.getTime() / 1000),
      sourceAccount: MOCK_ACCOUNT,
      originSourceSeq: 6001,
      originSourceTime: Math.floor(now.getTime() / 1000),
      createdAt,
      updatedAt: createdAt,
      completedAt: null,
    };
    this.tasks = [stripRevision(task), ...this.tasks];
    return 1;
  }

  async listSyncRuns(): Promise<SyncRun[]> {
    await this.simulate();
    this.syncFromStorage();
    return clone(this.runs);
  }

  async getSyncCoverage(): Promise<SyncCoverage> {
    await this.simulate();
    this.syncFromStorage();
    const latest = this.runs[0];
    const deferred = latest?.sessionsDeferred ?? 0;
    const skippedLastRun = latest?.skippedVoiceMessages ?? 0;
    const skippedTotal = this.runs.reduce(
      (total, run) => total + Math.max(0, run.skippedVoiceMessages ?? 0),
      0,
    );
    return {
      account: 'wxid_dm****mock',
      deferredSessions: deferred,
      failedSessions: latest?.sessionsFailed ?? 0,
      oldestDeferredAt: deferred > 0 ? (latest?.finishedAt ?? latest?.startedAt ?? null) : null,
      skippedVoiceTotal: skippedTotal,
      lastRunSessionsDeferred: deferred,
      lastRunSkippedVoice: skippedLastRun,
    };
  }

  async wechatStatus(): Promise<WechatStatus> {
    await this.simulate();
    this.syncFromStorage();
    return {
      wechatReady: true,
      installed: true,
      accountWxid: this.currentAccount(),
      dbDir: '~/Library/Containers/com.tencent.xinWeChat/…/wxid_dm****mock/db_storage',
      keysCount: this.keyCount,
      decryptedDbs: this.decryptedDbs,
      keys: [
        { db: 'contact/contact.db', preview: '9f3a****71c2' },
        { db: 'session/session.db', preview: '4b7e****0d18' },
        { db: 'message/message_0.db', preview: 'c2aa****5e93' },
        { db: 'message/message_4.db', preview: '18f0****a6d7' },
      ],
      imageKeySet: this.imageKeySet,
      imageKeyMasked: this.imageKeyMasked,
      attachDirPresent: this.attachDirPresent,
    };
  }

  async decryptWechat(force = false): Promise<DecryptResult> {
    await this.wait(Math.max(this.latencyMs, this.latencyMs > 0 ? 260 : 0));
    this.syncFromStorage();
    this.assertNotDisposed();
    const before = this.decryptedDbs;
    const updated = force ? false : this.decryptedDbs >= 4;
    this.decryptedDbs = 4;
    if (force) return { decrypted: 4, failed: 0, skipped: 0, message: '已完成只读快照解密（Mock）' };
    if (updated) return { decrypted: 0, failed: 0, skipped: 4, message: '数据库已是最新（Mock）' };
    const newly = 4 - before;
    return { decrypted: newly, failed: 0, skipped: 4 - newly, message: '增量只读解密完成（Mock）' };
  }

  async importLegacyKeys(): Promise<ImportLegacyResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    this.keyCount = Math.max(this.keyCount, 6);
    this.save();
    return { imported: 3, verified: 3, skipped: 0, message: '已从旧版迁移 3 把密钥并通过页 1 校验（Mock）' };
  }

  async addWechatKey(keyHex: string, wxid?: string): Promise<AddKeyResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const value = keyHex.trim();
    if (!/^[0-9a-fA-F]{64}$/.test(value)) throw new CoreApiError('密钥必须为 64 位十六进制字符串', 400, 'BAD_REQUEST');
    if (wxid !== undefined && wxid.includes('..')) throw new CoreApiError('非法 wxid', 400, 'BAD_REQUEST');
    this.keyCount += 1;
    this.save();
    return { ok: true, verified: true, message: `密钥 ${maskApiKey(value)} 校验通过并已保存到钥匙串（Mock）` };
  }

  async setWechatImageKey(aesKey: string, wxid?: string): Promise<WechatImageKeyResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const value = aesKey.trim();
    if (!value) throw new CoreApiError('图片密钥不能为空', 400, 'BAD_REQUEST');
    if (wxid !== undefined && wxid.includes('..')) throw new CoreApiError('非法 wxid', 400, 'BAD_REQUEST');
    // Never retain the raw AES key — only the masked preview is kept in memory.
    const masked = maskApiKey(value);
    this.imageKeySet = true;
    this.imageKeyMasked = masked;
    this.emit('wechat.status', { image_key_set: true });
    return {
      ok: true,
      wxid: 'wxid_dm****mock',
      verified: true,
      sampleCount: 2,
      imageKeyMasked: masked,
    };
  }

  async autoDeriveWechatImageKey(wxid?: string): Promise<WechatImageKeyResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    if (wxid !== undefined && wxid.includes('..')) throw new CoreApiError('非法 wxid', 400, 'BAD_REQUEST');
    const masked = '0c9d****mock';
    this.imageKeySet = true;
    this.imageKeyMasked = masked;
    this.emit('wechat.status', { image_key_set: true });
    return {
      ok: true,
      wxid: 'wxid_dm****mock',
      verified: true,
      sampleCount: 3,
      imageKeyMasked: masked,
    };
  }

  async getWechatImage(id: string, _params: { talker?: string; ts?: number | string } = {}): Promise<WechatImage> {
    await this.simulate();
    this.syncFromStorage();
    const imageId = id.trim();
    if (!imageId) throw new CoreApiError('图片 ID 不能为空', 400, 'BAD_REQUEST');
    return {
      ok: true,
      id: imageId,
      format: 'png',
      mime: 'image/png',
      size: MOCK_IMAGE_BYTE_SIZE,
      encryption: 'v2',
      dataBase64: MOCK_IMAGE_BASE64,
      dataUrl: buildImageDataUrl('image/png', MOCK_IMAGE_BASE64),
    };
  }

  async getConfig(): Promise<CoreConfig> {
    await this.simulate();
    this.syncFromStorage();
    return clone(this.config);
  }

  async updateConfig(update: ConfigUpdate): Promise<CoreConfig> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const next: CoreConfig = { ...this.config };
    if (update.enabled !== undefined) next.enabled = update.enabled;
    if (update.backend !== undefined && update.backend.trim()) next.backend = update.backend.trim();
    if (update.model !== undefined) next.model = update.model.trim();
    if (update.base_url !== undefined) next.baseUrl = update.base_url.trim();
    if (update.interval_minutes !== undefined) next.intervalMinutes = Math.max(1, Math.round(update.interval_minutes));
    if (update.quiet_hours_start !== undefined) next.quietHoursStart = normalizeConfig({ quiet_hours_start: update.quiet_hours_start }).quietHoursStart;
    if (update.quiet_hours_end !== undefined) next.quietHoursEnd = normalizeConfig({ quiet_hours_end: update.quiet_hours_end }).quietHoursEnd;
    if (update.max_sessions !== undefined) next.maxSessions = Math.max(1, Math.round(update.max_sessions));
    if (update.watch_sessions !== undefined) next.watchSessions = cleanSessionList(update.watch_sessions);
    if (update.ignore_sessions !== undefined) next.ignoreSessions = cleanSessionList(update.ignore_sessions);
    if (update.selfAliases !== undefined) next.selfAliases = normalizeSelfAliases(update.selfAliases);
    if (update.mentionOnlySessions !== undefined) {
      next.mentionOnlySessions = normalizeMentionOnlySessions(update.mentionOnlySessions);
    }
    if (update.notifications_enabled !== undefined) next.notificationsEnabled = update.notifications_enabled;
    if (update.extract_strictness !== undefined) {
      next.extractStrictness = normalizeConfig({ extract_strictness: update.extract_strictness }).extractStrictness;
    }
    if (update.noise_keywords !== undefined) next.noiseKeywords = cleanSessionList(update.noise_keywords);
    if (update.vision_enabled !== undefined) next.visionEnabled = update.vision_enabled;
    if (update.vision_model !== undefined) next.visionModel = update.vision_model.trim();
    if (update.vision_max_images_per_sync !== undefined) {
      next.visionMaxImagesPerSync = normalizeConfig({ vision_max_images_per_sync: update.vision_max_images_per_sync }).visionMaxImagesPerSync;
    }
    if (update.reminders_enabled !== undefined) next.remindersEnabled = update.reminders_enabled;
    if (update.reminders_list_name !== undefined) {
      const listName = update.reminders_list_name.trim().slice(0, 64);
      next.remindersListName = listName || DEFAULT_REMINDERS_LIST_NAME;
    }
    if (update.attachment_extract_enabled !== undefined) {
      next.attachmentExtractEnabled = update.attachment_extract_enabled;
    }
    if (update.selfRoleProfile !== undefined) {
      next.selfRoleProfile = normalizeSelfRoleProfile(update.selfRoleProfile);
    }
    if (update.wechat_account !== undefined) {
      const account = update.wechat_account.trim();
      if (account) next.wechatAccount = account;
      else delete next.wechatAccount;
    }
    if (typeof update.api_key === 'string' && update.api_key.trim() !== '') {
      // Never persist or echo the raw key — only the masked preview is retained.
      next.apiKeySet = true;
      next.apiKeyMasked = maskApiKey(update.api_key);
    }
    this.config = next;
    this.save();
    this.emit('config.changed', clone(next));
    return clone(next);
  }

  async syncReminders(options: RemindersSyncOptions = {}): Promise<RemindersSyncResult> {
    await this.simulate();
    this.syncFromStorage();
    this.assertNotDisposed();
    const requestedList = options.listName?.trim().slice(0, 64) ?? '';
    const listName = requestedList || this.config.remindersListName || DEFAULT_REMINDERS_LIST_NAME;
    let created = 0;
    let updated = 0;
    let completed = 0;
    let skipped = 0;
    for (const task of this.tasks) {
      if (task.status === 'todo') {
        const previous = this.reminderMirror.get(task.id);
        if (previous === undefined) created += 1;
        else if (previous === 'done') updated += 1;
        else if (options.force === true) updated += 1;
        else skipped += 1;
        this.reminderMirror.set(task.id, 'active');
      } else if (task.status === 'done') {
        const previous = this.reminderMirror.get(task.id);
        if (previous !== 'done') completed += 1;
        else skipped += 1;
        this.reminderMirror.set(task.id, 'done');
      }
    }
    return {
      ok: true,
      enabled: this.config.remindersEnabled,
      listName,
      created,
      updated,
      completed,
      skipped,
      errors: [],
    };
  }

  async testLlm(): Promise<LlmTestResult> {
    await this.wait(Math.max(this.latencyMs, this.latencyMs > 0 ? 160 : 0));
    this.syncFromStorage();
    if (this.config.backend !== 'ollama' && !this.config.apiKeySet) {
      return { ok: false, latencyMs: null, model: this.config.model, message: null, error: '尚未配置 API Key，请先填写并保存' };
    }
    return {
      ok: true,
      latencyMs: 142,
      model: this.config.model || 'qwen2.5:14b',
      message: `模型 ${this.config.model || 'qwen2.5:14b'} 连接成功（Mock）`,
      error: null,
    };
  }

  private buildAlertTasks(): Array<Record<string, unknown>> {
    const now = this.now();
    return this.tasks
      .filter((task) => {
        if (task.status !== 'todo') return false;
        const urgency = resolveUrgency(task, now);
        return task.priority === 'high' || urgency === 'expired' || urgency === 'advance_pin';
      })
      .slice(0, 2)
      .map((task) => {
        const urgency = resolveUrgency(task, now);
        return {
          id: task.id,
          title: task.title,
          priority: task.priority,
          deadline: task.deadlineRaw ?? '',
          advance_bucket: urgency === 'expired' ? 'expired' : urgency === 'advance_pin' ? 'advance' : 'normal',
          advance_badge:
            urgency === 'expired' ? '已过期' : urgency === 'advance_pin' ? '提前提醒' : task.priority === 'high' ? '高优' : '',
          source_talker_name: task.chatName ?? '',
        };
      });
  }

  async getTaskContext(
    id: string,
    options: { before?: number; after?: number } = {},
  ): Promise<TaskContextResponse> {
    await this.simulate();
    this.syncFromStorage();
    const task = this.tasks.find((item) => item.id === id);
    if (!task) throw new CoreApiError('未找到该待办', 404, 'NOT_FOUND');
    if (task.platform !== 'wechat' || !task.chatId) {
      return {
        available: false,
        reason: '该待办为手动创建，没有对应的微信聊天原话',
        taskId: task.id,
        talker: '',
        talkerName: '',
        messages: [],
      };
    }
    if (this.decryptedDbs <= 0) {
      return {
        available: false,
        reason: '微信数据库尚未解密，请先在同步与 AI 设置中完成只读解密',
        taskId: task.id,
        talker: task.chatId,
        talkerName: task.chatName ?? '',
        messages: [],
      };
    }

    const beforeCount = Math.min(10, Math.max(0, Math.round(options.before ?? 5)));
    const afterCount = Math.min(10, Math.max(0, Math.round(options.after ?? 3)));
    const sourceTimeMs = (() => {
      if (typeof task.sourceTime === 'number' && Number.isFinite(task.sourceTime)) {
        return task.sourceTime < 1e12 ? task.sourceTime * 1000 : task.sourceTime;
      }
      if (typeof task.sourceTime === 'string' && task.sourceTime.trim() !== '') {
        const parsed = new Date(task.sourceTime);
        return Number.isNaN(parsed.getTime()) ? null : parsed.getTime();
      }
      return null;
    })();
    const createdAtMs = task.createdAt ? new Date(task.createdAt).getTime() : Number.NaN;
    const baseMs = sourceTimeMs ?? (Number.isNaN(createdAtMs) ? this.now().getTime() : createdAtMs);
    const anchorMs = Number.isNaN(baseMs) ? this.now().getTime() : baseMs;
    const messages: TaskContextMessage[] = [];
    let seq =
      typeof task.sourceMsgSeq === 'number' && Number.isFinite(task.sourceMsgSeq)
        ? task.sourceMsgSeq
        : Math.max(1000, anchorMs % 100000);
    const pushMessage = (
      offsetSeconds: number,
      sender: string,
      senderName: string,
      content: string,
      isSelf: boolean,
      isAnchor: boolean,
    ): void => {
      seq += 1;
      const at = new Date(anchorMs + offsetSeconds * 1000);
      messages.push({
        seq,
        time: Math.floor(at.getTime() / 1000),
        timeIso: at.toISOString(),
        sender,
        senderName,
        isSelf,
        content,
        isAnchor,
      });
    };

    for (let i = 0; i < beforeCount; i += 1) {
      const line = BEFORE_CONTEXT_LINES[i % BEFORE_CONTEXT_LINES.length]!;
      const member = CONTEXT_MEMBER_NAMES[i % CONTEXT_MEMBER_NAMES.length]!;
      pushMessage(-(beforeCount - i) * 70, `${task.chatId}_member_${i % 3}`, member, line, false, false);
    }
    const senderName = task.senderName?.trim() || '群成员';
    const anchorParts = [task.title.trim(), task.detail.trim()].filter(Boolean);
    const anchorCore = `${anchorParts.join('：')}${task.deadlineRaw ? `（${task.deadlineRaw} 截止）` : ''}`;
    pushMessage(0, `${task.chatId}_${senderName}`, senderName, anchorCore, false, true);

    const pushSample = (
      offsetSeconds: number,
      senderId: string,
      sampleSenderName: string,
      extra: Partial<
        Pick<TaskContextMessage, 'msgType' | 'appMsgType' | 'quote' | 'attachment' | 'card' | 'imageId' | 'imageAvailable'>
      > & { content: string },
    ): void => {
      seq += 1;
      const at = new Date(anchorMs + offsetSeconds * 1000);
      messages.push({
        seq,
        time: Math.floor(at.getTime() / 1000),
        timeIso: at.toISOString(),
        sender: senderId,
        senderName: sampleSenderName,
        isSelf: false,
        isAnchor: false,
        ...extra,
      });
    };

    const pushStructuredSamples = (samples: {
      reply: string;
      fileName: string;
      fileExt: string;
      fileSize: number;
      cardTitle: string;
      cardDescription: string;
      cardAppName: string;
    }): void => {
      // Quote reply (WeChat app msg subtype 57)
      pushSample(26, `${task.chatId}_member_1`, CONTEXT_MEMBER_NAMES[1]!, {
        content: `回复 ${senderName}：${samples.reply}`,
        msgType: 49,
        appMsgType: 57,
        quote: { referSender: senderName, referContent: anchorCore },
      });
      // File attachment (subtype 6)
      pushSample(34, `${task.chatId}_member_0`, CONTEXT_MEMBER_NAMES[0]!, {
        content: `[文件] ${samples.fileName}`,
        msgType: 49,
        appMsgType: 6,
        attachment: { fileName: samples.fileName, fileExt: samples.fileExt, fileSize: samples.fileSize },
      });
      // Link card (subtype 5)
      pushSample(42, `${task.chatId}_${senderName}`, senderName, {
        content: samples.cardTitle,
        msgType: 49,
        appMsgType: 5,
        card: {
          kind: 'link',
          title: samples.cardTitle,
          description: samples.cardDescription,
          appName: samples.cardAppName,
        },
      });
    };

    if (task.id === 'tsk_mock_002') {
      pushSample(18, `${task.chatId}_member_0`, CONTEXT_MEMBER_NAMES[0]!, {
        content: '[图片]',
        msgType: 3,
        imageId: MOCK_IMAGE_ID,
        imageAvailable: true,
      });
      pushStructuredSamples({
        reply: '好的，我今晚先检查演示账号与内网穿透，明早一起过验收清单。',
        fileName: '验收演示环境Checklist.pdf',
        fileExt: 'pdf',
        fileSize: 1258291,
        cardTitle: '客户验收流程与演示环境说明',
        cardDescription: '包含内网穿透、演示账号分配和验收 Checklist 的完整流程，请提前核对。',
        cardAppName: '项目交付助手',
      });
    }
    if (task.id === 'tsk_mock_003') {
      pushStructuredSamples({
        reply: '收到，我把消融实验的指标变化和下一步排期整理进 PPT，组会前发群里。',
        fileName: '本周实验进展汇报.pptx',
        fileExt: 'pptx',
        fileSize: 2411724,
        cardTitle: '组会汇报模板与实验数据看板',
        cardDescription: '包含本周消融实验指标汇总与汇报结构参考，请提前查阅。',
        cardAppName: '实验室文档助手',
      });
    }
    for (let i = 0; i < afterCount; i += 1) {
      const line = AFTER_CONTEXT_LINES[i % AFTER_CONTEXT_LINES.length]!;
      if (i === 0) {
        pushMessage((i + 1) * 45, 'self', '我', line, true, false);
      } else {
        const member = CONTEXT_MEMBER_NAMES[(i + 1) % CONTEXT_MEMBER_NAMES.length]!;
        pushMessage((i + 1) * 45, `${task.chatId}_member_${(i + 1) % 3}`, member, line, false, false);
      }
    }

    return {
      available: true,
      reason: '',
      taskId: task.id,
      talker: task.chatId,
      talkerName: task.chatName ?? '微信群聊',
      messages,
    };
  }

  async searchChat(params: ChatSearchParams = {}): Promise<ChatSearchResponse> {
    await this.simulate();
    this.syncFromStorage();
    if (this.decryptedDbs <= 0) {
      return {
        available: false,
        reason: '微信数据库尚未解密，请先在同步与 AI 设置中完成只读解密',
        totalMatched: 0,
        truncated: false,
        results: [],
      };
    }
    const q = (params.q ?? '').trim().toLowerCase();
    const talkerFilter = (params.talker ?? '').trim().toLowerCase();
    const senderFilter = (params.sender ?? '').trim().toLowerCase();
    const startMs = parseChatDateBound(params.start, 'start');
    const endMs = parseChatDateBound(params.end, 'end');
    const limit = clampChatLimit(params.limit, 50);
    const transcripts = buildMockTranscripts(this.now());
    const matched: ChatSearchResultItem[] = [];
    for (const transcript of transcripts) {
      if (talkerFilter && !`${transcript.talker}\n${transcript.talkerName}`.toLowerCase().includes(talkerFilter)) {
        continue;
      }
      for (const message of transcript.messages) {
        const timestamp = message.time.getTime();
        if (startMs !== null && timestamp < startMs) continue;
        if (endMs !== null && timestamp > endMs) continue;
        if (senderFilter && !`${message.sender}\n${message.senderName}`.toLowerCase().includes(senderFilter)) continue;
        if (q && !transcriptMessageSearchText(transcript, message).includes(q)) continue;
        matched.push(transcriptMessageToSearchResult(transcript, message));
      }
    }
    matched.sort((a, b) => (b.time ?? 0) - (a.time ?? 0) || b.seq - a.seq);
    const totalMatched = matched.length;
    const results = matched.slice(0, limit);
    return { available: true, reason: '', totalMatched, truncated: totalMatched > results.length, results };
  }

  async getChatHistory(params: ChatHistoryParams): Promise<ChatHistoryResponse> {
    await this.simulate();
    this.syncFromStorage();
    const requestedTalker = (params.talker ?? '').trim();
    const transcripts = buildMockTranscripts(this.now());
    const transcript =
      transcripts.find((item) => item.talker === requestedTalker) ??
      transcripts.find((item) => item.talkerName === requestedTalker) ??
      null;
    const baseTalker = transcript?.talker ?? requestedTalker;
    const baseName = transcript?.talkerName ?? '';
    const baseGroup = transcript?.isGroup ?? baseTalker.endsWith('@chatroom');
    if (this.decryptedDbs <= 0) {
      return {
        available: false,
        reason: '微信数据库尚未解密，请先在同步与 AI 设置中完成只读解密',
        talker: baseTalker,
        talkerName: baseName,
        isGroup: baseGroup,
        messages: [],
      };
    }
    if (!transcript) {
      return { available: true, reason: '', talker: baseTalker, talkerName: baseName, isGroup: baseGroup, messages: [] };
    }
    const startMs = parseChatDateBound(params.start, 'start');
    const endMs = parseChatDateBound(params.end, 'end');
    const source = transcript.messages.filter((message) => {
      const timestamp = message.time.getTime();
      if (startMs !== null && timestamp < startMs) return false;
      if (endMs !== null && timestamp > endMs) return false;
      return true;
    });
    const anchorSeq =
      typeof params.anchorSeq === 'number' && Number.isFinite(params.anchorSeq) ? Math.round(params.anchorSeq) : null;
    const before = Math.min(50, Math.max(0, Math.round(params.before ?? 8)));
    const after = Math.min(50, Math.max(0, Math.round(params.after ?? 8)));
    const limit = clampChatLimit(params.limit, 200);
    let windowStart = 0;
    let windowEnd = source.length;
    if (anchorSeq !== null) {
      const anchorIndex = source.findIndex((message) => message.seq === anchorSeq);
      if (anchorIndex >= 0) {
        windowStart = Math.max(0, anchorIndex - before);
        windowEnd = Math.min(source.length, anchorIndex + after + 1);
      } else {
        let insertion = source.findIndex((message) => message.seq > anchorSeq);
        if (insertion < 0) insertion = source.length;
        windowStart = Math.max(0, insertion - before);
        windowEnd = Math.min(source.length, insertion + after);
      }
    } else if (source.length > limit) {
      windowStart = source.length - limit;
    }
    const messages = source
      .slice(windowStart, windowEnd)
      .map((message) => transcriptMessageToContext(message, anchorSeq !== null && message.seq === anchorSeq));
    return {
      available: true,
      reason: '',
      talker: transcript.talker,
      talkerName: transcript.talkerName,
      isGroup: transcript.isGroup,
      messages,
    };
  }

  async listWechatSessions(
    params: { limit?: number; q?: string; groupsOnly?: boolean } = {},
  ): Promise<WechatSessionsResponse> {
    await this.simulate();
    this.syncFromStorage();
    const nowMs = this.now().getTime();
    const query = params.q?.trim().toLowerCase() ?? '';
    const limit = Math.min(200, Math.max(1, Math.round(params.limit ?? 50)));
    let sessions: WechatSession[] = MOCK_SESSION_SEEDS.map((seed) => {
      const at = new Date(nowMs - seed.minutesAgo * 60_000);
      return {
        talker: seed.talker,
        name: seed.name,
        isGroup: seed.isGroup,
        unread: seed.unread,
        lastTime: Math.floor(at.getTime() / 1000),
        lastTimeIso: at.toISOString(),
      };
    });
    if (params.groupsOnly) sessions = sessions.filter((session) => session.isGroup);
    if (query) {
      sessions = sessions.filter((session) =>
        `${session.name}\n${session.talker}`.toLowerCase().includes(query),
      );
    }
    sessions = sessions
      .sort((a, b) => (b.lastTime ?? 0) - (a.lastTime ?? 0) || a.talker.localeCompare(b.talker))
      .slice(0, limit);
    return { available: true, sessions };
  }
}
