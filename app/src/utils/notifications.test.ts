import { afterEach, describe, expect, it, vi } from 'vitest';
import type { SyncAlertTask } from '../api/types';
import { buildSyncAlertNotification, notifyDesktop, setDesktopNotifier } from './notifications';

function alert(overrides: Partial<SyncAlertTask> = {}): SyncAlertTask {
  return {
    id: 't1',
    title: '提交开题报告终稿',
    priority: 'high',
    deadline: '明天 18:00',
    advanceBucket: 'advance',
    advanceBadge: '提前 7 天',
    sourceTalkerName: '研究生通知群',
    ...overrides,
  };
}

afterEach(() => {
  setDesktopNotifier(null);
});

describe('buildSyncAlertNotification', () => {
  it('builds a concise single-burst summary with the top task', () => {
    expect(buildSyncAlertNotification([])).toEqual({ title: '', body: '' });
    const single = buildSyncAlertNotification([alert()]);
    expect(single.title).toBe('发现 1 条高优/临期微信待办');
    expect(single.body).toContain('提交开题报告终稿');
    expect(single.body).toContain('研究生通知群');
    expect(single.body).toContain('明天 18:00');

    const multi = buildSyncAlertNotification([
      alert(),
      alert({ id: 't2', title: '客户验收评审', sourceTalkerName: '项目交付群', deadline: '周五 10:00' }),
    ]);
    expect(multi.title).toBe('发现 2 条高优/临期微信待办');
    expect(multi.body).toContain('提交开题报告终稿');
    expect(multi.body).toContain('等 2 条');
    expect(multi.body).not.toContain('客户验收评审');
  });

  it('collapses whitespace and omits missing optional fields', () => {
    const compact = buildSyncAlertNotification([
      alert({ title: '  多行\n标题  ', sourceTalkerName: '', deadline: '' }),
    ]);
    expect(compact.body).toBe('多行 标题');
  });
});

describe('notifyDesktop', () => {
  it('is a safe no-op outside Tauri', async () => {
    await expect(notifyDesktop('标题', '正文')).resolves.toBe(false);
  });

  it('supports overriding the desktop transport for tests/preview', async () => {
    const fake = vi.fn().mockResolvedValue(true);
    setDesktopNotifier(fake);
    await expect(notifyDesktop('发现 1 条高优/临期微信待办', '正文')).resolves.toBe(true);
    expect(fake).toHaveBeenCalledWith('发现 1 条高优/临期微信待办', '正文');
    setDesktopNotifier(null);
    await expect(notifyDesktop('标题', '正文')).resolves.toBe(false);
  });

  it('swallows transport failures', async () => {
    setDesktopNotifier(() => Promise.reject(new Error('boom')));
    await expect(notifyDesktop('标题', '正文')).resolves.toBe(false);
  });
});
