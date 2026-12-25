import { useLayoutEffect, useRef, type RefObject } from 'react';
import { useReducedMotion } from './useReducedMotion';

export interface FlipListOptions {
  /** Selector for items to snapshot and animate. Default: `[data-flip-key]`. */
  itemSelector?: string;
  /** Maximum number of items animated in one update (Workbook-60fps guard). */
  maxAnimatedItems?: number;
  /** Beyond this many items the list renders without FLIP (e.g. 120-card lists). */
  maxTotalItems?: number;
  /** Animation duration in milliseconds. */
  durationMs?: number;
}

interface FlipRect {
  x: number;
  y: number;
}

const FLIP_EASING = 'cubic-bezier(0.22, 1, 0.36, 1)';
const DEFAULT_ITEM_SELECTOR = '[data-flip-key]';
const DEFAULT_MAX_ANIMATED_ITEMS = 40;
const DEFAULT_MAX_TOTAL_ITEMS = 80;
const DEFAULT_DURATION_MS = 240;

/** Tracks in-flight FLIP animations so rapid reorders cancel + reverse cleanly. */
const activeAnimations = new WeakMap<Element, Animation>();

function supportsWebAnimations(): boolean {
  return typeof Element !== 'undefined' && typeof Element.prototype?.animate === 'function';
}

function resolveKey(item: HTMLElement, index: number): string {
  return (
    item.getAttribute('data-flip-key') ??
    item.getAttribute('data-key') ??
    item.getAttribute('data-task-id') ??
    String(index)
  );
}

function measureItems(container: HTMLElement, itemSelector: string): Map<string, FlipRect> {
  const rects = new Map<string, FlipRect>();
  const containerRect = container.getBoundingClientRect();
  const scrollLeft = container.scrollLeft || 0;
  const scrollTop = container.scrollTop || 0;
  const items = container.querySelectorAll<HTMLElement>(itemSelector);
  for (let index = 0; index < items.length; index += 1) {
    const item = items[index];
    const rect = item.getBoundingClientRect();
    rects.set(resolveKey(item, index), {
      x: rect.left - containerRect.left + scrollLeft,
      y: rect.top - containerRect.top + scrollTop,
    });
  }
  return rects;
}

function cancelTracked(item: Element): void {
  const running = activeAnimations.get(item);
  if (!running) return;
  activeAnimations.delete(item);
  try {
    running.cancel();
  } catch {
    // Cancelling an already-finished animation is harmless.
  }
}

/**
 * FLIP layout animation for reordered / inserted / removed list items.
 * Pure DOM measurement + Web Animations API — React 19 StrictMode safe.
 *
 * Pass a `keysSignature` string that changes whenever item order or identity
 * changes. Base CSS must not set `transition: transform` on the animated items.
 */
export function useFlipList(
  containerRef: RefObject<HTMLElement | null>,
  keysSignature: string,
  options: FlipListOptions = {},
): void {
  const itemSelector = options.itemSelector ?? DEFAULT_ITEM_SELECTOR;
  const maxAnimatedItems = options.maxAnimatedItems ?? DEFAULT_MAX_ANIMATED_ITEMS;
  const maxTotalItems = options.maxTotalItems ?? DEFAULT_MAX_TOTAL_ITEMS;
  const durationMs = options.durationMs ?? DEFAULT_DURATION_MS;

  const reducedMotion = useReducedMotion();
  const reducedMotionRef = useRef(reducedMotion);
  reducedMotionRef.current = reducedMotion;

  // `null` means "no snapshot yet" (first commit, or skipped oversized list).
  const previousRectsRef = useRef<Map<string, FlipRect> | null>(null);

  useLayoutEffect(() => {
    const container = containerRef.current;
    if (!container) return;

    const items = container.querySelectorAll<HTMLElement>(itemSelector);

    if (items.length === 0) {
      previousRectsRef.current = new Map();
      return;
    }

    if (items.length > maxTotalItems) {
      previousRectsRef.current = null;
      return;
    }

    const nextRects = measureItems(container, itemSelector);
    const previousRects = previousRectsRef.current;

    // First paint, reduced motion or missing WAAPI: record baseline only.
    if (!previousRects || reducedMotionRef.current || !supportsWebAnimations()) {
      previousRectsRef.current = nextRects;
      return;
    }

    previousRectsRef.current = nextRects;

    let animated = 0;
    for (let index = 0; index < items.length && animated < maxAnimatedItems; index += 1) {
      const item = items[index];
      const key = resolveKey(item, index);
      const previous = previousRects.get(key);
      const next = nextRects.get(key);
      if (!previous || !next) continue;

      const dx = Math.round((previous.x - next.x) * 100) / 100;
      const dy = Math.round((previous.y - next.y) * 100) / 100;
      if (Math.abs(dx) < 0.5 && Math.abs(dy) < 0.5) continue;

      cancelTracked(item);
      let animation: Animation | undefined;
      try {
        animation = item.animate(
          [{ transform: `translate3d(${dx}px, ${dy}px, 0)` }, { transform: 'none' }],
          { duration: durationMs, easing: FLIP_EASING },
        );
      } catch {
        continue;
      }
      if (!animation) continue;
      activeAnimations.set(item, animation);
      animated += 1;

      const cleanup = (): void => {
        if (activeAnimations.get(item) === animation) activeAnimations.delete(item);
      };
      const finished = animation.finished;
      if (finished && typeof finished.then === 'function') {
        void Promise.resolve(finished).then(cleanup, cleanup);
      } else {
        animation.onfinish = cleanup;
      }
    }
  }, [keysSignature, containerRef, itemSelector, maxAnimatedItems, maxTotalItems, durationMs]);
}

export default useFlipList;
