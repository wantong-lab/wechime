import { act, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { ChatHistoryResponse, TaskContextMessage } from './api/types';
import {
  TaskContextModal,
  clearWechatImageCache,
  formatSystemNoticeContent,
} from './components/context/TaskContextModal';
import { resetAppStore, useAppStore } from './stores/appStore';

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

function contextMessage(overrides: Partial<TaskContextMessage> = {}): TaskContextMessage {
  return {
    seq: 1,
    time: 1798065600,
    timeIso: '2026-12-24T04:00:00.000Z',
    sender: 'wxid_chen',
    senderName: '陈经理',
    isSelf: false,
    content: '正常聊天消息',
    isAnchor: false,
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

describe('v1.5.3 system notice formatting helper', () => {
  it('renders plaintext notices and suppresses raw sysmsg XML fixtures', () => {
    expect(formatSystemNoticeContent('你已添加了张三，现在可以开始聊天了。')).toBe(
      '你已添加了张三，现在可以开始聊天了。',
    );
    expect(formatSystemNoticeContent('')).toBe('[系统消息]');
    expect(formatSystemNoticeContent(null)).toBe('[系统消息]');
    expect(
      formatSystemNoticeContent(
        '<sysmsg type="revokemsg"><revokemsg><content><![CDATA["张三"撤回了一条消息]]></content></revokemsg></sysmsg>',
      ),
    ).toBe('[系统消息]');
    expect(formatSystemNoticeContent('<?xml version="1.0"?><sysmsg type="pat"><pat/></sysmsg>')).toBe(
      '[系统消息]',
    );
    expect(
      formatSystemNoticeContent('<msg><emoji aeskey="aeskeysecret" cdnurl="http://cdn"/></msg>'),
    ).toBe('[系统消息]');
  });

  it('scrubs secret tokens and strips legacy inline XML tags defensively', () => {
    const hex64 = 'ab'.repeat(32);
    const scrubbed = formatSystemNoticeContent(
      `你撤回了一条消息 密钥 sk-live-secret12345678 Bearer abcdef1234567890 ${hex64} <a href="weixin://dl/revoke">重新编辑</a>`,
    );
    expect(scrubbed).not.toContain('sk-live-secret12345678');
    expect(scrubbed).not.toContain('abcdef1234567890');
    expect(scrubbed).not.toContain(hex64);
    expect(scrubbed).not.toContain('<a');
    expect(scrubbed).not.toContain('weixin://');
    expect(scrubbed).toContain('你撤回了一条消息');
    expect(scrubbed).toContain('[REDACTED]');
  });
});

describe('v1.5.3 TaskContextModal centered system notice rendering', () => {
  it('renders 10000/10002 as centered pills without fake chat sender headers', async () => {
    const client = installFastMock();
    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    const response: ChatHistoryResponse = {
      available: true,
      reason: '',
      talker: '234567@chatroom',
      talkerName: '青岛港虚拟电厂项目',
      isGroup: true,
      messages: [
        contextMessage({ seq: 1, content: '普通群聊消息，来自陈经理' }),
        contextMessage({
          seq: 2,
          msgType: 10000,
          sender: '234567@chatroom',
          senderName: '青岛港虚拟电厂项目',
          content: '"张三"邀请"李四"加入了群聊',
          isAnchor: true,
        }),
        contextMessage({
          seq: 3,
          msgType: 10002,
          sender: '234567@chatroom',
          senderName: '青岛港虚拟电厂项目',
          content: '<sysmsg type="revokemsg"><revokemsg><content><![CDATA["张三"撤回了一条消息]]></content></revokemsg></sysmsg>',
        }),
        contextMessage({
          seq: 4,
          msgType: 10000,
          content: '你已添加了王工，现在可以开始聊天了。',
        }),
      ],
    };
    client.getChatHistory = async () => response;

    render(<TaskContextModal />);
    act(() => {
      useAppStore.getState().openChatHistory({
        talker: '234567@chatroom',
        talkerName: '青岛港虚拟电厂项目',
        anchorSeq: 2,
        title: '聊天记录上下文',
      });
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await screen.findByText('"张三"邀请"李四"加入了群聊');

    const allMessages = dialog.querySelectorAll('.qq-chat-msg');
    expect(allMessages).toHaveLength(4);
    const systemMessages = dialog.querySelectorAll('li.qq-chat-msg.is-system');
    expect(systemMessages).toHaveLength(3);
    for (const node of systemMessages) {
      expect(node.getAttribute('data-system')).toBe('true');
      expect(node.getAttribute('data-self')).toBe('false');
      expect(node.querySelector('.qq-chat-msg__system-pill')).toBeTruthy();
      expect(node.querySelector('.qq-chat-msg__head')).toBeNull();
      expect(node.querySelector('.qq-chat-msg__sender')).toBeNull();
      const text = node.textContent ?? '';
      expect(text).toMatch(/\d{2}:\d{2}:\d{2}/);
      // Never render the group/chatroom name as a fake sender header.
      expect(text).not.toContain('青岛港虚拟电厂项目');
    }

    // Anchor notice keeps the 命中原话 badge inside its compact pill.
    const anchorNotice = dialog.querySelector('li.qq-chat-msg.is-system.is-anchor') as HTMLElement;
    expect(anchorNotice).toBeTruthy();
    expect(anchorNotice.getAttribute('data-seq')).toBe('2');
    expect(anchorNotice.textContent).toContain('"张三"邀请"李四"加入了群聊');
    expect(anchorNotice.querySelector('.qq-chat-msg__system-pill .qq-chat-msg__badge')?.textContent).toBe(
      '命中原话',
    );

    // Raw sysmsg XML is defensively replaced with the safe placeholder.
    const rawNotice = dialog.querySelector('li.qq-chat-msg.is-system[data-seq="3"]') as HTMLElement;
    expect(rawNotice).toBeTruthy();
    expect(rawNotice.textContent).toContain('[系统消息]');
    expect(rawNotice.textContent).not.toContain('<sysmsg');
    expect(rawNotice.textContent).not.toContain('撤回了一条消息');

    // Non-system message keeps the regular sender header.
    const normal = dialog.querySelector('li.qq-chat-msg[data-seq="1"]') as HTMLElement;
    expect(normal.classList.contains('is-system')).toBe(false);
    expect(normal.getAttribute('data-system')).toBeNull();
    expect(normal.querySelector('.qq-chat-msg__sender')?.textContent).toBe('陈经理');
    expect(normal.textContent).toContain('普通群聊消息，来自陈经理');

    // Plaintext system notice remains compact and readable.
    const plainNotice = dialog.querySelector('li.qq-chat-msg.is-system[data-seq="4"]') as HTMLElement;
    expect(plainNotice.textContent).toContain('你已添加了王工，现在可以开始聊天了。');
  });
});
