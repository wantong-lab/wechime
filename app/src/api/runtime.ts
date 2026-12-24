import { TauriCoreClient, isTauriRuntime, type CoreClient } from './client';
import { subscribeTauriEvents } from './events';
import { MockCoreClient } from './mock';
import type { CoreEvent } from './types';

export type ApiMode = 'live' | 'mock';

export interface ApiProvider {
  mode: ApiMode;
  client: CoreClient;
  subscribe(onEvent: (event: CoreEvent) => void): () => void;
  dispose(): void;
}

const PREVIEW_STORAGE_KEY = 'wx-todo-studio:preview-mode';

export function forceMockFromEnv(): boolean {
  const value = import.meta.env.VITE_MOCK_CORE;
  return value === '1' || value === 'true';
}

export function isDevEnv(): boolean {
  return Boolean(import.meta.env.DEV);
}

/**
 * Preview mode may be toggled manually in dev builds (and in non-Tauri browser
 * previews), unless VITE_MOCK_CORE explicitly forces mock mode.
 */
export function canTogglePreview(): boolean {
  if (forceMockFromEnv()) return false;
  return isDevEnv() || !isTauriRuntime();
}

export function defaultMode(): ApiMode {
  if (forceMockFromEnv()) return 'mock';
  if (!isTauriRuntime()) return 'mock';
  return 'live';
}

/** Decide the boot mode, honoring a saved dev preview preference. */
export function resolveInitialMode(): ApiMode {
  if (forceMockFromEnv()) return 'mock';
  if (!isTauriRuntime() && !isDevEnv()) return 'mock';
  if (canTogglePreview()) {
    try {
      if (typeof localStorage !== 'undefined') {
        const saved = localStorage.getItem(PREVIEW_STORAGE_KEY);
        if (saved === 'mock' || saved === 'live') {
          // Non-Tauri browsers can never reach the UDS directly; keep them on mock.
          if (saved === 'live' && !isTauriRuntime()) return 'mock';
          return saved;
        }
      }
    } catch {
      // ignore storage failures
    }
  }
  return defaultMode();
}

export function persistPreviewPreference(mode: ApiMode): void {
  try {
    if (typeof localStorage !== 'undefined') localStorage.setItem(PREVIEW_STORAGE_KEY, mode);
  } catch {
    // ignore
  }
}

export function createMockProvider(): ApiProvider {
  const client = new MockCoreClient({ persist: true, broadcast: true });
  return {
    mode: 'mock',
    client,
    subscribe: (onEvent) => client.subscribe(onEvent),
    dispose: () => client.dispose(),
  };
}

export function createLiveProvider(): ApiProvider {
  const client = new TauriCoreClient();
  const listeners = new Set<(event: CoreEvent) => void>();
  let unlisten: (() => void) | null = null;
  let attaching = false;
  let disposed = false;

  return {
    mode: 'live',
    client,
    subscribe(onEvent) {
      listeners.add(onEvent);
      if (!attaching && !unlisten && !disposed) {
        attaching = true;
        void subscribeTauriEvents((event) => {
          for (const listener of listeners) {
            try {
              listener(event);
            } catch {
              // keep other subscribers alive
            }
          }
        }).then((fn) => {
          attaching = false;
          if (disposed) fn();
          else unlisten = fn;
        });
      }
      return () => {
        listeners.delete(onEvent);
      };
    },
    dispose() {
      disposed = true;
      try {
        unlisten?.();
      } catch {
        // ignore
      }
      unlisten = null;
      listeners.clear();
    },
  };
}

let activeProvider: ApiProvider | null = null;

export function activateProvider(mode: ApiMode): ApiProvider {
  if (activeProvider) activeProvider.dispose();
  activeProvider = mode === 'mock' ? createMockProvider() : createLiveProvider();
  return activeProvider;
}

export function getActiveProvider(): ApiProvider {
  if (!activeProvider) activeProvider = createLiveProviderOrMock(resolveInitialMode());
  return activeProvider;
}

function createLiveProviderOrMock(mode: ApiMode): ApiProvider {
  return mode === 'mock' ? createMockProvider() : createLiveProvider();
}

/** Test hook: inject a custom provider (e.g. a fast MockCoreClient with zero latency). */
export function setActiveProvider(provider: ApiProvider | null): void {
  if (activeProvider && activeProvider !== provider) {
    try {
      activeProvider.dispose();
    } catch {
      // ignore
    }
  }
  activeProvider = provider;
}
