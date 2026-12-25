import { StrictMode, useRef } from 'react';
import { act, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  Collapsible,
  setMotionPresenceInstantExit,
  useFlipList,
  usePresence,
  useReducedMotion,
  useSlidingIndicator,
  useTopLayerEscape,
  useValueBump,
} from './index';
import motionCssRaw from '../themes/qq-2007/motion.css?raw';
import skinCssRaw from '../themes/qq-2007/skin.css?raw';

const originalMatchMedia = window.matchMedia;
const originalAnimateDescriptor = Object.getOwnPropertyDescriptor(Element.prototype, 'animate');
const originalResizeObserver = globalThis.ResizeObserver;

afterEach(() => {
  setMotionPresenceInstantExit(true);
  vi.useRealTimers();
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    configurable: true,
    value: originalMatchMedia,
  });
  if (originalAnimateDescriptor) {
    Object.defineProperty(Element.prototype, 'animate', originalAnimateDescriptor);
  } else {
    delete (Element.prototype as unknown as { animate?: unknown }).animate;
  }
  Object.defineProperty(globalThis, 'ResizeObserver', {
    writable: true,
    configurable: true,
    value: originalResizeObserver,
  });
});

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

type MediaChangeListener = (event: { matches: boolean; media: string }) => void;

function mockMatchMedia(initialMatches: boolean, options: { legacy?: boolean } = {}) {
  let matches = initialMatches;
  const modernListeners = new Set<MediaChangeListener>();
  const legacyListeners = new Set<MediaChangeListener>();
  const media = '(prefers-reduced-motion: reduce)';
  const mql: Record<string, unknown> = {
    get matches() {
      return matches;
    },
    media,
    onchange: null,
    dispatchEvent: vi.fn(),
  };
  if (options.legacy) {
    mql.addListener = vi.fn((listener: MediaChangeListener) => legacyListeners.add(listener));
    mql.removeListener = vi.fn((listener: MediaChangeListener) => legacyListeners.delete(listener));
  } else {
    mql.addEventListener = vi.fn((type: string, listener: MediaChangeListener) => {
      if (type === 'change') modernListeners.add(listener);
    });
    mql.removeEventListener = vi.fn((type: string, listener: MediaChangeListener) => {
      if (type === 'change') modernListeners.delete(listener);
    });
    mql.addListener = vi.fn((listener: MediaChangeListener) => legacyListeners.add(listener));
    mql.removeListener = vi.fn((listener: MediaChangeListener) => legacyListeners.delete(listener));
  }
  const matchMediaMock = vi.fn((query: string) => {
    expect(query).toBe(media);
    return mql as unknown as MediaQueryList;
  });
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    configurable: true,
    value: matchMediaMock,
  });
  return {
    mql,
    matchMediaMock,
    modernListeners,
    legacyListeners,
    setMatches(next: boolean) {
      matches = next;
      const event = { matches: next, media };
      for (const listener of [...modernListeners]) listener(event);
      for (const listener of [...legacyListeners]) listener(event);
    },
  };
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

function stubLayout(positions: Record<string, number>) {
  return vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
    const key = this.getAttribute('data-flip-key');
    if (key) {
      const top = positions[key] ?? 0;
      return makeRect(10, top, 300, 36);
    }
    return makeRect(0, 0, 320, 600);
  });
}

// ---------------------------------------------------------------------------
// useReducedMotion
// ---------------------------------------------------------------------------

describe('useReducedMotion', () => {
  it('defaults to false when matchMedia reports no preference', () => {
    mockMatchMedia(false);
    const { result, unmount } = renderHook(() => useReducedMotion());
    expect(result.current).toBe(false);
    unmount();
  });

  it('reflects a matching reduced-motion preference and updates on change events', () => {
    const media = mockMatchMedia(false);
    const { result, unmount } = renderHook(() => useReducedMotion());
    expect(result.current).toBe(false);
    act(() => media.setMatches(true));
    expect(result.current).toBe(true);
    act(() => media.setMatches(false));
    expect(result.current).toBe(false);
    unmount();
    expect(media.mql.removeEventListener).toHaveBeenCalled();
  });

  it('falls back to legacy addListener/removeListener when addEventListener is absent', () => {
    const media = mockMatchMedia(false, { legacy: true });
    const { result, unmount } = renderHook(() => useReducedMotion());
    expect(result.current).toBe(false);
    act(() => media.setMatches(true));
    expect(result.current).toBe(true);
    expect(media.mql.addListener).toHaveBeenCalled();
    unmount();
    expect(media.mql.removeListener).toHaveBeenCalled();
  });
});

// ---------------------------------------------------------------------------
// usePresence
// ---------------------------------------------------------------------------

describe('usePresence', () => {
  it('enters through entering -> entered and updates presentValue immediately while open', async () => {
    const { result, rerender } = renderHook(
      ({ open, value }: { open: boolean; value?: string }) => usePresence<string>(open, { exitMs: 40, value }),
      { initialProps: { open: false, value: 'initial' as string | undefined } },
    );
    expect(result.current.mounted).toBe(false);
    expect(result.current.presentValue).toBeUndefined();

    rerender({ open: true, value: 'A' });
    expect(result.current.mounted).toBe(true);
    expect(result.current.phase).toBe('entering');
    expect(result.current.presentValue).toBe('A');

    await waitFor(() => expect(result.current.phase).toBe('entered'));

    rerender({ open: true, value: 'B' });
    expect(result.current.presentValue).toBe('B');
    expect(result.current.phase).toBe('entered');
  });

  it('retains the presentValue snapshot during exit and unmounts via fallback timer', async () => {
    setMotionPresenceInstantExit(false);
    const { result, rerender } = renderHook(
      ({ open, value }: { open: boolean; value?: string }) => usePresence<string>(open, { exitMs: 30, value }),
      { initialProps: { open: true, value: 'A' as string | undefined } },
    );
    await waitFor(() => expect(result.current.phase).toBe('entered'));

    rerender({ open: false, value: undefined });
    expect(result.current.mounted).toBe(true);
    expect(result.current.phase).toBe('exiting');
    expect(result.current.presentValue).toBe('A');

    // Value changes while exiting must not disturb the frozen snapshot.
    rerender({ open: false, value: 'C' });
    expect(result.current.presentValue).toBe('A');

    await waitFor(() => expect(result.current.mounted).toBe(false), { timeout: 600 });
    expect(result.current.presentValue).toBe('A');
  });

  it('completes exit on self transitionend only (ignores child events)', async () => {
    setMotionPresenceInstantExit(false);

    function PresenceProbe({ open, exitMs = 200 }: { open: boolean; exitMs?: number }) {
      const presence = usePresence(open, { exitMs, value: open ? 'content' : undefined });
      if (!presence.mounted) return null;
      return (
        <div
          data-testid="presence-root"
          data-phase={presence.phase}
          onTransitionEnd={presence.onTransitionEnd}
        >
          <span data-testid="presence-child">{presence.presentValue}</span>
        </div>
      );
    }

    const { container, rerender } = render(<PresenceProbe open />);
    await waitFor(() => expect(screen.getByTestId('presence-root').dataset.phase).toBe('entered'));

    rerender(<PresenceProbe open={false} />);
    expect(screen.getByTestId('presence-root').dataset.phase).toBe('exiting');
    expect(screen.getByTestId('presence-child').textContent).toBe('content');

    const child = screen.getByTestId('presence-child');
    fireEvent.transitionEnd(child, { bubbles: true });
    expect(container.querySelector('[data-testid="presence-root"]')).toBeTruthy();

    fireEvent.transitionEnd(screen.getByTestId('presence-root'));
    expect(container.querySelector('[data-testid="presence-root"]')).toBeNull();
  });

  it('cancels exit when re-opened mid-exit and reverses on the same node', async () => {
    setMotionPresenceInstantExit(false);
    const { result, rerender } = renderHook(
      ({ open, value }: { open: boolean; value?: string }) => usePresence<string>(open, { exitMs: 40, value }),
      { initialProps: { open: true, value: 'A' as string | undefined } },
    );
    await waitFor(() => expect(result.current.phase).toBe('entered'));

    rerender({ open: false, value: 'A' });
    expect(result.current.phase).toBe('exiting');
    expect(result.current.mounted).toBe(true);

    rerender({ open: true, value: 'B' });
    expect(result.current.mounted).toBe(true);
    expect(result.current.phase).toBe('entering');
    expect(result.current.presentValue).toBe('B');
    await waitFor(() => expect(result.current.phase).toBe('entered'));

    // Wait past the old exit fallback (40 + 40ms) — it must never fire.
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 140));
    });
    expect(result.current.mounted).toBe(true);
    expect(result.current.phase).toBe('entered');
  });

  it('unmounts synchronously on close when instant exit is enabled', async () => {
    setMotionPresenceInstantExit(true);
    const { result, rerender } = renderHook(
      ({ open }: { open: boolean }) => usePresence(open, { exitMs: 200 }),
      { initialProps: { open: true } },
    );
    await waitFor(() => expect(result.current.phase).toBe('entered'));
    rerender({ open: false });
    expect(result.current.mounted).toBe(false);
  });

  it('preserves existing instant-exit default when explicitly restored', () => {
    setMotionPresenceInstantExit(true);
    const { result, rerender } = renderHook(
      ({ open }: { open: boolean }) => usePresence(open, { exitMs: 200 }),
      { initialProps: { open: false } },
    );
    expect(result.current.mounted).toBe(false);
    rerender({ open: true });
    expect(result.current.mounted).toBe(true);
    rerender({ open: false });
    expect(result.current.mounted).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// useTopLayerEscape
// ---------------------------------------------------------------------------

describe('useTopLayerEscape', () => {
  function EscapeLayer({
    active,
    onEscape,
    isComposing,
  }: {
    active: boolean;
    onEscape: () => void;
    isComposing?: () => boolean;
  }) {
    useTopLayerEscape(active, onEscape, isComposing);
    return null;
  }

  it('invokes only the topmost active layer once per keydown and pops LIFO', () => {
    const lower = vi.fn();
    const middle = vi.fn();
    const upper = vi.fn();
    const { rerender, unmount } = render(
      <>
        <EscapeLayer active onEscape={lower} />
        <EscapeLayer active onEscape={middle} />
        <EscapeLayer active onEscape={upper} />
      </>,
    );

    fireEvent.keyDown(window, { key: 'Escape' });
    expect(upper).toHaveBeenCalledTimes(1);
    expect(middle).not.toHaveBeenCalled();
    expect(lower).not.toHaveBeenCalled();

    fireEvent.keyDown(window, { key: 'a' });
    expect(upper).toHaveBeenCalledTimes(1);

    rerender(
      <>
        <EscapeLayer active onEscape={lower} />
        <EscapeLayer active onEscape={middle} />
        <EscapeLayer active={false} onEscape={upper} />
      </>,
    );
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(middle).toHaveBeenCalledTimes(1);
    expect(lower).not.toHaveBeenCalled();

    rerender(
      <>
        <EscapeLayer active onEscape={lower} />
        <EscapeLayer active={false} onEscape={middle} />
        <EscapeLayer active={false} onEscape={upper} />
      </>,
    );
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(lower).toHaveBeenCalledTimes(1);

    unmount();
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(lower).toHaveBeenCalledTimes(1);
  });

  it('respects triple IME protection (callback, event flag, keyCode 229)', () => {
    const onEscape = vi.fn();
    const { rerender } = render(<EscapeLayer active onEscape={onEscape} isComposing={() => true} />);
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onEscape).not.toHaveBeenCalled();

    rerender(<EscapeLayer active onEscape={onEscape} />);

    const composingEvent = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
    Object.defineProperty(composingEvent, 'isComposing', { value: true });
    act(() => {
      window.dispatchEvent(composingEvent);
    });
    expect(onEscape).not.toHaveBeenCalled();

    const imeEvent = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
    Object.defineProperty(imeEvent, 'keyCode', { value: 229 });
    act(() => {
      window.dispatchEvent(imeEvent);
    });
    expect(onEscape).not.toHaveBeenCalled();

    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onEscape).toHaveBeenCalledTimes(1);
  });
});

// ---------------------------------------------------------------------------
// Collapsible
// ---------------------------------------------------------------------------

describe('Collapsible', () => {
  it('uses instant unmount when instant exit is enabled (legacy collapse tests)', () => {
    setMotionPresenceInstantExit(true);
    const { container, rerender } = render(
      <Collapsible open>
        <span>collapsible child</span>
      </Collapsible>,
    );
    const wrapper = container.querySelector('.qq-collapsible') as HTMLElement;
    expect(wrapper.dataset.open).toBe('true');
    expect(screen.getByText('collapsible child')).toBeTruthy();

    rerender(
      <Collapsible open={false}>
        <span>collapsible child</span>
      </Collapsible>,
    );
    expect(wrapper.dataset.open).toBe('false');
    expect(container.querySelector('.qq-collapsible__inner')).toBeNull();
    expect(screen.queryByText('collapsible child')).toBeNull();
  });

  it('unmounts children after the exit transition and marks inner inert + aria-hidden while closing', async () => {
    setMotionPresenceInstantExit(false);
    const { container, rerender } = render(
      <Collapsible open exitMs={160}>
        <button type="button">inside control</button>
      </Collapsible>,
    );
    const wrapper = container.querySelector('.qq-collapsible') as HTMLElement;
    await waitFor(() => expect(wrapper.dataset.phase).toBe('entered'));
    const inner = container.querySelector('.qq-collapsible__inner') as HTMLElement;
    expect(inner.getAttribute('aria-hidden')).toBe('false');
    expect(inner.hasAttribute('inert')).toBe(false);

    rerender(
      <Collapsible open={false} exitMs={160}>
        <button type="button">inside control</button>
      </Collapsible>,
    );
    expect(wrapper.dataset.open).toBe('false');
    expect(wrapper.dataset.phase).toBe('exiting');
    // Inert + aria-hidden keep collapsing controls out of the accessibility tree / tab order.
    expect(screen.queryByRole('button', { name: 'inside control' })).toBeNull();
    expect(screen.getByRole('button', { name: 'inside control', hidden: true })).toBeTruthy();
    expect(inner.getAttribute('aria-hidden')).toBe('true');
    expect(inner.hasAttribute('inert')).toBe(true);

    // Child transition events must not finish the exit.
    fireEvent.transitionEnd(inner.firstElementChild as HTMLElement, { bubbles: true });
    expect(container.querySelector('.qq-collapsible__inner')).toBeTruthy();

    // Self transitionend completes the exit and unmounts children.
    fireEvent.transitionEnd(inner);
    expect(container.querySelector('.qq-collapsible__inner')).toBeNull();
    expect(screen.queryByText('inside control')).toBeNull();
  });

  it('re-opening mid-exit clears inert and cancels pending unmount', async () => {
    setMotionPresenceInstantExit(false);
    const { container, rerender } = render(
      <Collapsible open exitMs={40}>
        <button type="button">inside control</button>
      </Collapsible>,
    );
    const wrapper = container.querySelector('.qq-collapsible') as HTMLElement;
    await waitFor(() => expect(wrapper.dataset.phase).toBe('entered'));

    rerender(
      <Collapsible open={false} exitMs={40}>
        <button type="button">inside control</button>
      </Collapsible>,
    );
    const inner = container.querySelector('.qq-collapsible__inner') as HTMLElement;
    expect(inner.hasAttribute('inert')).toBe(true);

    rerender(
      <Collapsible open exitMs={40}>
        <button type="button">inside control</button>
      </Collapsible>,
    );
    expect(screen.getByRole('button', { name: 'inside control' })).toBeTruthy();
    expect(inner.hasAttribute('inert')).toBe(false);
    expect(inner.getAttribute('aria-hidden')).toBe('false');
    await waitFor(() => expect(wrapper.dataset.phase).toBe('entered'));

    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 140));
    });
    expect(container.querySelector('.qq-collapsible__inner')).toBeTruthy();
  });
});

// ---------------------------------------------------------------------------
// useFlipList
// ---------------------------------------------------------------------------

describe('useFlipList', () => {
  function FlipList({ items }: { items: string[] }) {
    const ref = useRef<HTMLDivElement | null>(null);
    useFlipList(ref, items.join('|'));
    return (
      <div ref={ref} data-testid="flip-container">
        {items.map((item) => (
          <div key={item} data-flip-key={item}>
            {item}
          </div>
        ))}
      </div>
    );
  }

  it('skips initial mount, then animates only transform with the Apple spring curve', () => {
    const { animate, animations } = installAnimateMock();
    const positions: Record<string, number> = { a: 0, b: 40, c: 80 };
    stubLayout(positions);

    const { rerender } = render(<FlipList items={['a', 'b', 'c']} />);
    expect(animate).not.toHaveBeenCalled();

    positions.b = 0;
    positions.a = 40;
    positions.c = 80;
    rerender(<FlipList items={['b', 'a', 'c']} />);

    expect(animate).toHaveBeenCalledTimes(2);
    expect(animations.map((entry) => entry.element.getAttribute('data-flip-key'))).toEqual(['b', 'a']);
    for (const entry of animations) {
      expect(entry.options?.duration).toBe(240);
      expect(entry.options?.easing).toBe('cubic-bezier(0.22, 1, 0.36, 1)');
      expect(entry.frames).toHaveLength(2);
      expect(entry.frames[0]).toEqual({ transform: expect.stringMatching(/^translate3d\(/) });
      expect(entry.frames[1]).toEqual({ transform: 'none' });
      expect(Object.keys(entry.frames[0])).toEqual(['transform']);
    }
    expect(animations[0].frames[0].transform).toBe('translate3d(0px, 40px, 0)');
    expect(animations[1].frames[0].transform).toBe('translate3d(0px, -40px, 0)');
  });

  it('cancels in-flight animations before starting new ones on rapid reorders', () => {
    const { animate, animations } = installAnimateMock();
    const positions: Record<string, number> = { a: 0, b: 40 };
    stubLayout(positions);

    const { rerender } = render(<FlipList items={['a', 'b']} />);
    positions.b = 0;
    positions.a = 40;
    rerender(<FlipList items={['b', 'a']} />);
    expect(animate).toHaveBeenCalledTimes(2);
    const firstRound = animations.slice();

    positions.a = 0;
    positions.b = 40;
    rerender(<FlipList items={['a', 'b']} />);
    expect(animate).toHaveBeenCalledTimes(4);
    expect(firstRound[0].cancel).toHaveBeenCalledTimes(1);
    expect(firstRound[1].cancel).toHaveBeenCalledTimes(1);
  });

  it('degrades gracefully above maxTotalItems (e.g. 120-card list) and caps animated items', () => {
    const { animate } = installAnimateMock();
    const many = Array.from({ length: 120 }, (_, index) => `item-${index}`);
    const positions: Record<string, number> = {};
    for (const item of many) positions[item] = many.indexOf(item) * 36;
    stubLayout(positions);

    const { rerender } = render(<FlipList items={many} />);
    // Reorder all items — still above the 80-item cap, so zero animations.
    const reversed = [...many].reverse();
    reversed.forEach((item, index) => {
      positions[item] = index * 36;
    });
    rerender(<FlipList items={reversed} />);
    expect(animate).not.toHaveBeenCalled();

    // Back below the cap: the first render after oversize skips, then reorders animate.
    const fortyFive = many.slice(0, 45);
    fortyFive.forEach((item, index) => {
      positions[item] = index * 36;
    });
    rerender(<FlipList items={fortyFive} />);
    expect(animate).not.toHaveBeenCalled();

    const swapped = [...fortyFive].reverse();
    swapped.forEach((item, index) => {
      positions[item] = index * 36;
    });
    rerender(<FlipList items={swapped} />);
    expect(animate).toHaveBeenCalledTimes(40);
  });

  it('skips animation when reduced motion is preferred', () => {
    mockMatchMedia(true);
    const { animate } = installAnimateMock();
    const positions: Record<string, number> = { a: 0, b: 40 };
    stubLayout(positions);

    const { rerender } = render(<FlipList items={['a', 'b']} />);
    positions.b = 0;
    positions.a = 40;
    rerender(<FlipList items={['b', 'a']} />);
    expect(animate).not.toHaveBeenCalled();
  });

  it('is StrictMode-safe (initial double effect never animates)', () => {
    const { animate } = installAnimateMock();
    const positions: Record<string, number> = { a: 0, b: 40 };
    stubLayout(positions);

    const { rerender } = render(
      <StrictMode>
        <FlipList items={['a', 'b']} />
      </StrictMode>,
    );
    expect(animate).not.toHaveBeenCalled();

    positions.b = 0;
    positions.a = 40;
    rerender(
      <StrictMode>
        <FlipList items={['b', 'a']} />
      </StrictMode>,
    );
    expect(animate).toHaveBeenCalledTimes(2);
  });

  it('skips cleanly when Element.prototype.animate is unavailable', () => {
    Object.defineProperty(Element.prototype, 'animate', {
      writable: true,
      configurable: true,
      value: undefined,
    });
    const positions: Record<string, number> = { a: 0, b: 40 };
    stubLayout(positions);

    const { rerender } = render(<FlipList items={['a', 'b']} />);
    positions.b = 0;
    positions.a = 40;
    expect(() => rerender(<FlipList items={['b', 'a']} />)).not.toThrow();
  });
});

// ---------------------------------------------------------------------------
// useSlidingIndicator
// ---------------------------------------------------------------------------

describe('useSlidingIndicator', () => {
  interface SlidingTabsProps {
    items: Array<{ key: string; label: string }>;
    activeKey: string;
    activeSelector?: string;
  }

  function SlidingTabs({ items, activeKey, activeSelector }: SlidingTabsProps) {
    const containerRef = useRef<HTMLDivElement | null>(null);
    const { style, ready, indicatorRef } = useSlidingIndicator(containerRef, activeKey, { activeSelector });
    return (
      <div ref={containerRef} style={{ position: 'relative' }} data-testid="slider">
        {items.map((item) => (
          <button
            key={item.key}
            type="button"
            data-key={item.key}
            className={item.key === activeKey ? 'is-active' : ''}
          >
            {item.label}
          </button>
        ))}
        <span
          ref={indicatorRef}
          className="qq-slide-indicator"
          data-testid="indicator"
          data-ready={ready ? 'true' : 'false'}
          style={style}
        />
      </div>
    );
  }

  const items = [
    { key: 'a', label: 'A' },
    { key: 'b', label: 'B' },
  ];

  it('measures with offsetLeft/offsetWidth and outputs a compositor transform style', () => {
    const { container, rerender } = render(<SlidingTabs items={items} activeKey="a" />);
    const indicator = screen.getByTestId('indicator') as HTMLElement;
    expect(indicator.style.width).toBe('1px');
    expect(indicator.style.transformOrigin).toBe('left center');

    const buttonA = container.querySelector('button[data-key="a"]') as HTMLElement;
    Object.defineProperty(buttonA, 'offsetLeft', { configurable: true, value: 12 });
    Object.defineProperty(buttonA, 'offsetWidth', { configurable: true, value: 48 });
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    expect(indicator.style.transform).toBe('translate3d(12px, 0, 0) scaleX(48)');
    expect(indicator.dataset.ready).toBe('true');

    const buttonB = container.querySelector('button[data-key="b"]') as HTMLElement;
    Object.defineProperty(buttonB, 'offsetLeft', { configurable: true, value: 70 });
    Object.defineProperty(buttonB, 'offsetWidth', { configurable: true, value: 52 });
    rerender(<SlidingTabs items={items} activeKey="b" />);
    expect(indicator.style.transform).toBe('translate3d(70px, 0, 0) scaleX(52)');
  });

  it('falls back to getBoundingClientRect diff when layout offsets are unavailable', () => {
    const { container } = render(<SlidingTabs items={items} activeKey="a" />);
    const containerEl = screen.getByTestId('slider');
    const active = container.querySelector('button[data-key="a"]') as HTMLElement;
    vi.spyOn(containerEl, 'getBoundingClientRect').mockReturnValue(makeRect(10, 0, 300, 40));
    vi.spyOn(active, 'getBoundingClientRect').mockReturnValue(makeRect(34, 0, 60, 40));
    Object.defineProperty(containerEl, 'scrollLeft', { configurable: true, value: 5 });
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    const indicator = screen.getByTestId('indicator') as HTMLElement;
    expect(indicator.style.transform).toBe('translate3d(29px, 0, 0) scaleX(60)');
  });

  it('reports ready=false and zero-scale when no active item matches', () => {
    render(<SlidingTabs items={items} activeKey="missing" />);
    const indicator = screen.getByTestId('indicator') as HTMLElement;
    expect(indicator.dataset.ready).toBe('false');
    expect(indicator.style.transform).toBe('translate3d(0px, 0, 0) scaleX(0)');
  });

  it('observes container and active item with ResizeObserver and re-measures on callback', () => {
    const observe = vi.fn();
    const disconnect = vi.fn();
    let callback: (() => void) | null = null;
    class FakeResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        callback = () => cb([], this as unknown as ResizeObserver);
      }
      observe = observe;
      unobserve = vi.fn();
      disconnect = disconnect;
    }
    Object.defineProperty(globalThis, 'ResizeObserver', {
      writable: true,
      configurable: true,
      value: FakeResizeObserver,
    });

    const { container, unmount } = render(<SlidingTabs items={items} activeKey="a" />);
    expect(observe).toHaveBeenCalledTimes(2);
    const active = container.querySelector('button[data-key="a"]') as HTMLElement;
    Object.defineProperty(active, 'offsetLeft', { configurable: true, value: 20 });
    Object.defineProperty(active, 'offsetWidth', { configurable: true, value: 44 });
    act(() => callback?.());
    const indicator = screen.getByTestId('indicator') as HTMLElement;
    expect(indicator.style.transform).toBe('translate3d(20px, 0, 0) scaleX(44)');
    unmount();
    expect(disconnect).toHaveBeenCalledTimes(1);
  });

  it('honours an explicit activeSelector', () => {
    const { container } = render(
      <SlidingTabs items={items} activeKey="a" activeSelector="button[data-key='b']" />,
    );
    const buttonB = container.querySelector("button[data-key='b']") as HTMLElement;
    Object.defineProperty(buttonB, 'offsetLeft', { configurable: true, value: 30 });
    Object.defineProperty(buttonB, 'offsetWidth', { configurable: true, value: 40 });
    act(() => {
      window.dispatchEvent(new Event('resize'));
    });
    expect(screen.getByTestId('indicator').style.transform).toBe('translate3d(30px, 0, 0) scaleX(40)');
  });
});

// ---------------------------------------------------------------------------
// useValueBump
// ---------------------------------------------------------------------------

describe('useValueBump', () => {
  it('skips initial mount, bumps on change, and clears/restarts on rapid changes', () => {
    mockMatchMedia(false);
    vi.useFakeTimers();
    const { result, rerender } = renderHook(({ value }: { value: number }) => useValueBump(value, 100), {
      initialProps: { value: 1 },
    });
    expect(result.current).toBe(false);

    rerender({ value: 2 });
    expect(result.current).toBe(true);

    act(() => {
      vi.advanceTimersByTime(60);
    });
    expect(result.current).toBe(true);

    // Rapid change restarts the full 100ms window.
    rerender({ value: 3 });
    act(() => {
      vi.advanceTimersByTime(60);
    });
    expect(result.current).toBe(true);

    act(() => {
      vi.advanceTimersByTime(45);
    });
    expect(result.current).toBe(false);

    // Same value re-render never bumps again.
    rerender({ value: 3 });
    expect(result.current).toBe(false);
  });

  it('never bumps when reduced motion is preferred', () => {
    mockMatchMedia(true);
    vi.useFakeTimers();
    const { result, rerender } = renderHook(({ value }: { value: string }) => useValueBump(value, 80), {
      initialProps: { value: 'a' },
    });
    rerender({ value: 'b' });
    expect(result.current).toBe(false);
    act(() => {
      vi.advanceTimersByTime(200);
    });
    expect(result.current).toBe(false);
  });
});

// ---------------------------------------------------------------------------
// CSS contract smoke checks
// ---------------------------------------------------------------------------

describe('motion stylesheet contracts', () => {
  it('contains zero width transitions and opts fills into scaleX', () => {
    expect(skinCssRaw).not.toMatch(/transition:\s*width/);
    expect(motionCssRaw).not.toMatch(/transition:\s*width/);
    expect(motionCssRaw).toMatch(/\.qq-progress__fill\[data-scale-fill='true'\]/);
    expect(motionCssRaw).toMatch(/\.qq-sync-strip__fill\[data-scale-fill='true'\]/);
    expect(motionCssRaw).toMatch(/\.qq-toolbar__progress-fill\[data-scale-fill='true'\]/);
  });

  it('ships compositor pulse ring, collapsible grid, undo countdown and responsive rules', () => {
    expect(skinCssRaw).toMatch(/@keyframes qq-pulse-ring/);
    expect(skinCssRaw).not.toMatch(/@keyframes qq-pulse\s*\{/);
    expect(motionCssRaw).toMatch(/@keyframes qq-undo-countdown/);
    expect(motionCssRaw).toMatch(/\.qq-collapsible\s*\{[^}]*grid-template-rows:\s*0fr/);
    expect(motionCssRaw).toMatch(/@media \(max-width: 720px\)/);
  });

  it('scopes dark-mode rules under a single data-effective-scheme block', () => {
    expect(motionCssRaw).toMatch(/:root\[data-theme='qq-2007'\]\[data-effective-scheme='dark'\] \.qq-app[, ]/);
    expect(motionCssRaw).toMatch(
      /:root\[data-theme='qq-2007'\]\[data-effective-scheme='dark'\] \.qq-app \*,\n:root\[data-theme='qq-2007'\]\[data-effective-scheme='dark'\] \.qq-float-window \*,\n:root\[data-theme='qq-2007'\]\[data-effective-scheme='dark'\] \.qq-pill-page \* \{\n  color: inherit !important;\n\}/,
    );
    expect(motionCssRaw).not.toMatch(/@media \(prefers-color-scheme: (?:dark|light)\)/);
    expect(motionCssRaw).not.toMatch(/data-color-scheme='dark'\]/);
  });
});
