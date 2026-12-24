import { invoke } from '@tauri-apps/api/core';
import { isTauriRuntime } from '../api/client';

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
