//! Shared window helpers for Main / Float / Pill.

use serde_json::json;
use tauri::{AppHandle, Emitter, Manager, WebviewWindow};

pub const WINDOW_LABELS: [&str; 3] = ["main", "float", "pill"];
/// Tauri 2 global event name for window visibility changes. Must stay free of
/// `.` and use only `[A-Za-z0-9-/:_]` characters.
pub const WINDOW_VISIBILITY_EVENT: &str = "core:window:visibility";

pub fn is_allowed_label(label: &str) -> bool {
    WINDOW_LABELS.contains(&label)
}

fn resolve(app: &AppHandle, label: &str) -> Result<WebviewWindow, String> {
    if !is_allowed_label(label) {
        return Err(format!("未知窗口标识：{label}"));
    }
    app.get_webview_window(label)
        .ok_or_else(|| format!("窗口尚未创建：{label}"))
}

pub fn emit_visibility(app: &AppHandle, label: &str, visible: bool) {
    if let Err(err) = app.emit(
        WINDOW_VISIBILITY_EVENT,
        json!({ "label": label, "visible": visible }),
    ) {
        eprintln!("[windows] emit {WINDOW_VISIBILITY_EVENT} failed: {err}");
    }
}

pub fn show_window(app: &AppHandle, label: &str) -> Result<(), String> {
    let window = resolve(app, label)?;
    window.show().map_err(|err| format!("显示窗口失败：{err}"))?;
    let _ = window.unminimize();
    let _ = window.set_focus();
    emit_visibility(app, label, true);
    Ok(())
}

pub fn hide_window(app: &AppHandle, label: &str) -> Result<(), String> {
    let window = resolve(app, label)?;
    window.hide().map_err(|err| format!("隐藏窗口失败：{err}"))?;
    emit_visibility(app, label, false);
    Ok(())
}

pub fn toggle_window(app: &AppHandle, label: &str) -> Result<bool, String> {
    let window = resolve(app, label)?;
    let visible = window.is_visible().unwrap_or(false);
    if visible {
        hide_window(app, label)?;
        Ok(false)
    } else {
        show_window(app, label)?;
        Ok(true)
    }
}

pub fn set_pinned(app: &AppHandle, label: &str, pinned: bool) -> Result<(), String> {
    let window = resolve(app, label)?;
    window
        .set_always_on_top(pinned)
        .map_err(|err| format!("设置置顶失败：{err}"))
}

pub fn minimize_window(app: &AppHandle, label: &str) -> Result<(), String> {
    let window = resolve(app, label)?;
    window.minimize().map_err(|err| format!("最小化窗口失败：{err}"))
}

pub fn toggle_maximize_window(app: &AppHandle, label: &str) -> Result<(), String> {
    let window = resolve(app, label)?;
    let maximized = window.is_maximized().unwrap_or(false);
    if maximized {
        window.unmaximize().map_err(|err| format!("还原窗口失败：{err}"))
    } else {
        window.maximize().map_err(|err| format!("最大化窗口失败：{err}"))
    }
}

/// Main hides to the MenuBar tray; float/pill hide until toggled back.
pub fn close_or_hide_window(app: &AppHandle, label: &str) -> Result<(), String> {
    hide_window(app, label)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_known_window_labels_are_allowed() {
        assert!(is_allowed_label("main"));
        assert!(is_allowed_label("float"));
        assert!(is_allowed_label("pill"));
        assert!(!is_allowed_label("settings"));
        assert!(!is_allowed_label(""));
        assert!(!is_allowed_label("../main"));
    }

    #[test]
    fn window_visibility_event_is_valid_tauri_2_event_name() {
        assert_eq!(WINDOW_VISIBILITY_EVENT, "core:window:visibility");
        assert!(crate::sse::is_valid_tauri_event_name(WINDOW_VISIBILITY_EVENT));
        assert!(!WINDOW_VISIBILITY_EVENT.contains('.'));
        assert!(WINDOW_VISIBILITY_EVENT
            .chars()
            .all(|c| c.is_alphanumeric() || matches!(c, '-' | '/' | ':' | '_')));
    }
}
