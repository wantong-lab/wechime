import { describe, expect, it } from 'vitest';
import type { Task } from '../api/types';
import {
  filterPaletteActions,
  fuzzySubsequence,
  parseQuickCreateQuery,
  searchPaletteTasks,
  taskMatchScore,
} from './palette';

function task(overrides: Partial<Task>): Task {
  return {
    id: 't1',
    title: '默认标题',
    detail: '',
    status: 'todo',
    priority: 'normal',
    platform: 'manual',
    chatId: null,
    chatName: null,
    senderName: null,
    deadline: null,
    deadlineRaw: null,
    leadDays: 0,
    leadDeadline: null,
    urgency: 'normal',
    createdAt: '2026-12-20T02:00:00.000Z',
    updatedAt: '2026-12-20T02:00:00.000Z',
    completedAt: null,
    ...overrides,
  };
}

const TASKS: Task[] = [
  task({
    id: 'a',
    title: '提交开题报告终稿',
    detail: '上传 PDF 到教务系统',
    platform: 'wechat',
    chatName: '研究生通知群',
    priority: 'high',
  }),
  task({
    id: 'b',
    title: '客户验收评审准备',
    detail: '检查演示环境与验收 Checklist',
    platform: 'wechat',
    chatName: '项目交付群',
  }),
  task({ id: 'c', title: '整理报销发票', detail: '差旅发票分类', priority: 'high' }),
  task({ id: 'd', title: '已经完成的任务', status: 'done' }),
  task({ id: 'e', title: '已忽略的任务', status: 'dismissed' }),
];

describe('parseQuickCreateQuery', () => {
  it('parses > title prefix and falls back to plain queries', () => {
    expect(parseQuickCreateQuery('> 买牛奶')).toEqual({ isQuickCreate: true, title: '买牛奶' });
    expect(parseQuickCreateQuery('  >  提交周报  ')).toEqual({ isQuickCreate: true, title: '提交周报' });
    expect(parseQuickCreateQuery('>')).toEqual({ isQuickCreate: true, title: '' });
    expect(parseQuickCreateQuery(' 报销 ')).toEqual({ isQuickCreate: false, title: '报销' });
    expect(parseQuickCreateQuery('')).toEqual({ isQuickCreate: false, title: '' });
  });
});

describe('fuzzy matching', () => {
  it('matches in-order subsequences case-insensitively', () => {
    expect(fuzzySubsequence('提交开题报告终稿', '开报')).toBe(true);
    expect(fuzzySubsequence('客户验收评审准备', '验评')).toBe(true);
    expect(fuzzySubsequence('Checklist Review', 'clz')).toBe(false);
    expect(fuzzySubsequence('Checklist Review', 'clst')).toBe(true);
    expect(fuzzySubsequence('abc', '')).toBe(true);
    expect(fuzzySubsequence('abc', 'd')).toBe(false);
  });

  it('scores title > chat > detail and supports fuzzy fallback', () => {
    const report = TASKS[0]!;
    const acceptance = TASKS[1]!;
    const invoice = TASKS[2]!;
    expect(taskMatchScore(report, '开题报告')).toBeGreaterThan(taskMatchScore(report, '教务'));
    expect(taskMatchScore(acceptance, '验收')).toBeGreaterThan(taskMatchScore(acceptance, '演示环境'));
    expect(taskMatchScore(report, '研究生通知群')).toBeGreaterThan(0);
    expect(taskMatchScore(report, '开报')).toBeGreaterThan(0);
    expect(taskMatchScore(report, '不相关')).toBe(0);
    expect(taskMatchScore(invoice, '')).toBe(1);
  });
});

describe('searchPaletteTasks', () => {
  it('shows active smart-sorted tasks for an empty query and excludes dismissed', () => {
    const results = searchPaletteTasks(TASKS, '');
    expect(results.map((item) => item.id)).not.toContain('e');
    expect(results.map((item) => item.id)).toContain('a');
    expect(results.length).toBeLessThanOrEqual(12);
    expect(searchPaletteTasks(TASKS, '', 2)).toHaveLength(2);
  });

  it('matches title, detail and chat name with substring and fuzzy queries', () => {
    expect(searchPaletteTasks(TASKS, '报销').map((item) => item.id)).toEqual(['c']);
    expect(searchPaletteTasks(TASKS, 'Checklist').map((item) => item.id)).toEqual(['b']);
    expect(searchPaletteTasks(TASKS, '研究生通知群').map((item) => item.id)).toEqual(['a']);
    expect(searchPaletteTasks(TASKS, '开报').map((item) => item.id)).toEqual(['a']);
    expect(searchPaletteTasks(TASKS, '完全不存在')).toEqual([]);
  });
});

describe('filterPaletteActions', () => {
  const actions = [
    { id: 'sync', label: '立即同步微信', hint: '增量扫描', keywords: 'sync' },
    { id: 'settings', label: '打开同步与 AI 设置', hint: '同步策略', keywords: 'settings 配置' },
    { id: 'float', label: '打开/隐藏置顶浮窗', hint: '切换浮窗', keywords: 'float 浮窗' },
  ];

  it('returns all actions for empty queries and filters by label, hint or keywords', () => {
    expect(filterPaletteActions(actions, '')).toHaveLength(3);
    expect(filterPaletteActions(actions, 'AI').map((item) => item.id)).toEqual(['settings']);
    expect(filterPaletteActions(actions, 'sync').map((item) => item.id)).toEqual(['sync']);
    expect(filterPaletteActions(actions, '浮窗').map((item) => item.id)).toEqual(['float']);
    expect(filterPaletteActions(actions, '配置').map((item) => item.id)).toEqual(['settings']);
    expect(filterPaletteActions(actions, 'zzz')).toEqual([]);
  });
});
