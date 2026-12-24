import { describe, expect, it } from 'vitest';
import {
  formatClock,
  formatContextTime,
  formatDateTime,
  formatDeadline,
  formatDeadlineRelative,
  formatLatency,
  formatLeadDays,
  formatPercent,
  formatRelativeTime,
  humanDuration,
  maskWxid,
} from './format';

const NOW = new Date(2026, 11, 23, 10, 0, 0); // local 2026-12-23 10:00

describe('deadline formatting', () => {
  it('formats relative day names and clock time', () => {
    expect(formatDeadline(new Date(2026, 11, 23, 18, 0), NOW)).toBe('今天 18:00');
    expect(formatDeadline(new Date(2026, 11, 24, 9, 5), NOW)).toBe('明天 09:05');
    expect(formatDeadline(new Date(2026, 11, 22, 18, 0), NOW)).toBe('昨天 18:00');
    expect(formatDeadline(new Date(2026, 11, 25, 12, 0), NOW)).toBe('后天 12:00');
    expect(formatDeadline(new Date(2026, 11, 28, 10, 0), NOW)).toBe('12-28 10:00');
    expect(formatDeadline(new Date(2027, 0, 5, 20, 0), NOW)).toBe('2027-01-05 20:00');
  });

  it('handles missing / invalid dates', () => {
    expect(formatDeadline(null, NOW)).toBe('未设置');
    expect(formatDeadline('not-a-date', NOW)).toBe('未设置');
  });

  it('formats relative countdowns', () => {
    expect(formatDeadlineRelative(new Date(2026, 11, 23, 12, 0), NOW)).toBe('还剩 2 小时');
    expect(formatDeadlineRelative(new Date(2026, 11, 22, 7, 0), NOW)).toBe('已过期 1 天 3 小时');
    expect(formatDeadlineRelative(null, NOW)).toBe('');
  });

  it('humanizes durations', () => {
    expect(humanDuration(30_000)).toBe('不到 1 分钟');
    expect(humanDuration(5 * 60_000)).toBe('5 分钟');
    expect(humanDuration(2 * 3_600_000)).toBe('2 小时');
    expect(humanDuration(3 * 3_600_000 + 20 * 60_000)).toBe('3 小时 20 分');
    expect(humanDuration(2 * 86_400_000 + 3 * 3_600_000)).toBe('2 天 3 小时');
    expect(humanDuration(20 * 86_400_000)).toBe('20 天');
  });
});

describe('relative timestamps', () => {
  it('formats past instants', () => {
    const at = (deltaMs: number) => new Date(NOW.getTime() - deltaMs);
    expect(formatRelativeTime(at(10_000), NOW)).toBe('刚刚');
    expect(formatRelativeTime(at(5 * 60_000), NOW)).toBe('5 分钟前');
    expect(formatRelativeTime(at(3 * 3_600_000), NOW)).toBe('3 小时前');
    expect(formatRelativeTime(at(2 * 86_400_000), NOW)).toBe('2 天前');
    expect(formatRelativeTime(null, NOW)).toBe('尚未同步');
  });

  it('treats small clock skew as just now and future instants as later', () => {
    expect(formatRelativeTime(new Date(NOW.getTime() + 15_000), NOW)).toBe('刚刚');
    expect(formatRelativeTime(new Date(NOW.getTime() + 2 * 3_600_000), NOW)).toBe('2 小时后');
  });
});

describe('misc formatters', () => {
  it('formats clock and date-time', () => {
    expect(formatClock(new Date(2026, 11, 23, 7, 5))).toBe('07:05');
    expect(formatClock(new Date(2026, 11, 23, 22, 48))).toBe('22:48');
    expect(formatDateTime(new Date(2026, 11, 23, 9, 4))).toBe('12-23 09:04');
    expect(formatDateTime(null)).toBe('—');
  });

  it('formats lead days, latency and percent', () => {
    expect(formatLeadDays(7)).toBe('提前 7 天');
    expect(formatLeadDays(0)).toBe('');
    expect(formatLatency(142)).toBe('142 ms');
    expect(formatLatency(1234)).toBe('1.2 s');
    expect(formatLatency(null)).toBe('—');
    expect(formatPercent(66.6)).toBe('67%');
    expect(formatPercent(140)).toBe('100%');
    expect(formatPercent(Number.NaN)).toBe('0%');
  });

  it('masks wxid values and leaves already-masked values untouched', () => {
    expect(maskWxid('wxid_abcdefgh1234')).toBe('wxid_a****34');
    expect(maskWxid('wxid_dm****mock')).toBe('wxid_dm****mock');
    expect(maskWxid('')).toBe('未登录');
    expect(maskWxid('abc')).toBe('a***');
  });

  it('formats chat context timestamps as HH:MM:SS with epoch fallback', () => {
    const iso = new Date(2026, 11, 23, 18, 0, 0).toISOString();
    expect(formatContextTime({ timeIso: iso, time: 1798020000 })).toBe('18:00:00');
    const epoch = Math.floor(new Date(2026, 11, 23, 18, 1, 5).getTime() / 1000);
    expect(formatContextTime({ timeIso: null, time: epoch })).toBe('18:01:05');
    expect(formatContextTime({ timeIso: 'not-a-date', time: epoch })).toBe('18:01:05');
    expect(formatContextTime({})).toBe('--:--:--');
  });
});
