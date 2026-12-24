import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { App } from './App';
import { TauriCoreClient } from './api/client';
import { MockCoreClient } from './api/mock';
import { normalizeConfig, normalizeRemindersSync, normalizeTaskContext } from './api/normalize';
import { setActiveProvider } from './api/runtime';
import type { InvokeFn, RemindersSyncOptions, RemindersSyncResult, TaskContextResponse } from './api/types';
import {
  TaskContextModal,
  formatFileSize,
  quoteReferSender,
  quoteReplyBody,
} from './components/context/TaskContextModal';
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

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
  installFastMock();
});

describe('v1.4 normalize helpers for structured context & reminders', () => {
  it('maps quote (subtype 57), attachment (subtype 6) and card (subtype 5) wire fields', () => {
    const ctx = normalizeTaskContext({
      task_id: 'tsk_1',
      talker: '123456@chatroom',
      talker_name: '项目交付群',
      messages: [
        {
          seq: 1,
          sender: 'wxid_a',
          sender_name: '王同学',
          content: '回复 陈经理：好的，我今晚先核对清单。',
          msg_type: 49,
          app_msg_type: 57,
          quote: { refer_sender: ' 陈经理 ', refer_content: ' 客户验收评审：准备演示环境 ' },
        },
        {
          seq: 2,
          sender: 'wxid_b',
          sender_name: '李同学',
          content: '[文件] 验收清单.pdf',
          msgType: 49,
          appMsgType: 6,
          attachment: { file_name: ' 验收清单.pdf ', file_ext: '.pdf', file_size: '1258291' },
        },
        {
          seq: 3,
          sender: 'wxid_c',
          sender_name: '陈经理',
          content: '客户验收流程说明',
          msgType: 49,
          appMsgType: 5,
          card: {
            kind: 'link',
            title: '客户验收流程说明',
            description: '流程说明',
            app_name: '项目交付助手',
          },
        },
        {
          seq: 4,
          sender: 'wxid_c',
          sender_name: '陈经理',
          content: '普通文本消息',
        },
      ],
    });

    expect(ctx.messages).toHaveLength(4);
    expect(ctx.messages[0]).toMatchObject({
      msgType: 49,
      appMsgType: 57,
      quote: { referSender: '陈经理', referContent: '客户验收评审：准备演示环境' },
    });
    expect(ctx.messages[1]).toMatchObject({
      msgType: 49,
      appMsgType: 6,
      attachment: { fileName: '验收清单.pdf', fileExt: 'pdf', fileSize: 1258291 },
    });
    expect(ctx.messages[2]).toMatchObject({
      appMsgType: 5,
      card: {
        kind: 'link',
        title: '客户验收流程说明',
        description: '流程说明',
        appName: '项目交付助手',
      },
    });
    expect(ctx.messages[3]).not.toHaveProperty('appMsgType');
    expect(ctx.messages[3]).not.toHaveProperty('quote');
    expect(ctx.messages[3]).not.toHaveProperty('attachment');
    expect(ctx.messages[3]).not.toHaveProperty('card');
  });

  it('normalizes card kinds, optional fields and ignores empty structured objects', () => {
    const ctx = normalizeTaskContext({
      messages: [
        { seq: 10, card: { kind: 'miniprogram', title: '群接龙报名', app_name: '群接龙' } },
        { seq: 11, card: { type: 'merged-forward', title: '聊天记录' } },
        { seq: 12, card: { kind: 'unexpected-kind', title: '未知卡片' } },
        { seq: 13, quote: { refer_sender: '', refer_content: '   ' }, attachment: {}, card: {} },
        { seq: 14, attachment: { file_name: '', file_size: -10, file_ext: '  ' } },
      ],
    });
    expect(ctx.messages[0]?.card).toEqual({ kind: 'miniprogram', title: '群接龙报名', appName: '群接龙' });
    expect(ctx.messages[1]?.card).toEqual({ kind: 'forward', title: '聊天记录' });
    expect(ctx.messages[2]?.card).toEqual({ kind: 'link', title: '未知卡片' });
    for (const index of [3, 4]) {
      expect(ctx.messages[index]).not.toHaveProperty('quote');
      expect(ctx.messages[index]).not.toHaveProperty('attachment');
      expect(ctx.messages[index]).not.toHaveProperty('card');
    }
  });

  it('normalizes reminders config with safe defaults, snake/camel aliases and fallback list name', () => {
    expect(normalizeConfig({})).toMatchObject({ remindersEnabled: false, remindersListName: '微信待办' });
    expect(
      normalizeConfig({ reminders_enabled: true, reminders_list_name: ' 我的待办 ' }),
    ).toMatchObject({ remindersEnabled: true, remindersListName: '我的待办' });
    expect(
      normalizeConfig({ remindersEnabled: 1, remindersListName: '   ' }),
    ).toMatchObject({ remindersEnabled: true, remindersListName: '微信待办' });
    expect(normalizeConfig({ reminders_enabled: 'false' }).remindersEnabled).toBe(false);

    // List names longer than 64 characters are clamped on read.
    const longName = '待办'.repeat(33);
    const clamped = normalizeConfig({ reminders_list_name: ` ${longName} ` });
    expect(clamped.remindersListName).toHaveLength(64);
    expect(clamped.remindersListName).toBe(longName.slice(0, 64));
    expect(normalizeConfig({ remindersListName: 'A'.repeat(80) }).remindersListName).toBe('A'.repeat(64));
  });

  it('normalizes POST /v1/reminders/sync response counts and errors', () => {
    expect(
      normalizeRemindersSync({
        ok: true,
        enabled: true,
        list_name: '我的待办',
        created: '4',
        updated: 2,
        completed: 1,
        skipped: -3,
        errors: [' 列表不存在 ', '', 5],
      }),
    ).toEqual({
      ok: true,
      enabled: true,
      listName: '我的待办',
      created: 4,
      updated: 2,
      completed: 1,
      skipped: 0,
      errors: ['列表不存在', '5'],
    });
    expect(normalizeRemindersSync({})).toEqual({
      ok: true,
      enabled: true,
      listName: '微信待办',
      created: 0,
      updated: 0,
      completed: 0,
      skipped: 0,
      errors: [],
    });
  });

  it('TauriCoreClient speaks the frozen v1.4 config and reminders sync wire contract', async () => {
    const calls: Array<{ cmd: string; args?: Record<string, unknown> }> = [];
    const invoke: InvokeFn = async <T,>(cmd: string, args?: Record<string, unknown>) => {
      calls.push({ cmd, args });
      const path = String(args?.path ?? '');
      if (path === '/v1/reminders/sync') {
        return {
          ok: true,
          enabled: true,
          list_name: '我的待办',
          created: 3,
          updated: 1,
          completed: 2,
          skipped: 4,
          errors: [],
        } as T;
      }
      if (path === '/v1/config') {
        return { reminders_enabled: true, reminders_list_name: '我的待办' } as T;
      }
      return {} as T;
    };
    const client = new TauriCoreClient(invoke);

    const result = await client.syncReminders({ force: true, listName: ' 我的待办 ' });
    expect(result).toEqual({
      ok: true,
      enabled: true,
      listName: '我的待办',
      created: 3,
      updated: 1,
      completed: 2,
      skipped: 4,
      errors: [],
    });

    const config = await client.getConfig();
    expect(config).toMatchObject({ remindersEnabled: true, remindersListName: '我的待办' });

    await client.syncReminders();
    const syncCalls = calls.filter((call) => call.args?.path === '/v1/reminders/sync');
    expect(syncCalls).toHaveLength(2);
    expect(syncCalls[0]).toEqual({
      cmd: 'core_request',
      args: { method: 'POST', path: '/v1/reminders/sync', body: { force: true, list_name: '我的待办' } },
    });
    expect(syncCalls[1]).toEqual({
      cmd: 'core_request',
      args: { method: 'POST', path: '/v1/reminders/sync', body: {} },
    });
  });

  it('MockCoreClient exposes structured context samples and reminders sync state', async () => {
    const client = installFastMock();
    const context = await client.getTaskContext('tsk_mock_002');
    const quoteMessage = context.messages.find((message) => message.appMsgType === 57);
    expect(quoteMessage?.msgType).toBe(49);
    expect(quoteMessage?.quote).toMatchObject({ referSender: '陈经理' });
    expect(quoteMessage?.content.startsWith('回复 陈经理：')).toBe(true);

    const attachmentMessage = context.messages.find((message) => message.appMsgType === 6);
    expect(attachmentMessage?.attachment).toMatchObject({
      fileName: '验收演示环境Checklist.pdf',
      fileExt: 'pdf',
    });
    expect(attachmentMessage?.attachment?.fileSize).toBeGreaterThan(1024 * 1024);

    const cardMessage = context.messages.find((message) => message.appMsgType === 5);
    expect(cardMessage?.card).toMatchObject({ kind: 'link', appName: '项目交付助手' });
    expect(cardMessage?.card?.description).toBeTruthy();

    const defaults = await client.getConfig();
    expect(defaults).toMatchObject({ remindersEnabled: false, remindersListName: '微信待办' });
    const saved = await client.updateConfig({
      reminders_enabled: true,
      reminders_list_name: ' 我的待办 ',
    });
    expect(saved).toMatchObject({ remindersEnabled: true, remindersListName: '我的待办' });
    expect(await client.getConfig()).toMatchObject({ remindersEnabled: true, remindersListName: '我的待办' });

    const tasks = (await client.listTasks()).tasks;
    const activeCount = tasks.filter((task) => task.status === 'todo').length;
    const doneCount = tasks.filter((task) => task.status === 'done').length;
    const first = await client.syncReminders({ force: true, listName: '我的待办' });
    expect(first).toEqual({
      ok: true,
      enabled: true,
      listName: '我的待办',
      created: activeCount,
      updated: 0,
      completed: doneCount,
      skipped: 0,
      errors: [],
    });
    const second = await client.syncReminders({ force: true });
    expect(second).toMatchObject({
      enabled: true,
      listName: '我的待办',
      created: 0,
      updated: activeCount,
      completed: 0,
      skipped: doneCount,
      errors: [],
    });
  });

  it('persists remindersEnabled / remindersListName in persisted mock config', async () => {
    const first = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    await first.updateConfig({ reminders_enabled: true, reminders_list_name: '家庭提醒' });
    first.dispose();

    const second = new MockCoreClient({ latencyMs: 0, syncDurationMs: 0, persist: true, broadcast: false });
    expect(await second.getConfig()).toMatchObject({ remindersEnabled: true, remindersListName: '家庭提醒' });
    second.reset();
    expect(await second.getConfig()).toMatchObject({ remindersEnabled: false, remindersListName: '微信待办' });
    second.dispose();
  });
});

describe('v1.4 TaskContextModal structured quote / file / card blocks', () => {
  it('derives clean quote reply bodies and formats file sizes', () => {
    expect(
      quoteReplyBody({ content: '回复 陈经理：好的，我今晚先核对清单。', quote: { referSender: '陈经理', referContent: '原话' } }),
    ).toBe('好的，我今晚先核对清单。');
    expect(
      quoteReplyBody({
        content: '回复 陈经理：开题报告终稿请于明天 18:00 前上传\n我今晚先提交初稿。',
        quote: { referSender: '陈经理', referContent: '开题报告终稿请于明天 18:00 前上传' },
      }),
    ).toBe('我今晚先提交初稿。');
    expect(
      quoteReplyBody({ content: '回复 陈经理：原话内容', quote: { referSender: '陈经理', referContent: '原话内容' } }),
    ).toBe('');
    expect(quoteReplyBody({ content: '收到，马上去办。', quote: { referSender: '陈经理', referContent: '原话内容' } })).toBe(
      '收到，马上去办。',
    );
    // Bracketed quoted text containing Chinese / ASCII colons must not stop at the inner colon.
    expect(
      quoteReplyBody({
        content: '回复 张三「准备：清单」：好的',
        quote: { referSender: '张三', referContent: '准备：清单' },
      }),
    ).toBe('好的');
    expect(
      quoteReplyBody({
        content: '回复 Alice「Prepare: checklist: v2」: done, thanks',
        quote: { referSender: 'Alice', referContent: 'Prepare: checklist: v2' },
      }),
    ).toBe('done, thanks');
    expect(
      quoteReplyBody({
        content: '回复 张三「准备：清单」：好的',
        quote: { referSender: '张三', referContent: '准备：清单' },
      }),
    ).not.toContain('准备：清单');
    // Without quote metadata the content is never stripped (even if it looks like a prefix).
    expect(quoteReplyBody({ content: '回复 张三「准备：清单」：好的' })).toBe('回复 张三「准备：清单」：好的');
    expect(
      quoteReferSender({
        content: '回复 张三「准备：清单」：好的',
        quote: { referSender: '', referContent: '准备：清单' },
      }),
    ).toBe('张三');
    expect(formatFileSize(512)).toBe('512 B');
    expect(formatFileSize(2048)).toBe('2.0 KB');
    expect(formatFileSize(1258291)).toBe('1.2 MB');
    expect(formatFileSize(2 * 1024 * 1024 * 1024)).toBe('2.0 GB');
  });

  it('renders mock quote, file badge and read-only link card without duplicating content', async () => {
    installFastMock();
    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_002')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.querySelector('.qq-chat-log')).toBeTruthy());

    // Quote block with refer sender + full-text tooltip; reply body below is clean.
    const quoteEl = dialog.querySelector('.qq-chat-quote') as HTMLElement;
    expect(quoteEl).toBeTruthy();
    expect(quoteEl.textContent).toContain('回复 陈经理：');
    const quoteText = quoteEl.querySelector('.qq-chat-quote__text') as HTMLElement;
    expect(quoteText.textContent).toContain('客户验收评审：准备演示环境与验收 Checklist');
    expect(quoteText.getAttribute('title')).toBe(quoteText.textContent);
    const quoteMsg = quoteEl.closest('li') as HTMLElement;
    expect(quoteMsg.getAttribute('data-app-msg-type')).toBe('57');
    const replyBody = quoteMsg.querySelector('.qq-chat-msg__content') as HTMLElement;
    expect(replyBody.textContent).toBe('好的，我今晚先检查演示账号与内网穿透，明早一起过验收清单。');
    expect(replyBody.textContent).not.toContain('回复 陈经理：');
    expect(quoteEl.textContent).not.toContain(replyBody.textContent ?? '');

    // File badge: document icon + name + "PDF · 1.2 MB"; duplicate raw content hidden.
    const fileEl = dialog.querySelector('.qq-chat-file') as HTMLElement;
    expect(fileEl).toBeTruthy();
    expect(fileEl.querySelector('.qq-chat-file__icon .qq-glyph')).toBeTruthy();
    expect(fileEl.querySelector('.qq-chat-file__name')?.textContent).toBe('验收演示环境Checklist.pdf');
    expect(fileEl.querySelector('.qq-chat-file__meta')?.textContent).toBe('PDF · 1.2 MB');
    expect(fileEl.querySelector('button, a, input')).toBeNull();
    const fileMsg = fileEl.closest('li') as HTMLElement;
    expect(fileMsg.getAttribute('data-app-msg-type')).toBe('6');
    expect(fileMsg.querySelector('.qq-chat-msg__content')).toBeNull();

    // Non-navigating link card.
    const cardEl = dialog.querySelector('.qq-chat-card') as HTMLElement;
    expect(cardEl).toBeTruthy();
    expect(cardEl.getAttribute('data-card-kind')).toBe('link');
    expect(cardEl.querySelector('.qq-chat-card__tag')?.textContent).toBe('链接');
    expect(cardEl.querySelector('.qq-chat-card__app')?.textContent).toBe('项目交付助手');
    expect(cardEl.querySelector('.qq-chat-card__title')?.textContent).toBe('客户验收流程与演示环境说明');
    expect(cardEl.querySelector('.qq-chat-card__desc')?.textContent).toContain('验收 Checklist');
    expect(cardEl.querySelector('.qq-chat-card__desc')?.getAttribute('title')).toBe(
      cardEl.querySelector('.qq-chat-card__desc')?.textContent,
    );
    expect(cardEl.querySelector('button, a, input')).toBeNull();

    // Read-only transcript: zero untrusted links/forms/send controls anywhere.
    expect(dialog.querySelectorAll('a[href], a')).toHaveLength(0);
    expect(dialog.querySelectorAll('input, textarea, select, form')).toHaveLength(0);
    const buttons = within(dialog).getAllByRole('button');
    expect(buttons.some((button) => /发送|回复|转发|提交/.test(button.textContent ?? ''))).toBe(false);
  });

  it('renders bracketed quote text containing colons without truncating the reply body', async () => {
    const client = installFastMock();
    const context: TaskContextResponse = {
      available: true,
      reason: '',
      taskId: 'tsk_mock_001',
      talker: 'mock_chat_研究生通知群',
      talkerName: '研究生通知群',
      messages: [
        {
          seq: 1,
          time: 1798020000,
          timeIso: '2026-12-23T10:00:00.000Z',
          sender: 'wxid_a',
          senderName: '王同学',
          isSelf: false,
          isAnchor: false,
          content: '回复 张三「准备：清单」：好的',
          msgType: 49,
          appMsgType: 57,
          quote: { referSender: '张三', referContent: '准备：清单' },
        },
        {
          seq: 2,
          time: 1798020060,
          timeIso: '2026-12-23T10:01:00.000Z',
          sender: 'wxid_b',
          senderName: '李同学',
          isSelf: false,
          isAnchor: false,
          content: '回复 Alice「Prepare: checklist: v2」: done, thanks',
          msgType: 49,
          appMsgType: 57,
          quote: { referSender: 'Alice', referContent: 'Prepare: checklist: v2' },
        },
      ],
    };
    client.getTaskContext = async () => context;

    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.querySelectorAll('.qq-chat-msg')).toHaveLength(2));

    const [zhMsg, enMsg] = Array.from(dialog.querySelectorAll('.qq-chat-msg.is-quote')) as HTMLElement[];
    expect(zhMsg?.querySelector('.qq-chat-quote__head')?.textContent).toBe('回复 张三：');
    expect(zhMsg?.querySelector('.qq-chat-quote__text')?.textContent).toBe('准备：清单');
    expect(zhMsg?.querySelector('.qq-chat-msg__content')?.textContent).toBe('好的');

    expect(enMsg?.querySelector('.qq-chat-quote__head')?.textContent).toBe('回复 Alice：');
    expect(enMsg?.querySelector('.qq-chat-quote__text')?.textContent).toBe('Prepare: checklist: v2');
    expect(enMsg?.querySelector('.qq-chat-msg__content')?.textContent).toBe('done, thanks');
  });

  it('strips duplicated quoted content and renders mini-program & merged-forward cards as non-links', async () => {
    const client = installFastMock();
    const context: TaskContextResponse = {
      available: true,
      reason: '',
      taskId: 'tsk_mock_001',
      talker: 'mock_chat_研究生通知群',
      talkerName: '研究生通知群',
      messages: [
        {
          seq: 1,
          time: 1798020000,
          timeIso: '2026-12-23T10:00:00.000Z',
          sender: 'wxid_a',
          senderName: '王同学',
          isSelf: false,
          isAnchor: false,
          content: '回复 教务老师：开题报告终稿请于明天 18:00 前上传\n我今晚先提交一版初稿。',
          msgType: 49,
          appMsgType: 57,
          quote: { referSender: '教务老师', referContent: '开题报告终稿请于明天 18:00 前上传' },
        },
        {
          seq: 2,
          time: 1798020060,
          timeIso: '2026-12-23T10:01:00.000Z',
          sender: 'wxid_b',
          senderName: '李同学',
          isSelf: false,
          isAnchor: false,
          content: '年终总结模板.docx',
          msgType: 49,
          appMsgType: 6,
          attachment: { fileName: '年终总结模板.docx' },
        },
        {
          seq: 3,
          time: 1798020120,
          timeIso: '2026-12-23T10:02:00.000Z',
          sender: 'wxid_c',
          senderName: '陈同学',
          isSelf: false,
          isAnchor: false,
          content: '[小程序] 群接龙报名',
          msgType: 49,
          appMsgType: 33,
          card: {
            kind: 'miniprogram',
            title: '周末团建报名接龙',
            description: '点击填写饮食偏好与出发时间，截止周四中午',
            appName: '群接龙',
          },
        },
        {
          seq: 4,
          time: 1798020180,
          timeIso: '2026-12-23T10:03:00.000Z',
          sender: 'wxid_c',
          senderName: '陈同学',
          isSelf: false,
          isAnchor: false,
          content: '[合并转发] 聊天记录',
          msgType: 49,
          appMsgType: 19,
          card: {
            kind: 'forward',
            title: '开题答辩筹备讨论记录',
            description: '共 12 条聊天记录',
            appName: '微信群聊',
          },
        },
      ],
    };
    client.getTaskContext = async () => context;

    await act(async () => {
      await useAppStore.getState().bootstrap();
    });
    render(<TaskContextModal />);
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.querySelectorAll('.qq-chat-msg')).toHaveLength(4));

    // Quoted text shows once in the quote box and is stripped from the reply body.
    const quoteMsg = dialog.querySelector('.qq-chat-msg.is-quote') as HTMLElement;
    expect(quoteMsg.querySelector('.qq-chat-quote__text')?.textContent).toBe('开题报告终稿请于明天 18:00 前上传');
    expect(quoteMsg.querySelector('.qq-chat-msg__content')?.textContent).toBe('我今晚先提交一版初稿。');
    expect((quoteMsg.textContent?.match(/开题报告终稿请于明天 18:00 前上传/g) ?? []).length).toBe(1);

    // File extension is inferred from the file name when fileExt is absent.
    const fileEl = dialog.querySelector('.qq-chat-file') as HTMLElement;
    expect(fileEl.querySelector('.qq-chat-file__meta')?.textContent).toBe('DOCX');
    expect(fileEl.closest('li')?.querySelector('.qq-chat-msg__content')).toBeNull();

    // Mini-program card.
    const miniCard = dialog.querySelector('.qq-chat-card--miniprogram') as HTMLElement;
    expect(miniCard).toBeTruthy();
    expect(miniCard.querySelector('.qq-chat-card__tag')?.textContent).toBe('小程序');
    expect(miniCard.querySelector('.qq-chat-card__app')?.textContent).toBe('群接龙');
    expect(miniCard.querySelector('.qq-chat-card__title')?.textContent).toBe('周末团建报名接龙');
    expect(miniCard.querySelector('.qq-chat-card__desc')?.textContent).toBe('点击填写饮食偏好与出发时间，截止周四中午');
    expect(miniCard.closest('li')?.querySelector('.qq-chat-msg__content')).toBeNull();

    // Merged-forward card.
    const forwardCard = dialog.querySelector('.qq-chat-card--forward') as HTMLElement;
    expect(forwardCard).toBeTruthy();
    expect(forwardCard.querySelector('.qq-chat-card__tag')?.textContent).toBe('合并转发');
    expect(forwardCard.querySelector('.qq-chat-card__app')?.textContent).toBe('微信群聊');
    expect(forwardCard.querySelector('.qq-chat-card__title')?.textContent).toBe('开题答辩筹备讨论记录');
    expect(forwardCard.querySelector('.qq-chat-card__desc')?.textContent).toBe('共 12 条聊天记录');
    expect(forwardCard.closest('li')?.querySelector('.qq-chat-msg__content')).toBeNull();

    // Strictly non-navigating: zero anchor tags and zero interactive elements in the cards.
    expect(dialog.querySelectorAll('a')).toHaveLength(0);
    for (const card of Array.from(dialog.querySelectorAll('.qq-chat-card'))) {
      expect(card.querySelector('a, button, input, [onclick]')).toBeNull();
    }
  });
});

describe('v1.4 SettingsTab Apple Reminders one-way sync panel', () => {
  it('tracks dirty state for reminders toggle/list name, resets and persists config', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '微信数据' })).toBeTruthy());
    fireEvent.click(screen.getByRole('tab', { name: '同步与提醒' }));
    await waitFor(() => expect(screen.getByRole('heading', { name: '同步与提醒' })).toBeTruthy());

    expect(screen.getByText('Apple 提醒事项单向同步（经 iCloud 同步 iPhone）')).toBeTruthy();
    expect(
      screen.getByText(
        '仅单向写入本机 Apple 提醒事项，经 iCloud 自动同步到 iPhone / Apple Watch，不开放任何网络端口。',
      ),
    ).toBeTruthy();

    const remindersSwitch = screen.getByRole('switch', { name: 'Apple 提醒事项单向同步' });
    expect(remindersSwitch.getAttribute('aria-checked')).toBe('false');
    const listInput = screen.getByLabelText('目标列表名称') as HTMLInputElement;
    expect(listInput.value).toBe('微信待办');
    expect(listInput.getAttribute('maxlength')).toBe('64');
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // Toggling the switch marks config dirty; editing the list name keeps it dirty.
    fireEvent.click(remindersSwitch);
    expect(remindersSwitch.getAttribute('aria-checked')).toBe('true');
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.change(listInput, { target: { value: '我的提醒' } });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();

    // 还原修改 restores both reminders fields to saved config.
    fireEvent.click(screen.getByRole('button', { name: '还原修改' }));
    await waitFor(() => expect((screen.getByLabelText('目标列表名称') as HTMLInputElement).value).toBe('微信待办'));
    expect(screen.getByRole('switch', { name: 'Apple 提醒事项单向同步' }).getAttribute('aria-checked')).toBe('false');
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // Enable + rename + save persists both fields to the core config.
    fireEvent.click(screen.getByRole('switch', { name: 'Apple 提醒事项单向同步' }));
    fireEvent.change(screen.getByLabelText('目标列表名称'), { target: { value: '我的提醒' } });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    await waitFor(() => expect(useAppStore.getState().config?.remindersEnabled).toBe(true));
    expect(useAppStore.getState().config?.remindersListName).toBe('我的提醒');
    expect(await client.getConfig()).toMatchObject({ remindersEnabled: true, remindersListName: '我的提醒' });
    await waitFor(() => expect(screen.queryByText('● 有未保存的修改')).toBeNull());
    expect((screen.getByLabelText('目标列表名称') as HTMLInputElement).value).toBe('我的提醒');
  });

  it('立即同步到提醒事项 calls POST /v1/reminders/sync with force + list name, disables while syncing and toasts', async () => {
    const client = installFastMock();
    const calls: RemindersSyncOptions[] = [];
    let resolveSync: (result: RemindersSyncResult) => void = () => undefined;
    client.syncReminders = (options = {}) => {
      calls.push({ force: options.force, listName: options.listName });
      return new Promise<RemindersSyncResult>((resolve) => {
        resolveSync = resolve;
      });
    };

    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '微信数据' })).toBeTruthy());
    fireEvent.click(screen.getByRole('tab', { name: '同步与提醒' }));
    await waitFor(() => expect(screen.getByRole('heading', { name: '同步与提醒' })).toBeTruthy());

    fireEvent.change(screen.getByLabelText('目标列表名称'), { target: { value: '我的提醒' } });
    const syncButton = screen.getByRole('button', { name: '立即同步到提醒事项' });
    expect(syncButton.hasAttribute('disabled')).toBe(false);
    fireEvent.click(syncButton);

    expect(calls).toEqual([{ force: true, listName: '我的提醒' }]);
    await waitFor(() => {
      const pending = screen.getByRole('button', { name: '同步中…' });
      expect(pending.hasAttribute('disabled')).toBe(true);
      expect(useAppStore.getState().syncingReminders).toBe(true);
    });

    await act(async () => {
      resolveSync({
        ok: true,
        enabled: true,
        listName: '我的提醒',
        created: 8,
        updated: 0,
        completed: 2,
        skipped: 0,
        errors: [],
      });
    });

    await waitFor(() =>
      expect(
        useAppStore
          .getState()
          .toasts.some((toast) => toast.text === '已同步 Apple 提醒事项「我的提醒」：新增 8 · 更新 0 · 完成 2'),
      ).toBe(true),
    );
    expect(useAppStore.getState().syncingReminders).toBe(false);
    expect(screen.getByRole('button', { name: '立即同步到提醒事项' }).hasAttribute('disabled')).toBe(false);

    // Mock client wire path returns realistic counts from active/done tasks.
    const mock = installFastMock();
    await mock.updateConfig({ reminders_enabled: true, reminders_list_name: '我的提醒' });
    const result = await mock.syncReminders({ force: true, listName: '我的提醒' });
    const tasks = (await mock.listTasks()).tasks;
    expect(result).toEqual({
      ok: true,
      enabled: true,
      listName: '我的提醒',
      created: tasks.filter((task) => task.status === 'todo').length,
      updated: 0,
      completed: tasks.filter((task) => task.status === 'done').length,
      skipped: 0,
      errors: [],
    });
  });

  it('surfaces ok:false reminders sync as an error toast and returns false regardless of counts', async () => {
    const client = installFastMock();
    const failed: RemindersSyncResult = {
      ok: false,
      enabled: true,
      listName: '我的提醒',
      created: 4,
      updated: 1,
      completed: 2,
      skipped: 0,
      errors: [],
    };
    client.syncReminders = async () => ({ ...failed });

    const result = await useAppStore.getState().syncReminders({ force: true, listName: '我的提醒' });
    expect(result).toBe(false);
    expect(useAppStore.getState().syncingReminders).toBe(false);
    let toast = useAppStore.getState().toasts.at(-1);
    expect(toast?.kind).toBe('error');
    expect(toast?.text).toContain('同步 Apple 提醒事项失败');
    expect(toast?.text).toContain('macOS 自动化权限');
    expect(toast?.text).not.toContain('新增');

    // When errors[0] is provided, it takes precedence over the fallback hint.
    client.syncReminders = async () => ({ ...failed, errors: ['无法写入提醒事项列表：权限被拒绝'] });
    const second = await useAppStore.getState().syncReminders({ force: true, listName: '我的提醒' });
    expect(second).toBe(false);
    toast = useAppStore.getState().toasts.at(-1);
    expect(toast?.kind).toBe('error');
    expect(toast?.text).toContain('无法写入提醒事项列表：权限被拒绝');
    expect(toast?.text).not.toContain('macOS 自动化权限');
    expect(toast?.text).not.toContain('新增');
  });

  it('uses a warn toast carrying counts and the first error for partial reminder sync failures', async () => {
    const client = installFastMock();
    client.syncReminders = async () => ({
      ok: true,
      enabled: true,
      listName: '我的提醒',
      created: 5,
      updated: 1,
      completed: 2,
      skipped: 3,
      errors: ['第 3 条写入失败：列表被锁定', '第二条错误'],
    });

    const result = await useAppStore.getState().syncReminders({ force: true, listName: '我的提醒' });
    expect(result).toMatchObject({ ok: true, created: 5, updated: 1, completed: 2 });
    expect(useAppStore.getState().syncingReminders).toBe(false);
    const toast = useAppStore.getState().toasts.at(-1);
    expect(toast?.kind).toBe('warn');
    expect(toast?.text).toContain('已同步 Apple 提醒事项「我的提醒」');
    expect(toast?.text).toContain('新增 5 · 更新 1 · 完成 2');
    expect(toast?.text).toContain('第 3 条写入失败：列表被锁定');
    expect(toast?.text).not.toContain('第二条错误');
  });
});
