//! macOS MenuBar tray with quick actions.

use serde_json::json;
use tauri::menu::{MenuBuilder, MenuItemBuilder, PredefinedMenuItem};
use tauri::tray::TrayIconBuilder;
use tauri::{AppHandle, Emitter, Manager};

use crate::sidecar::SidecarState;
use crate::uds;
use crate::windows;

pub const TRAY_ID: &str = "wx-todo-tray";
pub const MENU_OPEN_MAIN: &str = "tray.open_main";
pub const MENU_TOGGLE_FLOAT: &str = "tray.toggle_float";
pub const MENU_TOGGLE_PILL: &str = "tray.toggle_pill";
pub const MENU_SYNC_NOW: &str = "tray.sync_now";
pub const MENU_QUIT: &str = "tray.quit";

pub fn build_tray(app: &AppHandle) -> tauri::Result<()> {
    let open_main = MenuItemBuilder::with_id(MENU_OPEN_MAIN, "打开主工作台").build(app)?;
    let toggle_float = MenuItemBuilder::with_id(MENU_TOGGLE_FLOAT, "显示 / 隐藏置顶浮窗").build(app)?;
    let toggle_pill = MenuItemBuilder::with_id(MENU_TOGGLE_PILL, "切换边缘悬浮球").build(app)?;
    let sync_now = MenuItemBuilder::with_id(MENU_SYNC_NOW, "立即同步微信").build(app)?;
    let sep_a = PredefinedMenuItem::separator(app)?;
    let sep_b = PredefinedMenuItem::separator(app)?;
    let quit = MenuItemBuilder::with_id(MENU_QUIT, "退出 wx-todo-studio").build(app)?;

    let menu = MenuBuilder::new(app)
        .item(&open_main)
        .item(&toggle_float)
        .item(&toggle_pill)
        .item(&sep_a)
        .item(&sync_now)
        .item(&sep_b)
        .item(&quit)
        .build()?;

    let mut builder = TrayIconBuilder::with_id(TRAY_ID)
        .menu(&menu)
        .show_menu_on_left_click(true)
        .tooltip("待办小蓝 · wx-todo-studio");
    if let Some(icon) = app.default_window_icon() {
        builder = builder.icon(icon.clone());
    }
    builder
        .on_menu_event(|app, event| {
            handle_menu_event(app, event.id().as_ref());
        })
        .build(app)?;
    Ok(())
}

pub fn handle_menu_event(app: &AppHandle, id: &str) {
    match id {
        MENU_OPEN_MAIN => {
            let _ = windows::show_window(app, "main");
        }
        MENU_TOGGLE_FLOAT => {
            let _ = windows::toggle_window(app, "float");
        }
        MENU_TOGGLE_PILL => {
            let _ = windows::toggle_window(app, "pill");
        }
        MENU_SYNC_NOW => {
            trigger_sync(app);
        }
        MENU_QUIT => {
            quit_app(app);
        }
        _ => {}
    }
}

pub fn quit_app(app: &AppHandle) {
    if let Some(state) = app.try_state::<SidecarState>() {
        state.stop();
    }
    app.exit(0);
}

fn trigger_sync(app: &AppHandle) {
    let socket = uds::socket_path();
    let handle = app.clone();
    tauri::async_runtime::spawn(async move {
        let body = json!({ "mode": "incremental" });
        let timeout = uds::request_timeout("POST", "/v1/sync");
        // HTTP errors (e.g. 409 already-syncing) still prove the core is reachable;
        // only transport failures surface as a connection warning.
        if let Err(_request_err) = uds::request(&socket, "POST", "/v1/sync", Some(&body), timeout).await {
            if let Err(emit_err) = handle.emit(
                crate::sse::CORE_CONNECTION_EVENT,
                json!({
                    "connected": false,
                    "reason": "无法触发同步：核心服务未连接，正在自动重连…"
                }),
            ) {
                eprintln!(
                    "[tray] emit {} failed: {emit_err}",
                    crate::sse::CORE_CONNECTION_EVENT
                );
            }
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashSet;

    #[test]
    fn tray_menu_ids_are_unique() {
        let ids = [
            TRAY_ID,
            MENU_OPEN_MAIN,
            MENU_TOGGLE_FLOAT,
            MENU_TOGGLE_PILL,
            MENU_SYNC_NOW,
            MENU_QUIT,
        ];
        let unique: HashSet<&str> = ids.iter().copied().collect();
        assert_eq!(unique.len(), ids.len());
    }
}
