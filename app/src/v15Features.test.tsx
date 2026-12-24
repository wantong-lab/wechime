import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { CoreApiError, TauriCoreClient } from './api/client';
import { MockCoreClient } from './api/mock';
import { normalizeChatHistory, normalizeChatSearch, normalizeConfig } from './api/normalize';
import { setActiveProvider } from './api/runtime';
import type { ChatSearchResultItem, InvokeFn } from './api/types';
import {
  chatSearchRangeStart,
  highlightChatSearchText,
  localDateKey,
} from './components/chat/ChatSearchModal';
import { TaskContextModal, clearWechatImageCache } from './components/context/TaskContextModal';
import { resetAppStore, useAppStore, type RouteName } from './stores/appStore';

function installFastMock(): MockCoreClient {
  const client = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: false, broadcast: false });
  setActiveProvider({
    mode: 'mock',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  });
  return client;
}

function setHash(route: RouteName): void {
  window.location.hash = `#/${route}`;
}

function renderRoute(route: RouteName) {
  setHash(route);
  useAppStore.getState().setRoute(route);
  return render(<App />);
}

async function bootMain(): Promise<{ client: MockCoreClient; container: HTMLElement }> {
  const client = installFastMock();
  const { container } = renderRoute('main');
  await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
  return { client, container };
}

function searchResultItem(overrides: Partial<ChatSearchResultItem> = {}): ChatSearchResultItem {
  return {
    talker: '234567@chatroom',
    talkerName: '项目交付群',
    isGroup: true,
    seq: 1001,
    time: 1798012800,
    timeIso: '2026-12-24T02:00:00.000Z',
    sender: 'wxid_chen',
    senderName: '陈经理',
    isSelf: false,
    content: '验收通知',
    ...overrides,
  };
}

beforeEach(() => {
  resetAppStore();
  clearWechatImageCache();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
  installFastMock();
});

describe('v1.5 attachmentExtractEnabled config, mock persistence & SettingsTab toggle', () => {
  it('normalizes attachment_extract_enabled with safe default true', () => {
    expect(normalizeConfig({}).attachmentExtractEnabled).toBe(true);
    expect(normalizeConfig({ attachment_extract_enabled: false }).attachmentExtractEnabled).toBe(false);
    expect(normalizeConfig({ attachmentExtractEnabled: true }).attachmentExtractEnabled).toBe(true);
    expect(normalizeConfig({ attachment_extract_enabled: 0 }).attachmentExtractEnabled).toBe(false);
    expect(normalizeConfig({ attachment_extract_enabled: 'false' }).attachmentExtractEnabled).toBe(false);
    expect(normalizeConfig({ attachment_extract_enabled: 'off' }).attachmentExtractEnabled).toBe(false);
    expect(normalizeConfig({ attachment_extract_enabled: 1 }).attachmentExtractEnabled).toBe(true);
  });

  it('MockCoreClient persists attachmentExtractEnabled across updateConfig and localStorage reload', async () => {
    const first = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    expect((await first.getConfig()).attachmentExtractEnabled).toBe(true);
    const updated = await first.updateConfig({ attachment_extract_enabled: false });
    expect(updated.attachmentExtractEnabled).toBe(false);
    expect((await first.getConfig()).attachmentExtractEnabled).toBe(false);
    first.dispose();

    const second = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    expect((await second.getConfig()).attachmentExtractEnabled).toBe(false);
    expect(localStorage.getItem('wx-todo-studio:mock:v2') ?? '').toContain('"attachmentExtractEnabled":false');
    second.dispose();
  });

  it('TauriCoreClient sends attachment_extract_enabled and chat search/history queries over the UDS contract', async () => {
    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      const path = String(args?.path ?? '');
      if (path === '/v1/config') return { attachment_extract_enabled: false } as T;
      if (path.startsWith('/v1/chat/search')) {
        return {
          available: true,
          reason: '',
          total_matched: 1,
          truncated: false,
          results: [
            {
              talker: '234567@chatroom',
              talker_name: '项目交付群',
              is_group: true,
              seq: 42,
              time: 1798012800,
              sender: 'wxid_chen',
              sender_name: '陈经理',
              is_self: false,
              content: '客户验收评审',
              msg_type: 49,
              app_msg_type: 57,
              quote: { refer_sender: '王同学', refer_content: '引用内容' },
            },
          ],
        } as T;
      }
      if (path.startsWith('/v1/chat/history')) {
        return {
          available: true,
          reason: '',
          talker: '234567@chatroom',
          talker_name: '项目交付群',
          is_group: true,
          messages: [
            {
              seq: 42,
              time: 1798012800,
              sender: 'wxid_chen',
              sender_name: '陈经理',
              content: '客户验收评审',
              is_anchor: true,
              quote: { refer_sender: '王同学', refer_content: '引用内容' },
            },
          ],
        } as T;
      }
      return {} as T;
    };
    const client = new TauriCoreClient(invoke);

    const saved = await client.updateConfig({ attachment_extract_enabled: false });
    expect(saved.attachmentExtractEnabled).toBe(false);
    expect(calls.find((call) => call.args?.method === 'PUT')).toEqual({
      cmd: 'core_request',
      args: { method: 'PUT', path: '/v1/config', body: { attachment_extract_enabled: false } },
    });

    const search = await client.searchChat({
      q: ' 验收 ',
      talker: ' 234567@chatroom ',
      start: '2026-12-18',
      limit: 999,
    });
    const searchPath = String(calls.at(-1)?.args?.path ?? '');
    expect(calls.at(-1)?.args?.method).toBe('GET');
    expect(searchPath.startsWith('/v1/chat/search?')).toBe(true);
    const searchQuery = new URLSearchParams(searchPath.split('?')[1] ?? '');
    expect(searchQuery.get('q')).toBe('验收');
    expect(searchQuery.get('talker')).toBe('234567@chatroom');
    expect(searchQuery.get('start')).toBe('2026-12-18');
    expect(searchQuery.get('limit')).toBe('200');
    expect(searchQuery.get('sender')).toBeNull();
    expect(searchQuery.get('end')).toBeNull();
    expect(search).toMatchObject({ available: true, totalMatched: 1, truncated: false });
    expect(search.results[0]).toMatchObject({
      talker: '234567@chatroom',
      talkerName: '项目交付群',
      isGroup: true,
      seq: 42,
      content: '客户验收评审',
      msgType: 49,
      appMsgType: 57,
      quote: { referSender: '王同学', referContent: '引用内容' },
    });
    expect(search.results[0]?.timeIso).toBe(new Date(1798012800 * 1000).toISOString());

    const history = await client.getChatHistory({
      talker: '234567@chatroom',
      anchorSeq: 42,
      before: 8,
      after: 8,
    });
    const historyPath = String(calls.at(-1)?.args?.path ?? '');
    expect(historyPath.startsWith('/v1/chat/history?')).toBe(true);
    const historyQuery = new URLSearchParams(historyPath.split('?')[1] ?? '');
    expect(historyQuery.get('talker')).toBe('234567@chatroom');
    expect(historyQuery.get('anchor_seq')).toBe('42');
    expect(historyQuery.get('before')).toBe('8');
    expect(historyQuery.get('after')).toBe('8');
    expect(history).toMatchObject({
      available: true,
      talker: '234567@chatroom',
      talkerName: '项目交付群',
      isGroup: true,
    });
    expect(history.messages[0]).toMatchObject({
      seq: 42,
      content: '客户验收评审',
      isAnchor: true,
      quote: { referSender: '王同学', referContent: '引用内容' },
    });
  });

  it('AI 引擎 tab wires 解析文档附件 in the merged media section through dirty tracking, reset and save', async () => {
    const { client, container } = await bootMain();
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);

    expect(screen.getByText('媒体内容识别')).toBeTruthy();
    expect(screen.getByText('解析文档附件')).toBeTruthy();
    expect(screen.queryByText('附件正文抽取')).toBeNull();
    const initialToggle = screen.getByRole('switch', { name: '解析文档附件' });
    expect(initialToggle.getAttribute('aria-checked')).toBe('true');
    // Vision stays off by default, so its dependent inputs stay hidden.
    expect(screen.getByRole('switch', { name: '识别聊天图片' }).getAttribute('aria-checked')).toBe('false');
    expect(screen.queryByLabelText('独立识图模型')).toBeNull();
    expect(screen.queryByLabelText('单次同步最多识图数')).toBeNull();
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // Toggle off makes the form dirty; 还原修改 restores the saved value.
    fireEvent.click(initialToggle);
    expect(screen.getByRole('switch', { name: '解析文档附件' }).getAttribute('aria-checked')).toBe('false');
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '还原修改' }));
    await waitFor(() =>
      expect(screen.getByRole('switch', { name: '解析文档附件' }).getAttribute('aria-checked')).toBe('true'),
    );
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // Toggle off and save → persists attachment_extract_enabled: false.
    fireEvent.click(screen.getByRole('switch', { name: '解析文档附件' }));
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.attachmentExtractEnabled).toBe(false));
    expect((await client.getConfig()).attachmentExtractEnabled).toBe(false);
    await waitFor(() => expect(screen.queryByText('● 有未保存的修改')).toBeNull());
    expect(screen.getByRole('switch', { name: '解析文档附件' }).getAttribute('aria-checked')).toBe('false');

    // Turn back on and save → persists true; vision inputs remain hidden.
    fireEvent.click(screen.getByRole('switch', { name: '解析文档附件' }));
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.attachmentExtractEnabled).toBe(true));
    expect((await client.getConfig()).attachmentExtractEnabled).toBe(true);
    expect(screen.queryByLabelText('独立识图模型')).toBeNull();
  });
});

describe('v1.5 chat search & history normalize helpers', () => {
  it('normalizes search responses with snake/camel aliases, structured items and safe defaults', () => {
    const response = normalizeChatSearch({
      available: false,
      reason: '尚未解密',
      total_matched: '12',
      is_truncated: true,
      results: [
        {
          talker: '234567@chatroom',
          talker_name: '项目交付群',
          seq: '42',
          time: 1798012800,
          sender: 'wxid_chen',
          sender_name: '陈经理',
          content: '客户验收评审',
          msg_type: 49,
          app_msg_type: 6,
          image_id: 'abc',
          image_available: 1,
          quote: { refer_sender: '王同学', refer_content: '好的' },
          attachment: { file_name: '验收清单.pdf', file_ext: '.pdf', file_size: '1024' },
          card: { kind: 'miniprogram', title: '小程序标题', description: '描述', app_name: '助手' },
        },
        {
          talker: 'wxid_zhang',
          talkerName: '张师兄',
          isGroup: false,
          seq: 7,
          sender: 'self',
          senderName: '我',
          isSelf: true,
          content: '收到',
        },
      ],
    });
    expect(response).toMatchObject({ available: false, reason: '尚未解密', totalMatched: 12, truncated: true });
    expect(response.results).toHaveLength(2);
    expect(response.results[0]).toMatchObject({
      talker: '234567@chatroom',
      talkerName: '项目交付群',
      isGroup: true,
      seq: 42,
      time: 1798012800,
      sender: 'wxid_chen',
      senderName: '陈经理',
      isSelf: false,
      content: '客户验收评审',
      msgType: 49,
      appMsgType: 6,
      imageId: 'abc',
      imageAvailable: true,
      quote: { referSender: '王同学', referContent: '好的' },
      attachment: { fileName: '验收清单.pdf', fileExt: 'pdf', fileSize: 1024 },
      card: { kind: 'miniprogram', title: '小程序标题', description: '描述', appName: '助手' },
    });
    expect(response.results[0]?.timeIso).toBe(new Date(1798012800 * 1000).toISOString());
    expect(response.results[1]).toMatchObject({
      talkerName: '张师兄',
      isGroup: false,
      seq: 7,
      isSelf: true,
      content: '收到',
    });
    expect(response.results[1]).not.toHaveProperty('quote');
    expect(response.results[1]).not.toHaveProperty('attachment');
    expect(response.results[1]).not.toHaveProperty('card');

    const defaults = normalizeChatSearch({ results: [{ talker: 'a', content: 'x' }] });
    expect(defaults).toMatchObject({ available: true, reason: '', totalMatched: 1, truncated: false });
    expect(normalizeChatSearch(null)).toEqual({
      available: true,
      reason: '',
      totalMatched: 0,
      truncated: false,
      results: [],
    });
    expect(normalizeChatSearch([{ talker: 'g@chatroom', content: 'hi' }]).results[0]?.isGroup).toBe(true);
  });

  it('normalizes chat history responses and message anchors', () => {
    const history = normalizeChatHistory({
      available: true,
      talker: 'wxid_zhang',
      talker_name: '张师兄',
      is_group: false,
      messages: [
        {
          seq: 5,
          time: 1798012800,
          sender: 'wxid_zhang',
          sender_name: '张师兄',
          content: '记得带实验记录本',
          is_anchor: true,
        },
        {
          seq: 6,
          time: 1798012860,
          sender: 'self',
          sender_name: '我',
          content: '收到',
          is_self: true,
          msg_type: 49,
          app_msg_type: 57,
          quote: { refer_sender: '张师兄', refer_content: '记得带实验记录本' },
        },
      ],
    });
    expect(history).toMatchObject({
      available: true,
      reason: '',
      talker: 'wxid_zhang',
      talkerName: '张师兄',
      isGroup: false,
    });
    expect(history.messages[0]).toMatchObject({ seq: 5, isAnchor: true, content: '记得带实验记录本' });
    expect(history.messages[1]).toMatchObject({ seq: 6, isSelf: true, msgType: 49, appMsgType: 57 });
    expect(normalizeChatHistory({ talker: '9@chatroom' }).isGroup).toBe(true);
    expect(normalizeChatHistory({ available: false, reason: '离线', talker: 'x' })).toMatchObject({
      available: false,
      reason: '离线',
      messages: [],
    });
  });
});

describe('v1.5 MockCoreClient chat search & history', () => {
  const fixedNow = new Date(2026, 11, 24, 12, 0, 0);

  it('searches mock transcripts with q, talker, sender, date ranges and truncation', async () => {
    const mock = new MockCoreClient({ now: fixedNow, latencyMs: 0, persist: false, broadcast: false });
    try {
      expect(localDateKey(fixedNow)).toBe('2026-12-24');
      expect(chatSearchRangeStart('all', fixedNow)).toBeUndefined();
      expect(chatSearchRangeStart('today', fixedNow)).toBe('2026-12-24');
      expect(chatSearchRangeStart('7d', fixedNow)).toBe('2026-12-18');
      expect(chatSearchRangeStart('30d', fixedNow)).toBe('2026-11-25');

      const byKeyword = await mock.searchChat({ q: ' 验收 ', talker: '项目交付', limit: 100 });
      expect(byKeyword.available).toBe(true);
      expect(byKeyword.totalMatched).toBe(6);
      expect(byKeyword.truncated).toBe(false);
      expect(byKeyword.results.every((item) => item.talker === '234567@chatroom')).toBe(true);
      expect(byKeyword.results.every((item) => item.talkerName === '项目交付群')).toBe(true);
      expect(byKeyword.results[0]?.attachment?.fileName).toBe('验收演示环境Checklist.pdf');
      expect(byKeyword.results.some((item) => item.quote?.referSender === '陈经理')).toBe(true);
      expect(byKeyword.results.some((item) => item.card?.kind === 'link')).toBe(true);
      // Newest-first ordering.
      const times = byKeyword.results.map((item) => item.time ?? 0);
      expect([...times].sort((a, b) => b - a)).toEqual(times);

      const fullGroup = await mock.searchChat({ talker: '项目交付群', limit: 100 });
      expect(fullGroup.totalMatched).toBe(11);
      expect(fullGroup.results.some((item) => item.msgType === 3 && item.imageId && item.imageAvailable)).toBe(true);

      const today = await mock.searchChat({
        talker: '项目交付群',
        start: chatSearchRangeStart('today', fixedNow),
        limit: 100,
      });
      expect(today.totalMatched).toBe(3);
      const last7 = await mock.searchChat({
        talker: '项目交付群',
        start: chatSearchRangeStart('7d', fixedNow),
        limit: 100,
      });
      expect(last7.totalMatched).toBe(8);
      const last30 = await mock.searchChat({
        talker: '项目交付群',
        start: chatSearchRangeStart('30d', fixedNow),
        limit: 100,
      });
      expect(last30.totalMatched).toBe(10);
      const beforeDate = await mock.searchChat({ talker: '项目交付群', end: '2026-12-17', limit: 100 });
      expect(beforeDate.totalMatched).toBe(3);

      const bySender = await mock.searchChat({ q: '验收', talker: '项目交付', sender: '陈经理', limit: 100 });
      expect(bySender.totalMatched).toBe(4);
      expect(bySender.results.every((item) => item.senderName === '陈经理')).toBe(true);
      const bySenderId = await mock.searchChat({ q: '验收', talker: '项目交付', sender: 'wxid_chen', limit: 100 });
      expect(bySenderId.totalMatched).toBe(4);
      // Sender filter without a talker spans every group and private chat.
      const bySenderGlobal = await mock.searchChat({ q: '验收', sender: '陈经理', limit: 100 });
      expect(bySenderGlobal.totalMatched).toBe(6);
      expect(bySenderGlobal.results.some((item) => item.talker === 'wxid_chen' && !item.isGroup)).toBe(true);

      const selfHit = await mock.searchChat({ q: '记到待办', talker: '研究生通知', limit: 100 });
      expect(selfHit.totalMatched).toBe(1);
      expect(selfHit.results[0]).toMatchObject({ isSelf: true, senderName: '我' });

      const truncated = await mock.searchChat({ talker: '项目交付群', limit: 2 });
      expect(truncated.totalMatched).toBe(11);
      expect(truncated.truncated).toBe(true);
      expect(truncated.results).toHaveLength(2);

      const noMatch = await mock.searchChat({ q: '完全不存在的内容', limit: 50 });
      expect(noMatch).toMatchObject({ available: true, totalMatched: 0, truncated: false, results: [] });

      const internals = mock as unknown as { decryptedDbs: number };
      internals.decryptedDbs = 0;
      const unavailable = await mock.searchChat({ q: '验收' });
      expect(unavailable.available).toBe(false);
      expect(unavailable.reason).toContain('尚未解密');
      expect(unavailable.results).toEqual([]);
    } finally {
      mock.dispose();
    }
  });

  it('builds anchored history windows from search seqs with structured blocks and graceful fallbacks', async () => {
    const mock = new MockCoreClient({ now: fixedNow, latencyMs: 0, persist: false, broadcast: false });
    try {
      const search = await mock.searchChat({ q: '验收演示环境Checklist', talker: '项目交付' });
      expect(search.results).toHaveLength(1);
      const hit = search.results[0]!;

      const history = await mock.getChatHistory({
        talker: hit.talker,
        anchorSeq: hit.seq,
        before: 8,
        after: 8,
      });
      expect(history).toMatchObject({
        available: true,
        talker: '234567@chatroom',
        talkerName: '项目交付群',
        isGroup: true,
      });
      expect(history.messages.filter((message) => message.isAnchor)).toHaveLength(1);
      const anchor = history.messages.find((message) => message.seq === hit.seq);
      expect(anchor?.isAnchor).toBe(true);
      expect(anchor?.attachment?.fileName).toBe('验收演示环境Checklist.pdf');
      expect(history.messages.some((message) => message.quote?.referSender === '陈经理')).toBe(true);
      expect(history.messages.some((message) => message.msgType === 3 && message.imageId && message.imageAvailable)).toBe(
        true,
      );
      expect(history.messages.some((message) => message.card?.kind === 'link')).toBe(true);

      const clipped = await mock.getChatHistory({
        talker: '234567@chatroom',
        anchorSeq: hit.seq,
        before: 1,
        after: 0,
      });
      expect(clipped.messages.map((message) => message.seq)).toEqual([hit.seq - 1, hit.seq]);
      expect(clipped.messages[1]?.isAnchor).toBe(true);

      const tail = await mock.getChatHistory({ talker: '234567@chatroom', limit: 2 });
      expect(tail.messages).toHaveLength(2);
      expect(tail.messages.every((message) => message.isAnchor === false)).toBe(true);
      expect(tail.messages[1]?.attachment?.fileName).toBe('验收演示环境Checklist.pdf');

      const unknown = await mock.getChatHistory({ talker: 'unknown_talker' });
      expect(unknown).toMatchObject({
        available: true,
        talker: 'unknown_talker',
        isGroup: false,
        messages: [],
      });

      const internals = mock as unknown as { decryptedDbs: number };
      internals.decryptedDbs = 0;
      const unavailable = await mock.getChatHistory({ talker: '234567@chatroom', anchorSeq: hit.seq });
      expect(unavailable.available).toBe(false);
      expect(unavailable.reason).toContain('尚未解密');
      expect(unavailable.messages).toEqual([]);
    } finally {
      mock.dispose();
    }
  });
});

describe('v1.5 highlight helper', () => {
  it('escapes regex metacharacters and renders only safe React text nodes', () => {
    const source = '价格 a+b (测试) [x] <img src=x>';
    const { container } = render(<div>{highlightChatSearchText(source, 'a+b')}</div>);
    expect(container.querySelector('mark')?.textContent).toBe('a+b');
    expect(container.textContent).toBe(source);
    expect(container.querySelector('img')).toBeNull();
    expect(container.querySelectorAll('mark')).toHaveLength(1);
  });
});

describe('v1.5 ChatSearchModal entry points, IME guards & search', () => {
  it('opens from TaskWorkspace 查聊天, closes via Esc with IME guards, and opens from the Cmd+K palette action', async () => {
    await bootMain();
    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    const dialog = await screen.findByRole('dialog', { name: '查聊天' });
    expect(dialog.getAttribute('aria-modal')).toBe('true');
    expect(dialog.textContent).not.toContain('安全只读');
    expect(dialog.textContent).not.toContain('零发送');
    expect(screen.getByLabelText('搜索聊天关键词')).toBeTruthy();
    expect(screen.getByLabelText('限定群聊或联系人')).toBeTruthy();
    for (const label of ['全部', '今天', '近 7 天', '近 30 天']) {
      expect(within(dialog).getByRole('button', { name: label })).toBeTruthy();
    }
    expect(within(dialog).getByRole('button', { name: '全部' }).getAttribute('aria-pressed')).toBe('true');
    expect(dialog.textContent).toContain('输入关键词或会话开始搜索');
    expect(dialog.textContent).not.toContain('发送人');

    // Escape must not close while a Chinese IME composition is active.
    const keyword = screen.getByLabelText('搜索聊天关键词');
    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true }),
    );
    expect(screen.getByRole('dialog', { name: '查聊天' })).toBeTruthy();
    fireEvent.keyDown(window, { key: 'Escape', keyCode: 229 });
    expect(screen.getByRole('dialog', { name: '查聊天' })).toBeTruthy();
    fireEvent.compositionStart(keyword);
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.getByRole('dialog', { name: '查聊天' })).toBeTruthy();
    fireEvent.compositionEnd(keyword);
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查聊天' })).toBeNull());
    expect(useAppStore.getState().chatSearchOpen).toBe(false);

    // Cmd+K palette appends the new action AFTER every existing action.
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    const palette = await waitFor(() => {
      const element = document.querySelector('#RetroCommandPalette') as HTMLElement | null;
      expect(element).toBeTruthy();
      return element!;
    });
    const actionOptions = Array.from(
      palette.querySelectorAll<HTMLElement>('.qq-cmdk__item[data-item-kind="action"]'),
    );
    const labels = actionOptions.map(
      (item) => item.querySelector('.qq-cmdk__item-label')?.textContent ?? '',
    );
    const searchIndex = labels.indexOf('检索微信聊天记录（查聊天）');
    expect(searchIndex).toBeGreaterThan(-1);
    expect(searchIndex).toBe(labels.length - 1);
    expect(labels.indexOf('快速新建')).toBeLessThan(searchIndex);

    fireEvent.click(within(palette).getByRole('option', { name: /检索微信聊天记录（查聊天）/ }));
    await waitFor(() => expect(screen.getByRole('dialog', { name: '查聊天' })).toBeTruthy());
    expect(document.querySelector('#RetroCommandPalette')).toBeNull();
  });

  it('triggers search on Enter and ignores Enter while an IME composition is active', async () => {
    const { client } = await bootMain();
    const searchSpy = vi.spyOn(client, 'searchChat');
    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    const dialog = await screen.findByRole('dialog', { name: '查聊天' });
    const keyword = screen.getByLabelText('搜索聊天关键词');
    fireEvent.change(keyword, { target: { value: '验收' } });

    fireEvent(
      keyword,
      new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true }),
    );
    expect(searchSpy).not.toHaveBeenCalled();
    fireEvent.keyDown(keyword, { key: 'Enter', keyCode: 229 });
    expect(searchSpy).not.toHaveBeenCalled();
    fireEvent.compositionStart(keyword);
    fireEvent.keyDown(keyword, { key: 'Enter' });
    expect(searchSpy).not.toHaveBeenCalled();
    fireEvent.compositionEnd(keyword);

    fireEvent.keyDown(keyword, { key: 'Enter' });
    await waitFor(() => expect(searchSpy).toHaveBeenCalledTimes(1));
    // 6 group hits + 3 hits in the private chat with 陈经理 (including a self note).
    await waitFor(() => expect(dialog.querySelectorAll('[data-chat-result="true"]')).toHaveLength(9));

    // Enter in the optional talker filter also submits the current keyword/range.
    const talkerInput = screen.getByLabelText('限定群聊或联系人');
    fireEvent.change(talkerInput, { target: { value: '项目交付' } });
    fireEvent.keyDown(talkerInput, { key: 'Enter' });
    await waitFor(() => expect(searchSpy).toHaveBeenCalledTimes(2));
    expect(searchSpy.mock.calls[1]?.[0]).toMatchObject({ q: '验收', talker: '项目交付', limit: 50 });
  });

  it('searches with keyword, talker and range pill, highlights matches and stays strictly read-only', async () => {
    const { client } = await bootMain();
    const searchSpy = vi.spyOn(client, 'searchChat');
    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    const dialog = await screen.findByRole('dialog', { name: '查聊天' });
    const keyword = screen.getByLabelText('搜索聊天关键词') as HTMLInputElement;
    const talkerInput = screen.getByLabelText('限定群聊或联系人') as HTMLInputElement;
    const expectedStart = chatSearchRangeStart('7d', new Date());

    fireEvent.change(keyword, { target: { value: '验收' } });
    fireEvent.change(talkerInput, { target: { value: '项目交付' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '近 7 天' }));
    expect(within(dialog).getByRole('button', { name: '近 7 天' }).getAttribute('aria-pressed')).toBe('true');
    expect(within(dialog).getByRole('button', { name: '全部' }).getAttribute('aria-pressed')).toBe('false');
    fireEvent.click(within(dialog).getByRole('button', { name: '搜索' }));

    await waitFor(() => expect(dialog.querySelectorAll('[data-chat-result="true"]')).toHaveLength(6));
    expect(searchSpy).toHaveBeenCalledWith({
      limit: 50,
      q: '验收',
      talker: '项目交付',
      start: expectedStart,
    });
    const rows = Array.from(dialog.querySelectorAll<HTMLElement>('[data-chat-result="true"]'));
    for (const row of rows) {
      expect(row.querySelector('.qq-chatsearch-item__kind')?.textContent).toBe('群聊');
      expect(row.querySelector('.qq-chatsearch-item__talker')?.textContent).toBe('项目交付群');
      expect(row.querySelector('.qq-chatsearch-item__sender')?.textContent).toBeTruthy();
      expect(row.querySelector('.qq-chatsearch-item__time')?.textContent).toBeTruthy();
      expect(within(row).getByRole('button', { name: '查看上下文' })).toBeTruthy();
    }
    const marks = Array.from(dialog.querySelectorAll('mark.qq-chatsearch-mark'));
    expect(marks.length).toBeGreaterThan(0);
    expect(marks.every((mark) => mark.textContent === '验收')).toBe(true);
    expect(dialog.textContent).toContain('共匹配 6 条');
    expect(dialog.textContent).toContain('文件 · 验收演示环境Checklist.pdf');
    expect(dialog.textContent).toContain('引用');
    expect(dialog.textContent).toContain('链接');

    // Broad search exposes image / quote / file / card badges across the group.
    fireEvent.change(keyword, { target: { value: '项目交付' } });
    fireEvent.change(talkerInput, { target: { value: '项目交付群' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '全部' }));
    fireEvent.click(within(dialog).getByRole('button', { name: '搜索' }));
    await waitFor(() => expect(dialog.querySelectorAll('[data-chat-result="true"]')).toHaveLength(11));
    const badgeLabels = Array.from(dialog.querySelectorAll('.qq-chatsearch-badge')).map(
      (badge) => badge.textContent ?? '',
    );
    expect(badgeLabels).toContain('图片');
    expect(badgeLabels).toContain('引用');
    expect(badgeLabels).toContain('链接');
    expect(badgeLabels).toContain('文件 · 验收演示环境Checklist.pdf');

    // Strictly read-only: zero links, zero reply/send controls.
    expect(dialog.querySelectorAll('a[href], textarea, form')).toHaveLength(0);
    const buttonTexts = within(dialog)
      .getAllByRole('button')
      .map((button) => button.textContent ?? '');
    expect(buttonTexts.some((text) => /发送|回复|转发|提交/.test(text))).toBe(false);
  });

  it('renders untrusted result text as escaped React nodes (no HTML injection or <a href>)', async () => {
    const { client } = await bootMain();
    const malicious = '<img src=x onerror=alert(1)> <a href="https://evil.example">点我</a> 验收';
    client.searchChat = async () => ({
      available: true,
      reason: '',
      totalMatched: 1,
      truncated: false,
      results: [
        searchResultItem({
          talker: 'evil@chatroom',
          talkerName: '<b>群</b>',
          senderName: '<script>alert(1)</script>',
          content: malicious,
        }),
      ],
    });
    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    const dialog = await screen.findByRole('dialog', { name: '查聊天' });
    fireEvent.change(screen.getByLabelText('搜索聊天关键词'), { target: { value: '验收' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '搜索' }));
    await waitFor(() => expect(dialog.querySelectorAll('[data-chat-result="true"]')).toHaveLength(1));

    expect(dialog.querySelectorAll('a[href], img, script, b')).toHaveLength(0);
    expect(dialog.querySelector('.qq-chatsearch-item__content')?.textContent).toBe(malicious);
    expect(dialog.querySelector('.qq-chatsearch-item__content mark')?.textContent).toBe('验收');
    expect(dialog.textContent).toContain('<b>群</b>');
    expect(dialog.textContent).toContain('<script>alert(1)</script>');
  });

  it('renders unavailable, empty and error-with-retry states', async () => {
    const { client } = await bootMain();
    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    const dialog = await screen.findByRole('dialog', { name: '查聊天' });
    const keyword = screen.getByLabelText('搜索聊天关键词') as HTMLInputElement;
    const originalSearch = client.searchChat.bind(client);

    client.searchChat = async () => ({
      available: false,
      reason: '微信数据库尚未解密，请先完成只读解密',
      totalMatched: 0,
      truncated: false,
      results: [],
    });
    fireEvent.change(keyword, { target: { value: '验收' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '搜索' }));
    await waitFor(() => expect(dialog.textContent).toContain('暂不可检索聊天记录'));
    expect(dialog.textContent).toContain('微信数据库尚未解密，请先完成只读解密');
    expect(dialog.querySelectorAll('[data-chat-result="true"]')).toHaveLength(0);

    client.searchChat = async () => ({
      available: true,
      reason: '',
      totalMatched: 0,
      truncated: false,
      results: [],
    });
    fireEvent.change(keyword, { target: { value: '不存在的关键词' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '搜索' }));
    await waitFor(() => expect(dialog.textContent).toContain('没有找到匹配的聊天记录'));

    let attempts = 0;
    client.searchChat = async () => {
      attempts += 1;
      if (attempts === 1) throw new CoreApiError('核心服务未连接，请稍后重试', null, 'CORE_UNAVAILABLE');
      return {
        available: true,
        reason: '',
        totalMatched: 3,
        truncated: true,
        results: [
          searchResultItem({ seq: 1002 }),
          searchResultItem({ seq: 1001, content: '验收补充说明' }),
        ],
      };
    };
    fireEvent.click(within(dialog).getByRole('button', { name: '搜索' }));
    await waitFor(() => expect(dialog.textContent).toContain('检索失败'));
    expect(dialog.textContent).toContain('核心服务未连接，请稍后重试');

    fireEvent.click(within(dialog).getByRole('button', { name: '重试' }));
    await waitFor(() => expect(dialog.querySelectorAll('[data-chat-result="true"]')).toHaveLength(2));
    expect(attempts).toBe(2);
    expect(dialog.textContent).toContain('共匹配 3 条');
    expect(dialog.textContent).toContain('已展示前 2 条，可缩小范围');
    client.searchChat = originalSearch;
  });

  it('opens dual-mode TaskContextModal anchored at the chosen result with quote/file/card/image & lightbox', async () => {
    const { client } = await bootMain();
    const historySpy = vi.spyOn(client, 'getChatHistory');
    const imageSpy = vi.spyOn(client, 'getWechatImage');
    fireEvent.click(screen.getByRole('button', { name: '查聊天' }));
    const dialog = await screen.findByRole('dialog', { name: '查聊天' });
    fireEvent.change(screen.getByLabelText('搜索聊天关键词'), {
      target: { value: '验收演示环境Checklist' },
    });
    fireEvent.change(screen.getByLabelText('限定群聊或联系人'), { target: { value: '项目交付' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '搜索' }));
    await waitFor(() => expect(dialog.querySelectorAll('[data-chat-result="true"]')).toHaveLength(1));
    const row = dialog.querySelector('[data-chat-result="true"]') as HTMLElement;
    const seq = Number(row.getAttribute('data-seq'));
    expect(row.textContent).toContain('项目交付群');
    expect(row.textContent).toContain('陈经理');
    expect(row.textContent).toContain('文件 · 验收演示环境Checklist.pdf');

    fireEvent.click(within(row).getByRole('button', { name: '查看上下文' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查聊天' })).toBeNull());
    const contextDialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    expect(useAppStore.getState().chatSearchOpen).toBe(false);
    expect(useAppStore.getState().contextTask).toBeNull();
    expect(useAppStore.getState().contextHistoryTarget).toEqual({
      talker: '234567@chatroom',
      talkerName: '项目交付群',
      anchorSeq: seq,
      title: '聊天记录上下文',
    });
    expect(historySpy).toHaveBeenCalledWith({
      talker: '234567@chatroom',
      anchorSeq: seq,
      before: 8,
      after: 8,
    });

    await waitFor(() => expect(contextDialog.querySelector('.qq-chat-msg.is-anchor')).toBeTruthy());
    expect(contextDialog.textContent).toContain('聊天记录上下文 · 项目交付群');
    expect(contextDialog.textContent).toContain(`定位消息 #${seq}`);
    const anchors = contextDialog.querySelectorAll('.qq-chat-msg.is-anchor');
    expect(anchors).toHaveLength(1);
    expect(anchors[0]?.getAttribute('data-seq')).toBe(String(seq));
    expect(anchors[0]?.textContent).toContain('命中原话');
    expect(anchors[0]?.textContent).toContain('验收演示环境Checklist.pdf');
    expect(contextDialog.querySelector('.qq-chat-quote')?.textContent).toContain('陈经理');
    expect(contextDialog.querySelector('.qq-chat-file')?.textContent).toContain('验收演示环境Checklist.pdf');
    expect(contextDialog.querySelector('.qq-chat-card')?.textContent).toContain('客户验收流程与演示环境说明');

    // Inline V2 image preview loads from the anchored history window.
    const thumb = await waitFor(
      () => contextDialog.querySelector('img.qq-chat-image-thumb') as HTMLImageElement,
    );
    expect(thumb.getAttribute('src')?.startsWith('data:image/png;base64,')).toBe(true);
    expect(imageSpy).toHaveBeenCalled();

    // Read-only transcript: no form controls, no links, no send/reply buttons.
    expect(contextDialog.querySelectorAll('input, textarea, select, form, a[href]')).toHaveLength(0);
    const contextButtons = within(contextDialog)
      .getAllByRole('button')
      .map((button) => button.textContent ?? '');
    expect(contextButtons.some((text) => /发送|回复|转发|提交/.test(text))).toBe(false);

    // Lightbox opens from the thumbnail; Escape closes only the lightbox first.
    fireEvent.click(within(contextDialog).getByRole('button', { name: '查看原图' }));
    const lightbox = await screen.findByRole('dialog', { name: '原图预览' });
    expect(lightbox.querySelector('img')?.getAttribute('src')).toBe(thumb.getAttribute('src'));
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '原图预览' })).toBeNull());
    expect(screen.getByRole('dialog', { name: '查看微信原话' })).toBeTruthy();

    // IME guard protects modal Escape; a plain Escape closes and clears state.
    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true }),
    );
    expect(screen.getByRole('dialog', { name: '查看微信原话' })).toBeTruthy();
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());
    expect(useAppStore.getState().contextHistoryTarget).toBeNull();
  });

  it('history mode surfaces unavailable reasons and recovers from errors via 重试', async () => {
    const client = installFastMock();
    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    let fail = true;
    const originalHistory = client.getChatHistory.bind(client);
    client.getChatHistory = async (params) => {
      if (fail) throw new CoreApiError('历史读取失败测试', 500, 'CORE_ERROR');
      return originalHistory(params);
    };
    render(<TaskContextModal />);
    act(() => {
      useAppStore.getState().openChatHistory({
        talker: '234567@chatroom',
        talkerName: '项目交付群',
        anchorSeq: 1109,
        title: '聊天记录上下文',
      });
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.textContent).toContain('读取原话失败'));
    expect(dialog.textContent).toContain('历史读取失败测试');

    fail = false;
    fireEvent.click(within(dialog).getByRole('button', { name: '重试' }));
    await waitFor(() => expect(dialog.querySelector('.qq-chat-msg.is-anchor')).toBeTruthy());
    expect(dialog.textContent).toContain('聊天记录上下文 · 项目交付群');
    expect(dialog.querySelector('.qq-chat-msg.is-anchor')?.getAttribute('data-seq')).toBe('1109');

    client.getChatHistory = async () => ({
      available: false,
      reason: '微信数据库尚未解密',
      talker: '234567@chatroom',
      talkerName: '项目交付群',
      isGroup: true,
      messages: [],
    });
    act(() => {
      useAppStore.getState().openChatHistory({
        talker: '234567@chatroom',
        talkerName: '项目交付群',
        anchorSeq: 1110,
      });
    });
    await waitFor(() => expect(dialog.textContent).toContain('暂不可查看原话'));
    expect(dialog.textContent).toContain('微信数据库尚未解密');
  });
});

describe('v1.5 store context modal transitions', () => {
  it('keeps task context and chat history targets mutually exclusive and clears both on close', async () => {
    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    const task = useAppStore.getState().tasks[0]!;
    expect(useAppStore.getState().chatSearchOpen).toBe(false);
    expect(useAppStore.getState().contextHistoryTarget).toBeNull();

    act(() => {
      useAppStore.getState().openChatSearch();
    });
    expect(useAppStore.getState().chatSearchOpen).toBe(true);
    act(() => {
      useAppStore.getState().closeChatSearch();
    });
    expect(useAppStore.getState().chatSearchOpen).toBe(false);

    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    expect(useAppStore.getState().contextTask?.id).toBe(task.id);
    expect(useAppStore.getState().contextHistoryTarget).toBeNull();

    act(() => {
      useAppStore.getState().openChatHistory({
        talker: '234567@chatroom',
        talkerName: '项目交付群',
        anchorSeq: 1107,
        title: '聊天记录上下文',
      });
    });
    expect(useAppStore.getState().contextTask).toBeNull();
    expect(useAppStore.getState().contextHistoryTarget).toEqual({
      talker: '234567@chatroom',
      talkerName: '项目交付群',
      anchorSeq: 1107,
      title: '聊天记录上下文',
    });
    expect(useAppStore.getState().chatSearchOpen).toBe(false);

    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    expect(useAppStore.getState().contextHistoryTarget).toBeNull();

    act(() => {
      useAppStore.getState().openChatHistory({ talker: 'x', talkerName: 'X', anchorSeq: 1 });
    });
    act(() => {
      useAppStore.getState().closeTaskContext();
    });
    expect(useAppStore.getState().contextTask).toBeNull();
    expect(useAppStore.getState().contextHistoryTarget).toBeNull();
  });
});
