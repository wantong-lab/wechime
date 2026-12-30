//! wx-todo-studio desktop host — thin Tauri 2 shell.
//!
//! Security posture:
//! - unprivileged GUI process, no TCP listeners;
//! - all backend traffic goes through the `0600` Unix domain socket `core.sock`;
//! - request bodies (which may carry API keys) are never logged;
//! - three synchronized windows (main / float / pill) share one SSE event stream.

mod commands;
mod hotkey;
mod notify;
mod sidecar;
mod sse;
mod sse_bridge;
mod tray;
mod uds;
mod windows;

use tauri::{AppHandle, Manager, RunEvent, WindowEvent, WebviewUrl, WebviewWindowBuilder};

use sidecar::SidecarState;

fn create_windows(app: &AppHandle) -> tauri::Result<()> {
    WebviewWindowBuilder::new(app, "main", WebviewUrl::App("index.html#/main".into()))
        .title("待办小蓝 · WeChime")
        .inner_size(1160.0, 740.0)
        .min_inner_size(980.0, 640.0)
        .decorations(false)
        .transparent(true)
        .shadow(true)
        .resizable(true)
        .center()
        .build()?;

    let (screen_w, screen_h) = app
        .primary_monitor()
        .ok()
        .flatten()
        .map(|monitor| {
            let scale = monitor.scale_factor();
            let size = monitor.size();
            (size.width as f64 / scale, size.height as f64 / scale)
        })
        .unwrap_or((1440.0, 900.0));

    let float_x = (screen_w - 380.0 - 24.0).max(12.0);
    WebviewWindowBuilder::new(app, "float", WebviewUrl::App("index.html#/float".into()))
        .title("待办小蓝 · 置顶浮窗")
        .inner_size(380.0, 600.0)
        .min_inner_size(320.0, 440.0)
        .position(float_x, 72.0)
        .decorations(false)
        .transparent(true)
        .shadow(true)
        .always_on_top(true)
        .skip_taskbar(true)
        .resizable(true)
        .visible(false)
        .build()?;

    let pill_x = (screen_w - 148.0 - 18.0).max(12.0);
    let pill_y = (screen_h * 0.42).max(60.0);
    WebviewWindowBuilder::new(app, "pill", WebviewUrl::App("index.html#/pill".into()))
        .title("待办小蓝 · 悬浮球")
        .inner_size(148.0, 42.0)
        .position(pill_x, pill_y)
        .decorations(false)
        .transparent(true)
        .shadow(false)
        .always_on_top(true)
        .skip_taskbar(true)
        .resizable(false)
        .visible(true)
        .build()?;

    Ok(())
}

pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_global_shortcut::Builder::new().build())
        .manage(SidecarState::new())
        .invoke_handler(tauri::generate_handler![
            commands::core_request,
            commands::core_status,
            commands::window_show,
            commands::window_hide,
            commands::window_toggle_pin,
            commands::window_minimize,
            commands::window_toggle_maximize,
            commands::window_close_or_hide,
            notify::notify_desktop,
        ])
        .setup(|app| {
            let handle = app.handle().clone();
            create_windows(&handle)?;
            tray::build_tray(&handle)?;
            hotkey::register_global_hotkey(&handle);

            let sidecar = app.state::<SidecarState>().inner().clone();
            let home = uds::app_home_dir();
            let socket = uds::socket_path();
            if let Err(err) = sidecar.ensure_started(&home, &socket) {
                eprintln!("[sidecar] {err}");
            }

            let shutdown = sse_bridge::ShutdownSignal::new();
            app.manage(shutdown.clone());
            sse_bridge::spawn(handle, shutdown);
            Ok(())
        })
        .on_window_event(|window, event| {
            if let WindowEvent::CloseRequested { api, .. } = event {
                let label = window.label().to_string();
                if windows::is_allowed_label(&label) {
                    api.prevent_close();
                    let _ = windows::hide_window(window.app_handle(), &label);
                }
            }
        })
        .build(tauri::generate_context!())
        .expect("failed to build WeChime application")
        .run(|app_handle, event| match event {
            #[cfg(target_os = "macos")]
            RunEvent::Reopen { .. } => {
                let _ = windows::show_window(app_handle, "main");
            }
            RunEvent::Exit => {
                if let Some(shutdown) = app_handle.try_state::<sse_bridge::ShutdownSignal>() {
                    shutdown.trigger();
                }
                if let Some(state) = app_handle.try_state::<SidecarState>() {
                    state.stop();
                }
            }
            _ => {}
        });
}

#[cfg(test)]
mod tests {
    use serde_json::Value;

    fn tauri_conf() -> Value {
        serde_json::from_str(include_str!("../tauri.conf.json"))
            .expect("tauri.conf.json must be valid JSON")
    }

    #[test]
    fn tauri_conf_uses_wechime_product_name_without_renaming_binary_or_bundle_id() {
        let conf = tauri_conf();
        assert_eq!(conf["productName"], "WeChime");
        assert_eq!(conf["identifier"], "com.wxtodostudio.desktop");
        // Leaving mainBinaryName unset keeps CFBundleExecutable as the Cargo
        // package name (`wx-todo-studio-app`) and keeps the bundled
        // `core-daemon` sidecar co-located inside the app bundle.
        assert!(conf.get("mainBinaryName").map_or(true, Value::is_null));
        assert_eq!(
            conf["bundle"]["externalBin"],
            serde_json::json!(["binaries/core-daemon", "binaries/wx-todo-mcp"])
        );
        assert!(
            conf["bundle"]["longDescription"]
                .as_str()
                .is_some_and(|desc| desc.starts_with("WeChime — ")),
            "longDescription must carry the WeChime product name"
        );
    }

    #[test]
    fn tauri_conf_version_matches_cargo_package_version() {
        let conf = tauri_conf();
        assert_eq!(conf["version"], "1.9.0");
        let cargo_toml = include_str!("../Cargo.toml");
        let package_version = cargo_toml
            .lines()
            .skip_while(|line| line.trim() != "[package]")
            .skip(1)
            .take_while(|line| !line.trim_start().starts_with('['))
            .find_map(|line| {
                line.trim()
                    .strip_prefix("version")
                    .and_then(|rest| rest.trim_start().strip_prefix('='))
                    .map(|value| value.trim().trim_matches('"'))
            });
        assert_eq!(package_version, Some("1.9.0"));
        assert_eq!(conf["productName"], "WeChime");
    }
}
