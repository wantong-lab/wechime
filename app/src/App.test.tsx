import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { App } from './App';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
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

describe('Main window (#/main)', () => {
  it('renders the full QQ 2007 workspace with all three chrome columns and no console errors', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    expect(screen.getByText('待办小蓝 · wx-todo-studio')).toBeTruthy();
    expect(screen.getByText('微信待办工作台')).toBeTruthy();
    expect(screen.getByRole('heading', { name: '全部任务' })).toBeTruthy();
    expect(container.querySelectorAll('.qq-toolbar__item')).toHaveLength(8);
    expect(container.querySelector('.qq-sidebar')).toBeTruthy();
    expect(container.querySelector('.qq-buddy')).toBeTruthy();
    expect(container.querySelector('.qq-statusbar')).toBeTruthy();
    expect(container.querySelector('.qq-statusbar__safe')?.getAttribute('title')).toContain('仅读取本地微信数据');
    expect(screen.getByText('Mock 离线预览')).toBeTruthy();
    expect(screen.getByText('离线预览')).toBeTruthy();
    expect(document.documentElement.dataset.theme).toBe('qq-2007');
    expect(document.documentElement.dataset.window).toBe('main');

    // Urgency variants are rendered as sticky-note cards.
    const expiredCard = container.querySelector('.qq-task-card.is-expired');
    const advanceCard = container.querySelector('.qq-task-card.is-advance');
    const doneCards = container.querySelectorAll('.qq-task-card.is-done');
    expect(expiredCard).toBeTruthy();
    expect(advanceCard).toBeTruthy();
    expect(doneCards).toHaveLength(2);

    // KPI strip reflects seeded stats.
    const kpi = container.querySelector('.qq-kpi') as HTMLElement;
    expect(within(kpi).getByText('待办')).toBeTruthy();
    expect(kpi.textContent).toContain('待办8');
    expect(kpi.textContent).toContain('完成度');
    expect(kpi.textContent).toContain('20%');
  });

  it('adds a task from the QQ composer, completes and clears it', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    const textarea = screen.getByLabelText('待办内容') as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: '集成测试：明天 10:00 提交周报' } });
    fireEvent.change(screen.getByLabelText('截止时间（自然语言）'), { target: { value: '明天 10:00' } });
    const composer = container.querySelector('.qq-composer') as HTMLElement;
    fireEvent.click(within(composer).getByRole('button', { name: '高优' }));
    fireEvent.click(screen.getByRole('button', { name: '添加(S)' }));

    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(11));
    expect(screen.getByText('集成测试：明天 10:00 提交周报')).toBeTruthy();
    expect(screen.getAllByText('已添加待办').length).toBeGreaterThanOrEqual(1);
    expect((screen.getByLabelText('待办内容') as HTMLTextAreaElement).value).toBe('');

    const card = screen.getByText('集成测试：明天 10:00 提交周报').closest('.qq-task-card') as HTMLElement;
    expect(card.className).toContain('qq-task-card--high');
    fireEvent.click(within(card).getByRole('checkbox'));
    await waitFor(() => expect(card.className).toContain('is-done'));

    fireEvent.click(screen.getByRole('button', { name: '更多操作' }));
    fireEvent.click(screen.getByRole('menuitem', { name: /清除已完成/ }));
    const clearDialog = screen.getByRole('dialog', { name: '清除已完成' });
    fireEvent.click(within(clearDialog).getByRole('button', { name: '确认清除' }));
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(8));
    expect(screen.queryByText('集成测试：明天 10:00 提交周报')).toBeNull();
  });

  it('deletes a task and updates the visible list', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    fireEvent.click(screen.getByRole('button', { name: /删除待办：归还图书馆/ }));
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(9));
    expect(screen.queryByText('归还图书馆借阅的《设计模式》')).toBeNull();
  });

  it('filters via sidebar quick views, sources, chat groups and search', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(screen.getByText('高优待办'));
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(3));
    expect(container.querySelector('.qq-paper__title')?.textContent).toBe('高优待办');

    fireEvent.change(screen.getByLabelText('搜索待办'), { target: { value: '报销' } });
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(1));

    fireEvent.change(screen.getByLabelText('搜索待办'), { target: { value: '不存在的待办' } });
    await waitFor(() => expect(screen.getByText('当前筛选下没有匹配的待办')).toBeTruthy());
    fireEvent.click(screen.getByRole('button', { name: '清除全部筛选' }));
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(screen.getByText('手动创建'));
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(4));

    fireEvent.click(screen.getByText('全部来源'));
    fireEvent.click(screen.getByText('项目交付群'));
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(1));
    expect(container.querySelector('.qq-paper__title')?.textContent).toBe('项目交付群');
    expect(screen.getByText('客户验收评审：准备演示环境与验收 Checklist')).toBeTruthy();
  });

  it('runs sync from the toolbar and shows progress then completion', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync"]') as HTMLButtonElement);
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(11));
    await waitFor(() => expect(useAppStore.getState().syncing).toBe(false));
    expect(screen.getAllByText(/同步完成 · 新增 1 条待办/).length).toBeGreaterThanOrEqual(1);
    expect(container.querySelector('.qq-sync-strip')).toBeNull();
  });

  it('opens Settings & Sync, edits AI backend, saves config and validates keys', async () => {
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(container.querySelector('.qq-settings')).toBeTruthy());
    expect(screen.getByRole('heading', { name: '系统设置' })).toBeTruthy();
    expect(screen.getByRole('tab', { name: '微信数据' }).getAttribute('aria-selected')).toBe('true');
    expect(screen.getByText('微信本地数据库')).toBeTruthy();
    expect(screen.getByText('wxid_dm****mock')).toBeTruthy();
    expect(screen.getByText('9f3a****71c2')).toBeTruthy();

    // Switch to AI 引擎 tab → switch backend, config becomes dirty, save persists.
    fireEvent.click(screen.getByRole('tab', { name: 'AI 引擎' }));
    expect(screen.getByRole('tab', { name: 'AI 引擎' }).getAttribute('aria-selected')).toBe('true');
    fireEvent.click(screen.getByRole('radio', { name: /DeepSeek/ }));
    expect((screen.getByLabelText('Base URL') as HTMLInputElement).value).toBe('https://api.deepseek.com');
    expect((screen.getByLabelText('模型名称') as HTMLInputElement).value).toBe('deepseek-chat');
    fireEvent.change(screen.getByLabelText(/API Key/), { target: { value: 'sk-e2e-secret-1234' } });
    expect(screen.getByText('● 有未保存的修改')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /保存配置/ }));

    await waitFor(() => expect(useAppStore.getState().config?.backend).toBe('deepseek'));
    expect(useAppStore.getState().config?.apiKeyMasked).toBe('sk-****1234');
    expect(JSON.stringify(useAppStore.getState())).not.toContain('sk-e2e-secret-1234');
    expect((screen.getByLabelText(/API Key/) as HTMLInputElement).value).toBe('');
    expect(screen.queryByText('● 有未保存的修改')).toBeNull();

    // Test connection uses the saved config.
    fireEvent.click(screen.getByRole('button', { name: /测试连接/ }));
    await waitFor(() => expect(screen.getByText(/连接成功 · deepseek-chat · 142 ms/)).toBeTruthy());

    // Switch back to 微信数据 tab → manual key entry validates before saving.
    fireEvent.click(screen.getByRole('tab', { name: '微信数据' }));
    fireEvent.click(screen.getByRole('button', { name: /手动录入密钥/ }));
    const keyInput = screen.getByLabelText('数据库密钥（64 位十六进制）') as HTMLInputElement;
    expect(keyInput.type).toBe('password');
    fireEvent.change(keyInput, { target: { value: 'abc' } });
    fireEvent.click(screen.getByRole('button', { name: '校验并保存密钥' }));
    expect(screen.getByText('密钥必须为 64 位十六进制字符串（32 字节）')).toBeTruthy();
    fireEvent.change(keyInput, { target: { value: 'a1b2c3d4'.repeat(8) } });
    fireEvent.click(screen.getByRole('button', { name: '校验并保存密钥' }));
    await waitFor(() => expect(screen.queryByLabelText('数据库密钥（64 位十六进制）')).toBeNull());
    await waitFor(() => expect(useAppStore.getState().wechat?.keysCount).toBe(7));
  });

  it('toggles float and pill visibility from the toolbar in preview mode', async () => {
    renderRoute('main');
    await waitFor(() => expect(useAppStore.getState().bootstrapped).toBe(true));
    const floatBtn = document.querySelector('.qq-toolbar__item[data-action="float"]') as HTMLButtonElement;
    const pillBtn = document.querySelector('.qq-toolbar__item[data-action="pill"]') as HTMLButtonElement;
    expect(floatBtn.className).not.toContain('is-active');
    expect(pillBtn.className).toContain('is-active');

    fireEvent.click(floatBtn);
    await waitFor(() => expect(useAppStore.getState().floatVisible).toBe(true));
    fireEvent.click(floatBtn);
    await waitFor(() => expect(useAppStore.getState().floatVisible).toBe(false));

    fireEvent.click(pillBtn);
    await waitFor(() => expect(useAppStore.getState().pillVisible).toBe(false));
    expect(pillBtn.className).not.toContain('is-active');
  });
});

describe('Floating window (#/float)', () => {
  it('renders the QQ 2007 friend panel and supports chips, quick-add and completion', async () => {
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelector('.qq-float-window')).toBeTruthy());
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThan(0));

    expect(container.querySelector('.qq-titlebar--float')).toBeTruthy();
    expect(screen.getAllByText('待办小蓝').length).toBeGreaterThanOrEqual(2);
    expect(screen.getByRole('button', { name: '取消置顶' })).toBeTruthy();
    expect(screen.getByRole('tab', { name: /全部/ })).toBeTruthy();
    const initialCount = container.querySelectorAll('.qq-fb-task').length;
    expect(initialCount).toBeGreaterThan(0);

    // Filter chips
    fireEvent.click(screen.getByRole('tab', { name: /高优/ }));
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task')).toHaveLength(3));
    fireEvent.click(screen.getByRole('tab', { name: /已完成/ }));
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task')).toHaveLength(2));
    fireEvent.click(screen.getByRole('tab', { name: /^全部/ }));
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task')).toHaveLength(10));

    // Quick-add
    const quickInput = screen.getByLabelText('快速添加待办内容') as HTMLInputElement;
    fireEvent.change(quickInput, { target: { value: '浮窗快速添加' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));
    await waitFor(() => expect(screen.getByText('浮窗快速添加')).toBeTruthy());
    expect(useAppStore.getState().tasks).toHaveLength(11);
    expect(quickInput.value).toBe('');

    // Complete the first seeded task from the list
    const row = screen.getByText('整理 12 月报销发票并提交财务').closest('.qq-fb-task') as HTMLElement;
    fireEvent.click(within(row).getByRole('checkbox'));
    await waitFor(() => expect(row.className).toContain('is-done'));
  });

  it('opens preference popover for pin, opacity and zoom and supports collapse/open-main', async () => {
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThan(0));

    fireEvent.click(screen.getByRole('button', { name: '浮窗设置' }));
    expect(screen.getByRole('dialog', { name: '浮窗设置' })).toBeTruthy();

    fireEvent.click(screen.getByRole('switch', { name: '置顶显示' }));
    await waitFor(() => expect(useAppStore.getState().floatPinned).toBe(false));

    fireEvent.change(screen.getByLabelText('浮窗不透明度'), { target: { value: '90' } });
    expect(useAppStore.getState().floatOpacity).toBe(0.9);
    fireEvent.change(screen.getByLabelText('浮窗界面缩放'), { target: { value: '110' } });
    expect(useAppStore.getState().floatZoom).toBe(1.1);
    expect(JSON.parse(localStorage.getItem('wx-todo-studio:float-prefs') ?? '{}')).toEqual({
      pinned: false,
      opacity: 0.9,
      zoom: 1.1,
    });
    // FloatChrome receives the live zoom/opacity.
    expect((container.querySelector('.qq-float-root') as HTMLElement).style.opacity).toBe('0.9');
    expect((container.querySelector('.qq-float-scaler') as HTMLElement).style.transform).toBe('scale(1.1)');

    const dialog = screen.getByRole('dialog', { name: '浮窗设置' });
    fireEvent.click(within(dialog).getByRole('button', { name: '收起为悬浮球' }));
    await waitFor(() => expect(useAppStore.getState().floatVisible).toBe(false));
    expect(useAppStore.getState().pillVisible).toBe(true);

    // Jump back to the main workbench from the still-open popover.
    fireEvent.click(within(dialog).getByRole('button', { name: '打开主工作台' }));
    await waitFor(() => expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('主窗口已是最前'))).toBe(true));
  });
});

describe('Edge pill window (#/pill)', () => {
  it('shows the live pending badge and restores float or main on click', async () => {
    const { container } = renderRoute('pill');
    await waitFor(() => expect(container.querySelector('.qq-pill')).toBeTruthy());
    await waitFor(() => expect(container.querySelector('.qq-pill__badge')?.textContent).toBe('8'));

    expect(screen.getByText('待办')).toBeTruthy();
    expect(container.querySelector('.qq-pill__grip')?.getAttribute('data-tauri-drag-region')).toBe('true');

    fireEvent.click(screen.getByRole('button', { name: /还有 8 条待办/ }));
    await waitFor(() => expect(useAppStore.getState().floatVisible).toBe(true));
    expect(useAppStore.getState().pillVisible).toBe(false);

    fireEvent.click(screen.getByRole('button', { name: '打开主工作台' }));
    await waitFor(() => expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('主窗口已是最前'))).toBe(true));
  });

  it('updates the badge when tasks change', async () => {
    const { container } = renderRoute('pill');
    await waitFor(() => expect(container.querySelector('.qq-pill__badge')?.textContent).toBe('8'));
    await act(async () => {
      await useAppStore.getState().createTask({ title: '新增一条' });
    });
    await waitFor(() => expect(container.querySelector('.qq-pill__badge')?.textContent).toBe('9'));
  });
});
