//! Tauri commands exposed to the webview: generic UDS proxy + host status +
//! window controls. Never logs request bodies (may contain API keys).

use std::time::Duration;

use serde::Serialize;
use serde_json::Value;
use tauri::{AppHandle, State};

use crate::sidecar::SidecarState;
use crate::uds;
use crate::windows;

/// Upper bound for JSON request bodies forwarded to the local core.
pub const MAX_REQUEST_BODY_BYTES: usize = 1024 * 1024;

#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct CoreHostStatus {
    pub socket_path: String,
    pub socket_reachable: bool,
    pub sidecar_state: String,
    pub app_version: String,
    pub core_version: Option<String>,
    pub home: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub sidecar_error: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub mcp_binary_path: Option<String>,
    pub mcp_binary_available: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub mcp_socket_arg: Option<String>,
}

/// Generic HTTP-over-UDS proxy: the only way the frontend reaches the Go core.
#[tauri::command]
pub async fn core_request(method: String, path: String, body: Option<Value>) -> Result<Value, String> {
    let payload = match body {
        Some(value) if !value.is_null() => Some(
            serde_json::to_vec(&value)
                .map_err(|err| format!("CORE_BAD_REQUEST: 请求体序列化失败：{err}"))?,
        ),
        _ => None,
    };
    if let Some(bytes) = &payload {
        if bytes.len() > MAX_REQUEST_BODY_BYTES {
            return Err("CORE_BAD_REQUEST: 请求体过大".to_string());
        }
    }
    let timeout = uds::request_timeout(&method, &path);
    let socket = uds::socket_path();
    let response = uds::request_raw(&socket, &method, &path, payload, timeout)
        .await
        .map_err(|err| err.to_wire())?;

    if (200..300).contains(&response.status) {
        let trimmed = response.body.trim();
        if trimmed.is_empty() {
            return Ok(Value::Null);
        }
        Ok(serde_json::from_str::<Value>(trimmed).unwrap_or(Value::String(response.body)))
    } else {
        Err(format!("HTTP {}: {}", response.status, response.body))
    }
}

/// Resolve the MCP fields exposed to the frontend. An unmappable socket pin
/// disables MCP availability entirely so the UI never offers an unpinned
/// config missing `--socket`.
fn resolve_mcp_status(
    binary_path: Option<String>,
    socket_arg: uds::McpSocketArg,
) -> (Option<String>, bool, Option<String>) {
    match socket_arg {
        uds::McpSocketArg::Default => {
            let available = binary_path.is_some();
            (binary_path, available, None)
        }
        uds::McpSocketArg::Pinned(path) => {
            let available = binary_path.is_some();
            (binary_path, available, Some(path))
        }
        uds::McpSocketArg::Invalid => (None, false, None),
    }
}

#[tauri::command]
pub async fn core_status(sidecar: State<'_, SidecarState>) -> Result<CoreHostStatus, String> {
    let socket = uds::socket_path();
    let home = uds::app_home_dir();
    let response = uds::request_raw(&socket, "GET", "/v1/health", None, Duration::from_millis(900)).await;
    let (reachable, core_version) = match response {
        Ok(resp) if (200..300).contains(&resp.status) => {
            let version = serde_json::from_str::<Value>(&resp.body)
                .ok()
                .and_then(|value| value.get("version").and_then(|v| v.as_str()).map(str::to_string));
            (true, version)
        }
        _ => (false, None),
    };
    let sidecar_state = sidecar.label(reachable);
    let sidecar_error = sidecar.last_error();
    let (mcp_binary_path, mcp_binary_available, mcp_socket_arg) =
        resolve_mcp_status(crate::sidecar::find_mcp_binary(), uds::mcp_socket_arg());
    Ok(CoreHostStatus {
        socket_path: socket.to_string_lossy().into_owned(),
        socket_reachable: reachable,
        sidecar_state,
        app_version: env!("CARGO_PKG_VERSION").to_string(),
        core_version,
        home: Some(home.to_string_lossy().into_owned()),
        sidecar_error,
        mcp_binary_path,
        mcp_binary_available,
        mcp_socket_arg,
    })
}

#[tauri::command]
pub fn window_show(app: AppHandle, label: String) -> Result<(), String> {
    windows::show_window(&app, &label)
}

#[tauri::command]
pub fn window_hide(app: AppHandle, label: String) -> Result<(), String> {
    windows::hide_window(&app, &label)
}

#[tauri::command]
pub fn window_toggle_pin(app: AppHandle, label: String, pinned: bool) -> Result<(), String> {
    windows::set_pinned(&app, &label, pinned)
}

#[tauri::command]
pub fn window_minimize(app: AppHandle, label: String) -> Result<(), String> {
    windows::minimize_window(&app, &label)
}

#[tauri::command]
pub fn window_toggle_maximize(app: AppHandle, label: String) -> Result<(), String> {
    windows::toggle_maximize_window(&app, &label)
}

#[tauri::command]
pub fn window_close_or_hide(app: AppHandle, label: String) -> Result<(), String> {
    windows::close_or_hide_window(&app, &label)
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[tokio::test]
    async fn rejects_non_v1_paths_before_touching_the_socket() {
        let err = core_request("GET".into(), "/etc/passwd".into(), None)
            .await
            .expect_err("non-/v1 path must be rejected");
        assert!(err.starts_with("CORE_BAD_REQUEST"), "got: {err}");

        let err = core_request("TRACE".into(), "/v1/health".into(), None)
            .await
            .expect_err("unsupported method must be rejected");
        assert!(err.starts_with("CORE_BAD_REQUEST"), "got: {err}");

        let err = core_request("GET".into(), "/v1/health\r\nX-Injected: 1".into(), None)
            .await
            .expect_err("header injection must be rejected");
        assert!(err.starts_with("CORE_BAD_REQUEST"), "got: {err}");
    }

    #[test]
    fn host_status_serializes_mcp_fields_in_camel_case() {
        let status = CoreHostStatus {
            socket_path: "/tmp/core.sock".into(),
            socket_reachable: true,
            sidecar_state: "running".into(),
            app_version: "1.9.0".into(),
            core_version: Some("1.9.0".into()),
            home: Some("/tmp/home".into()),
            sidecar_error: None,
            mcp_binary_path: Some("/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp".into()),
            mcp_binary_available: true,
            mcp_socket_arg: Some("/tmp/home/core.sock".into()),
        };
        let value = serde_json::to_value(&status).unwrap();
        assert_eq!(
            value["mcpBinaryPath"],
            json!("/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp")
        );
        assert_eq!(value["mcpBinaryAvailable"], json!(true));
        assert_eq!(value["mcpSocketArg"], json!("/tmp/home/core.sock"));
        assert!(value.get("mcp_binary_path").is_none());

        let none_status = CoreHostStatus {
            mcp_binary_path: None,
            mcp_binary_available: false,
            mcp_socket_arg: None,
            ..status
        };
        let none_value = serde_json::to_value(&none_status).unwrap();
        assert!(none_value.get("mcpBinaryPath").is_none());
        assert!(none_value.get("mcpSocketArg").is_none());
        assert_eq!(none_value["mcpBinaryAvailable"], json!(false));
    }

    #[test]
    fn invalid_socket_arg_disables_mcp_availability() {
        let binary = Some("/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp".to_string());
        assert_eq!(
            resolve_mcp_status(binary.clone(), uds::McpSocketArg::Invalid),
            (None, false, None)
        );
        assert_eq!(
            resolve_mcp_status(binary.clone(), uds::McpSocketArg::Default),
            (binary.clone(), true, None)
        );
        assert_eq!(
            resolve_mcp_status(
                binary.clone(),
                uds::McpSocketArg::Pinned("/tmp/home/core.sock".into())
            ),
            (binary, true, Some("/tmp/home/core.sock".into()))
        );
        assert_eq!(
            resolve_mcp_status(None, uds::McpSocketArg::Pinned("/tmp/home/core.sock".into())),
            (None, false, Some("/tmp/home/core.sock".into()))
        );
    }

    struct TestEnvVar {
        name: &'static str,
        previous: Option<std::ffi::OsString>,
    }

    impl TestEnvVar {
        fn set(name: &'static str, value: impl AsRef<std::ffi::OsStr>) -> Self {
            let previous = std::env::var_os(name);
            std::env::set_var(name, value);
            Self { name, previous }
        }

        fn unset(name: &'static str) -> Self {
            let previous = std::env::var_os(name);
            std::env::remove_var(name);
            Self { name, previous }
        }
    }

    impl Drop for TestEnvVar {
        fn drop(&mut self) {
            match self.previous.take() {
                Some(value) => std::env::set_var(self.name, value),
                None => std::env::remove_var(self.name),
            }
        }
    }

    #[test]
    fn u2028_home_disables_mcp_availability() {
        let _lock = crate::sidecar::TEST_ENV_LOCK
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let _socket = TestEnvVar::unset("WX_TODO_SOCKET");
        let _home = TestEnvVar::set("WX_TODO_HOME", "/tmp/wechime\u{2028}bad-home");

        let socket_arg = uds::mcp_socket_arg();
        assert_eq!(socket_arg, uds::McpSocketArg::Invalid);
        let resolved = resolve_mcp_status(
            Some("/Applications/WeChime.app/Contents/MacOS/wx-todo-mcp".into()),
            socket_arg,
        );
        assert_eq!(resolved, (None, false, None));
    }

    #[tokio::test]
    async fn rejects_oversized_request_bodies() {
        let huge = json!({ "title": "x".repeat(MAX_REQUEST_BODY_BYTES + 16) });
        let err = core_request("POST".into(), "/v1/tasks".into(), Some(huge))
            .await
            .expect_err("oversized body must be rejected");
        assert!(err.starts_with("CORE_BAD_REQUEST"), "got: {err}");
        assert!(err.contains("请求体过大"));
    }
}
