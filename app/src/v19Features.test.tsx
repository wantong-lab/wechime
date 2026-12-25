import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import type { Task, WechatSession } from './api/types';
import { DismissNoiseModal } from './components/workspace/DismissNoiseModal';
import { describeFilter } from './components/workspace/TaskWorkspace';
import { resetAppStore, useAppStore } from './stores/appStore';
import { DEFAULT_TASK_FILTER } from './utils/tasks';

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

function renderRoute(route: 'main' | 'float' | 'pill') {
  window.location.hash = `#/${route}`;
  useAppStore.getState().setRoute(route);
  return render(<App />);
}

function makeTask(overrides: Partial<Task> & { id: string }): Task {
  return {
    title: `任务 ${overrides.id}`,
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
    urgency: null,
    createdAt: '2026-12-20T02:00:00.000Z',
    updatedAt: '2026-12-20T02:00:00.000Z',
    completedAt: null,
    ...overrides,
  };
}

let client: MockCoreClient;

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/main';
  client = installFastMock();
});

describe('v1.9 stable chat filter labels', () => {
  it('resolves chat keys to human labels and never exposes raw id keys', () => {
    const key = 'id:acct:123%40chatroom';
    expect(describeFilter({ ...DEFAULT_TASK_FILTER, chat: key }, [{ key, name: '项目交付群' }])).toBe('项目交付群');
    expect(describeFilter({ ...DEFAULT_TASK_FILTER, chat: '项目交付群' }, [{ name: '项目交付群' }])).toBe('项目交付群');
    expect(describeFilter({ ...DEFAULT_TASK_FILTER, chat: 'id:acct:unknown' })).toBe('微信群聊');
    expect(describeFilter({ ...DEFAULT_TASK_FILTER, chat: 'name:行政通知群' })).toBe('行政通知群');
    expect(describeFilter({ ...DEFAULT_TASK_FILTER, chat: '行政通知群' })).toBe('行政通知群');
    expect(describeFilter({ ...DEFAULT_TASK_FILTER, chat: 'name:' })).toBe('微信群聊');
  });
});

describe('v1.9 SettingsTab synthesized session names', () => {
  it('excludes synthesized names from watch/ignore alias matching and toggles by talker only', async () => {
    const sessions: WechatSession[] = [
      {
        talker: '999@chatroom',
        name: '综合通知群（自动）',
        nameSynthesized: true,
        isGroup: true,
        unread: 0,
        lastTime: null,
        lastTimeIso: null,
      },
      {
        talker: '777@chatroom',
        name: '新合成群',
        nameSynthesized: true,
        isGroup: true,
        unread: 0,
        lastTime: null,
        lastTimeIso: null,
      },
    ];
    vi.spyOn(client, 'listWechatSessions').mockResolvedValue({ available: true, sessions });
    await client.updateConfig({
      watch_sessions: ['综合通知群（自动）'],
      ignore_sessions: ['综合通知群（自动）'],
    });
    const updateSpy = vi.spyOn(client, 'updateConfig');

    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '微信本地数据库' })).toBeTruthy());
    fireEvent.click(screen.getByRole('tab', { name: '同步与提醒' }));
    await waitFor(() => expect(screen.getByRole('heading', { name: '同步策略' })).toBeTruthy());
    const picker = container.querySelector('.qq-session-picker') as HTMLElement;
    await waitFor(() => expect(picker.querySelectorAll('.qq-session-row')).toHaveLength(2));

    const synthRow = picker.querySelector('[data-session-name="综合通知群（自动）"]') as HTMLElement;
    expect(synthRow).toBeTruthy();
    expect(synthRow.querySelector('.qq-session-row__name')?.textContent).toBe('综合通知群（自动）');
    // Legacy display-name entries in watch/ignore must not mark a synthesized row as active.
    expect(synthRow.className).not.toContain('is-watching');
    expect(synthRow.className).not.toContain('is-ignored');
    expect(within(synthRow).getByRole('button', { name: '+ 关注' }).getAttribute('aria-pressed')).toBe('false');
    expect(within(synthRow).getByRole('button', { name: '屏蔽' }).getAttribute('aria-pressed')).toBe('false');

    // Toggling watch on a synthesized row stores the exact talker, never the synthesized name.
    const freshRow = picker.querySelector('[data-session-name="新合成群"]') as HTMLElement;
    fireEvent.click(within(freshRow).getByRole('button', { name: '+ 关注' }));
    expect(freshRow.className).toContain('is-watching');

    // Toggling ignore on the other synthesized row stores its exact talker.
    fireEvent.click(within(synthRow).getByRole('button', { name: '屏蔽' }));
    expect(synthRow.className).toContain('is-ignored');

    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(updateSpy).toHaveBeenCalled());
    const update = updateSpy.mock.calls.at(-1)?.[0];
    expect(update?.watch_sessions).toContain('777@chatroom');
    expect(update?.watch_sessions).not.toContain('新合成群');
    expect(update?.ignore_sessions).toContain('999@chatroom');
    expect(update?.ignore_sessions).not.toContain('新合成群');
  });
});

describe('v1.9 DismissNoiseModal chatId fallback', () => {
  it('shows chatId when chatName is absent and enables mute', async () => {
    const dismiss = vi.fn().mockResolvedValue(true);
    const original = useAppStore.getState().dismissTaskAsNoise;
    useAppStore.setState({ dismissTaskAsNoise: dismiss });
    try {
      const task = makeTask({ id: 'tsk_chat_id_only', platform: 'wechat', chatId: '123@chatroom', chatName: null });
      render(<DismissNoiseModal task={task} onClose={() => {}} />);
      expect(screen.getByText('来源会话：123@chatroom')).toBeTruthy();
      const checkbox = screen.getByRole('checkbox', {
        name: /同时屏蔽会话「123@chatroom」/,
      }) as HTMLInputElement;
      expect(checkbox.disabled).toBe(false);
      fireEvent.click(checkbox);
      fireEvent.click(screen.getByRole('button', { name: /确认非待办/ }));
      await waitFor(() =>
        expect(dismiss).toHaveBeenCalledWith(task.id, { muteChat: true, noiseKeyword: undefined }),
      );
    } finally {
      useAppStore.setState({ dismissTaskAsNoise: original });
    }
  });

  it('falls back to 未知群聊 and disables mute when both chat fields are absent', () => {
    const task = makeTask({ id: 'tsk_no_chat', platform: 'wechat', chatId: null, chatName: null });
    render(<DismissNoiseModal task={task} onClose={() => {}} />);
    expect(screen.getByText('来源会话：未知群聊')).toBeTruthy();
    const checkbox = screen.getByRole('checkbox', { name: /同时屏蔽会话「未知群聊」/ }) as HTMLInputElement;
    expect(checkbox.disabled).toBe(true);
  });
});
