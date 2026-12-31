import { beforeEach, describe, expect, it, vi } from 'vitest';

const hoisted = vi.hoisted(() => ({
  handlers: new Map<string, (event: { payload: unknown }) => void>(),
  listened: [] as string[],
  fail: false,
}));

vi.mock('@tauri-apps/api/event', () => ({
  listen: async (name: string, handler: (event: { payload: unknown }) => void) => {
    if (hoisted.fail) throw new Error('event bridge unavailable');
    hoisted.listened.push(name);
    hoisted.handlers.set(name, handler);
    return () => {
      hoisted.handlers.delete(name);
    };
  },
}));

import {
  TAURI_EVENT_NAME_PATTERN,
  TAURI_EVENT_TYPES,
  subscribeTauriEvents,
} from './events';
import type { CoreEvent, CoreEventType } from './types';

beforeEach(() => {
  hoisted.handlers.clear();
  hoisted.listened.length = 0;
  hoisted.fail = false;
});

describe('Tauri 2 event name contract', () => {
  it('uses zero-dot Tauri 2-safe names for every core event', () => {
    expect(TAURI_EVENT_TYPES).toHaveLength(8);
    const seenTypes = new Set<CoreEventType>();
    for (const [name, type] of TAURI_EVENT_TYPES) {
      expect(name).toMatch(/^[a-zA-Z0-9\-/:_]+$/);
      expect(TAURI_EVENT_NAME_PATTERN.test(name)).toBe(true);
      expect(name).not.toContain('.');
      expect(name.startsWith('core:')).toBe(true);
      seenTypes.add(type);
    }
    expect(seenTypes.size).toBe(TAURI_EVENT_TYPES.length);
    expect([...seenTypes].sort()).toEqual(
      [
        'config.changed',
        'connection',
        'feedback.changed',
        'sync.completed',
        'sync.progress',
        'task.changed',
        'wechat.status',
        'window.visibility',
      ].sort(),
    );
  });

  it('maps every colon-delimited Tauri event 1:1 to its internal CoreEventType', () => {
    expect(Object.fromEntries(TAURI_EVENT_TYPES)).toEqual({
      'core:task:changed': 'task.changed',
      'core:sync:progress': 'sync.progress',
      'core:sync:completed': 'sync.completed',
      'core:config:changed': 'config.changed',
      'core:feedback:changed': 'feedback.changed',
      'core:connection': 'connection',
      'core:wechat:status': 'wechat.status',
      'core:window:visibility': 'window.visibility',
    });
  });

  it('forwards payloads under the internal core event type and unsubscribes cleanly', async () => {
    const received: CoreEvent[] = [];
    const unsubscribe = await subscribeTauriEvents((event) => received.push(event));
    expect(hoisted.listened).toEqual(TAURI_EVENT_TYPES.map(([name]) => name));

    hoisted.handlers.get('core:task:changed')?.({ payload: { action: 'created' } });
    hoisted.handlers.get('core:window:visibility')?.({ payload: { label: 'float', visible: true } });
    expect(received).toEqual([
      { type: 'task.changed', payload: { action: 'created' } },
      { type: 'window.visibility', payload: { label: 'float', visible: true } },
    ]);

    unsubscribe();
    expect(hoisted.handlers.size).toBe(0);
  });

  it('degrades to a no-op subscriber when the Tauri event bridge is unavailable', async () => {
    hoisted.fail = true;
    const received: CoreEvent[] = [];
    const unsubscribe = await subscribeTauriEvents((event) => received.push(event));
    expect(hoisted.listened).toEqual([]);
    expect(received).toEqual([]);
    expect(() => unsubscribe()).not.toThrow();
  });
});
