import { useEffect, useState } from 'react';

const REDUCED_MOTION_QUERY = '(prefers-reduced-motion: reduce)';

function readInitialPreference(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false;
  try {
    return Boolean(window.matchMedia(REDUCED_MOTION_QUERY).matches);
  } catch {
    return false;
  }
}

/**
 * Tracks `prefers-reduced-motion: reduce` with a safe jsdom fallback (`false`).
 * Supports both the modern `addEventListener('change')` API and legacy
 * `addListener` / `removeListener`.
 */
export function useReducedMotion(): boolean {
  const [reduced, setReduced] = useState<boolean>(readInitialPreference);

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
    let mediaQuery: MediaQueryList;
    try {
      mediaQuery = window.matchMedia(REDUCED_MOTION_QUERY);
    } catch {
      return;
    }

    setReduced(Boolean(mediaQuery.matches));
    const onChange = (event: MediaQueryListEvent | MediaQueryList): void => {
      setReduced(Boolean(event.matches));
    };

    if (typeof mediaQuery.addEventListener === 'function') {
      mediaQuery.addEventListener('change', onChange);
      return () => mediaQuery.removeEventListener('change', onChange);
    }
    if (typeof mediaQuery.addListener === 'function') {
      mediaQuery.addListener(onChange);
      return () => mediaQuery.removeListener(onChange);
    }
  }, []);

  return reduced;
}

export default useReducedMotion;
