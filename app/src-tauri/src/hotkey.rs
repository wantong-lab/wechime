//! Global hotkey: `Cmd+Shift+T` toggles the floating widget.
//!
//! Registration failures (shortcut already occupied by another app, invalid
//! accelerator, missing permission) are logged and swallowed so app startup
//! never fails because of the hotkey.

use tauri::AppHandle;
use tauri_plugin_global_shortcut::{GlobalShortcutExt, ShortcutState};

use crate::windows;

/// macOS `CommandOrControl` maps to ⌘ (Cmd), so this is ⌘⇧T.
pub const TOGGLE_FLOAT_SHORTCUT: &str = "CommandOrControl+Shift+T";
pub const HOTKEY_DESCRIPTION: &str = "显示 / 隐藏置顶浮窗";

/// Register the global toggle-float hotkey. Always returns `()`; errors are
/// logged as warnings and never propagated to Tauri setup.
pub fn register_global_hotkey(app: &AppHandle) {
    let result = app.global_shortcut().on_shortcut(
        TOGGLE_FLOAT_SHORTCUT,
        |app, _shortcut, event| {
            if event.state != ShortcutState::Pressed {
                return;
            }
            if let Err(err) = windows::toggle_window(app, "float") {
                eprintln!("[hotkey] 切换置顶浮窗失败：{err}");
            }
        },
    );
    if let Err(err) = result {
        eprintln!(
            "[hotkey] 无法注册全局快捷键 {TOGGLE_FLOAT_SHORTCUT}（{HOTKEY_DESCRIPTION}，可能已被占用）：{err}"
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn toggle_float_shortcut_is_cmd_shift_t() {
        assert_eq!(TOGGLE_FLOAT_SHORTCUT, "CommandOrControl+Shift+T");
        assert!(TOGGLE_FLOAT_SHORTCUT.contains("Shift"));
        assert!(TOGGLE_FLOAT_SHORTCUT.ends_with('T'));
        assert!(!HOTKEY_DESCRIPTION.trim().is_empty());
    }
}
