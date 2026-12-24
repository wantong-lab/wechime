import { invoke } from '@tauri-apps/api/core';
import { getCurrentWindow } from '@tauri-apps/api/window';
import { isTauriRuntime } from '../api/client';

export type WindowDragger = () => Promise<boolean>;

let activeDragger: WindowDragger | null = null;

/** Test/preview hook: override native window dragging (null restores default). */
export function setWindowDragger(dragger: WindowDragger | null): void {
  activeDragger = dragger;
}

/**
 * Start dragging the current Tauri window (used by custom drag handles such as
 * the edge pill body). Never throws: returns false outside Tauri or on error.
 */
export async function startWindowDragging(): Promise<boolean> {
  try {
    if (activeDragger) return await activeDragger();
    if (!isTauriRuntime()) return false;
    await getCurrentWindow().startDragging();
    return true;
  } catch {
    return false;
  }
}

export type WindowCommandName =
  | 'window_show'
  | 'window_hide'
  | 'window_toggle_pin'
  | 'window_minimize'
  | 'window_toggle_maximize'
  | 'window_close_or_hide';

export interface WindowCommandArgs {
  label?: string;
  pinned?: boolean;
}

/**
 * Invoke a Rust window control command. In non-Tauri previews this resolves as
 * a no-op so UI components stay fully testable in a browser.
 */
export async function callWindowCommand(command: WindowCommandName, args: WindowCommandArgs = {}): Promise<boolean> {
  if (!isTauriRuntime()) return false;
  try {
    await invoke(command, args as Record<string, unknown>);
    return true;
  } catch {
    return false;
  }
}
