import { fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { setWindowDragger } from '../../utils/windowCommands';
import { ThemeProvider, useTheme } from '../ThemeContext';
import { DEFAULT_THEME_ID, THEMES, applyTheme, getTheme, listThemes } from '../registry';
import type {
  BuddyPanelProps,
  PillProps,
  SidebarProps,
  StatusBarProps,
  TitleBarProps,
  ToolbarAction,
  ToolbarProps,
} from '../types';
import qq2007Theme from './index';
import skinCssRaw from './skin.css?raw';
import { EmblemIcon, Glyph, Mascot } from './icons';

describe('theme registry (3-layer Token + Skin + Chrome Slots)', () => {
  it('registers qq-2007 with manifest, token CSS, skin CSS and all chrome slots', () => {
    expect(DEFAULT_THEME_ID).toBe('qq-2007');
    expect(THEMES['qq-2007']).toBe(qq2007Theme);
    expect(listThemes()).toHaveLength(1);
    const manifest = qq2007Theme.manifest;
    expect(manifest.id).toBe('qq-2007');
    expect(manifest.name).toContain('QQ 2007');
    expect(manifest.windowTitle).toBe('待办小蓝 · WeChime');
    expect(manifest.slots.titleBar.surface).toBe('xp-luna-titlebar');
    expect(manifest.slots.toolbar.surface).toBe('aero-glass-toolbar');
    expect(manifest.slots.buddy).toMatchObject({ width: 216, name: '待办小蓝', level: 'LV 07' });
    expect(manifest.slots.float).toMatchObject({ width: 380, height: 600 });
    expect(manifest.slots.pill).toMatchObject({ width: 148, height: 42 });
    expect(manifest.visual.titlebarGradient).toEqual(['#4A95EA', '#2875D6', '#1D66C6', '#3B8AE5']);
    expect(manifest.visual.toolbarGradient).toEqual(['#F3F9FF', '#E1EFFE', '#CBE2FB']);

    for (const slot of [
      'TitleBar',
      'Toolbar',
      'Sidebar',
      'BuddyPanel',
      'StatusBar',
      'FloatChrome',
      'Pill',
      'Mascot',
      'Emblem',
    ] as const) {
      expect(typeof qq2007Theme.slots[slot]).toBe('function');
    }
    expect(typeof qq2007Theme.tokensCss).toBe('string');
    expect(typeof qq2007Theme.skinCss).toBe('string');
    expect(qq2007Theme.tokensCss.length).toBeGreaterThan(0);
    expect(qq2007Theme.skinCss.length).toBeGreaterThan(0);
  });

  it('applies data-theme and css variables to the document root', () => {
    applyTheme('qq-2007');
    expect(document.documentElement.dataset.theme).toBe('qq-2007');
    expect(document.documentElement.classList.contains('theme-qq-2007')).toBe(true);
    expect(document.documentElement.style.getPropertyValue('--theme-accent')).toBe('#2875d6');

    // Unknown ids fall back to the default theme.
    const fallback = applyTheme('does-not-exist');
    expect(fallback.manifest.id).toBe('qq-2007');
    expect(document.documentElement.dataset.theme).toBe('qq-2007');
  });

  it('provides the theme via context', () => {
    function Probe() {
      const theme = useTheme();
      return <span data-testid="probe">{theme.manifest.id}</span>;
    }
    render(
      <ThemeProvider>
        <Probe />
      </ThemeProvider>,
    );
    expect(screen.getByTestId('probe').textContent).toBe('qq-2007');
  });
});

describe('QQ2007TitleBar slot', () => {
  const baseProps = (): TitleBarProps => ({
    variant: 'main',
    title: '待办小蓝 · WeChime',
    subtitle: '只读微信待办工作台',
    windowLabel: 'main',
    onMinimize: vi.fn(),
    onToggleMaximize: vi.fn(),
    onClose: vi.fn(),
  });

  it('renders main chrome with emblem, title and XP control buttons', () => {
    const props = baseProps();
    const { container } = render(<qq2007Theme.slots.TitleBar {...props} />);
    const header = container.querySelector('.qq-titlebar');
    expect(header?.getAttribute('data-tauri-drag-region')).toBe('true');

    expect(screen.getByText('待办小蓝 · WeChime')).toBeTruthy();
    expect(screen.getByText('只读微信待办工作台')).toBeTruthy();
    expect(container.querySelector('.qq-emblem')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: '最小化' }));
    fireEvent.click(screen.getByRole('button', { name: '最大化或还原' }));
    fireEvent.click(screen.getByRole('button', { name: '隐藏主窗口' }));
    expect(props.onMinimize).toHaveBeenCalledTimes(1);
    expect(props.onToggleMaximize).toHaveBeenCalledTimes(1);
    expect(props.onClose).toHaveBeenCalledTimes(1);
  });

  it('renders float chrome with pin / collapse / open-main / close actions', () => {
    const props: TitleBarProps = {
      variant: 'float',
      title: '待办小蓝',
      windowLabel: 'float',
      pinned: true,
      onMinimize: vi.fn(),
      onToggleMaximize: vi.fn(),
      onClose: vi.fn(),
      onTogglePin: vi.fn(),
      onOpenMain: vi.fn(),
      onCollapse: vi.fn(),
    };
    render(<qq2007Theme.slots.TitleBar {...props} />);
    expect(screen.getByText('待办小蓝')).toBeTruthy();
    const pin = screen.getByRole('button', { name: '取消置顶' });
    expect(pin.getAttribute('aria-pressed')).toBe('true');
    fireEvent.click(pin);
    fireEvent.click(screen.getByRole('button', { name: '收起为边缘悬浮球' }));
    fireEvent.click(screen.getByRole('button', { name: '打开主工作台' }));
    fireEvent.click(screen.getByRole('button', { name: '隐藏浮窗' }));
    expect(props.onTogglePin).toHaveBeenCalledTimes(1);
    expect(props.onCollapse).toHaveBeenCalledTimes(1);
    expect(props.onOpenMain).toHaveBeenCalledTimes(1);
    expect(props.onClose).toHaveBeenCalledTimes(1);
  });
});

describe('QQ2007Toolbar slot', () => {
  const actions: ToolbarAction[] = [
    { id: 'sync', label: '立即同步', icon: 'sync', hint: '同步微信' },
    { id: 'lookback', label: '补扫 3h', icon: 'lookback', hint: '补扫' },
    { id: 'new', label: '新建待办', icon: 'new', hint: '新建' },
    { id: 'tasks', label: '待办视图', icon: 'tasks', hint: '任务', active: true },
    { id: 'settings', label: '同步与 AI', icon: 'settings', hint: '设置' },
    { id: 'float', label: '置顶浮窗', icon: 'float', hint: '浮窗' },
    { id: 'pill', label: '边缘悬浮球', icon: 'pill', hint: '悬浮球' },
  ];

  it('renders all seven actions and dispatches clicks', () => {
    const onAction = vi.fn();
    const props: ToolbarProps = { actions, onAction, syncing: false };
    const { container } = render(<qq2007Theme.slots.Toolbar {...props} />);
    const buttons = container.querySelectorAll('.qq-toolbar__item');
    expect(buttons).toHaveLength(7);
    expect(container.querySelectorAll('.qq-toolbar__sep')).toHaveLength(3);
    expect(screen.getByRole('button', { name: '待办视图' }).className).toContain('is-active');

    fireEvent.click(screen.getByRole('button', { name: '立即同步' }));
    expect(onAction).toHaveBeenCalledWith('sync');
    fireEvent.click(screen.getByRole('button', { name: '边缘悬浮球' }));
    expect(onAction).toHaveBeenCalledWith('pill');
  });

  it('shows live progress while syncing', () => {
    const props: ToolbarProps = { actions, onAction: vi.fn(), syncing: true, progressPercent: 42 };
    const { container } = render(<qq2007Theme.slots.Toolbar {...props} />);
    expect(screen.getByText('同步中 42%')).toBeTruthy();
    expect(container.querySelector('.qq-toolbar__spinner')).toBeTruthy();
    expect((container.querySelector('.qq-toolbar__progress-fill') as HTMLElement).style.transform).toBe('scaleX(0.42)');
  });
});

describe('QQ2007Sidebar slot', () => {
  function sidebarProps(overrides: Partial<SidebarProps> = {}): SidebarProps {
    return {
      activeView: 'tasks',
      filter: { quickView: 'all', platform: 'all', chat: null, q: '' },
      quickViews: [
        { id: 'all', label: '全部任务', count: 10, icon: 'all' },
        { id: 'todo', label: '待办中', count: 8, icon: 'todo' },
        { id: 'high', label: '高优待办', count: 3, icon: 'high', tone: 'danger' },
        { id: 'expired', label: '已过期', count: 1, icon: 'expired', tone: 'danger' },
        { id: 'advance', label: '提前提醒', count: 4, icon: 'advance', tone: 'warn' },
        { id: 'done', label: '已完成', count: 2, icon: 'done' },
      ],
      platforms: [
        { id: 'all', label: '全部来源', count: 10, icon: 'folder' },
        { id: 'wechat', label: '微信消息', count: 6, icon: 'wechat' },
        { id: 'manual', label: '手动创建', count: 4, icon: 'manual' },
      ],
      chatGroups: [
        { name: '项目交付群', count: 1, total: 1 },
        { name: '行政通知群', count: 1, total: 2 },
      ],
      health: null,
      connected: true,
      mode: 'mock',
      syncing: false,
      lastSyncLabel: '刚刚',
      onQuickView: vi.fn(),
      onPlatform: vi.fn(),
      onChat: vi.fn(),
      onOpenSettings: vi.fn(),
      onOpenTasks: vi.fn(),
      onNewTask: vi.fn(),
      onSearch: vi.fn(),
      ...overrides,
    };
  }

  it('renders the two collapsible groups, counts, single settings entry and presence card', () => {
    const props = sidebarProps();
    const { container } = render(<qq2007Theme.slots.Sidebar {...props} />);
    expect(screen.getByText('快捷视图')).toBeTruthy();
    expect(screen.getByText('来源分组')).toBeTruthy();
    expect(screen.getByText('系统设置')).toBeTruthy();
    expect(container.querySelectorAll('[data-settings-nav]')).toHaveLength(1);
    expect(screen.queryByText('置顶浮窗')).toBeNull();
    expect(screen.queryByText('边缘悬浮球')).toBeNull();
    expect(screen.queryByText('微信数据')).toBeNull();
    expect(screen.queryByText('AI 引擎')).toBeNull();
    expect(screen.queryByText('同步与提醒')).toBeNull();
    expect(screen.queryByText('系统与环境')).toBeNull();
    expect(container.querySelector('[data-quickview="all"]')?.textContent).toContain('10');
    expect(container.querySelector('[data-quickview="all"]')?.className).toContain('is-active');
    expect(container.querySelector('[data-quickview="high"]')?.className).toContain('tone-danger');
    expect(screen.getByText('离线预览 · Mock 数据')).toBeTruthy();
    expect(screen.getByText('预览')).toBeTruthy();
  });

  it('dispatches quick view, platform, chat, settings and search callbacks', () => {
    const props = sidebarProps();
    render(<qq2007Theme.slots.Sidebar {...props} />);
    fireEvent.click(screen.getByText('高优待办'));
    expect(props.onQuickView).toHaveBeenCalledWith('high');
    fireEvent.click(screen.getByText('微信消息'));
    expect(props.onPlatform).toHaveBeenCalledWith('wechat');
    fireEvent.click(screen.getByText('项目交付群'));
    expect(props.onChat).toHaveBeenCalledWith('项目交付群');
    fireEvent.click(screen.getByText('系统设置'));
    expect(props.onOpenSettings).toHaveBeenCalledTimes(1);

    const search = screen.getByLabelText('搜索待办') as HTMLInputElement;
    fireEvent.change(search, { target: { value: '周报' } });
    expect(props.onSearch).toHaveBeenCalledWith('周报');
  });

  it('uses stable chat keys for filtering while keeping the human label', () => {
    const props = sidebarProps({
      chatGroups: [
        { key: 'id:acct:123%40chatroom', name: '项目交付群', count: 2, total: 3 },
        { key: 'name:行政通知群', name: '行政通知群', count: 1, total: 1 },
      ],
    });
    const { container } = render(<qq2007Theme.slots.Sidebar {...props} />);
    const row = container.querySelector('[data-chat="项目交付群"]') as HTMLElement;
    expect(row.getAttribute('data-chat-key')).toBe('id:acct:123%40chatroom');
    expect(row.textContent).toContain('项目交付群');
    fireEvent.click(row);
    expect(props.onChat).toHaveBeenCalledWith('id:acct:123%40chatroom');
  });

  it('marks a chat active by key or legacy name and toggles it off', () => {
    const onChat = vi.fn();
    const chatGroups = [{ key: 'id:acct:123%40chatroom', name: '项目交付群', count: 1, total: 1 }];
    const { rerender } = render(
      <qq2007Theme.slots.Sidebar
        {...sidebarProps({
          filter: { quickView: 'all', platform: 'wechat', chat: 'id:acct:123%40chatroom', q: '' },
          chatGroups,
          onChat,
        })}
      />,
    );
    const row = document.querySelector('[data-chat="项目交付群"]') as HTMLElement;
    expect(row.className).toContain('is-active');
    fireEvent.click(row);
    expect(onChat).toHaveBeenCalledWith(null);

    rerender(
      <qq2007Theme.slots.Sidebar
        {...sidebarProps({
          filter: { quickView: 'all', platform: 'wechat', chat: '项目交付群', q: '' },
          chatGroups,
          onChat,
        })}
      />,
    );
    expect((document.querySelector('[data-chat="项目交付群"]') as HTMLElement).className).toContain('is-active');
  });

  it('toggles the bottom scroll fade only while content overflows below', () => {
    const { container } = render(<qq2007Theme.slots.Sidebar {...sidebarProps()} />);
    const scroll = container.querySelector('.qq-sidebar__scroll') as HTMLElement;
    let scrollTop = 0;
    Object.defineProperty(scroll, 'scrollHeight', { configurable: true, value: 600 });
    Object.defineProperty(scroll, 'clientHeight', { configurable: true, value: 400 });
    Object.defineProperty(scroll, 'scrollTop', {
      configurable: true,
      get: () => scrollTop,
      set: (value: number) => {
        scrollTop = value;
      },
    });
    expect(scroll.getAttribute('data-scroll-bottom-fade')).toBeNull();

    fireEvent.scroll(scroll);
    expect(scroll.getAttribute('data-scroll-bottom-fade')).toBe('true');

    scrollTop = 200;
    fireEvent.scroll(scroll);
    expect(scroll.getAttribute('data-scroll-bottom-fade')).toBeNull();

    scrollTop = 0;
    fireEvent.scroll(scroll);
    expect(scroll.getAttribute('data-scroll-bottom-fade')).toBe('true');

    // Window resize recomputes overflow state as well.
    scrollTop = 200;
    fireEvent(window, new Event('resize'));
    expect(scroll.getAttribute('data-scroll-bottom-fade')).toBeNull();
  });

  it('collapses groups and the whole sidebar rail', () => {
    const props = sidebarProps();
    const { container } = render(<qq2007Theme.slots.Sidebar {...props} />);
    fireEvent.click(screen.getByText('快捷视图'));
    expect(container.querySelector('[data-quickview="all"]')).toBeNull();
    fireEvent.click(screen.getByText('快捷视图'));
    expect(container.querySelector('[data-quickview="all"]')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: '收起侧栏' }));
    expect(container.querySelector('.qq-sidebar.is-rail')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '展开侧栏' }));
    expect(container.querySelector('.qq-sidebar.is-rail')).toBeNull();
  });

  it('expands chat groups beyond the first four on demand', () => {
    const chats = ['群一', '群二', '群三', '群四', '群五', '群六'].map((name) => ({ name, count: 1, total: 1 }));
    const { container } = render(<qq2007Theme.slots.Sidebar {...sidebarProps({ chatGroups: chats })} />);
    expect(container.querySelectorAll('.qq-group__row--chat')).toHaveLength(4);
    const more = screen.getByRole('button', { name: '展开其余 2 个群聊' });
    fireEvent.click(more);
    expect(container.querySelectorAll('.qq-group__row--chat')).toHaveLength(6);
    expect(screen.getByText('群六')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '收起群聊' }));
    expect(container.querySelectorAll('.qq-group__row--chat')).toHaveLength(4);
  });

  it('reflects live online and offline presence states', () => {
    const { rerender } = render(<qq2007Theme.slots.Sidebar {...sidebarProps({ mode: 'live', connected: true })} />);
    expect(screen.getByText('在线 · 本地微信')).toBeTruthy();
    expect(screen.getByText('在线')).toBeTruthy();
    rerender(<qq2007Theme.slots.Sidebar {...sidebarProps({ mode: 'live', connected: false })} />);
    expect(screen.getByText('离线 · 等待核心服务')).toBeTruthy();
    expect(screen.getByText('离线')).toBeTruthy();
  });
});

describe('QQ2007BuddyPanel slot', () => {
  function buddyProps(overrides: Partial<BuddyPanelProps> = {}): BuddyPanelProps {
    return {
      mascotName: '待办小蓝',
      level: 'LV 07',
      bubbleText: '还有 8 件待办等你处理！',
      mood: 'happy',
      connected: true,
      mode: 'mock',
      wechatReady: true,
      decryptedDbs: 4,
      keysCount: 6,
      backend: 'Ollama',
      model: 'qwen2.5:14b',
      latencyLabel: '未测试',
      completion: 20,
      stats: { todo: 8, high: 3, done: 2, total: 10 },
      syncing: false,
      onAction: vi.fn(),
      ...overrides,
    };
  }

  it('renders mascot, bubble, status radar and completion gauge', () => {
    const props = buddyProps();
    const { container } = render(<qq2007Theme.slots.BuddyPanel {...props} />);
    expect(screen.getByRole('img', { name: '待办小蓝' })).toBeTruthy();
    expect(screen.getAllByText('LV 07').length).toBe(1);
    expect(screen.getByText('还有 8 件待办等你处理！')).toBeTruthy();
    expect(screen.getByText('已解密 4 个')).toBeTruthy();
    expect(screen.getByText('已就绪')).toBeTruthy();
    expect(screen.getByText('Ollama')).toBeTruthy();
    expect(screen.getByText('qwen2.5:14b')).toBeTruthy();
    expect(screen.getByText('20%')).toBeTruthy();
    expect(screen.getByText('待办 8')).toBeTruthy();
    expect(screen.getByRole('progressbar').getAttribute('aria-valuenow')).toBe('20');
    expect(container.querySelector('.qq-progress__fill')).toBeTruthy();
  });

  it('dispatches buddy quick actions', () => {
    const props = buddyProps();
    render(<qq2007Theme.slots.BuddyPanel {...props} />);
    fireEvent.click(screen.getByRole('button', { name: '高优' }));
    expect(props.onAction).toHaveBeenCalledWith('high');
    fireEvent.click(screen.getByRole('button', { name: '设置' }));
    expect(props.onAction).toHaveBeenCalledWith('settings');
    fireEvent.click(screen.getByRole('button', { name: '同步' }));
    expect(props.onAction).toHaveBeenCalledWith('sync');
    fireEvent.click(screen.getByRole('button', { name: '待办' }));
    expect(props.onAction).toHaveBeenCalledWith('tasks');
  });

  it('shows live core offline banner chip when disconnected', () => {
    render(<qq2007Theme.slots.BuddyPanel {...buddyProps({ mode: 'live', connected: false, wechatReady: false })} />);
    expect(screen.getByText('核心离线')).toBeTruthy();
    expect(screen.getByText('未就绪')).toBeTruthy();
  });
});

describe('QQ2007StatusBar slot', () => {
  function statusProps(overrides: Partial<StatusBarProps> = {}): StatusBarProps {
    return {
      connected: true,
      mode: 'live',
      syncing: false,
      syncText: '上次同步 5 分钟前 · 新增 2 条',
      clock: '22:48',
      version: '0.1.0',
      themeLabel: 'QQ 2007',
      ...overrides,
    };
  }

  it('renders a single shield icon with tooltip, connection state, sync summary, clock and version', () => {
    const { container, rerender } = render(<qq2007Theme.slots.StatusBar {...statusProps()} />);
    const shield = container.querySelector('.qq-statusbar__safe');
    expect(shield).toBeTruthy();
    expect(shield?.getAttribute('title')).toContain('仅读取本地微信数据');
    expect(container.querySelector('.qq-statusbar__safe .qq-glyph')).toBeTruthy();
    expect(container.querySelector('.qq-statusbar__safe')?.textContent).toBe('');
    expect(screen.getByText('本地服务已连接')).toBeTruthy();
    expect(screen.getByText('上次同步 5 分钟前 · 新增 2 条')).toBeTruthy();
    expect(screen.getByText('22:48')).toBeTruthy();
    expect(screen.getByText('v0.1.0')).toBeTruthy();

    rerender(<qq2007Theme.slots.StatusBar {...statusProps({ connected: false })} />);
    expect(screen.getByText('本地服务未连接')).toBeTruthy();
    rerender(<qq2007Theme.slots.StatusBar {...statusProps({ mode: 'mock', syncing: true })} />);
    expect(screen.getByText('Mock 离线预览')).toBeTruthy();
  });
});

describe('QQ2007FloatChrome & QQ2007Pill slots', () => {
  it('applies opacity and zoom scaling to the float frame', () => {
    const { container } = render(
      <qq2007Theme.slots.FloatChrome opacity={0.9} zoom={1.25}>
        <div data-testid="float-child">content</div>
      </qq2007Theme.slots.FloatChrome>,
    );
    const root = container.querySelector('.qq-float-root') as HTMLElement;
    expect(root.style.opacity).toBe('0.9');
    const scaler = container.querySelector('.qq-float-scaler') as HTMLElement;
    expect(scaler.style.transform).toBe('scale(1.25)');
    expect(scaler.style.width).toBe('80%');
    expect(screen.getByTestId('float-child').textContent).toBe('content');
  });

  it('renders pill badge, online dot and dispatches restore/open-main', () => {
    const props: PillProps = {
      todoCount: 8,
      connected: true,
      syncing: false,
      mode: 'live',
      onRestore: vi.fn(),
      onOpenMain: vi.fn(),
    };
    const { container, rerender } = render(<qq2007Theme.slots.Pill {...props} />);
    expect(within(container).getByText('待办')).toBeTruthy();
    expect(within(container).getByText('8')).toBeTruthy();
    expect(container.querySelector('.qq-pill.is-online')).toBeTruthy();
    expect(container.querySelector('.qq-pill__grip')?.getAttribute('data-tauri-drag-region')).toBe('true');

    fireEvent.click(screen.getByRole('button', { name: /还有 8 条待办/ }));
    expect(props.onRestore).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole('button', { name: '打开主工作台' }));
    expect(props.onOpenMain).toHaveBeenCalledTimes(1);

    rerender(<qq2007Theme.slots.Pill {...props} todoCount={120} connected={false} syncing mode="live" />);
    expect(screen.getByText('99+')).toBeTruthy();
    expect(container.querySelector('.qq-pill.is-offline')).toBeTruthy();
    expect(container.querySelector('.qq-pill.is-syncing')).toBeTruthy();
  });

  it('renders zero badge calmly and Mascot / Emblem glyphs', () => {
    const { container } = render(
      <qq2007Theme.slots.Pill todoCount={0} connected syncing={false} mode="mock" onRestore={vi.fn()} onOpenMain={vi.fn()} />,
    );
    expect(container.querySelector('.qq-pill__badge.is-zero')?.textContent).toBe('0');

    render(<Mascot size={120} mood="working" />);
    render(<EmblemIcon size={24} />);
    expect(screen.getByRole('img', { name: '待办小蓝' })).toBeTruthy();

    const { container: glyphs } = render(
      <div>
        <Glyph name="sync" size={18} />
        <Glyph name="tasks" />
        <Glyph name="shield" />
      </div>,
    );
    expect(glyphs.querySelectorAll('.qq-glyph')).toHaveLength(3);
  });

  it('exposes a fallback getter for unknown theme ids', () => {
    expect(getTheme('nope').manifest.id).toBe('qq-2007');
    expect(getTheme().manifest.id).toBe('qq-2007');
  });
});

describe('QQ2007Pill window drag vs click', () => {
  function pillProps(overrides: Partial<PillProps> = {}): PillProps {
    return {
      todoCount: 8,
      connected: true,
      syncing: false,
      mode: 'live',
      onRestore: vi.fn(),
      onOpenMain: vi.fn(),
      ...overrides,
    };
  }

  afterEach(() => {
    setWindowDragger(null);
  });

  // jsdom has no PointerEvent implementation, so build real bubbling events
  // carrying the pointer fields the component reads.
  function dispatchPointer(
    target: EventTarget,
    type: 'pointerdown' | 'pointermove' | 'pointerup' | 'pointercancel',
    init: { button?: number; clientX?: number; clientY?: number; pointerId?: number } = {},
  ) {
    const event = new Event(type, { bubbles: true, cancelable: true });
    Object.assign(event, { button: 0, pointerId: 1, clientX: 0, clientY: 0, ...init });
    target.dispatchEvent(event);
  }

  it('starts window dragging on left mousedown on the grip', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const { container } = render(<qq2007Theme.slots.Pill {...pillProps()} />);
    const grip = container.querySelector('.qq-pill__grip') as HTMLElement;
    expect(grip.getAttribute('data-tauri-drag-region')).toBe('true');

    fireEvent.mouseDown(grip, { button: 2 });
    expect(drag).not.toHaveBeenCalled();

    fireEvent.mouseDown(grip, { button: 0 });
    expect(drag).toHaveBeenCalledTimes(1);
  });

  it('starts window dragging after a >=4px pointer drag on the body and suppresses the click', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const props = pillProps();
    render(<qq2007Theme.slots.Pill {...props} />);
    const main = screen.getByRole('button', { name: /还有 8 条待办/ });

    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 100, clientY: 100 });
    dispatchPointer(window, 'pointermove', { clientX: 103, clientY: 100 });
    expect(drag).not.toHaveBeenCalled();

    dispatchPointer(window, 'pointermove', { clientX: 105, clientY: 100 });
    expect(drag).toHaveBeenCalledTimes(1);

    dispatchPointer(window, 'pointermove', { clientX: 130, clientY: 140 });
    expect(drag).toHaveBeenCalledTimes(1);
    dispatchPointer(window, 'pointerup');

    fireEvent.click(main, { detail: 1 });
    expect(props.onRestore).not.toHaveBeenCalled();

    // A subsequent normal click restores normally.
    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 100, clientY: 100 });
    dispatchPointer(window, 'pointerup');
    fireEvent.click(main, { detail: 1 });
    expect(props.onRestore).toHaveBeenCalledTimes(1);
  });

  it('never eats a keyboard activation after a drag whose trailing click was swallowed', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const props = pillProps();
    render(<qq2007Theme.slots.Pill {...props} />);
    const main = screen.getByRole('button', { name: /还有 8 条待办/ });

    // Drag >=4px and never fire a trailing mouse click (WKWebView behavior).
    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 100, clientY: 100 });
    dispatchPointer(window, 'pointermove', { clientX: 110, clientY: 100 });
    dispatchPointer(window, 'pointerup');
    expect(drag).toHaveBeenCalledTimes(1);

    // First keyboard activation (Enter -> click with detail 0) must restore.
    fireEvent.keyDown(main, { key: 'Enter', code: 'Enter' });
    fireEvent.click(main, { detail: 0 });
    expect(props.onRestore).toHaveBeenCalledTimes(1);
  });

  it('does not suppress a detail-0 activation even without a preceding keydown', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const props = pillProps();
    render(<qq2007Theme.slots.Pill {...props} />);
    const main = screen.getByRole('button', { name: /还有 8 条待办/ });

    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 40, clientY: 40 });
    dispatchPointer(window, 'pointermove', { clientX: 48, clientY: 40 });
    dispatchPointer(window, 'pointerup');
    // No trailing pointer click arrived; a detail-0 activation still restores.
    fireEvent.click(main, { detail: 0 });
    expect(props.onRestore).toHaveBeenCalledTimes(1);

    // And a later pointer click is unaffected.
    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 40, clientY: 40 });
    dispatchPointer(window, 'pointerup');
    fireEvent.click(main, { detail: 1 });
    expect(props.onRestore).toHaveBeenCalledTimes(2);
  });

  it('treats clicks and <4px jitter on the body as restore, never drag', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const props = pillProps();
    render(<qq2007Theme.slots.Pill {...props} />);
    const main = screen.getByRole('button', { name: /还有 8 条待办/ });

    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 50, clientY: 50 });
    dispatchPointer(window, 'pointermove', { clientX: 52, clientY: 51 });
    dispatchPointer(window, 'pointerup');
    fireEvent.click(main);
    expect(drag).not.toHaveBeenCalled();
    expect(props.onRestore).toHaveBeenCalledTimes(1);

    // Keyboard / direct activation still restores.
    fireEvent.click(main);
    expect(props.onRestore).toHaveBeenCalledTimes(2);

    // Right-button pointer drag never starts a window drag.
    dispatchPointer(main, 'pointerdown', { button: 2, clientX: 50, clientY: 50 });
    dispatchPointer(window, 'pointermove', { clientX: 90, clientY: 90 });
    expect(drag).not.toHaveBeenCalled();
  });

  it('keeps the home button a pure click without dragging', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const props = pillProps();
    render(<qq2007Theme.slots.Pill {...props} />);
    const home = screen.getByRole('button', { name: '打开主工作台' });

    dispatchPointer(home, 'pointerdown', { button: 0, clientX: 10, clientY: 10 });
    dispatchPointer(window, 'pointermove', { clientX: 60, clientY: 60 });
    dispatchPointer(window, 'pointerup');
    fireEvent.click(home);
    expect(props.onOpenMain).toHaveBeenCalledTimes(1);
    expect(props.onRestore).not.toHaveBeenCalled();
    expect(drag).not.toHaveBeenCalled();
  });

  it('cleans up pending drag listeners on unmount', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const props = pillProps();
    const { unmount } = render(<qq2007Theme.slots.Pill {...props} />);
    const main = screen.getByRole('button', { name: /还有 8 条待办/ });

    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 20, clientY: 20 });
    unmount();
    dispatchPointer(window, 'pointermove', { clientX: 80, clientY: 80 });
    expect(drag).not.toHaveBeenCalled();
  });

  it('pins pointer-events and user-select CSS needed for reliable dragging', () => {
    expect(skinCssRaw).toMatch(/\.qq-pill__grip\s*>\s*\*\s*\{[^}]*pointer-events:\s*none/);
    expect(skinCssRaw).toMatch(/\.qq-titlebar__emblem\s*\{[^}]*pointer-events:\s*none/);
    expect(skinCssRaw).toMatch(/\.qq-pill\s*\{[^}]*user-select:\s*none/);
  });
});
