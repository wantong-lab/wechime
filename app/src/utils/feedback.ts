import type { DismissContextMessage, HealthResponse } from '../api/types';

export const DISMISS_REASON_MAX = 160;
export const DISMISS_KEYWORD_MAX = 64;
export const DISMISS_REASON_CHIPS = ['他人负责的分工', '无需我跟进', '纯背景/通知'] as const;

export function countCodePoints(value: string): number {
  return Array.from(value).length;
}

export function clampCodePoints(value: string, max: number): string {
  if (max <= 0) return '';
  const chars = Array.from(value);
  return chars.length <= max ? value : chars.slice(0, max).join('');
}

/** Append a quick-reason chip as a whole segment without overwriting existing text. */
export function appendReasonChip(current: string, chip: string, max = DISMISS_REASON_MAX): string {
  const existing = current;
  if (!chip) return existing;
  const segments = existing
    .split(/[；;，,、。.!！?？\n]/)
    .map((segment) => segment.trim())
    .filter(Boolean);
  if (segments.includes(chip)) return existing;
  if (!existing.trim()) {
    return countCodePoints(chip) <= max ? chip : existing;
  }
  const needsSeparator = !/[\s；;，,。.!！?？]$/.test(existing);
  const next = `${existing}${needsSeparator ? '；' : ''}${chip}`;
  if (countCodePoints(next) > max) return existing;
  return next;
}

export function supportsDismissFeedback(health: HealthResponse | null | undefined): boolean {
  const caps = health?.capabilities;
  if (!caps) return false;
  const feedback = Number(caps.dismiss_feedback ?? 0);
  const undo = Number(caps.dismiss_undo ?? 0);
  return Number.isFinite(feedback) && Number.isFinite(undo) && feedback >= 1 && undo >= 1;
}

export function contextStatusLabel(status: string): string {
  switch (status) {
    case 'captured':
      return '已含聊天片段';
    case 'anchor_missing':
      return '原消息未找到';
    case 'legacy_unverified':
      return '旧片段未确认';
    case 'unsupported':
      return '不支持关联';
    case 'unavailable':
    default:
      return '仅原因';
  }
}

export function contextRoleLabel(message: Pick<DismissContextMessage, 'role' | 'isSelf'>): string {
  if (message.isSelf || message.role === 'self') return '我';
  const match = /^other_(\d+)$/.exec(message.role);
  if (match) return `其他成员 ${match[1]}`;
  return message.role || '其他成员';
}

export function isZeroAnchor(item: { sourceSeq: number; sourceTime: number }): boolean {
  return Math.trunc(item.sourceSeq) === 0 && Math.trunc(item.sourceTime) === 0;
}

let requestSeq = 0;
export function makeRequestId(prefix = 'req'): string {
  requestSeq += 1;
  try {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
      return `${prefix}_${crypto.randomUUID()}`;
    }
  } catch {
    // fall through to timestamp-based id
  }
  return `${prefix}_${Date.now().toString(36)}_${requestSeq.toString(36)}_${Math.random().toString(36).slice(2, 8)}`;
}

export function epochSecondsToMs(seconds: number | null | undefined): number | null {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds) || seconds <= 0) return null;
  return seconds > 1e12 ? seconds : seconds * 1000;
}
