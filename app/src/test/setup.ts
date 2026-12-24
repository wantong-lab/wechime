import { afterEach, beforeEach, vi } from 'vitest';
import { cleanup } from '@testing-library/react';
import { setMotionPresenceInstantExit } from '../motion/usePresence';

function ensureLocalStorage(): void {
  try {
    if (typeof localStorage !== 'undefined' && localStorage) {
      localStorage.setItem('__probe__', '1');
      localStorage.removeItem('__probe__');
      return;
    }
  } catch {
    // fall through to in-memory implementation
  }
  const data = new Map<string, string>();
  const storage: Storage = {
    get length() {
      return data.size;
    },
    clear() {
      data.clear();
    },
    getItem(key: string) {
      return data.has(key) ? (data.get(key) as string) : null;
    },
    key(index: number) {
      return [...data.keys()][index] ?? null;
    },
    removeItem(key: string) {
      data.delete(key);
    },
    setItem(key: string, value: string) {
      data.set(key, String(value));
    },
  };
  Object.defineProperty(globalThis, 'localStorage', { value: storage, configurable: true, writable: true });
  if (typeof window !== 'undefined' && (window as unknown) !== (globalThis as unknown)) {
    Object.defineProperty(window, 'localStorage', { value: storage, configurable: true, writable: true });
  }
}

ensureLocalStorage();

// Existing behavior tests expect closing overlays/collapsibles to unmount
// synchronously; motion-specific tests opt into real exit timing explicitly.
setMotionPresenceInstantExit(true);

beforeEach(() => {
  try {
    localStorage.clear();
  } catch {
    // ignore
  }
});

afterEach(() => {
  cleanup();
});

if (typeof window !== 'undefined') {
  if (!window.matchMedia) {
    Object.defineProperty(window, 'matchMedia', {
      writable: true,
      value: vi.fn().mockImplementation((query: string) => ({
        matches: false,
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    });
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = vi.fn();
  }
}
