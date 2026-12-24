import { useCallback, useEffect, useRef, useState, type TransitionEvent } from 'react';

export type PresencePhase = 'entering' | 'entered' | 'exiting';

export interface UsePresenceOptions<T = unknown> {
  /** Expected exit duration in milliseconds. A fallback timer fires at `exitMs + 40`. */
  exitMs?: number;
  /** Current value while open; retained as a frozen snapshot while exiting. */
  value?: T;
}

export interface PresenceResult<T = unknown> {
  mounted: boolean;
  phase: PresencePhase;
  presentValue: T | undefined;
  onTransitionEnd: (event: TransitionEvent<HTMLElement>) => void;
}

const DEFAULT_EXIT_MS = 220;
const EXIT_FALLBACK_GRACE_MS = 40;

let instantExitEnabled = false;

/**
 * Global test / snapshot switch. Defaults to `false` in production so exit
 * animations always run. Tests that need real exit timing call
 * `setMotionPresenceInstantExit(false)` and restore `true` afterwards.
 */
export function setMotionPresenceInstantExit(enabled: boolean): void {
  instantExitEnabled = enabled;
}

/**
 * Presence state machine for enter/exit transitions.
 *
 * - `entering` paints the pre-enter state, then one animation frame later
 *   moves to `entered` so CSS transitions run on the same DOM node.
 * - `exiting` keeps the node mounted until `onTransitionEnd` (self only) or a
 *   `exitMs + 40` fallback timer completes the exit.
 * - Re-opening mid-exit bumps a generation counter, cancels pending frame /
 *   timer callbacks and reverses back to `entered` on the same node.
 * - `presentValue` is frozen while exiting so overlay content never blanks out
 *   when the store value is cleared on close.
 */
export function usePresence<T = unknown>(open: boolean, options: UsePresenceOptions<T> = {}): PresenceResult<T> {
  const exitMs = options.exitMs ?? DEFAULT_EXIT_MS;

  const valueRef = useRef<T | undefined>(open ? options.value : undefined);
  if (open) valueRef.current = options.value;
  const presentValue = open ? options.value : valueRef.current;

  const [state, setState] = useState<{ mounted: boolean; phase: PresencePhase }>(() => ({
    mounted: open,
    phase: open ? 'entering' : 'exiting',
  }));

  const stateRef = useRef(state);
  stateRef.current = state;
  const openRef = useRef(open);
  openRef.current = open;
  const prevOpenRef = useRef(open);

  const generationRef = useRef(0);
  const rafRef = useRef<number | null>(null);
  const enterTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const exitTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearScheduledEnter = useCallback((): void => {
    if (rafRef.current !== null) {
      if (typeof cancelAnimationFrame === 'function') cancelAnimationFrame(rafRef.current);
      rafRef.current = null;
    }
    if (enterTimerRef.current !== null) {
      clearTimeout(enterTimerRef.current);
      enterTimerRef.current = null;
    }
  }, []);

  const clearExitTimer = useCallback((): void => {
    if (exitTimerRef.current !== null) {
      clearTimeout(exitTimerRef.current);
      exitTimerRef.current = null;
    }
  }, []);

  const finishExit = useCallback((): void => {
    clearExitTimer();
    generationRef.current += 1;
    setState({ mounted: false, phase: 'exiting' });
  }, [clearExitTimer]);

  useEffect(() => {
    const wasOpen = prevOpenRef.current;
    prevOpenRef.current = open;
    const generation = ++generationRef.current;
    clearScheduledEnter();

    if (open) {
      clearExitTimer();
      setState((prev) => (prev.mounted && prev.phase === 'entered' ? prev : { mounted: true, phase: 'entering' }));

      const markEntered = (): void => {
        if (generationRef.current !== generation) return;
        rafRef.current = null;
        enterTimerRef.current = null;
        setState((prev) => (prev.mounted && prev.phase === 'entered' ? prev : { mounted: true, phase: 'entered' }));
      };

      if (typeof window !== 'undefined' && typeof window.requestAnimationFrame === 'function') {
        rafRef.current = window.requestAnimationFrame(markEntered);
      } else {
        enterTimerRef.current = setTimeout(markEntered, 16);
      }
      return;
    }

    // open === false
    if (!wasOpen) return;

    clearScheduledEnter();
    if (instantExitEnabled) {
      setState({ mounted: false, phase: 'exiting' });
      return;
    }

    setState((prev) => (prev.mounted ? { mounted: true, phase: 'exiting' } : prev));
    exitTimerRef.current = setTimeout(() => {
      if (generationRef.current !== generation) return;
      finishExit();
    }, Math.max(0, exitMs) + EXIT_FALLBACK_GRACE_MS);
  }, [open, exitMs, clearScheduledEnter, clearExitTimer, finishExit]);

  // Invalidate every pending callback and timer when the consumer unmounts.
  useEffect(() => {
    return () => {
      generationRef.current += 1;
      clearScheduledEnter();
      clearExitTimer();
    };
  }, [clearScheduledEnter, clearExitTimer]);

  const onTransitionEnd = useCallback(
    (event: TransitionEvent<HTMLElement>): void => {
      if (event.target !== event.currentTarget) return;
      if (openRef.current) return;
      const current = stateRef.current;
      if (!current.mounted || current.phase !== 'exiting') return;
      finishExit();
    },
    [finishExit],
  );

  let mounted: boolean;
  let phase: PresencePhase;
  if (open) {
    mounted = true;
    phase = state.phase === 'exiting' ? 'entering' : state.phase;
  } else {
    mounted = state.mounted;
    phase = 'exiting';
  }

  return { mounted, phase, presentValue, onTransitionEnd };
}

interface EscapeLayer {
  id: number;
  onEscape: () => void;
  isComposing?: () => boolean;
}

const escapeStack: EscapeLayer[] = [];
let escapeLayerSeq = 0;
let escapeListenerBound = false;

function onGlobalKeydown(event: KeyboardEvent): void {
  if (event.key !== 'Escape') return;
  const top = escapeStack[escapeStack.length - 1];
  if (!top) return;
  if (top.isComposing?.() || event.isComposing || event.keyCode === 229) return;
  if (typeof event.preventDefault === 'function') event.preventDefault();
  top.onEscape();
}

function bindEscapeListener(): void {
  if (escapeListenerBound || typeof window === 'undefined') return;
  window.addEventListener('keydown', onGlobalKeydown);
  escapeListenerBound = true;
}

function unbindEscapeListener(): void {
  if (!escapeListenerBound || typeof window === 'undefined') return;
  window.removeEventListener('keydown', onGlobalKeydown);
  escapeListenerBound = false;
}

/**
 * Module-level LIFO stack for top-layer Escape handling. Only the topmost
 * active (i.e. non-exiting) registered layer receives Escape, exactly once per
 * keydown event, and IME composition always wins.
 */
export function useTopLayerEscape(active: boolean, onEscape: () => void, isComposing?: () => boolean): void {
  const idRef = useRef<number>(0);
  if (idRef.current === 0) {
    escapeLayerSeq += 1;
    idRef.current = escapeLayerSeq;
  }

  const entryRef = useRef<EscapeLayer>({ id: idRef.current, onEscape, isComposing });
  entryRef.current.onEscape = onEscape;
  entryRef.current.isComposing = isComposing;

  useEffect(() => {
    if (!active) return;
    const entry = entryRef.current;
    escapeStack.push(entry);
    bindEscapeListener();
    return () => {
      const index = escapeStack.lastIndexOf(entry);
      if (index !== -1) escapeStack.splice(index, 1);
      if (escapeStack.length === 0) unbindEscapeListener();
    };
  }, [active]);
}
