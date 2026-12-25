import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { MockCoreClient } from './api/mock';
import { setActiveProvider } from './api/runtime';
import { setMotionPresenceInstantExit } from './motion';
import { resetAppStore, useAppStore } from './stores/appStore';
import baseCssRaw from './styles/base.css?raw';
import type {
  BuddyPanelProps,
  PillProps,
  SidebarProps,
  StatusBarProps,
  TitleBarProps,
  ToolbarAction,
  ToolbarProps,
} from './themes/types';
import qq2007Theme from './themes/qq-2007/index';
import motionCssRaw from './themes/qq-2007/motion.css?raw';
import skinCssRaw from './themes/qq-2007/skin.css?raw';
import { setWindowDragger } from './utils/windowCommands';

const originalAnimateDescriptor = Object.getOwnPropertyDescriptor(Element.prototype, 'animate');

afterEach(() => {
  setMotionPresenceInstantExit(true);
  vi.useRealTimers();
  vi.restoreAllMocks();
  setWindowDragger(null);
  if (originalAnimateDescriptor) {
    Object.defineProperty(Element.prototype, 'animate', originalAnimateDescriptor);
  } else {
    delete (Element.prototype as unknown as { animate?: unknown }).animate;
  }
});

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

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

function makeRect(left: number, top: number, width: number, height: number): DOMRect {
  return {
    left,
    top,
    width,
    height,
    right: left + width,
    bottom: top + height,
    x: left,
    y: top,
    toJSON: () => ({}),
  } as DOMRect;
}

/** Extract a brace-balanced CSS block starting at `marker` (e.g. a media query). */
function extractBraceBlock(source: string, marker: string): string | null {
  const start = source.indexOf(marker);
  if (start === -1) return null;
  const open = source.indexOf('{', start + marker.length);
  if (open === -1) return null;
  let depth = 0;
  for (let i = open; i < source.length; i += 1) {
    const ch = source[i];
    if (ch === '{') depth += 1;
    else if (ch === '}') {
      depth -= 1;
      if (depth === 0) return source.slice(start, i + 1);
    }
  }
  return null;
}

function dispatchPointer(
  target: EventTarget,
  type: 'pointerdown' | 'pointermove' | 'pointerup' | 'pointercancel',
  init: { button?: number; clientX?: number; clientY?: number; pointerId?: number } = {},
) {
  const event = new Event(type, { bubbles: true, cancelable: true });
  Object.assign(event, { button: 0, pointerId: 1, clientX: 0, clientY: 0, ...init });
  target.dispatchEvent(event);
}

interface FakeAnimation {
  frames: Keyframe[];
  options?: KeyframeAnimationOptions;
  element: Element;
  cancel: ReturnType<typeof vi.fn>;
  finished: Promise<never>;
  onfinish: (() => void) | null;
}

function installAnimateMock() {
  const animations: FakeAnimation[] = [];
  const animate = vi.fn(function (this: Element, frames: Keyframe[], options?: KeyframeAnimationOptions) {
    const animation: FakeAnimation = {
      frames,
      options,
      element: this,
      cancel: vi.fn(),
      finished: new Promise<never>(() => undefined),
      onfinish: null,
    };
    animations.push(animation);
    return animation;
  });
  Object.defineProperty(Element.prototype, 'animate', {
    writable: true,
    configurable: true,
    value: animate,
  });
  return { animate, animations };
}

function sidebarProps(overrides: Partial<SidebarProps> = {}): SidebarProps {
  return {
    activeView: 'tasks',
    filter: { quickView: 'all', platform: 'all', chat: null, q: '' },
    quickViews: [
      { id: 'all', label: '全部任务', count: 10, icon: 'all' },
      { id: 'todo', label: '待办中', count: 8, icon: 'todo' },
      { id: 'high', label: '高优待办', count: 3, icon: 'high', tone: 'danger' },
      { id: 'done', label: '已完成', count: 2, icon: 'done' },
    ],
    platforms: [
      { id: 'all', label: '全部来源', count: 10, icon: 'folder' },
      { id: 'wechat', label: '微信消息', count: 6, icon: 'wechat' },
      { id: 'manual', label: '手动创建', count: 4, icon: 'manual' },
    ],
    chatGroups: ['群一', '群二', '群三', '群四', '群五', '群六'].map((name) => ({ name, count: 1, total: 1 })),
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

const toolbarActions: ToolbarAction[] = [
  { id: 'sync', label: '立即同步', icon: 'sync', hint: '同步微信' },
  { id: 'tasks', label: '待办视图', icon: 'tasks', hint: '任务', active: true },
];

beforeEach(() => {
  resetAppStore();
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
  window.location.hash = '#/float';
  installFastMock();
});

// ---------------------------------------------------------------------------
// FloatWindow: prefs popover presence exit + mid-exit reversal + Escape
// ---------------------------------------------------------------------------

describe('FloatWindow prefs popover motion', () => {
  it('retains the exiting popover, reverses mid-exit on the same node, and closes via Escape', async () => {
    setMotionPresenceInstantExit(false);
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThanOrEqual(1));

    fireEvent.click(screen.getByRole('button', { name: '浮窗设置' }));
    await waitFor(() => {
      const prefs = container.querySelector('.qq-fb-prefs') as HTMLElement | null;
      expect(prefs?.dataset.phase).toBe('entered');
    });
    const prefsNode = container.querySelector('.qq-fb-prefs') as HTMLElement;
    expect(prefsNode.getAttribute('aria-hidden')).toBe('false');

    // Close: node stays mounted with frozen content while exiting.
    fireEvent.click(screen.getByRole('button', { name: '关闭浮窗设置' }));
    expect(container.querySelector('.qq-fb-prefs')).toBe(prefsNode);
    expect(prefsNode.dataset.phase).toBe('exiting');
    expect(prefsNode.getAttribute('aria-hidden')).toBe('true');
    expect(within(prefsNode).getByText('浮窗设置')).toBeTruthy();

    // Re-open mid-exit: same DOM node reverses back to entered.
    fireEvent.click(screen.getByRole('button', { name: '浮窗设置' }));
    expect(container.querySelector('.qq-fb-prefs')).toBe(prefsNode);
    expect(prefsNode.getAttribute('aria-hidden')).toBe('false');
    await waitFor(() => expect(prefsNode.dataset.phase).toBe('entered'));

    // Past the original exit fallback window: still mounted, never unmounted.
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 240));
    });
    expect(container.querySelector('.qq-fb-prefs')).toBe(prefsNode);
    expect(prefsNode.dataset.phase).toBe('entered');

    // Top-layer Escape closes the popover; self transitionend completes unmount.
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(container.querySelector('.qq-fb-prefs')).toBe(prefsNode);
    expect(prefsNode.dataset.phase).toBe('exiting');
    fireEvent.transitionEnd(prefsNode);
    expect(container.querySelector('.qq-fb-prefs')).toBeNull();
  });

  it('unmounts the popover synchronously when instant exit is enabled', async () => {
    setMotionPresenceInstantExit(true);
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThanOrEqual(1));

    fireEvent.click(screen.getByRole('button', { name: '浮窗设置' }));
    expect(container.querySelector('.qq-fb-prefs')).toBeTruthy();
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(container.querySelector('.qq-fb-prefs')).toBeNull();
  });
});

// ---------------------------------------------------------------------------
// FloatWindow: sliding indicator, FLIP list keys + active FLIP, scrubbing guard
// ---------------------------------------------------------------------------

describe('FloatWindow sliding indicator and FLIP list', () => {
  it('tracks the active chip with a GPU transform indicator and exposes data-flip-key items', async () => {
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThanOrEqual(1));

    const chips = container.querySelector('.qq-fb-chips') as HTMLElement;
    expect(chips.style.position).toBe('relative');
    const indicator = chips.querySelector('.qq-slide-indicator') as HTMLElement;
    expect(indicator).toBeTruthy();
    expect(indicator.getAttribute('aria-hidden')).toBe('true');
    expect(indicator.style.width).toBe('1px');
    expect(indicator.style.transformOrigin).toBe('left center');

    const chipButtons = Array.from(chips.querySelectorAll<HTMLButtonElement>('.qq-fb-chip'));
    chipButtons.forEach((button, index) => {
      Object.defineProperty(button, 'offsetLeft', { configurable: true, value: 4 + index * 42 });
      Object.defineProperty(button, 'offsetWidth', { configurable: true, value: 38 });
    });
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    expect(indicator.dataset.ready).toBe('true');
    expect(indicator.style.transform).toBe('translate3d(4px, 0, 0) scaleX(38)');

    fireEvent.click(chips.querySelector('[data-chip="todo"]') as HTMLButtonElement);
    await waitFor(() => expect(indicator.style.transform).toBe('translate3d(46px, 0, 0) scaleX(38)'));

    const items = Array.from(container.querySelectorAll<HTMLElement>('.qq-fb-task'));
    expect(items.length).toBeGreaterThan(0);
    for (const item of items) {
      expect(item.getAttribute('data-flip-key')).toBe(item.getAttribute('data-task-id'));
    }
  });

  it('animates reordered FloatWindow items with FLIP transform keyframes', async () => {
    const { animate, animations } = installAnimateMock();
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const key = this.getAttribute('data-flip-key');
      if (key) {
        const list = this.closest('.qq-fb-list');
        if (list) {
          const items = Array.from(list.querySelectorAll('[data-flip-key]'));
          const index = items.indexOf(this);
          return makeRect(10, index * 44, 320, 40);
        }
      }
      return makeRect(0, 0, 344, 600);
    });

    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBe(10));
    expect(animate).not.toHaveBeenCalled();

    fireEvent.click(container.querySelector('[data-chip="done"]') as HTMLButtonElement);
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBe(2));

    expect(animations.length).toBe(2);
    for (const entry of animations) {
      expect(entry.options?.duration).toBe(240);
      expect(entry.options?.easing).toBe('cubic-bezier(0.22, 1, 0.36, 1)');
      expect(entry.frames[0].transform).toBe('translate3d(0px, 352px, 0)');
      expect(entry.frames[1].transform).toBe('none');
    }
  });

  it('toggles qq-is-scrubbing while opacity/zoom sliders are dragged', async () => {
    const { container } = renderRoute('float');
    await waitFor(() => expect(container.querySelectorAll('.qq-fb-task').length).toBeGreaterThanOrEqual(1));
    fireEvent.click(screen.getByRole('button', { name: '浮窗设置' }));

    const root = container.querySelector('.qq-float-content') as HTMLElement;
    const opacitySlider = screen.getByLabelText('浮窗不透明度');
    const zoomSlider = screen.getByLabelText('浮窗界面缩放');
    expect(root.classList.contains('qq-is-scrubbing')).toBe(false);

    fireEvent.pointerDown(opacitySlider);
    expect(root.classList.contains('qq-is-scrubbing')).toBe(true);
    fireEvent.pointerUp(opacitySlider);
    expect(root.classList.contains('qq-is-scrubbing')).toBe(false);

    fireEvent.pointerDown(opacitySlider);
    expect(root.classList.contains('qq-is-scrubbing')).toBe(true);
    fireEvent.blur(opacitySlider);
    expect(root.classList.contains('qq-is-scrubbing')).toBe(false);

    fireEvent.pointerDown(zoomSlider);
    expect(root.classList.contains('qq-is-scrubbing')).toBe(true);
    act(() => {
      window.dispatchEvent(new Event('pointerup'));
    });
    expect(root.classList.contains('qq-is-scrubbing')).toBe(false);

    fireEvent.pointerDown(zoomSlider);
    fireEvent.pointerCancel(zoomSlider);
    expect(root.classList.contains('qq-is-scrubbing')).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// Sidebar: Collapsible unmount-after-exit, reversal, chevrons, chat expansion
// ---------------------------------------------------------------------------

describe('Sidebar collapsible motion', () => {
  it('keeps collapsing groups mounted while exiting, reverses mid-exit, then unmounts on transitionend', async () => {
    setMotionPresenceInstantExit(false);
    const { container } = render(<qq2007Theme.slots.Sidebar {...sidebarProps()} />);

    const quickHeader = screen.getByText('快捷视图').closest('button') as HTMLButtonElement;
    const chevron = quickHeader.querySelector('.qq-chevron') as SVGElement;
    expect(chevron.classList.contains('is-open')).toBe(true);
    expect(quickHeader.getAttribute('aria-expanded')).toBe('true');

    const quickWrapper = quickHeader.nextElementSibling as HTMLElement;
    expect(quickWrapper.classList.contains('qq-collapsible')).toBe(true);
    await waitFor(() => expect(quickWrapper.dataset.phase).toBe('entered'));

    fireEvent.click(quickHeader);
    expect(quickHeader.getAttribute('aria-expanded')).toBe('false');
    expect(chevron.classList.contains('is-open')).toBe(false);
    expect(quickWrapper.dataset.open).toBe('false');
    expect(quickWrapper.dataset.phase).toBe('exiting');

    const content = container.querySelector('[data-quickview="all"]') as HTMLElement;
    expect(content).toBeTruthy();
    const inner = quickWrapper.querySelector('.qq-collapsible__inner') as HTMLElement;
    expect(inner.getAttribute('aria-hidden')).toBe('true');
    expect(inner.hasAttribute('inert')).toBe(true);

    // Re-open mid-exit reverses on the same DOM nodes.
    fireEvent.click(quickHeader);
    expect(quickWrapper.dataset.phase).toBe('entering');
    expect(container.querySelector('[data-quickview="all"]')).toBe(content);
    expect(inner.hasAttribute('inert')).toBe(false);
    await waitFor(() => expect(quickWrapper.dataset.phase).toBe('entered'));

    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 260));
    });
    expect(container.querySelector('[data-quickview="all"]')).toBe(content);

    // Collapse again and finish via self transitionend -> children unmount.
    fireEvent.click(quickHeader);
    expect(quickWrapper.dataset.phase).toBe('exiting');
    fireEvent.transitionEnd(inner);
    expect(container.querySelector('[data-quickview="all"]')).toBeNull();
    expect(quickWrapper.querySelector('.qq-collapsible__inner')).toBeNull();
  });

  it('expands and collapses extra chat groups smoothly before unmounting them', async () => {
    setMotionPresenceInstantExit(false);
    const { container } = render(<qq2007Theme.slots.Sidebar {...sidebarProps()} />);
    expect(container.querySelectorAll('.qq-group__row--chat')).toHaveLength(4);

    fireEvent.click(screen.getByRole('button', { name: '展开其余 2 个群聊' }));
    expect(container.querySelectorAll('.qq-group__row--chat')).toHaveLength(6);
    const extraWrapper = (container.querySelector('[data-chat="群五"]') as HTMLElement).closest('.qq-collapsible') as HTMLElement;
    expect(extraWrapper.dataset.open).toBe('true');
    await waitFor(() => expect(extraWrapper.dataset.phase).toBe('entered'));

    fireEvent.click(screen.getByRole('button', { name: '收起群聊' }));
    expect(extraWrapper.dataset.open).toBe('false');
    expect(extraWrapper.dataset.phase).toBe('exiting');
    // Still mounted while exiting, then unmounts on transitionend.
    expect(container.querySelectorAll('.qq-group__row--chat')).toHaveLength(6);
    const inner = extraWrapper.querySelector('.qq-collapsible__inner') as HTMLElement;
    fireEvent.transitionEnd(inner);
    expect(container.querySelectorAll('.qq-group__row--chat')).toHaveLength(4);
  });

  it('uses a single rotating chevron per group header', () => {
    const { container } = render(<qq2007Theme.slots.Sidebar {...sidebarProps()} />);
    const headers = container.querySelectorAll('.qq-group__header');
    expect(headers.length).toBe(2);
    for (const header of headers) {
      expect(header.querySelectorAll('.qq-chevron')).toHaveLength(1);
      expect(header.querySelector('.qq-glyph.qq-chevron')).toBeTruthy();
    }
  });
});

// ---------------------------------------------------------------------------
// QQ2007Pill drag guard + value bump
// ---------------------------------------------------------------------------

describe('QQ2007Pill direct manipulation and badge bump', () => {
  it('adds is-dragging during pointer drag / grip drag and clears on pointerup, pointercancel, blur and unmount', () => {
    const drag = vi.fn().mockResolvedValue(true);
    setWindowDragger(drag);
    const props = pillProps();
    const { container, unmount } = render(<qq2007Theme.slots.Pill {...props} />);
    const pill = container.querySelector('.qq-pill') as HTMLElement;
    const main = screen.getByRole('button', { name: /还有 8 条待办/ });
    const grip = container.querySelector('.qq-pill__grip') as HTMLElement;

    expect(pill.classList.contains('is-dragging')).toBe(false);

    // Body pointer drag: guard active from pointerdown through drag.
    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 100, clientY: 100 });
    expect(pill.classList.contains('is-dragging')).toBe(true);
    dispatchPointer(window, 'pointermove', { clientX: 112, clientY: 100 });
    expect(drag).toHaveBeenCalledTimes(1);
    expect(pill.classList.contains('is-dragging')).toBe(true);
    dispatchPointer(window, 'pointerup');
    expect(pill.classList.contains('is-dragging')).toBe(false);

    // pointercancel clears.
    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 100, clientY: 100 });
    expect(pill.classList.contains('is-dragging')).toBe(true);
    dispatchPointer(window, 'pointercancel');
    expect(pill.classList.contains('is-dragging')).toBe(false);

    // window blur clears.
    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 100, clientY: 100 });
    expect(pill.classList.contains('is-dragging')).toBe(true);
    window.dispatchEvent(new Event('blur'));
    expect(pill.classList.contains('is-dragging')).toBe(false);

    // Grip mouseDown engages the guard; pointerup releases it.
    fireEvent.mouseDown(grip, { button: 0 });
    expect(pill.classList.contains('is-dragging')).toBe(true);
    dispatchPointer(window, 'pointerup');
    expect(pill.classList.contains('is-dragging')).toBe(false);

    // Right-click never engages the guard.
    fireEvent.mouseDown(grip, { button: 2 });
    expect(pill.classList.contains('is-dragging')).toBe(false);

    // Unmount mid-drag removes global listeners and clears the class state.
    const dragCallsBeforeUnmount = drag.mock.calls.length;
    const removeSpy = vi.spyOn(window, 'removeEventListener');
    dispatchPointer(main, 'pointerdown', { button: 0, clientX: 20, clientY: 20 });
    expect(pill.classList.contains('is-dragging')).toBe(true);
    unmount();
    expect(removeSpy).toHaveBeenCalledWith('pointerup', expect.any(Function));
    expect(removeSpy).toHaveBeenCalledWith('pointercancel', expect.any(Function));
    expect(removeSpy).toHaveBeenCalledWith('blur', expect.any(Function));
    dispatchPointer(window, 'pointermove', { clientX: 90, clientY: 90 });
    expect(drag).toHaveBeenCalledTimes(dragCallsBeforeUnmount);
  });

  it('bumps the pill badge when the count changes and settles afterwards', async () => {
    const props = pillProps();
    const { container, rerender } = render(<qq2007Theme.slots.Pill {...props} />);
    const badge = () => container.querySelector('.qq-pill__badge') as HTMLElement;
    expect(badge().classList.contains('is-bumping')).toBe(false);

    rerender(<qq2007Theme.slots.Pill {...props} todoCount={9} />);
    expect(badge().textContent).toBe('9');
    expect(badge().classList.contains('is-bumping')).toBe(true);

    await waitFor(() => expect(badge().classList.contains('is-bumping')).toBe(false), { timeout: 900 });
  });
});

// ---------------------------------------------------------------------------
// Toolbar / BuddyPanel GPU fills, value bumps, TitleBar pin, StatusBar pulse
// ---------------------------------------------------------------------------

describe('Toolbar GPU progress fill', () => {
  it('uses data-scale-fill + scaleX transform with exact clamping and no inline width', () => {
    const base: ToolbarProps = { actions: toolbarActions, onAction: vi.fn(), syncing: true };
    const { container, rerender } = render(<qq2007Theme.slots.Toolbar {...base} progressPercent={42} />);
    const fill = () => container.querySelector('.qq-toolbar__progress-fill') as HTMLElement;

    expect(fill().getAttribute('data-scale-fill')).toBe('true');
    expect(fill().style.transform).toBe('scaleX(0.42)');
    expect(fill().style.width).toBe('');
    expect(fill().getAttribute('style')).not.toContain('width');
    expect(screen.getByText('同步中 42%')).toBeTruthy();

    rerender(<qq2007Theme.slots.Toolbar {...base} progressPercent={0} />);
    expect(fill().style.transform).toBe('scaleX(0.04)');
    rerender(<qq2007Theme.slots.Toolbar {...base} progressPercent={100} />);
    expect(fill().style.transform).toBe('scaleX(1)');
    rerender(<qq2007Theme.slots.Toolbar {...base} progressPercent={150} />);
    expect(fill().style.transform).toBe('scaleX(1)');
    expect(fill().style.width).toBe('');
  });
});

describe('BuddyPanel GPU progress fill and value bumps', () => {
  it('uses data-scale-fill + scaleX transform with exact clamping and no inline width', () => {
    const { container, rerender } = render(<qq2007Theme.slots.BuddyPanel {...buddyProps({ completion: 20 })} />);
    const fill = () => container.querySelector('.qq-progress__fill') as HTMLElement;

    expect(fill().getAttribute('data-scale-fill')).toBe('true');
    expect(fill().style.transform).toBe('scaleX(0.2)');
    expect(fill().style.width).toBe('');
    expect(fill().getAttribute('style')).not.toContain('width');

    rerender(<qq2007Theme.slots.BuddyPanel {...buddyProps({ completion: 0 })} />);
    expect(fill().style.transform).toBe('scaleX(0.02)');
    rerender(<qq2007Theme.slots.BuddyPanel {...buddyProps({ completion: 100 })} />);
    expect(fill().style.transform).toBe('scaleX(1)');
    rerender(<qq2007Theme.slots.BuddyPanel {...buddyProps({ completion: 150 })} />);
    expect(fill().style.transform).toBe('scaleX(1)');
    expect(fill().style.width).toBe('');
  });

  it('bumps completion percentage and gauge counts on changes with tabular numerals', () => {
    const first = buddyProps({ completion: 20, stats: { todo: 8, high: 3, done: 2, total: 10 } });
    const { container, rerender } = render(<qq2007Theme.slots.BuddyPanel {...first} />);
    expect((container.querySelector('.qq-gauge__value') as HTMLElement).classList.contains('is-bumping')).toBe(false);
    expect((container.querySelector('.qq-gauge__foot') as HTMLElement).style.fontVariantNumeric).toBe('tabular-nums');

    const next = buddyProps({ completion: 50, stats: { todo: 9, high: 4, done: 2, total: 11 } });
    rerender(<qq2007Theme.slots.BuddyPanel {...next} />);

    const gaugeValue = container.querySelector('.qq-gauge__value') as HTMLElement;
    expect(gaugeValue.textContent).toBe('50%');
    expect(gaugeValue.classList.contains('is-bumping')).toBe(true);

    const foot = container.querySelector('.qq-gauge__foot') as HTMLElement;
    expect(within(foot).getByText('待办 9').classList.contains('is-bumping')).toBe(true);
    expect(within(foot).getByText('高优 4').classList.contains('is-bumping')).toBe(true);
    expect(within(foot).getByText('完成 2').classList.contains('is-bumping')).toBe(false);
  });
});

describe('TitleBar float pin icon', () => {
  it('toggles qq-pin-icon is-pinned and rotates smoothly between pinned and unpinned', () => {
    const base: TitleBarProps = {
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
    const { container, rerender } = render(<qq2007Theme.slots.TitleBar {...base} />);
    const icon = () => container.querySelector('.qq-pin-icon') as HTMLElement;
    expect(icon().classList.contains('is-pinned')).toBe(true);
    expect(icon().style.transform).toBe('rotate(0deg)');
    expect(icon().getAttribute('data-motion-travel')).toBe('true');
    expect(icon().querySelector('svg')).toBeTruthy();

    rerender(<qq2007Theme.slots.TitleBar {...base} pinned={false} />);
    expect(icon().classList.contains('is-pinned')).toBe(false);
    expect(icon().style.transform).toBe('rotate(-32deg)');
  });
});

describe('SettingsTab footer exit presence', () => {
  async function openSettingsAiTab(container: HTMLElement): Promise<void> {
    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(container.querySelector('.qq-settings')).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);
  }

  function installDelayedUpdate(client: MockCoreClient): { release: () => void } {
    const originalUpdate = client.updateConfig.bind(client);
    const handle: { release: () => void } = { release: () => {} };
    vi.spyOn(client, 'updateConfig').mockImplementation(
      (update) =>
        new Promise((resolve, reject) => {
          handle.release = () => {
            originalUpdate(update).then(resolve, reject);
          };
        }),
    );
    return handle;
  }

  it('retains the dirty snapshot and keeps actions disabled while the footer exits', async () => {
    setMotionPresenceInstantExit(false);
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));

    fireEvent.click(container.querySelector('.qq-toolbar__item[data-action="sync-settings"]') as HTMLButtonElement);
    await waitFor(() => expect(container.querySelector('.qq-settings')).toBeTruthy());
    fireEvent.click(container.querySelector('[data-settings-tab="ai"]') as HTMLButtonElement);

    const textarea = screen.getByLabelText('我的角色与工作视角') as HTMLTextAreaElement;
    fireEvent.change(textarea, { target: { value: '临时修改' } });
    await waitFor(() => expect(container.querySelector('.qq-settings__footer')).toBeTruthy());
    const footer = container.querySelector('.qq-settings__footer') as HTMLElement;
    expect(within(footer).getByText('● 有未保存的修改')).toBeTruthy();
    expect(within(footer).getByRole('button', { name: '还原修改' })).toBeTruthy();

    // Reverting clears dirty state; the exiting footer keeps the frozen snapshot on the same node.
    fireEvent.click(within(footer).getByRole('button', { name: '还原修改' }));
    await waitFor(() => expect(textarea.value).toBe(''));
    expect(container.querySelector('.qq-settings__footer')).toBe(footer);
    expect(footer.dataset.phase).toBe('exiting');
    expect(footer.getAttribute('aria-hidden')).toBe('true');
    expect(within(footer).getByText('● 有未保存的修改')).toBeTruthy();
    const footerButtons = Array.from(footer.querySelectorAll('button'));
    const revertBtn = footerButtons.find((btn) => btn.textContent?.includes('还原修改')) as HTMLButtonElement | undefined;
    const saveBtn = footerButtons.find((btn) => btn.textContent?.includes('保存配置')) as HTMLButtonElement | undefined;
    expect(revertBtn).toBeTruthy();
    expect(saveBtn).toBeTruthy();
    expect(revertBtn?.disabled).toBe(true);
    expect(saveBtn?.disabled).toBe(true);

    fireEvent.transitionEnd(footer);
    expect(container.querySelector('.qq-settings__footer')).toBeNull();
  });

  it('keeps 保存中… frozen while a delayed save exits without flashing back', async () => {
    setMotionPresenceInstantExit(false);
    const client = installFastMock();
    const delayed = installDelayedUpdate(client);
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    await openSettingsAiTab(container);
    fireEvent.click(screen.getByRole('radio', { name: /DeepSeek/ }));
    await waitFor(() => expect(container.querySelector('.qq-settings__footer')).toBeTruthy());
    const footer = container.querySelector('.qq-settings__footer') as HTMLElement;

    fireEvent.click(within(footer).getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(within(footer).getByText('保存中…')).toBeTruthy());
    const savingBtn = within(footer).getByText('保存中…').closest('button') as HTMLButtonElement;
    expect(savingBtn.disabled).toBe(true);
    expect(useAppStore.getState().config?.backend).not.toBe('deepseek');

    await act(async () => {
      delayed.release();
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    await waitFor(() => expect(useAppStore.getState().config?.backend).toBe('deepseek'));
    await waitFor(() => expect(footer.dataset.phase).toBe('exiting'));
    expect(container.querySelector('.qq-settings__footer')).toBe(footer);
    expect(footer.getAttribute('aria-hidden')).toBe('true');
    const frozenBtn = within(footer).getByText('保存中…').closest('button') as HTMLButtonElement;
    expect(frozenBtn.disabled).toBe(true);
    expect(within(footer).queryByText('保存配置')).toBeNull();

    fireEvent.transitionEnd(footer);
    expect(container.querySelector('.qq-settings__footer')).toBeNull();
  });

  it('clears the API key before the delayed save footer exits and keeps 保存中… frozen', async () => {
    setMotionPresenceInstantExit(false);
    const client = installFastMock();
    const delayed = installDelayedUpdate(client);
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    await openSettingsAiTab(container);
    const keyInput = screen.getByLabelText(/API Key/) as HTMLInputElement;
    fireEvent.change(keyInput, { target: { value: 'sk-delayed-secret-1234' } });
    await waitFor(() => expect(container.querySelector('.qq-settings__footer')).toBeTruthy());
    const footer = container.querySelector('.qq-settings__footer') as HTMLElement;

    fireEvent.click(within(footer).getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(within(footer).getByText('保存中…')).toBeTruthy());
    expect(keyInput.value).toBe('sk-delayed-secret-1234');

    await act(async () => {
      delayed.release();
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    await waitFor(() => expect(useAppStore.getState().config?.apiKeyMasked).toBe('sk-****1234'));
    await waitFor(() => expect(footer.dataset.phase).toBe('exiting'));
    expect(keyInput.value).toBe('');
    expect(container.querySelector('.qq-settings__footer')).toBe(footer);
    const frozenBtn = within(footer).getByText('保存中…').closest('button') as HTMLButtonElement;
    expect(frozenBtn.disabled).toBe(true);

    fireEvent.transitionEnd(footer);
    expect(container.querySelector('.qq-settings__footer')).toBeNull();
  });

  it('keeps the footer open and interactive when a delayed save fails', async () => {
    setMotionPresenceInstantExit(false);
    const client = installFastMock();
    let rejectUpdate: ((error: Error) => void) | null = null;
    const updateSpy = vi.spyOn(client, 'updateConfig').mockImplementation(
      () =>
        new Promise((_, reject) => {
          rejectUpdate = reject;
        }),
    );
    const { container } = renderRoute('main');
    await waitFor(() => expect(container.querySelectorAll('.qq-task-card')).toHaveLength(10));
    await openSettingsAiTab(container);
    fireEvent.click(screen.getByRole('radio', { name: /DeepSeek/ }));
    await waitFor(() => expect(container.querySelector('.qq-settings__footer')).toBeTruthy());
    const footer = container.querySelector('.qq-settings__footer') as HTMLElement;

    fireEvent.click(within(footer).getByRole('button', { name: /保存配置/ }));
    await waitFor(() => expect(within(footer).getByText('保存中…')).toBeTruthy());
    await waitFor(() => expect(rejectUpdate).not.toBeNull());

    await act(async () => {
      rejectUpdate?.(new Error('保存失败'));
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    await waitFor(() =>
      expect(useAppStore.getState().toasts.some((toast) => toast.text.includes('保存配置失败：保存失败'))).toBe(true),
    );
    await waitFor(() => expect(footer.dataset.phase).toBe('entered'));
    expect(container.querySelector('.qq-settings__footer')).toBe(footer);
    expect(footer.getAttribute('aria-hidden')).toBeNull();
    expect(footer.hasAttribute('inert')).toBe(false);
    const saveBtn = within(footer).getByRole('button', { name: '保存配置' }) as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(false);
    expect(updateSpy).toHaveBeenCalledTimes(1);
    expect(useAppStore.getState().config?.backend).not.toBe('deepseek');
  });
});

describe('motion polish CSS contracts', () => {
  it('reserves enough mobile composer height for the two-line placeholder and brightens dark delete icons', () => {
    const mobileBlock = extractBraceBlock(motionCssRaw, '@media (max-width: 720px)');
    expect(mobileBlock).toBeTruthy();
    const inputRule = /\.qq-composer__input\s*\{([^}]*)\}/.exec(mobileBlock ?? '');
    expect(inputRule).toBeTruthy();
    const body = inputRule?.[1] ?? '';
    const minHeight = Number(/min-height:\s*(\d+(?:\.\d+)?)px/.exec(body)?.[1] ?? 0);
    const lineHeight = Number(/line-height:\s*([\d.]+)/.exec(body)?.[1] ?? 0);
    const paddingY = Number(/padding:\s*(\d+(?:\.\d+)?)px/.exec(body)?.[1] ?? 0);
    // 13px font wrapping to two lines plus vertical padding must fit within min-height.
    expect(minHeight).toBeGreaterThanOrEqual(Math.ceil(13 * lineHeight * 2 + paddingY * 2));

    const darkDelColors = Array.from(
      motionCssRaw.matchAll(/\.qq-fb-task__del\s*\{\s*color:\s*(#[0-9a-f]{6})\s*!important;/gi),
    ).map((match) => match[1].toLowerCase());
    expect(darkDelColors).toHaveLength(1);
    for (const hex of darkDelColors) {
      const brightness =
        (parseInt(hex.slice(1, 3), 16) + parseInt(hex.slice(3, 5), 16) + parseInt(hex.slice(5, 7), 16)) / 3;
      expect(brightness).toBeGreaterThan(190);
    }
  });
});

// ---------------------------------------------------------------------------
// Browser preview backdrop CSS contracts (Tauri windows stay transparent)
// ---------------------------------------------------------------------------

interface ParsedCssRule {
  selector: string;
  declarations: string;
}

interface ParsedCssDeclaration {
  property: string;
  value: string;
}

const BACKGROUND_PROPERTIES = new Set(['background', 'background-color', 'background-image']);

function stripCssComments(source: string): string {
  return source.replace(/\/\*[\s\S]*?\*\//g, '');
}

/** Parse top-level rules, descending into @media / @keyframes / @supports / @layer blocks. */
function parseCssRules(source: string): ParsedCssRule[] {
  const rules: ParsedCssRule[] = [];
  const text = stripCssComments(source);
  let index = 0;
  while (index < text.length) {
    while (index < text.length && /[\s;]/.test(text[index])) index += 1;
    if (index >= text.length) break;

    const preludeStart = index;
    let paren = 0;
    let bracket = 0;
    let quote: string | null = null;
    while (index < text.length) {
      const ch = text[index];
      if (quote) {
        if (ch === '\\') index += 1;
        else if (ch === quote) quote = null;
      } else if (ch === '"' || ch === "'") {
        quote = ch;
      } else if (ch === '(') {
        paren += 1;
      } else if (ch === ')') {
        paren = Math.max(0, paren - 1);
      } else if (ch === '[') {
        bracket += 1;
      } else if (ch === ']') {
        bracket = Math.max(0, bracket - 1);
      } else if (paren === 0 && bracket === 0 && (ch === '{' || ch === ';')) {
        break;
      }
      index += 1;
    }
    if (index >= text.length) break;
    const prelude = text.slice(preludeStart, index).trim();
    if (text[index] === ';') {
      index += 1;
      continue;
    }

    const bodyStart = index + 1;
    let depth = 1;
    let cursor = bodyStart;
    quote = null;
    while (cursor < text.length && depth > 0) {
      const ch = text[cursor];
      if (quote) {
        if (ch === '\\') cursor += 1;
        else if (ch === quote) quote = null;
      } else if (ch === '"' || ch === "'") {
        quote = ch;
      } else if (ch === '{') {
        depth += 1;
      } else if (ch === '}') {
        depth -= 1;
      }
      cursor += 1;
    }
    const body = text.slice(bodyStart, Math.max(bodyStart, cursor - 1));
    index = cursor;

    if (prelude.startsWith('@')) {
      rules.push(...parseCssRules(body));
      continue;
    }
    if (prelude) rules.push({ selector: prelude, declarations: body });
  }
  return rules;
}

/** Split comma-separated selector branches while respecting (), [] and quotes. */
function splitSelectorBranches(selector: string): string[] {
  const branches: string[] = [];
  let paren = 0;
  let bracket = 0;
  let quote: string | null = null;
  let start = 0;
  for (let i = 0; i < selector.length; i += 1) {
    const ch = selector[i];
    if (quote) {
      if (ch === '\\') i += 1;
      else if (ch === quote) quote = null;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '(') {
      paren += 1;
    } else if (ch === ')') {
      paren = Math.max(0, paren - 1);
    } else if (ch === '[') {
      bracket += 1;
    } else if (ch === ']') {
      bracket = Math.max(0, bracket - 1);
    } else if (ch === ',' && paren === 0 && bracket === 0) {
      branches.push(selector.slice(start, i).trim());
      start = i + 1;
    }
  }
  branches.push(selector.slice(start).trim());
  return branches.filter((branch) => branch.length > 0);
}

/** Split a selector branch into compound selectors at top-level combinators. */
function splitCompounds(selector: string): string[] {
  const compounds: string[] = [];
  let paren = 0;
  let bracket = 0;
  let quote: string | null = null;
  let current = '';
  const flush = () => {
    if (current) {
      compounds.push(current);
      current = '';
    }
  };
  for (let i = 0; i < selector.length; i += 1) {
    const ch = selector[i];
    if (quote) {
      current += ch;
      if (ch === '\\' && i + 1 < selector.length) {
        current += selector[i + 1];
        i += 1;
      } else if (ch === quote) {
        quote = null;
      }
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      current += ch;
      continue;
    }
    if (ch === '(') paren += 1;
    else if (ch === ')') paren = Math.max(0, paren - 1);
    else if (ch === '[') bracket += 1;
    else if (ch === ']') bracket = Math.max(0, bracket - 1);
    if (paren === 0 && bracket === 0 && (/\s/.test(ch) || ch === '>' || ch === '+' || ch === '~')) {
      flush();
      continue;
    }
    current += ch;
  }
  flush();
  return compounds;
}

function hasPseudoElement(compound: string): boolean {
  let paren = 0;
  let bracket = 0;
  let quote: string | null = null;
  for (let i = 0; i < compound.length; i += 1) {
    const ch = compound[i];
    if (quote) {
      if (ch === '\\') i += 1;
      else if (ch === quote) quote = null;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      continue;
    }
    if (ch === '(') paren += 1;
    else if (ch === ')') paren = Math.max(0, paren - 1);
    else if (ch === '[') bracket += 1;
    else if (ch === ']') bracket = Math.max(0, bracket - 1);
    else if (ch === ':' && paren === 0 && bracket === 0) {
      if (compound[i + 1] === ':') return true;
      const rest = compound.slice(i + 1).toLowerCase();
      if (/^(before|after|first-line|first-letter)(?![\w-])/.test(rest)) return true;
    }
  }
  return false;
}

/** True only when the compound's subject is the standalone `tag` type selector. */
function compoundTargetsElementType(compound: string, tag: string): boolean {
  if (hasPseudoElement(compound)) return false;
  const match = /^([a-zA-Z][a-zA-Z0-9-]*)/.exec(compound);
  if (!match || match[1].toLowerCase() !== tag.toLowerCase()) return false;
  const rest = compound.slice(match[0].length);
  return rest === '' || /^[.#[:]/.test(rest);
}

function selectorTargetsElementType(selector: string, tag: string): boolean {
  return splitSelectorBranches(selector).some((branch) => {
    const compounds = splitCompounds(branch);
    const subject = compounds[compounds.length - 1];
    return subject ? compoundTargetsElementType(subject, tag) : false;
  });
}

/** Selector targets the HTML `body` element (not `.qq-main-body`, `[data-body]`, `body::before`, ...). */
function targetsBodyElement(selector: string): boolean {
  return selectorTargetsElementType(selector, 'body');
}

function targetsHtmlElement(selector: string): boolean {
  return selectorTargetsElementType(selector, 'html');
}

/** Strip balanced `:not(...)` clauses so `:not(.is-browser-preview)` is never a positive match. */
function stripNotClauses(selector: string): string {
  let result = '';
  let cursor = 0;
  const lower = selector.toLowerCase();
  while (cursor < selector.length) {
    const start = lower.indexOf(':not(', cursor);
    if (start === -1) {
      result += selector.slice(cursor);
      break;
    }
    result += selector.slice(cursor, start);
    let depth = 1;
    let index = start + ':not('.length;
    let quote: string | null = null;
    while (index < selector.length && depth > 0) {
      const ch = selector[index];
      if (quote) {
        if (ch === '\\') index += 1;
        else if (ch === quote) quote = null;
      } else if (ch === '"' || ch === "'") {
        quote = ch;
      } else if (ch === '(') {
        depth += 1;
      } else if (ch === ')') {
        depth -= 1;
      }
      index += 1;
    }
    cursor = index;
  }
  return result;
}

function hasPositiveBrowserPreview(selector: string): boolean {
  return /\.is-browser-preview(?![-\w])/.test(stripNotClauses(selector));
}

function parseDeclarations(body: string): ParsedCssDeclaration[] {
  const declarations: ParsedCssDeclaration[] = [];
  let start = 0;
  let paren = 0;
  let bracket = 0;
  let quote: string | null = null;
  const push = (chunk: string) => {
    const colon = chunk.indexOf(':');
    if (colon === -1) return;
    const property = chunk.slice(0, colon).trim().toLowerCase();
    const value = chunk.slice(colon + 1).trim();
    if (property && value) declarations.push({ property, value });
  };
  for (let i = 0; i <= body.length; i += 1) {
    const ch = body[i];
    if (ch === undefined) {
      push(body.slice(start));
      break;
    }
    if (quote) {
      if (ch === '\\') i += 1;
      else if (ch === quote) quote = null;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '(') {
      paren += 1;
    } else if (ch === ')') {
      paren = Math.max(0, paren - 1);
    } else if (ch === '[') {
      bracket += 1;
    } else if (ch === ']') {
      bracket = Math.max(0, bracket - 1);
    } else if (ch === ';' && paren === 0 && bracket === 0) {
      push(body.slice(start, i));
      start = i + 1;
    }
  }
  return declarations;
}

function normalizeCssValue(value: string): string {
  return value.replace(/!\s*important\s*$/i, '').trim().toLowerCase();
}

/** True when any background/background-color/background-image declaration is neither `transparent` nor `none`. */
function setsNonTransparentBackground(declarations: string): boolean {
  return parseDeclarations(declarations).some(({ property, value }) => {
    if (!BACKGROUND_PROPERTIES.has(property)) return false;
    const normalized = normalizeCssValue(value);
    return normalized !== 'transparent' && normalized !== 'none';
  });
}

function declaresTransparentBackground(declarations: string): boolean {
  return parseDeclarations(declarations).some(
    ({ property, value }) =>
      (property === 'background' || property === 'background-color') && normalizeCssValue(value) === 'transparent',
  );
}

function backgroundValues(declarations: string): string {
  return parseDeclarations(declarations)
    .filter(({ property }) => property === 'background' || property === 'background-image')
    .map(({ value }) => normalizeCssValue(value))
    .join(' ');
}

function hasAttributeValue(selector: string, attribute: string, value: string): boolean {
  return new RegExp(`\\[\\s*${attribute}\\s*=\\s*(?:'${value}'|"${value}"|${value})\\s*\\]`, 'i').test(selector);
}

function hasPreviewBodyBackdrop(rules: ParsedCssRule[], options: { window: string; scheme?: string }): boolean {
  return rules.some((rule) => {
    if (!setsNonTransparentBackground(rule.declarations)) return false;
    if (!backgroundValues(rule.declarations).includes('radial-gradient(')) return false;
    return splitSelectorBranches(rule.selector).some((branch) => {
      if (!targetsBodyElement(branch)) return false;
      if (!hasPositiveBrowserPreview(branch)) return false;
      if (!hasAttributeValue(branch, 'data-window', options.window)) return false;
      if (options.scheme && !hasAttributeValue(branch, 'data-effective-scheme', options.scheme)) return false;
      return true;
    });
  });
}

function findUnscopedBodyBackdrops(source: string): string[] {
  const offenders: string[] = [];
  for (const rule of parseCssRules(source)) {
    if (!setsNonTransparentBackground(rule.declarations)) continue;
    for (const branch of splitSelectorBranches(rule.selector)) {
      if (targetsBodyElement(branch) && !hasPositiveBrowserPreview(branch)) {
        offenders.push(branch);
      }
    }
  }
  return offenders;
}

describe('browser preview backdrop CSS contracts', () => {
  const motionRules = parseCssRules(motionCssRaw);
  const skinRules = parseCssRules(skinCssRaw);
  const baseRules = parseCssRules(baseCssRaw);

  it('targets body/html only as standalone type selectors and requires positive preview scoping', () => {
    expect(targetsBodyElement('html.is-browser-preview body')).toBe(true);
    expect(targetsBodyElement(":root[data-theme='qq-2007'][data-window='main'] body")).toBe(true);
    expect(targetsBodyElement(':is(.qq-a, .qq-b) > body:hover')).toBe(true);
    expect(targetsBodyElement('.qq-main-body')).toBe(false);
    expect(targetsBodyElement('.qq-dialog__body')).toBe(false);
    expect(targetsBodyElement('.qq-pill-page-body')).toBe(false);
    expect(targetsBodyElement('.qq-body__inner')).toBe(false);
    expect(targetsBodyElement('[data-body]')).toBe(false);
    expect(targetsBodyElement('body::before')).toBe(false);
    expect(targetsBodyElement('body > .qq-child')).toBe(false);
    expect(targetsHtmlElement('html.is-browser-preview')).toBe(true);
    expect(targetsHtmlElement('#root')).toBe(false);

    expect(hasPositiveBrowserPreview("html.is-browser-preview[data-window='main'] body")).toBe(true);
    expect(hasPositiveBrowserPreview(':root.is-browser-preview body')).toBe(true);
    expect(hasPositiveBrowserPreview('html:not(.is-browser-preview) body')).toBe(false);
    expect(hasPositiveBrowserPreview(":root:not(.is-browser-preview[data-window='main']) body")).toBe(false);
    expect(hasPositiveBrowserPreview(':root:not(:is(.is-browser-preview, .x)) body')).toBe(false);

    expect(setsNonTransparentBackground('background: transparent;')).toBe(false);
    expect(setsNonTransparentBackground('background-color: transparent !important;')).toBe(false);
    expect(setsNonTransparentBackground('background-image: none;')).toBe(false);
    expect(setsNonTransparentBackground('background: none;')).toBe(false);
    expect(setsNonTransparentBackground('background-color: #ffffff !important;')).toBe(true);
    expect(
      setsNonTransparentBackground('background: radial-gradient(circle at 20% 15%, #1c2e45 0%, #0a1320 100%);'),
    ).toBe(true);

    const unscopedRule =
      ":root[data-theme='qq-2007'][data-effective-scheme='dark'][data-window='pill'] body {\n" +
      '  background: radial-gradient(circle at 25% 18%, #1b2c42 0%, #080e17 100%);\n' +
      '}';
    const sample = [
      '@media (max-width: 720px) { .qq-a, .qq-b { background: transparent; } }',
      '/* comment with body { background: #000; } */',
      unscopedRule,
      '.qq-main-body { background: #090e15; }',
    ].join('\n');
    const unscopedSelector = ":root[data-theme='qq-2007'][data-effective-scheme='dark'][data-window='pill'] body";
    expect(findUnscopedBodyBackdrops(sample)).toEqual([unscopedSelector]);
    expect(
      findUnscopedBodyBackdrops(sample.replace(unscopedSelector, unscopedSelector.replace(' body', '.is-browser-preview body'))),
    ).toEqual([]);
  });

  it('keeps every non-transparent body backdrop in motion.css and skin.css scoped to positive .is-browser-preview', () => {
    const offenders = [
      ...findUnscopedBodyBackdrops(motionCssRaw).map((selector) => `motion.css: ${selector}`),
      ...findUnscopedBodyBackdrops(skinCssRaw).map((selector) => `skin.css: ${selector}`),
    ];
    expect(offenders).toEqual([]);
    expect(motionRules.length).toBeGreaterThan(0);
    expect(skinRules.length).toBeGreaterThan(0);
  });

  it('preserves dark preview backdrop rules for main/float/pill in motion.css and light preview rules in skin.css', () => {
    for (const route of ['main', 'float', 'pill'] as const) {
      expect(hasPreviewBodyBackdrop(motionRules, { window: route, scheme: 'dark' })).toBe(true);
      expect(hasPreviewBodyBackdrop(motionRules, { window: route, scheme: 'light' })).toBe(false);
      expect(hasPreviewBodyBackdrop(skinRules, { window: route })).toBe(true);
    }
  });

  it('declares explicit transparent backgrounds on html and body in base.css', () => {
    const transparentTargets = new Set<string>();
    const offending: string[] = [];
    for (const rule of baseRules) {
      for (const branch of splitSelectorBranches(rule.selector)) {
        for (const [tag, matcher] of [
          ['html', targetsHtmlElement],
          ['body', targetsBodyElement],
        ] as const) {
          if (!matcher(branch)) continue;
          if (declaresTransparentBackground(rule.declarations)) transparentTargets.add(tag);
          if (setsNonTransparentBackground(rule.declarations)) offending.push(`${tag}: ${branch}`);
        }
      }
    }
    expect(offending).toEqual([]);
    expect(Array.from(transparentTargets).sort()).toEqual(['body', 'html']);
  });
});

describe('StatusBar connection dot pulse', () => {
  it('pulses with a compositor-only ring while syncing or reconnecting', () => {
    const base: StatusBarProps = {
      connected: true,
      mode: 'live',
      syncing: false,
      syncText: '上次同步 5 分钟前',
      clock: '22:48',
      version: '0.1.0',
      themeLabel: 'QQ 2007',
    };
    const { container, rerender } = render(<qq2007Theme.slots.StatusBar {...base} />);
    expect(container.querySelector('.qq-statusbar__dot.is-pulsing')).toBeNull();

    rerender(<qq2007Theme.slots.StatusBar {...base} syncing />);
    const syncingDot = container.querySelector('.qq-statusbar__dot.is-pulsing') as HTMLElement;
    expect(syncingDot).toBeTruthy();
    const ring = syncingDot.querySelector('.qq-statusbar__dot-ring') as HTMLElement;
    expect(ring).toBeTruthy();
    expect(ring.style.animation).toContain('qq-pulse-ring');
    expect(ring.getAttribute('aria-hidden')).toBe('true');

    rerender(<qq2007Theme.slots.StatusBar {...base} connected={false} />);
    expect(container.querySelector('.qq-statusbar__dot.is-pulsing')).toBeTruthy();

    rerender(<qq2007Theme.slots.StatusBar {...base} connected={false} mode="mock" />);
    expect(container.querySelector('.qq-statusbar__dot.is-pulsing')).toBeNull();
  });
});
