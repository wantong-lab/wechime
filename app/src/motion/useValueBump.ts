import { useEffect, useRef, useState } from 'react';
import { useReducedMotion } from './useReducedMotion';

/**
 * Returns `true` for `durationMs` after `value` changes so numeric displays can
 * play a subtle bump. Skips the initial mount and respects reduced motion.
 * Rapid changes clear and restart the timer.
 */
export function useValueBump(value: string | number, durationMs = 240): boolean {
  const reducedMotion = useReducedMotion();
  const [bumping, setBumping] = useState(false);
  const previousValueRef = useRef(value);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    if (reducedMotion) {
      if (timerRef.current !== null) {
        clearTimeout(timerRef.current);
        timerRef.current = null;
      }
      previousValueRef.current = value;
      setBumping(false);
      return;
    }

    if (Object.is(previousValueRef.current, value)) return;
    previousValueRef.current = value;

    if (timerRef.current !== null) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    setBumping(true);
    timerRef.current = setTimeout(() => {
      timerRef.current = null;
      setBumping(false);
    }, Math.max(0, durationMs));
  }, [value, reducedMotion, durationMs]);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        clearTimeout(timerRef.current);
        timerRef.current = null;
      }
    };
  }, []);

  return bumping;
}

export default useValueBump;
