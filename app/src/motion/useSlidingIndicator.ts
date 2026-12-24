import { useLayoutEffect, useRef, useState, type CSSProperties, type RefObject } from 'react';

export interface SlidingIndicatorOptions {
  /** Selector for the active item inside the container. */
  activeSelector?: string;
}

export interface SlidingIndicatorResult<T extends HTMLElement = HTMLSpanElement> {
  style: CSSProperties;
  ready: boolean;
  indicatorRef: RefObject<T | null>;
}

const KEY_ATTRIBUTES = [
  'data-sliding-key',
  'data-key',
  'data-tab-key',
  'data-settings-tab',
  'data-tab',
  'data-action',
] as const;

const DEFAULT_ACTIVE_SELECTOR = '.is-active, [aria-selected="true"], [aria-current="true"], [data-active="true"]';

interface IndicatorMetrics {
  x: number;
  width: number;
  active: boolean;
}

const EMPTY_METRICS: IndicatorMetrics = { x: 0, width: 0, active: false };

function readNodeKey(node: HTMLElement): string | null {
  for (const attribute of KEY_ATTRIBUTES) {
    const value = node.getAttribute(attribute);
    if (value !== null) return value;
  }
  return null;
}

function findActiveElement(
  container: HTMLElement,
  activeKey: string | number | null | undefined,
  activeSelector: string | undefined,
): HTMLElement | null {
  const key = activeKey === null || activeKey === undefined ? null : String(activeKey);

  if (activeSelector) {
    const matches = Array.from(container.querySelectorAll<HTMLElement>(activeSelector));
    if (matches.length === 0) return null;
    if (key !== null && matches.length > 1) {
      const keyed = matches.find((node) => readNodeKey(node) === key);
      if (keyed) return keyed;
    }
    return matches[0];
  }

  if (key !== null) {
    const keyed = Array.from(container.querySelectorAll<HTMLElement>('[data-sliding-key], [data-key], [data-tab-key], [data-settings-tab], [data-tab], [data-action]'));
    const match = keyed.find((node) => readNodeKey(node) === key);
    if (match) return match;
  }

  return container.querySelector<HTMLElement>(DEFAULT_ACTIVE_SELECTOR);
}

function measureActiveElement(container: HTMLElement, active: HTMLElement | null): { x: number; width: number } | null {
  if (!active) return null;

  const offsetLeft = active.offsetLeft;
  const offsetWidth = active.offsetWidth;
  if (offsetWidth > 0 || offsetLeft !== 0) {
    return { x: offsetLeft, width: offsetWidth };
  }

  const containerRect = container.getBoundingClientRect();
  const activeRect = active.getBoundingClientRect();
  const hasRectData =
    activeRect.width !== 0 ||
    activeRect.height !== 0 ||
    activeRect.left !== 0 ||
    activeRect.top !== 0 ||
    containerRect.width !== 0 ||
    containerRect.height !== 0 ||
    containerRect.left !== 0 ||
    containerRect.top !== 0;
  if (!hasRectData) return { x: 0, width: 0 };

  return {
    x: activeRect.left - containerRect.left + (container.scrollLeft || 0),
    width: activeRect.width,
  };
}

function round(value: number): number {
  return Math.round(value * 100) / 100;
}

/**
 * GPU-composited sliding underline / indicator for tab bars and segmented
 * controls. Outputs `width: 1px; transform-origin: left center;` plus
 * `translate3d(x, 0, 0) scaleX(width)` — never animates `width`.
 */
export function useSlidingIndicator<T extends HTMLElement = HTMLSpanElement>(
  containerRef: RefObject<HTMLElement | null>,
  activeKey: string | number | null | undefined,
  options: SlidingIndicatorOptions = {},
): SlidingIndicatorResult<T> {
  const activeSelector = options.activeSelector;
  const indicatorRef = useRef<T | null>(null);
  const [metrics, setMetrics] = useState<IndicatorMetrics>(EMPTY_METRICS);

  useLayoutEffect(() => {
    const container = containerRef.current;
    if (!container) return;

    const update = (): void => {
      const active = findActiveElement(container, activeKey, activeSelector);
      const measured = measureActiveElement(container, active);
      const next: IndicatorMetrics = measured
        ? { x: round(measured.x), width: round(measured.width), active: true }
        : EMPTY_METRICS;
      setMetrics((prev) =>
        prev.active === next.active && prev.x === next.x && prev.width === next.width ? prev : next,
      );
    };

    update();

    let observer: ResizeObserver | null = null;
    if (typeof ResizeObserver === 'function') {
      observer = new ResizeObserver(() => update());
      observer.observe(container);
      const active = findActiveElement(container, activeKey, activeSelector);
      if (active) observer.observe(active);
    }

    if (typeof window !== 'undefined') {
      window.addEventListener('resize', update);
    }

    return () => {
      if (observer) observer.disconnect();
      if (typeof window !== 'undefined') {
        window.removeEventListener('resize', update);
      }
    };
  }, [containerRef, activeKey, activeSelector]);

  const style: CSSProperties = {
    width: '1px',
    transformOrigin: 'left center',
    transform: `translate3d(${metrics.x}px, 0, 0) scaleX(${metrics.width})`,
  };

  return { style, ready: metrics.active, indicatorRef };
}

export default useSlidingIndicator;
