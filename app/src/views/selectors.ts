import type { Task, TaskStats } from '../api/types';
import type { PlatformItem, QuickViewItem } from '../themes/types';
import { collectChatGroups, computeStats, countUrgent, pickNextUrgentTask, resolveUrgency } from '../utils/tasks';
import { formatDeadline, formatRelativeTime } from '../utils/format';

export function buildQuickViews(tasks: readonly Task[], now: Date = new Date()): QuickViewItem[] {
  const stats = computeStats(tasks);
  const urgent = countUrgent(tasks, now);
  return [
    { id: 'all', label: '全部任务', count: tasks.length, icon: 'all' },
    { id: 'todo', label: '待办中', count: stats.todo, icon: 'todo' },
    { id: 'high', label: '高优待办', count: stats.high, icon: 'high', tone: stats.high > 0 ? 'danger' : 'default' },
    { id: 'expired', label: '已过期', count: urgent.expired, icon: 'expired', tone: urgent.expired > 0 ? 'danger' : 'default' },
    { id: 'advance', label: '提前提醒', count: urgent.advance, icon: 'advance', tone: urgent.advance > 0 ? 'warn' : 'default' },
    { id: 'done', label: '已完成', count: stats.done, icon: 'done' },
  ];
}

export function buildPlatforms(tasks: readonly Task[]): PlatformItem[] {
  let wechat = 0;
  let manual = 0;
  for (const task of tasks) {
    if (task.platform === 'wechat') wechat += 1;
    else manual += 1;
  }
  return [
    { id: 'all', label: '全部来源', count: tasks.length, icon: 'folder' },
    { id: 'wechat', label: '微信消息', count: wechat, icon: 'wechat' },
    { id: 'manual', label: '手动创建', count: manual, icon: 'manual' },
  ];
}

export interface BuddyBubbleOptions {
  mascotName: string;
  syncing: boolean;
  mode: 'live' | 'mock';
  connected: boolean;
  stats: TaskStats;
  tasks: readonly Task[];
  now: Date;
}

export function buildBuddyBubble(options: BuddyBubbleOptions): string {
  const { mascotName, syncing, mode, connected, stats, tasks, now } = options;
  if (mode === 'live' && !connected) {
    return '核心服务还没连上呢… 我先休息一下，连接恢复后立刻帮你整理待办！';
  }
  if (syncing) {
    return '正在扫描微信群消息，帮你抓出新的 DDL 和待办，稍等一下下～';
  }
  const urgent = countUrgent(tasks, now);
  const next = pickNextUrgentTask(tasks, now);
  if (!next) {
    if (tasks.length === 0) return '还没有待办哦～ 在下方输入框写一条，或者点「立即同步」让我去群里帮你找！';
    return '全部待办都搞定啦！喝口水休息一下，我继续替你盯着群消息～';
  }
  const deadlinePart = next.deadline ? formatDeadline(next.deadline, now) : next.deadlineRaw;
  if (urgent.expired > 0) {
    return `有 ${urgent.expired} 件已经过期啦！先处理「${truncate(next.title, 18)}」吧，${mascotName}陪你一起清掉它！`;
  }
  if (urgent.advance > 0) {
    const rel = deadlinePart ? `（${deadlinePart}）` : '';
    return `还有 ${stats.todo} 件待办等你处理，最近一件：${truncate(next.title, 18)}${rel}，提前准备更从容！`;
  }
  return `还有 ${stats.todo} 件待办在排队，最近一件：${truncate(next.title, 20)}${deadlinePart ? `（${deadlinePart}）` : ''}，加油！`;
}

function truncate(text: string, max: number): string {
  const clean = text.replace(/\s+/g, ' ').trim();
  return clean.length > max ? `${clean.slice(0, max)}…` : clean;
}

export interface SyncTextOptions {
  syncing: boolean;
  progressMessage?: string;
  lastSyncSummary: {
    at: string;
    tasksCreated: number;
    mode: string;
    status?: string;
    sessionsFailed?: number;
    sessionsDeferred?: number;
    error?: string | null;
  } | null;
  healthLastSync: string | null;
  now: Date;
}

export function buildSyncText(options: SyncTextOptions): string {
  const { syncing, progressMessage, lastSyncSummary, healthLastSync, now } = options;
  if (syncing) return progressMessage || '正在同步微信群消息…';
  const at = lastSyncSummary?.at ?? healthLastSync;
  if (!at) return '尚未同步';
  const relative = formatRelativeTime(at, now);
  if (lastSyncSummary && lastSyncSummary.at === at) {
    const status = (lastSyncSummary.status ?? '').trim().toLowerCase();
    if (status === 'failed' || status === 'error' || (lastSyncSummary.error ?? '').trim() !== '') {
      return `上次同步失败 · ${relative}`;
    }
    const failed = lastSyncSummary.sessionsFailed ?? 0;
    const deferred = lastSyncSummary.sessionsDeferred ?? 0;
    if (failed > 0) {
      const deferredPart = deferred > 0 ? `，${deferred} 个待补扫` : '';
      return `上次同步 ${relative} · ${failed} 个会话失败${deferredPart}`;
    }
    if (deferred > 0) {
      return `上次同步 ${relative} · 新增 ${lastSyncSummary.tasksCreated} 条 · ${deferred} 个待补扫`;
    }
    return `上次同步 ${relative} · 新增 ${lastSyncSummary.tasksCreated} 条`;
  }
  return `上次同步 ${relative}`;
}

const BACKEND_LABELS: Record<string, string> = {
  ollama: 'Ollama',
  deepseek: 'DeepSeek',
  openai_compatible: 'OpenAI 兼容',
};

export function backendLabel(backend: string | null | undefined): string {
  if (!backend) return '未配置';
  return BACKEND_LABELS[backend] ?? backend;
}

/** Latest urgent task label for compact widgets. */
export function buildUrgentHint(tasks: readonly Task[], now: Date = new Date()): string {
  const next = pickNextUrgentTask(tasks, now);
  if (!next) return '暂无待办';
  const urgency = resolveUrgency(next, now);
  return urgency === 'expired' ? `已过期：${next.title}` : next.title;
}

export function buildChatGroups(tasks: readonly Task[]): ReturnType<typeof collectChatGroups> {
  return collectChatGroups(tasks);
}
