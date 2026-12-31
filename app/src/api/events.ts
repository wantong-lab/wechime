import { listen, type UnlistenFn } from '@tauri-apps/api/event';
import { normalizeSyncProgress, type NormalizedSyncProgress } from './normalize';
import type { CoreEvent, CoreEventType } from './types';

/**
 * Tauri 2 rejects global event names containing `.`
 * (`tauri/src/event/event_name.rs::is_event_name_valid`); only alphanumerics
 * and `- / : _` are accepted. Internal `CoreEventType` names stay unchanged.
 */
export const TAURI_EVENT_NAME_PATTERN = /^[a-zA-Z0-9\-/:_]+$/;

/** Tauri global event names emitted by the Rust SSE forwarder / window commands. */
export const TAURI_EVENT_TYPES: ReadonlyArray<readonly [string, CoreEventType]> = [
  ['core:task:changed', 'task.changed'],
  ['core:sync:progress', 'sync.progress'],
  ['core:sync:completed', 'sync.completed'],
  ['core:config:changed', 'config.changed'],
  ['core:feedback:changed', 'feedback.changed'],
  ['core:connection', 'connection'],
  ['core:wechat:status', 'wechat.status'],
  ['core:window:visibility', 'window.visibility'],
];

/**
 * Subscribe to all `core:*` Tauri global events. The SSE bridge fans out to
 * every window, so Main / Floating / Pill stay in lockstep. Failures to attach
 * (e.g. running in a plain browser) resolve to a harmless no-op unsubscriber.
 */
export async function subscribeTauriEvents(onEvent: (event: CoreEvent) => void): Promise<() => void> {
  const unlisteners: UnlistenFn[] = [];
  for (const [name, type] of TAURI_EVENT_TYPES) {
    try {
      const unlisten = await listen<unknown>(name, (event) => {
        onEvent({ type, payload: event.payload });
      });
      unlisteners.push(unlisten);
    } catch {
      // Event bridge unavailable (browser preview) — continue without it.
    }
  }
  let active = true;
  return () => {
    if (!active) return;
    active = false;
    for (const unlisten of unlisteners) {
      try {
        unlisten();
      } catch {
        // ignore
      }
    }
  };
}

/** Normalize a `sync.progress` event (or raw payload) with canonical + legacy field names. */
export function normalizeSyncProgressEvent(input: CoreEvent | unknown): NormalizedSyncProgress {
  if (typeof input === 'object' && input !== null && 'type' in input && 'payload' in input) {
    const event = input as CoreEvent;
    if (event.type === 'sync.progress') return normalizeSyncProgress(event.payload);
  }
  return normalizeSyncProgress(input);
}
