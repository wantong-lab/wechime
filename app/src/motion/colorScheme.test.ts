import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { resolveEffectiveColorScheme, syncEffectiveColorScheme } from './colorScheme';

type Listener = (event?: { matches: boolean; media: string }) => void;

const DARK_QUERY = '(prefers-color-scheme: dark)';
const originalMatchMedia = window.matchMedia;

function createMql(initialMatches: boolean, options: { legacy?: boolean } = {}) {
  let matches = initialMatches;
  const modern = new Set<Listener>();
  const legacy = new Set<Listener>();
  const mql: Record<string, unknown> = {
    get matches() {
      return matches;
    },
    media: DARK_QUERY,
    onchange: null,
    dispatchEvent: vi.fn(),
  };
  if (options.legacy) {
    mql.addListener = vi.fn((listener: Listener) => legacy.add(listener));
    mql.removeListener = vi.fn((listener: Listener) => legacy.delete(listener));
  } else {
    mql.addEventListener = vi.fn((type: string, listener: Listener) => {
      if (type === 'change') modern.add(listener);
    });
    mql.removeEventListener = vi.fn((type: string, listener: Listener) => {
      if (type === 'change') modern.delete(listener);
    });
  }
  return {
    mql: mql as unknown as MediaQueryList,
    modern,
    legacy,
    setMatches(next: boolean) {
      matches = next;
      const event = { matches: next, media: DARK_QUERY };
      for (const listener of [...modern]) listener(event);
      for (const listener of [...legacy]) listener(event);
    },
  };
}

function installMatchMedia(initialMatches: boolean, options: { legacy?: boolean } = {}) {
  const media = createMql(initialMatches, options);
  const matchMedia = vi.fn((query: string) => {
    expect(query).toBe(DARK_QUERY);
    return media.mql;
  });
  Object.defineProperty(window, 'matchMedia', { writable: true, configurable: true, value: matchMedia });
  return { ...media, matchMedia };
}

async function flushMutation(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0));
}

let cleanups: Array<() => void> = [];

beforeEach(() => {
  document.documentElement.removeAttribute('data-color-scheme');
  document.documentElement.removeAttribute('data-effective-scheme');
  cleanups = [];
});

afterEach(() => {
  for (const cleanup of cleanups) cleanup();
  cleanups = [];
  document.documentElement.removeAttribute('data-color-scheme');
  document.documentElement.removeAttribute('data-effective-scheme');
  Object.defineProperty(window, 'matchMedia', { writable: true, configurable: true, value: originalMatchMedia });
  vi.restoreAllMocks();
});

describe('resolveEffectiveColorScheme', () => {
  it('prefers explicit data-color-scheme over the OS preference', () => {
    const root = document.createElement('div');
    root.dataset.colorScheme = 'light';
    const darkMedia = vi.fn(() => createMql(true).mql);
    expect(resolveEffectiveColorScheme(root, darkMedia)).toBe('light');
    expect(darkMedia).not.toHaveBeenCalled();

    root.dataset.colorScheme = 'dark';
    const lightMedia = vi.fn(() => createMql(false).mql);
    expect(resolveEffectiveColorScheme(root, lightMedia)).toBe('dark');
    expect(lightMedia).not.toHaveBeenCalled();
  });

  it('falls back to the OS dark preference and defaults to light when unavailable', () => {
    const root = document.createElement('div');
    expect(resolveEffectiveColorScheme(root, () => createMql(true).mql)).toBe('dark');
    expect(resolveEffectiveColorScheme(root, () => createMql(false).mql)).toBe('light');
    expect(resolveEffectiveColorScheme(root, null)).toBe('light');
    expect(resolveEffectiveColorScheme(null, () => createMql(true).mql)).toBe('dark');
  });

  it('defaults root to documentElement and matchMedia to window.matchMedia', () => {
    const media = createMql(true);
    const matchMedia = vi.fn(() => media.mql);
    Object.defineProperty(window, 'matchMedia', { writable: true, configurable: true, value: matchMedia });
    document.documentElement.dataset.colorScheme = 'light';
    expect(resolveEffectiveColorScheme()).toBe('light');
    document.documentElement.removeAttribute('data-color-scheme');
    expect(resolveEffectiveColorScheme()).toBe('dark');
    expect(matchMedia).toHaveBeenCalledWith(DARK_QUERY);
  });
});

describe('syncEffectiveColorScheme', () => {
  it('returns a no-op cleanup when document is unavailable (SSR)', () => {
    vi.stubGlobal('document', undefined);
    try {
      const cleanup = syncEffectiveColorScheme();
      expect(typeof cleanup).toBe('function');
      expect(() => cleanup()).not.toThrow();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('writes data-effective-scheme synchronously and tracks OS preference changes', () => {
    const media = installMatchMedia(true);
    const cleanup = syncEffectiveColorScheme();
    cleanups.push(cleanup);
    expect(document.documentElement.dataset.effectiveScheme).toBe('dark');

    media.setMatches(false);
    expect(document.documentElement.dataset.effectiveScheme).toBe('light');
    media.setMatches(true);
    expect(document.documentElement.dataset.effectiveScheme).toBe('dark');
  });

  it('honors explicit data-color-scheme overrides and reacts to attribute mutations', async () => {
    const media = installMatchMedia(true);
    document.documentElement.dataset.colorScheme = 'light';
    const cleanup = syncEffectiveColorScheme();
    cleanups.push(cleanup);
    expect(document.documentElement.dataset.effectiveScheme).toBe('light');

    document.documentElement.dataset.colorScheme = 'dark';
    await flushMutation();
    expect(document.documentElement.dataset.effectiveScheme).toBe('dark');

    document.documentElement.removeAttribute('data-color-scheme');
    await flushMutation();
    expect(document.documentElement.dataset.effectiveScheme).toBe('dark');

    media.setMatches(false);
    expect(document.documentElement.dataset.effectiveScheme).toBe('light');
  });

  it('supports legacy MediaQueryList.addListener/removeListener', () => {
    const media = installMatchMedia(false, { legacy: true });
    const cleanup = syncEffectiveColorScheme();
    cleanups.push(cleanup);
    expect(document.documentElement.dataset.effectiveScheme).toBe('light');
    expect(media.legacy.size).toBe(1);

    media.setMatches(true);
    expect(document.documentElement.dataset.effectiveScheme).toBe('dark');

    cleanup();
    expect(media.legacy.size).toBe(0);
    expect((media.mql as unknown as { removeListener: ReturnType<typeof vi.fn> }).removeListener).toHaveBeenCalledTimes(1);
  });

  it('cleans up modern listeners and is idempotent', () => {
    const media = installMatchMedia(false);
    const cleanup = syncEffectiveColorScheme();
    expect(media.modern.size).toBe(1);

    cleanup();
    cleanup();
    expect(media.modern.size).toBe(0);
    expect((media.mql as unknown as { removeEventListener: ReturnType<typeof vi.fn> }).removeEventListener).toHaveBeenCalledTimes(1);

    media.setMatches(true);
    expect(document.documentElement.dataset.effectiveScheme).toBe('light');
  });

  it('tears down the previous singleton before re-initializing', () => {
    const first = installMatchMedia(false);
    const cleanupFirst = syncEffectiveColorScheme();
    expect(first.modern.size).toBe(1);

    const second = installMatchMedia(true);
    const cleanupSecond = syncEffectiveColorScheme();
    expect(first.modern.size).toBe(0);
    expect(second.modern.size).toBe(1);
    expect(document.documentElement.dataset.effectiveScheme).toBe('dark');

    // A stale cleanup from the first sync must not disturb the active second sync.
    cleanupFirst();
    expect(second.modern.size).toBe(1);
    second.setMatches(false);
    expect(document.documentElement.dataset.effectiveScheme).toBe('light');

    cleanupSecond();
    expect(second.modern.size).toBe(0);
  });

  it('disconnects the previous MutationObserver on re-init', () => {
    const disconnectSpy = vi.spyOn(MutationObserver.prototype, 'disconnect');
    installMatchMedia(false);
    const cleanupFirst = syncEffectiveColorScheme();
    installMatchMedia(true);
    const cleanupSecond = syncEffectiveColorScheme();
    expect(disconnectSpy).toHaveBeenCalledTimes(1);

    cleanupFirst();
    cleanupSecond();
    expect(disconnectSpy).toHaveBeenCalledTimes(2);
  });

  it('falls back to light and still observes explicit overrides when matchMedia is unavailable', async () => {
    Object.defineProperty(window, 'matchMedia', { writable: true, configurable: true, value: undefined });
    const cleanup = syncEffectiveColorScheme();
    cleanups.push(cleanup);
    expect(document.documentElement.dataset.effectiveScheme).toBe('light');

    document.documentElement.dataset.colorScheme = 'dark';
    await flushMutation();
    expect(document.documentElement.dataset.effectiveScheme).toBe('dark');
  });

  it('still syncs when MutationObserver is unavailable', () => {
    const media = installMatchMedia(true);
    vi.stubGlobal('MutationObserver', undefined);
    try {
      const cleanup = syncEffectiveColorScheme();
      cleanups.push(cleanup);
      expect(document.documentElement.dataset.effectiveScheme).toBe('dark');
      media.setMatches(false);
      expect(document.documentElement.dataset.effectiveScheme).toBe('light');
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
