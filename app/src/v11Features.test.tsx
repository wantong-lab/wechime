import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { App } from './App';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import { resetAppStore, useAppStore, type RouteName } from './stores/appStore';
import { setDesktopNotifier } from './utils/notifications';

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

function openPaletteFromToolbar(): HTMLElement {
  fireEvent.click(screen.getByRole('button', { name: '打开命令面板' }));
  const palette = document.querySelector('#RetroCommandPalette') as HTMLElement;
  expect(palette).toBeTruthy();
  return palette;
}

function paletteInput(): HTMLInputElement {
  return screen.getByLabelText('命令面板搜索') as HTMLInputElement;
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

describe('Retro QQ 2007 Cmd+K command palette', () => {
  it('opens via Cmd+K / Ctrl+K / toolbar trigger and closes via Escape, shortcut toggle and buttons', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const palette = openPaletteFromToolbar();
    expect(palette.getAttribute('role')).toBe('dialog');
    expect(palette.getAttribute('aria-modal')).toBe('true');
    expect(palette.id).toBe('RetroCommandPalette');
    const input = paletteInput();
    await waitFor(() => expect(document.activeElement).toBe(input));

    // Quick actions listed in the unfiltered palette.
    for (const label of [
      '立即同步微信',
      '补扫 3h',
      '新建待办',
      '打开/隐藏置顶浮窗',
      '切到边缘悬浮球',
      '打开同步与 AI 设置',
      '快速新建',
    ]) {
      expect(within(palette).getByText(label)).toBeTruthy();
    }

    fireEvent.keyDown(input, { key: 'Escape' });
    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeNull());

    // Cmd+K opens and Cmd+K toggles closed.
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeTruthy());
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeNull());

    // Ctrl+K also opens; the close button dismisses.
    fireEvent.keyDown(window, { key: 'K', ctrlKey: true });
    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeTruthy());
    fireEvent.click(screen.getByRole('button', { name: '关闭命令面板' }));
    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeNull());
  });

  it('supports ArrowUp / ArrowDown / Enter navigation across filtered actions and opens settings', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    openPaletteFromToolbar();
    const input = paletteInput();
    fireEvent.change(input, { target: { value: '同步' } });

    const options = () => Array.from(container.querySelectorAll<HTMLElement>('.qq-cmdk__item'));
    expect(options().length).toBeGreaterThanOrEqual(2);
    expect(options()[0]?.getAttribute('aria-selected')).toBe('true');
    expect(options()[0]?.textContent).toContain('立即同步微信');

    // ArrowUp wraps to the last item; ArrowDown returns to the first.
    fireEvent.keyDown(input, { key: 'ArrowUp' });
    expect(options()[options().length - 1]?.getAttribute('aria-selected')).toBe('true');
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    expect(options()[0]?.getAttribute('aria-selected')).toBe('true');

    // ArrowDown selects "打开同步与 AI 设置"; Enter activates it.
    fireEvent.keyDown(input, { key: 'ArrowDown' });
    const active = container.querySelector('.qq-cmdk__item.is-active') as HTMLElement;
    expect(active.textContent).toContain('打开同步与 AI 设置');
    fireEvent.keyDown(input, { key: 'Enter' });

    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeNull());
    expect(useAppStore.getState().activeView).toBe('settings');
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    expect(screen.getByRole('tab', { name: '微信数据' }).getAttribute('aria-selected')).toBe('true');
  });

  it('navigates Enter on a task to the Todos tab, filters it and opens its chat context', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    // Start from Settings to prove the palette switches back to Todos.
    act(() => {
      useAppStore.getState().setActiveView('settings');
    });
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());

    openPaletteFromToolbar();
    const input = paletteInput();
    fireEvent.change(input, { target: { value: '验收' } });
    const first = container.querySelector('.qq-cmdk__item[data-item-kind="task"]') as HTMLElement;
    expect(first?.textContent).toContain('客户验收评审');
    expect(first?.getAttribute('aria-selected')).toBe('true');

    fireEvent.keyDown(input, { key: 'Enter' });

    await waitFor(() => expect(document.querySelector('#RetroCommandPalette')).toBeNull());
    expect(useAppStore.getState().activeView).toBe('tasks');
    expect(useAppStore.getState().filter.q).toBe('客户验收评审：准备演示环境与验收 Checklist');
    await waitFor(() => expect(screen.getByRole('dialog', { name: '查看微信原话' })).toBeTruthy());
    await waitFor(() => expect(container.querySelector('.qq-chat-msg.is-anchor')).toBeTruthy());
    fireEvent.click(screen.getByRole('button', { name: '关闭原话窗口' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());
  });

  it('creates a task directly via > 标题 and via the 快速新建 fallback result', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    openPaletteFromToolbar();
    let input = paletteInput();
    fireEvent.change(input, { target: { value: '> 买牛奶' } });
    const quickItem = container.querySelector('.qq-cmdk__item') as HTMLElement;
    expect(quickItem.textContent).toContain('快速新建「买牛奶」');
    expect(quickItem.getAttribute('aria-selected')).toBe('true');
    fireEvent.keyDown(input, { key: 'Enter' });

    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(11));
    expect(useAppStore.getState().tasks.some((task) => task.title === '买牛奶' && task.platform === 'manual' && task.status === 'todo')).toBe(true);
    expect(document.querySelector('#RetroCommandPalette')).toBeNull();

    // Query with no matching command/task offers a quick-create fallback at the end.
    openPaletteFromToolbar();
    input = paletteInput();
    fireEvent.change(input, { target: { value: '完全不存在的新待办' } });
    const fallback = container.querySelector('.qq-cmdk__item') as HTMLElement;
    expect(fallback.textContent).toContain('快速新建「完全不存在的新待办」');
    fireEvent.keyDown(input, { key: 'Enter' });

    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(12));
    expect(useAppStore.getState().tasks.some((task) => task.title === '完全不存在的新待办')).toBe(true);
  });

  it('ignores Enter / arrows / Escape while a Chinese IME composition is active', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    openPaletteFromToolbar();
    const input = paletteInput();
    fireEvent.change(input, { target: { value: '> 输入法测试' } });
    expect(container.querySelector('.qq-cmdk__item')?.textContent).toContain('快速新建「输入法测试」');

    // Native isComposing flag must not trigger quick-create or close the panel.
    const imeEnter = new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true });
    fireEvent(input, imeEnter);
    expect(document.querySelector('#RetroCommandPalette')).toBeTruthy();
    expect(useAppStore.getState().tasks).toHaveLength(10);

    // Legacy IME keyCode 229 path.
    fireEvent.keyDown(input, { key: 'Enter', keyCode: 229 });
    expect(document.querySelector('#RetroCommandPalette')).toBeTruthy();
    expect(useAppStore.getState().tasks).toHaveLength(10);

    // Arrow keys must not move selection while composing.
    const arrowCompose = new KeyboardEvent('keydown', { key: 'ArrowDown', isComposing: true, bubbles: true, cancelable: true });
    fireEvent(input, arrowCompose);
    expect(container.querySelector('.qq-cmdk__item.is-active')?.textContent).toContain('快速新建「输入法测试」');

    // Escape cancels the IME candidate window, not the palette.
    const escapeInput = new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true });
    fireEvent(input, escapeInput);
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true, cancelable: true }));
    expect(document.querySelector('#RetroCommandPalette')).toBeTruthy();

    // compositionStart / compositionEnd fallback even if native flags are absent.
    fireEvent.compositionStart(input);
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(document.querySelector('#RetroCommandPalette')).toBeTruthy();
    expect(useAppStore.getState().tasks).toHaveLength(10);
    fireEvent.compositionEnd(input);

    // After composition ends, Enter behaves normally again.
    fireEvent.keyDown(input, { key: 'Enter' });
    await waitFor(() => expect(useAppStore.getState().tasks).toHaveLength(11));
    expect(useAppStore.getState().tasks.some((task) => task.title === '输入法测试')).toBe(true);
    expect(document.querySelector('#RetroCommandPalette')).toBeNull();
  });

  it('runs quick actions such as toggling the floating window', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    openPaletteFromToolbar();
    fireEvent.click(screen.getByRole('option', { name: /打开\/隐藏置顶浮窗/ }));
    await waitFor(() => expect(useAppStore.getState().floatVisible).toBe(true));
    expect(document.querySelector('#RetroCommandPalette')).toBeNull();

    openPaletteFromToolbar();
    fireEvent.click(screen.getByRole('option', { name: /切到边缘悬浮球/ }));
    await waitFor(() => expect(useAppStore.getState().pillVisible).toBe(false));
  });
});

describe('TaskContextModal (查看原话)', () => {
  it('opens from every wechat TaskCard in main window, highlights the anchor and is strictly read-only', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    // Only wechat-sourced cards expose 查看原话 (6 seeded wechat tasks vs 4 manual).
    expect(container.querySelectorAll('.qq-context-btn')).toHaveLength(6);
    const manualCard = container.querySelector('[data-task-id="tsk_mock_004"]') as HTMLElement;
    expect(within(manualCard).queryByRole('button', { name: '查看原话' })).toBeNull();

    const wechatCard = container.querySelector('[data-task-id="tsk_mock_001"]') as HTMLElement;
    fireEvent.click(within(wechatCard).getByRole('button', { name: '查看原话' }));

    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.querySelector('.qq-chat-log')).toBeTruthy());
    expect(dialog.textContent).toContain('查看原话 · 研究生通知群');
    expect(dialog.textContent).not.toContain('安全只读');

    const anchors = dialog.querySelectorAll('.qq-chat-msg.is-anchor');
    expect(anchors).toHaveLength(1);
    const anchor = anchors[0] as HTMLElement;
    expect(anchor.getAttribute('data-anchor')).toBe('true');
    expect(anchor.textContent).toContain('命中原话');
    expect(anchor.textContent).toContain('教务老师');
    expect(anchor.textContent).toContain('请将 PDF 终稿上传至教务系统');
    expect(anchor.querySelector('.qq-chat-msg__head')?.textContent).toMatch(/教务老师\s*\d{2}:\d{2}:\d{2}/);

    const selfMessages = dialog.querySelectorAll('.qq-chat-msg.is-self');
    expect(selfMessages.length).toBeGreaterThan(0);
    expect(selfMessages[0]?.getAttribute('data-self')).toBe('true');
    expect(selfMessages[0]?.querySelector('.qq-chat-msg__head')?.textContent).toMatch(/我\s*\d{2}:\d{2}:\d{2}/);

    // Non-self, non-anchor messages render as well.
    expect(dialog.querySelectorAll('.qq-chat-msg:not(.is-self):not(.is-anchor)').length).toBeGreaterThan(0);

    // Strictly read-only: no inputs/forms and no send/reply controls.
    expect(dialog.querySelectorAll('input, textarea, select, form')).toHaveLength(0);
    const buttons = within(dialog).getAllByRole('button');
    expect(buttons.some((button) => /发送|回复|提交|发送消息/.test(button.textContent ?? ''))).toBe(false);

    // Escape closes the modal.
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());
  });

  it('is accessible from the floating widget list', async () => {
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThan(0));

    const wechatRow = container.querySelector('.qq-fb-task[data-task-id="tsk_mock_001"]') as HTMLElement;
    expect(within(wechatRow).getByRole('button', { name: '查看原话' })).toBeTruthy();
    const manualRow = container.querySelector('.qq-fb-task[data-task-id="tsk_mock_004"]') as HTMLElement;
    expect(within(manualRow).queryByRole('button', { name: '查看原话' })).toBeNull();

    fireEvent.click(within(wechatRow).getByRole('button', { name: '查看原话' }));
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.querySelector('.qq-chat-msg.is-anchor')).toBeTruthy());
    fireEvent.click(within(dialog).getByRole('button', { name: '关闭' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());
  });

  it('shows a graceful unavailable state for manual tasks', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const manual = useAppStore.getState().tasks.find((task) => task.id === 'tsk_mock_004')!;
    act(() => {
      useAppStore.getState().openTaskContext(manual);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.textContent).toContain('暂不可查看原话'));
    expect(dialog.textContent).toContain('该待办为手动创建');
    expect(dialog.querySelector('.qq-chat-log')).toBeNull();
    expect(dialog.querySelectorAll('input, textarea, form')).toHaveLength(0);
    fireEvent.click(within(dialog).getByRole('button', { name: '关闭' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '查看微信原话' })).toBeNull());
  });

  it('shows error and empty states with retry', async () => {
    const client = installFastMock();
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    const task = useAppStore.getState().tasks.find((item) => item.id === 'tsk_mock_001')!;
    const original = client.getTaskContext.bind(client);
    let call = 0;
    client.getTaskContext = async () => {
      call += 1;
      if (call === 1) throw 'HTTP 500: {"error":"微信数据库尚未解密"}';
      return { available: true, reason: '', taskId: task.id, talker: 'mock_chat', talkerName: '研究生通知群', messages: [] };
    };

    act(() => {
      useAppStore.getState().openTaskContext(task);
    });
    const dialog = await screen.findByRole('dialog', { name: '查看微信原话' });
    await waitFor(() => expect(dialog.textContent).toContain('读取原话失败'));
    expect(dialog.textContent).toContain('微信数据库尚未解密');

    fireEvent.click(within(dialog).getByRole('button', { name: '重试' }));
    await waitFor(() => expect(dialog.textContent).toContain('没有找到原话上下文'));
    client.getTaskContext = original;
  });
});

describe('Settings visual session picker & notifications', () => {
  // Heavy session-picker interaction suite; allow extra time under parallel jsdom load.
  it('filters sessions, toggles watch/ignore with mutual exclusion, removes chips and persists config', async () => {
    const client = installFastMock();
    const sent: Array<{ title: string; body: string }> = [];
    setDesktopNotifier(async (title, body) => {
      sent.push({ title, body });
      return true;
    });
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy());
    fireEvent.click(screen.getByRole('tab', { name: '同步与提醒' }));
    expect(screen.getByRole('tab', { name: '同步与提醒' }).getAttribute('aria-selected')).toBe('true');

    const picker = container.querySelector('.qq-session-picker') as HTMLElement;
    expect(picker).toBeTruthy();
    await waitFor(() => expect(picker.querySelectorAll('.qq-session-row').length).toBeGreaterThanOrEqual(6));
    expect(within(picker).getByText('从微信会话选择')).toBeTruthy();
    expect(picker.querySelector('[data-session-name="研究生通知群"]')).toBeTruthy();
    expect(picker.querySelector('[data-session-name="张师兄"]')).toBeTruthy();

    const row = (name: string): HTMLElement => picker.querySelector(`[data-session-name="${name}"]`) as HTMLElement;
    // Seed config watches three groups.
    expect(within(row('研究生通知群')).getByRole('button', { name: '已关注' }).getAttribute('aria-pressed')).toBe('true');
    expect(within(row('家庭群')).getByRole('button', { name: '屏蔽' }).getAttribute('aria-pressed')).toBe('false');
    expect(container.querySelectorAll('.qq-chip--watch').length).toBe(3);

    // Search + groups-only filters.
    fireEvent.change(screen.getByLabelText('搜索微信会话'), { target: { value: '项目交付' } });
    await waitFor(() => expect(picker.querySelectorAll('.qq-session-row')).toHaveLength(1));
    expect(row('项目交付群')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('搜索微信会话'), { target: { value: '' } });

    fireEvent.click(screen.getByRole('switch', { name: '仅看群聊' }));
    await waitFor(() => expect(picker.querySelector('[data-session-name="张师兄"]')).toBeNull());
    expect(picker.querySelector('[data-session-name="家庭群"]')).toBeTruthy();
    fireEvent.click(screen.getByRole('switch', { name: '仅看群聊' }));
    await waitFor(() => expect(picker.querySelector('[data-session-name="张师兄"]')).toBeTruthy());

    // Ignore a non-watched group, then move it to watch (+ 关注 removes from ignore).
    fireEvent.click(within(row('家庭群')).getByRole('button', { name: '屏蔽' }));
    expect(row('家庭群').className).toContain('is-ignored');
    expect(within(row('家庭群')).getByRole('button', { name: '屏蔽' }).getAttribute('aria-pressed')).toBe('true');
    expect(within(row('家庭群')).getByRole('button', { name: '+ 关注' }).getAttribute('aria-pressed')).toBe('false');
    expect(screen.getByRole('button', { name: '取消屏蔽：家庭群' })).toBeTruthy();

    fireEvent.click(within(row('家庭群')).getByRole('button', { name: '+ 关注' }));
    expect(row('家庭群').className).toContain('is-watching');
    expect(row('家庭群').className).not.toContain('is-ignored');
    expect(within(row('家庭群')).getByRole('button', { name: '已关注' }).getAttribute('aria-pressed')).toBe('true');
    expect(within(row('家庭群')).getByRole('button', { name: '屏蔽' }).getAttribute('aria-pressed')).toBe('false');
    expect(screen.queryByRole('button', { name: '取消屏蔽：家庭群' })).toBeNull();
    expect(screen.getByRole('button', { name: '移除关注：家庭群' })).toBeTruthy();

    // Ignore a watched group (屏蔽 removes it from watch).
    fireEvent.click(within(row('项目交付群')).getByRole('button', { name: '屏蔽' }));
    expect(row('项目交付群').className).toContain('is-ignored');
    expect(within(row('项目交付群')).getByRole('button', { name: '+ 关注' }).getAttribute('aria-pressed')).toBe('false');
    expect(screen.queryByRole('button', { name: '移除关注：项目交付群' })).toBeNull();
    expect(screen.getByRole('button', { name: '取消屏蔽：项目交付群' })).toBeTruthy();

    // Remove a chip via ×.
    fireEvent.click(screen.getByRole('button', { name: '移除关注：家庭群' }));
    expect(screen.queryByRole('button', { name: '移除关注：家庭群' })).toBeNull();

    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() =>
      expect(useAppStore.getState().config?.watchSessions).toEqual(['123456@chatroom', '345678@chatroom']),
    );
    expect(useAppStore.getState().config?.ignoreSessions).toEqual(['234567@chatroom']);
    expect(useAppStore.getState().config?.notificationsEnabled).toBe(true);
    expect((await client.getConfig()).ignoreSessions).toEqual(['234567@chatroom']);

    // Remove the ignore chip and persist the cleared blacklist.
    fireEvent.click(screen.getByRole('button', { name: '取消屏蔽：项目交付群' }));
    expect(screen.queryByRole('button', { name: '取消屏蔽：项目交付群' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.ignoreSessions).toEqual([]));
    expect(useAppStore.getState().config?.watchSessions).toEqual(['123456@chatroom', '345678@chatroom']);

    // Test notification button invokes the native transport.
    fireEvent.click(screen.getByRole('button', { name: '测试通知' }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.title).toContain('系统通知测试');
    await waitFor(() => expect(useAppStore.getState().toasts.at(-1)?.text).toContain('已发送测试系统通知'));

    // Toggle notifications off, save, verify persisted; then re-enable.
    const notifySwitch = screen.getByRole('switch', { name: '系统通知' });
    expect(notifySwitch.getAttribute('aria-checked')).toBe('true');
    fireEvent.click(notifySwitch);
    expect(notifySwitch.getAttribute('aria-checked')).toBe('false');
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.notificationsEnabled).toBe(false));
    fireEvent.click(screen.getByRole('switch', { name: '系统通知' }));
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(useAppStore.getState().config?.notificationsEnabled).toBe(true));
  }, 90_000);
});
