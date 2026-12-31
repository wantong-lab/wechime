import type {
  DailyDigestCounts,
  QuickView,
  SortMode,
  Task,
  TaskPlatform,
  TaskPriority,
  TaskRestoreInput,
  TaskStats,
  TaskStatus,
  TaskUrgency,
} from '../api/types';

export interface TaskFilter {
  quickView: QuickView;
  platform: 'all' | TaskPlatform;
  /** Optional chat / group name drill-down from the sidebar source groups. */
  chat: string | null;
  q: string;
}

export const DEFAULT_TASK_FILTER: TaskFilter = {
  quickView: 'all',
  platform: 'all',
  chat: null,
  q: '',
};

const PRIORITY_RANK: Record<TaskPriority, number> = { high: 0, normal: 1, low: 2 };
const URGENCY_RANK: Record<TaskUrgency, number> = { expired: 0, advance_pin: 1, normal: 2 };
const STATUS_RANK: Record<TaskStatus, number> = { todo: 0, done: 1, dismissed: 2 };

function timeMs(iso: string | null): number | null {
  if (!iso) return null;
  const value = new Date(iso).getTime();
  return Number.isNaN(value) ? null : value;
}

/**
 * Resolve urgency: trust the server bucket when present, otherwise derive it
 * locally from deadline / lead_deadline timestamps.
 */
export function resolveUrgency(task: Pick<Task, 'urgency' | 'deadline' | 'leadDeadline'>, now: Date = new Date()): TaskUrgency {
  if (task.urgency) return task.urgency;
  const nowMs = now.getTime();
  const deadline = timeMs(task.deadline);
  if (deadline !== null && deadline < nowMs) return 'expired';
  const lead = timeMs(task.leadDeadline);
  if (lead !== null && lead <= nowMs) return 'advance_pin';
  return 'normal';
}

export function isOverdue(task: Pick<Task, 'status' | 'urgency' | 'deadline' | 'leadDeadline'>, now: Date = new Date()): boolean {
  if (task.status !== 'todo') return false;
  if (resolveUrgency(task, now) === 'expired') return true;
  const deadline = timeMs(task.deadline);
  return deadline !== null && deadline < now.getTime();
}

export function matchesQuickView(task: Task, quickView: QuickView, now: Date = new Date()): boolean {
  const urgency = resolveUrgency(task, now);
  switch (quickView) {
    case 'all':
      return task.status !== 'dismissed';
    case 'todo':
      return task.status === 'todo';
    case 'high':
      return task.status === 'todo' && task.priority === 'high';
    case 'expired':
      return task.status === 'todo' && urgency === 'expired';
    case 'advance':
      return task.status === 'todo' && urgency === 'advance_pin';
    case 'done':
      return task.status === 'done';
    default:
      return true;
  }
}

/**
 * Stable chat filter key for a WeChat task: `id:<account>:<chatId>` when a
 * chat id is present, otherwise legacy `name:<chatName>`.
 */
export function taskChatFilterKey(task: Task): string | null {
  if (task.platform !== 'wechat') return null;
  const chatId = task.chatId?.trim();
  if (chatId) {
    return `id:${encodeURIComponent((task.sourceAccount ?? '').trim())}:${encodeURIComponent(chatId)}`;
  }
  const chatName = task.chatName?.trim();
  if (chatName) return `name:${chatName}`;
  return null;
}

export function filterTasks(tasks: readonly Task[], filter: TaskFilter, now: Date = new Date()): Task[] {
  const query = filter.q.trim().toLowerCase();
  return tasks.filter((task) => {
    if (!matchesQuickView(task, filter.quickView, now)) return false;
    if (filter.platform !== 'all' && task.platform !== filter.platform) return false;
    if (filter.chat) {
      if (filter.chat.startsWith('id:') || filter.chat.startsWith('name:')) {
        if (taskChatFilterKey(task) !== filter.chat) return false;
      } else if (task.chatName !== filter.chat && task.chatId !== filter.chat) {
        return false;
      }
    }
    if (query) {
      const haystack = [
        task.title,
        task.detail,
        task.chatName ?? '',
        task.chatId ?? '',
        task.senderName ?? '',
        task.deadlineRaw ?? '',
      ]
        .join('\n')
        .toLowerCase();
      if (!haystack.includes(query)) return false;
    }
    return true;
  });
}

function compareNullableAsc(a: number | null, b: number | null): number {
  if (a === null && b === null) return 0;
  if (a === null) return 1;
  if (b === null) return -1;
  return a - b;
}

function compareDeadline(a: Task, b: Task): number {
  return compareNullableAsc(timeMs(a.deadline), timeMs(b.deadline));
}

function compareCreatedDesc(a: Task, b: Task): number {
  const diff = compareNullableAsc(timeMs(b.createdAt), timeMs(a.createdAt));
  if (diff !== 0) return diff;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

function compareUrgency(a: Task, b: Task, now: Date): number {
  return URGENCY_RANK[resolveUrgency(a, now)] - URGENCY_RANK[resolveUrgency(b, now)];
}

export function sortTasks(tasks: readonly Task[], sort: SortMode, now: Date = new Date()): Task[] {
  const copy = [...tasks];
  copy.sort((a, b) => {
    if (sort === 'created') return compareCreatedDesc(a, b);
    if (sort === 'deadline') {
      return compareDeadline(a, b) || PRIORITY_RANK[a.priority] - PRIORITY_RANK[b.priority] || compareCreatedDesc(a, b);
    }
    if (sort === 'priority') {
      return (
        PRIORITY_RANK[a.priority] - PRIORITY_RANK[b.priority] ||
        STATUS_RANK[a.status] - STATUS_RANK[b.status] ||
        compareDeadline(a, b) ||
        compareCreatedDesc(a, b)
      );
    }
    // smart (default): active first -> urgency -> deadline -> priority -> newest.
    return (
      STATUS_RANK[a.status] - STATUS_RANK[b.status] ||
      (a.status === 'todo' ? compareUrgency(a, b, now) : 0) ||
      compareDeadline(a, b) ||
      PRIORITY_RANK[a.priority] - PRIORITY_RANK[b.priority] ||
      compareCreatedDesc(a, b)
    );
  });
  return copy;
}

export function filterAndSortTasks(tasks: readonly Task[], filter: TaskFilter, sort: SortMode, now: Date = new Date()): Task[] {
  return sortTasks(filterTasks(tasks, filter, now), sort, now);
}

export function computeStats(tasks: readonly Task[]): TaskStats {
  let todo = 0;
  let high = 0;
  let done = 0;
  for (const task of tasks) {
    if (task.status === 'todo') {
      todo += 1;
      if (task.priority === 'high') high += 1;
    } else if (task.status === 'done') {
      done += 1;
    }
  }
  return { todo, high, done, total: tasks.length };
}

/** Completion percentage of actionable tasks (done / (todo + done)). */
export function completionPercent(stats: Pick<TaskStats, 'todo' | 'done'>): number {
  const total = stats.todo + stats.done;
  if (total <= 0) return 0;
  return Math.round((stats.done / total) * 100);
}

/** Collect chat/group source keys with todo counts, sorted stably. */
export function collectChatGroups(
  tasks: readonly Task[],
): Array<{ key: string; name: string; count: number; total: number }> {
  const map = new Map<string, { key: string; name: string; count: number; total: number; rank: number }>();
  for (const task of tasks) {
    const key = taskChatFilterKey(task);
    if (!key) continue;
    const chatName = (task.chatName ?? '').trim();
    const chatId = (task.chatId ?? '').trim();
    const label = chatName || chatId;
    if (!label) continue;
    // Prefer a readable non-@chatroom chatName, then any chatName, then chatId.
    const rank = chatName ? (chatName.endsWith('@chatroom') ? 1 : 2) : 0;
    let entry = map.get(key);
    if (!entry) {
      entry = { key, name: label, count: 0, total: 0, rank };
      map.set(key, entry);
    } else if (rank > entry.rank) {
      entry.name = label;
      entry.rank = rank;
    }
    entry.total += 1;
    if (task.status === 'todo') entry.count += 1;
  }
  return [...map.values()]
    .map(({ key, name, count, total }) => ({ key, name, count, total }))
    .sort((a, b) => b.count - a.count || b.total - a.total || a.name.localeCompare(b.name, 'zh-Hans-CN'));
}

/** Pick the next urgent todo for the companion bubble. */
export function pickNextUrgentTask(tasks: readonly Task[], now: Date = new Date()): Task | null {
  const todos = tasks.filter((task) => task.status === 'todo');
  if (todos.length === 0) return null;
  return sortTasks(todos, 'smart', now)[0] ?? null;
}

export function countUrgent(tasks: readonly Task[], now: Date = new Date()): { expired: number; advance: number } {
  let expired = 0;
  let advance = 0;
  for (const task of tasks) {
    if (task.status !== 'todo') continue;
    const urgency = resolveUrgency(task, now);
    if (urgency === 'expired') expired += 1;
    else if (urgency === 'advance_pin') advance += 1;
  }
  return { expired, advance };
}

function pad2(value: number): string {
  return String(value).padStart(2, '0');
}

function formatLocalDateTime(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

export type SnoozePreset = 'tomorrow' | '3days' | 'nextMonday' | 'clear';

/**
 * Compute a concrete `YYYY-MM-DD HH:mm` deadline for quick-snooze presets
 * (`clear` returns `""` so the caller can clear the deadline).
 */
export function computeSnoozeDeadline(preset: SnoozePreset | (string & {}), now: Date = new Date()): string {
  const key = String(preset).trim();
  const lowered = key.toLowerCase();
  if (lowered === 'clear' || lowered === 'none' || lowered === 'remove' || lowered === '清除截止' || key === '') return '';
  if (lowered === 'tomorrow' || lowered === 'tomorrow18' || lowered === '1day' || lowered === 'nextday' || key === '明天 18:00') {
    return formatLocalDateTime(new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 18, 0, 0, 0));
  }
  if (
    lowered === '3days' ||
    lowered === '3d' ||
    lowered === 'threedays' ||
    lowered === '+3d' ||
    lowered === '+3days' ||
    key === '+3 天'
  ) {
    return formatLocalDateTime(new Date(now.getFullYear(), now.getMonth(), now.getDate() + 3, now.getHours(), now.getMinutes(), 0, 0));
  }
  // nextMonday: next week's Monday 10:00 (if today is Monday, +7 days).
  const day = now.getDay(); // 0 = Sunday … 6 = Saturday
  const daysUntilNextMonday = day === 1 ? 7 : (8 - day) % 7;
  return formatLocalDateTime(new Date(now.getFullYear(), now.getMonth(), now.getDate() + daysUntilNextMonday, 10, 0, 0, 0));
}

export type TaskBucketKey = 'overdue' | 'today' | 'upcoming' | 'later' | 'done';

export interface TaskBucket {
  key: TaskBucketKey;
  label: string;
  tasks: Task[];
}

const BUCKET_ORDER: Array<{ key: TaskBucketKey; label: string }> = [
  { key: 'overdue', label: '已过期' },
  { key: 'today', label: '今日到期' },
  { key: 'upcoming', label: '3 天内 / 提前提醒' },
  { key: 'later', label: '后续与无截止' },
  { key: 'done', label: '已完成' },
];

/**
 * Group tasks into ordered smart time buckets, keeping only non-empty groups.
 * Dismissed tasks are ignored; completed tasks land in the trailing `done` bucket.
 */
export function groupTasksByBucket(tasks: readonly Task[], now: Date = new Date()): TaskBucket[] {
  const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const startOfTomorrow = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1).getTime();
  const startOfDayPlus4 = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 4).getTime();

  const buckets: Record<TaskBucketKey, Task[]> = {
    overdue: [],
    today: [],
    upcoming: [],
    later: [],
    done: [],
  };

  for (const task of tasks) {
    if (task.status === 'done') {
      buckets.done.push(task);
      continue;
    }
    if (task.status !== 'todo') continue;

    if (isOverdue(task, now)) {
      buckets.overdue.push(task);
      continue;
    }
    const deadlineMs = timeMs(task.deadline);
    if (deadlineMs !== null && deadlineMs >= startOfToday && deadlineMs < startOfTomorrow) {
      buckets.today.push(task);
      continue;
    }
    if (
      resolveUrgency(task, now) === 'advance_pin' ||
      (deadlineMs !== null && deadlineMs >= startOfTomorrow && deadlineMs < startOfDayPlus4)
    ) {
      buckets.upcoming.push(task);
      continue;
    }
    buckets.later.push(task);
  }

  return BUCKET_ORDER.map(({ key, label }) => ({ key, label, tasks: buckets[key] })).filter((bucket) => bucket.tasks.length > 0);
}

/**
 * Format the daily-digest copy toast so every bucket stays conserved:
 * active buckets sum to `待办 N`, while `今日完成 M` always sits outside the
 * parentheses so it can never be misread as a subset of active tasks.
 */
export function formatDailyDigestToast(counts: DailyDigestCounts): string {
  const clamp = (value: number): number => (Number.isFinite(value) && value > 0 ? Math.floor(value) : 0);
  const overdue = clamp(counts.overdue);
  const today = clamp(counts.today);
  const upcoming = clamp(counts.upcoming);
  const later = clamp(counts.later);
  const doneToday = clamp(counts.doneToday);
  const activeTotal = overdue + today + upcoming + later;

  const parts: string[] = [];
  if (overdue > 0) parts.push(`过期 ${overdue}`);
  if (today > 0) parts.push(`今日 ${today}`);
  if (upcoming > 0) parts.push(`临期 ${upcoming}`);
  if (later > 0) parts.push(`稍后 ${later}`);

  if (activeTotal === 0) {
    return doneToday > 0
      ? `已复制全部待办简报 · 当前无待办 · 今日完成 ${doneToday}`
      : '已复制全部待办简报 · 当前无待办';
  }
  const active = `已复制全部待办简报 · 待办 ${activeTotal}（${parts.join(' · ')}）`;
  return doneToday > 0 ? `${active} · 今日完成 ${doneToday}` : active;
}

/** Convert an epoch seconds/millis value or ISO timestamp to integer Unix seconds. */
export function toUnixSeconds(value: string | number | null | undefined): number | null {
  if (value === null || value === undefined || value === '') return null;
  if (typeof value === 'number') {
    if (!Number.isFinite(value) || value <= 0) return null;
    return Math.floor(value > 1e12 ? value / 1000 : value);
  }
  const trimmed = value.trim();
  if (/^\d{10}$/.test(trimmed)) return Number(trimmed);
  if (/^\d{13}$/.test(trimmed)) return Math.floor(Number(trimmed) / 1000);
  if (trimmed.startsWith('0001-01-01') || trimmed.startsWith('0000-00-00')) return null;
  const parsed = Date.parse(trimmed);
  if (Number.isNaN(parsed) || parsed <= 0) return null;
  return Math.floor(parsed / 1000);
}

/**
 * Source anchor times must already be numeric Unix timestamps. ISO strings are
 * never forwarded into `source_time` (which is an int64 seconds field).
 */
function sourceTimeUnixSeconds(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value) && value > 0) {
    return Math.floor(value > 1e12 ? value / 1000 : value);
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (/^\d{10}$/.test(trimmed)) return Number(trimmed);
    if (/^\d{13}$/.test(trimmed)) return Math.floor(Number(trimmed) / 1000);
  }
  return null;
}

/** Build the frozen `POST /v1/tasks/restore` snapshot for Undo. */
export function taskToRestoreInput(task: Task): TaskRestoreInput {
  const snapshot: TaskRestoreInput = {
    title: task.title,
    priority: task.priority,
    status: task.status,
    platform: task.platform,
    source_type: task.platform === 'wechat' ? 'wechat' : 'manual',
    id: task.id,
    origin_source_seq: Math.max(0, Math.round(task.originSourceSeq ?? 0)),
    origin_source_time: Math.max(0, Math.round(task.originSourceTime ?? 0)),
  };
  if (task.detail) snapshot.detail = task.detail;
  if (task.deadlineRaw !== null) snapshot.deadline_raw = task.deadlineRaw;
  // Never write a synthesized display name back into the persisted source chat name.
  const persistedChatName = task.rawChatName !== undefined ? task.rawChatName : task.chatName;
  if (persistedChatName) snapshot.source_chat_name = persistedChatName;
  if (task.senderName) snapshot.source_sender = task.senderName;
  if (task.chatId) snapshot.source_talker = task.chatId;
  if (task.sourceAccount) snapshot.source_account = task.sourceAccount;
  if (task.deadlineDate) snapshot.deadline_date = task.deadlineDate;
  if (typeof task.sourceMsgSeq === 'number' && Number.isFinite(task.sourceMsgSeq)) {
    snapshot.source_msg_seq = task.sourceMsgSeq;
  }
  const sourceTime = sourceTimeUnixSeconds(task.sourceTime);
  if (sourceTime !== null) snapshot.source_time = sourceTime;
  const createdAt = toUnixSeconds(task.createdAt);
  if (createdAt !== null) snapshot.created_at = createdAt;
  const completedAt = toUnixSeconds(task.completedAt);
  if (completedAt !== null) snapshot.completed_at = completedAt;
  return snapshot;
}

/** A dismiss-feedback target must be a WeChat group chat task. */
export function isWechatGroupTask(task: Pick<Task, 'platform' | 'chatId'> | null | undefined): boolean {
  if (!task || task.platform !== 'wechat') return false;
  const chatId = task.chatId?.trim() ?? '';
  if (!chatId) return false;
  // Mock preview group talks use `mock_chat_*`; real Core groups end in @chatroom.
  return chatId.endsWith('@chatroom') || chatId.startsWith('mock_chat_');
}
