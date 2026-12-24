import { describe, expect, it } from 'vitest';
import type { WechatSession } from '../api/types';
import {
  filterWechatSessions,
  parseSessionList,
  toggleIgnoreSession,
  toggleWatchSession,
  uniqueSessionNames,
} from './sessions';

const SESSIONS: WechatSession[] = [
  { talker: '1@chatroom', name: '项目交付群', isGroup: true, unread: 2, lastTime: 100, lastTimeIso: null },
  { talker: 'wxid_a', name: '张师兄', isGroup: false, unread: 0, lastTime: 90, lastTimeIso: null },
  { talker: '2@chatroom', name: '实验室周会群', isGroup: true, unread: 0, lastTime: 80, lastTimeIso: null },
];

describe('session list parsing', () => {
  it('splits on newlines/commas, trims, drops blanks and dedupes', () => {
    expect(parseSessionList('项目交付群\n实验室周会群')).toEqual(['项目交付群', '实验室周会群']);
    expect(parseSessionList(' 群A , 群B，群A\n\n  ')).toEqual(['群A', '群B']);
    expect(uniqueSessionNames([' a ', 'a', '', 'b'])).toEqual(['a', 'b']);
    expect(parseSessionList('')).toEqual([]);
  });
});

describe('watch / ignore mutual exclusion', () => {
  it('adding to watch removes from ignore', () => {
    expect(toggleWatchSession([], ['项目交付群'], '项目交付群')).toEqual({
      watch: ['项目交付群'],
      ignore: [],
    });
    expect(toggleWatchSession(['群A'], ['项目交付群', '群B'], '项目交付群')).toEqual({
      watch: ['群A', '项目交付群'],
      ignore: ['群B'],
    });
  });

  it('toggling an already watched session removes it', () => {
    expect(toggleWatchSession(['群A', '群B'], ['群C'], '群B')).toEqual({
      watch: ['群A'],
      ignore: ['群C'],
    });
  });

  it('adding to ignore removes from watch', () => {
    expect(toggleIgnoreSession(['项目交付群', '群A'], [], '项目交付群')).toEqual({
      watch: ['群A'],
      ignore: ['项目交付群'],
    });
    expect(toggleIgnoreSession([], ['群A'], '群B')).toEqual({
      watch: [],
      ignore: ['群A', '群B'],
    });
  });

  it('toggling an already ignored session removes it', () => {
    expect(toggleIgnoreSession(['群A'], ['群B', '群C'], '群B')).toEqual({
      watch: ['群A'],
      ignore: ['群C'],
    });
  });

  it('ignores blank names safely', () => {
    expect(toggleWatchSession(['群A'], ['群B'], '   ')).toEqual({ watch: ['群A'], ignore: ['群B'] });
    expect(toggleIgnoreSession(['群A'], ['群B'], '')).toEqual({ watch: ['群A'], ignore: ['群B'] });
  });
});

describe('filterWechatSessions', () => {
  it('filters by query over name and talker and by groups-only', () => {
    expect(filterWechatSessions(SESSIONS, '', false)).toHaveLength(3);
    expect(filterWechatSessions(SESSIONS, '', true).map((s) => s.name)).toEqual(['项目交付群', '实验室周会群']);
    expect(filterWechatSessions(SESSIONS, '周会', false).map((s) => s.name)).toEqual(['实验室周会群']);
    expect(filterWechatSessions(SESSIONS, 'WXID_A', false).map((s) => s.name)).toEqual(['张师兄']);
    expect(filterWechatSessions(SESSIONS, '群', true).map((s) => s.name)).toEqual(['项目交付群', '实验室周会群']);
    expect(filterWechatSessions(SESSIONS, '不存在', false)).toEqual([]);
  });
});
