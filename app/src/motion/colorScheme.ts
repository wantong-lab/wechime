/**
 * Resolve the effective color scheme (explicit `data-color-scheme` override or
 * OS preference) onto `data-effective-scheme` so CSS can target one dark block
 * without duplicating rules across `prefers-color-scheme` media queries.
 */

export type EffectiveColorScheme = 'light' | 'dark';

const DARK_QUERY = '(prefers-color-scheme: dark)';

type MatchMediaFn = (query: string) => MediaQueryList;

interface ActiveSync {
  cleanup: () => void;
}

let activeSync: ActiveSync | null = null;

function defaultMatchMedia(): MatchMediaFn | null {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return null;
  return (query: string) => window.matchMedia(query);
}

/**
 * Resolve the effective scheme for `root` (defaults to `document.documentElement`).
 * Explicit `data-color-scheme` wins; otherwise the OS dark preference applies.
 */
export function resolveEffectiveColorScheme(
  root?: HTMLElement | null,
  matchMediaFn?: MatchMediaFn | null,
): EffectiveColorScheme {
  const target =
    root === undefined
      ? typeof document !== 'undefined'
        ? document.documentElement
        : null
      : root;
  const explicit = target?.dataset?.colorScheme?.trim().toLowerCase();
  if (explicit === 'light' || explicit === 'dark') return explicit;
  const media = matchMediaFn === undefined ? defaultMatchMedia() : matchMediaFn;
  if (!media) return 'light';
  try {
    return media(DARK_QUERY)?.matches ? 'dark' : 'light';
  } catch {
    return 'light';
  }
}

/**
 * Synchronize `data-effective-scheme` on the document root and keep it updated
 * when the OS preference or `data-color-scheme` attribute changes.
 *
 * Singleton: calling again tears down the previous listener/observer first.
 * Returns an idempotent cleanup function (also used for HMR disposal).
 */
export function syncEffectiveColorScheme(): () => void {
  if (typeof document === 'undefined') return () => {};

  if (activeSync) {
    const previous = activeSync;
    activeSync = null;
    previous.cleanup();
  }

  const root = document.documentElement;
  if (!root) return () => {};

  const mql =
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia(DARK_QUERY)
      : null;

  const apply = (): void => {
    root.dataset.effectiveScheme = resolveEffectiveColorScheme(root, mql ? () => mql : null);
  };

  // Write synchronously before any subscription so the first paint is correct.
  apply();

  const onChange = (): void => apply();
  let listenerMode: 'modern' | 'legacy' | null = null;
  if (mql) {
    if (typeof mql.addEventListener === 'function') {
      mql.addEventListener('change', onChange);
      listenerMode = 'modern';
    } else if (typeof mql.addListener === 'function') {
      mql.addListener(onChange);
      listenerMode = 'legacy';
    }
  }

  let observer: MutationObserver | null = null;
  if (typeof MutationObserver === 'function') {
    observer = new MutationObserver(() => apply());
    observer.observe(root, { attributes: true, attributeFilter: ['data-color-scheme'] });
  }

  let cleaned = false;
  const entry: ActiveSync = { cleanup: () => {} };
  const cleanup = (): void => {
    if (cleaned) return;
    cleaned = true;
    if (observer) {
      observer.disconnect();
      observer = null;
    }
    if (mql) {
      if (listenerMode === 'modern' && typeof mql.removeEventListener === 'function') {
        mql.removeEventListener('change', onChange);
      } else if (listenerMode === 'legacy' && typeof mql.removeListener === 'function') {
        mql.removeListener(onChange);
      }
    }
    if (activeSync === entry) activeSync = null;
  };
  entry.cleanup = cleanup;
  activeSync = entry;
  return cleanup;
}
