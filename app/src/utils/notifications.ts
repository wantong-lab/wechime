import { invoke } from '@tauri-apps/api/core';
import { isTauriRuntime } from '../api/client';
import type { SyncAlertTask } from '../api/types';

export interface DesktopNotificationPayload {
  title: string;
  body: string;
}

export type DesktopNotifier = (title: string, body: string) => Promise<boolean>;

let activeNotifier: DesktopNotifier | null = null;

/** Test/preview hook: override the desktop notification transport (null restores default). */
export function setDesktopNotifier(notifier: DesktopNotifier | null): void {
  activeNotifier = notifier;
}

/**
 * Send a macOS native notification through the Rust `notify_desktop` command.
 * Outside Tauri (browser preview / tests) this is a safe no-op returning false.
 */
export async function notifyDesktop(title: string, body: string): Promise<boolean> {
  try {
    if (activeNotifier) return await activeNotifier(title, body);
    if (!isTauriRuntime()) return false;
    await invoke('notify_desktop', { title, body });
    return true;
  } catch {
    return false;
  }
}

function compact(text: string): string {
  return text.replace(/\s+/g, ' ').trim();
}

/**
 * Build one concise notification for a sync burst: a summary title with the
 * alert count plus the top task's title, chat and deadline.
 */
export function buildSyncAlertNotification(tasks: readonly SyncAlertTask[]): DesktopNotificationPayload {
  if (tasks.length === 0) return { title: '', body: '' };
  const count = tasks.length;
  const top = tasks[0]!;
  const title = `发现 ${count} 条高优/临期微信待办`;
  const parts = [compact(top.title)];
  const source = compact(top.sourceTalkerName);
  if (source) parts.push(`来自「${source}」`);
  const deadline = compact(top.deadline);
  if (deadline) parts.push(`截止 ${deadline}`);
  if (count > 1) parts.push(`等 ${count} 条`);
  return { title, body: parts.filter(Boolean).join(' · ') };
}
