const DAY_MS = 24 * 60 * 60 * 1000;

function pad2(value: number): string {
  return String(value).padStart(2, '0');
}

export function toDate(value: string | number | Date | null | undefined): Date | null {
  if (value === null || value === undefined) return null;
  const date = value instanceof Date ? new Date(value.getTime()) : new Date(value);
  return Number.isNaN(date.getTime()) ? null : date;
}

export function startOfLocalDay(date: Date): number {
  return new Date(date.getFullYear(), date.getMonth(), date.getDate()).getTime();
}

/** "22:48" — live clock for status bars. */
export function formatClock(date: Date): string {
  return `${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

/** "12-23 22:48" — compact date-time for logs. */
export function formatDateTime(value: string | number | Date | null | undefined): string {
  const date = toDate(value);
  if (!date) return '—';
  return `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

function timePart(date: Date): string {
  return `${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

/**
 * Friendly Chinese deadline formatting:
 * "今天 18:00" / "明天 09:00" / "昨天 18:00" / "12-25 18:00" / "2027-01-02 18:00".
 */
export function formatDeadline(value: string | number | Date | null | undefined, now: Date = new Date()): string {
  const date = toDate(value);
  if (!date) return '未设置';
  const dayDiff = Math.round((startOfLocalDay(date) - startOfLocalDay(now)) / DAY_MS);
  if (dayDiff === 0) return `今天 ${timePart(date)}`;
  if (dayDiff === 1) return `明天 ${timePart(date)}`;
  if (dayDiff === -1) return `昨天 ${timePart(date)}`;
  if (dayDiff === 2) return `后天 ${timePart(date)}`;
  if (dayDiff === -2) return `前天 ${timePart(date)}`;
  if (date.getFullYear() === now.getFullYear()) {
    return `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${timePart(date)}`;
  }
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ${timePart(date)}`;
}

/** Human duration used for countdown / overdue pills. */
export function humanDuration(ms: number): string {
  const abs = Math.max(0, Math.round(ms));
  const minute = 60_000;
  const hour = 60 * minute;
  const day = 24 * hour;
  if (abs < minute) return '不到 1 分钟';
  if (abs < hour) return `${Math.floor(abs / minute)} 分钟`;
  if (abs < day) {
    const hours = Math.floor(abs / hour);
    const minutes = Math.floor((abs % hour) / minute);
    return hours < 6 && minutes > 0 ? `${hours} 小时 ${minutes} 分` : `${hours} 小时`;
  }
  const days = Math.floor(abs / day);
  const remHours = Math.floor((abs % day) / hour);
  return remHours > 0 && days < 14 ? `${days} 天 ${remHours} 小时` : `${days} 天`;
}

/** "还有 2 小时" / "已过期 3 小时" for a deadline. */
export function formatDeadlineRelative(value: string | number | Date | null | undefined, now: Date = new Date()): string {
  const date = toDate(value);
  if (!date) return '';
  const diff = date.getTime() - now.getTime();
  return diff >= 0 ? `还剩 ${humanDuration(diff)}` : `已过期 ${humanDuration(-diff)}`;
}

/** "刚刚" / "5 分钟前" / "2 小时前" / "3 天前" for past instants (e.g. last sync). */
export function formatRelativeTime(value: string | number | Date | null | undefined, now: Date = new Date()): string {
  const date = toDate(value);
  if (!date) return '尚未同步';
  const diff = now.getTime() - date.getTime();
  if (diff < 0) {
    const future = -diff;
    // Small clock skew between client tick and server timestamp: treat as "just now".
    return future < 60_000 ? '刚刚' : `${humanDuration(future)}后`;
  }
  if (diff < 45_000) return '刚刚';
  if (diff < 3_600_000) return `${Math.max(1, Math.floor(diff / 60_000))} 分钟前`;
  if (diff < DAY_MS) return `${Math.floor(diff / 3_600_000)} 小时前`;
  return `${Math.floor(diff / DAY_MS)} 天前`;
}

/**
 * "18:00:00" — classic QQ chat transcript timestamp for context messages.
 * Prefers `timeIso` (rendered in the local timezone) and falls back to epoch seconds.
 */
export function formatContextTime(message: { timeIso?: string | null; time?: number | null }): string {
  const fromIso = toDate(message.timeIso ?? null);
  if (fromIso) return `${pad2(fromIso.getHours())}:${pad2(fromIso.getMinutes())}:${pad2(fromIso.getSeconds())}`;
  if (typeof message.time === 'number' && Number.isFinite(message.time)) {
    const ms = message.time < 1e12 ? message.time * 1000 : message.time;
    const date = new Date(ms);
    if (!Number.isNaN(date.getTime())) {
      return `${pad2(date.getHours())}:${pad2(date.getMinutes())}:${pad2(date.getSeconds())}`;
    }
  }
  return '--:--:--';
}

/** "提前 7 天" or "已过期" style lead-time chip label. */
export function formatLeadDays(leadDays: number): string {
  if (!Number.isFinite(leadDays) || leadDays <= 0) return '';
  return `提前 ${Math.round(leadDays)} 天`;
}

/** Local HH:MM for a Date, used for subtle birthday/date copy. */
export function formatMonthDay(date: Date): string {
  return `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`;
}

/**
 * Mask an account wxid for display (never show a full personal wxid).
 * Already-masked values (containing "*") are returned untouched.
 */
export function maskWxid(wxid: string): string {
  const value = (wxid ?? '').trim();
  if (!value) return '未登录';
  if (value.includes('*') || value.includes('•')) return value;
  if (value.length <= 6) return `${value.slice(0, 1)}***`;
  return `${value.slice(0, 6)}****${value.slice(-2)}`;
}

export function formatLatency(ms: number | null): string {
  if (ms === null || !Number.isFinite(ms)) return '—';
  if (ms < 1000) return `${Math.round(ms)} ms`;
  return `${(ms / 1000).toFixed(1)} s`;
}

/** 86 -> "86%". */
export function formatPercent(value: number): string {
  if (!Number.isFinite(value)) return '0%';
  return `${Math.round(Math.max(0, Math.min(100, value)))}%`;
}
