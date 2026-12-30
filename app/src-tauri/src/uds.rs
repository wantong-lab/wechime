//! HTTP/1.1 client over the core daemon's `0600` Unix Domain Socket.
//!
//! The Tauri GUI never opens a TCP port: every backend call is an HTTP/1.1
//! request written onto `$WX_TODO_HOME/core.sock`.

use std::path::{Path, PathBuf};
use std::time::Duration;

use bytes::Bytes;
use http::{Method, Request};
use http_body_util::{BodyExt, Full};
use hyper::client::conn::http1;
use hyper_util::rt::TokioIo;
use serde_json::Value;
use tokio::net::UnixStream;
use tokio::time::{timeout_at, Instant};

pub const MAX_RESPONSE_BYTES: usize = 8 * 1024 * 1024;
pub const DEFAULT_TIMEOUT: Duration = Duration::from_secs(15);
pub const SEARCH_TIMEOUT: Duration = Duration::from_secs(60);
pub const LONG_TIMEOUT: Duration = Duration::from_secs(120);

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UdsResponse {
    pub status: u16,
    pub body: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum UdsError {
    Unavailable(String),
    Timeout(String),
    BadRequest(String),
    Transport(String),
}

impl UdsError {
    /// Map internal errors onto the stable wire prefixes the frontend parses.
    pub fn to_wire(&self) -> String {
        match self {
            UdsError::Unavailable(message) => format!("CORE_UNAVAILABLE: {message}"),
            UdsError::Timeout(message) => format!("CORE_TIMEOUT: {message}"),
            UdsError::BadRequest(message) => format!("CORE_BAD_REQUEST: {message}"),
            UdsError::Transport(message) => format!("CORE_UNAVAILABLE: {message}"),
        }
    }
}

impl std::fmt::Display for UdsError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(&self.to_wire())
    }
}

impl std::error::Error for UdsError {}

/// `~/Library/Application Support/wx-todo-studio` (ignores `WX_TODO_HOME`).
pub fn default_app_home_dir() -> PathBuf {
    let base = std::env::var_os("HOME")
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from("."));
    base.join("Library")
        .join("Application Support")
        .join("wx-todo-studio")
}

/// `$WX_TODO_HOME` or `~/Library/Application Support/wx-todo-studio`.
pub fn app_home_dir() -> PathBuf {
    if let Ok(home) = std::env::var("WX_TODO_HOME") {
        let trimmed = home.trim();
        if !trimmed.is_empty() {
            return PathBuf::from(trimmed);
        }
    }
    default_app_home_dir()
}

pub fn socket_path() -> PathBuf {
    app_home_dir().join("core.sock")
}

/// Outcome of resolving the `--socket` pin for `wx-todo-mcp`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum McpSocketArg {
    /// Standard install: no `--socket` argument is needed.
    Default,
    /// Non-default home or inherited socket env: pin the GUI's absolute socket.
    Pinned(String),
    /// A non-default override is present but the GUI socket path cannot be
    /// represented safely; callers must keep MCP setup disabled (never collapse
    /// to `Default`, which would emit an unpinned config).
    Invalid,
}

/// Extra `--socket <path>` argument needed for `wx-todo-mcp` to reach the same
/// socket as the GUI. Returns `Default` only for the standard install, and
/// pins the GUI's absolute socket when `WX_TODO_HOME` points elsewhere or an
/// inherited `WX_TODO_SOCKET` could otherwise hijack the child process.
/// Invalid pins are reported explicitly instead of silently falling back.
pub fn mcp_socket_arg() -> McpSocketArg {
    let default_home = default_app_home_dir();
    let home_overridden = match std::env::var_os("WX_TODO_HOME") {
        None => false,
        Some(raw) => match raw.to_str() {
            Some(value) => {
                let trimmed = value.trim();
                if trimmed.is_empty() {
                    false
                } else {
                    match (
                        crate::sidecar::to_stable_utf8_abs(Path::new(trimmed)),
                        crate::sidecar::to_stable_utf8_abs(&default_home),
                    ) {
                        (Some(explicit), Some(default)) => explicit != default,
                        // An explicit home that cannot be normalized is still
                        // a non-default override (never Default).
                        (None, _) | (Some(_), None) => true,
                    }
                }
            }
            // Non-UTF-8 home is ignored by app_home_dir (default fallback),
            // but is still a non-default env override worth pinning against.
            None => true,
        },
    };
    let socket_env_present = std::env::var_os("WX_TODO_SOCKET").is_some_and(|raw| !raw.is_empty());
    if !home_overridden && !socket_env_present {
        return McpSocketArg::Default;
    }
    match crate::sidecar::to_stable_utf8_abs(&socket_path()) {
        Some(path) => McpSocketArg::Pinned(path),
        None => McpSocketArg::Invalid,
    }
}

/// Longer timeout for endpoints that decrypt DBs, sync/derive keys, call LLMs
/// or run bounded chat search synchronously.
pub fn request_timeout(method: &str, path: &str) -> Duration {
    let upper = method.to_ascii_uppercase();
    let path_only = path.split('?').next().unwrap_or(path);
    let is_long = matches!(
        (upper.as_str(), path_only),
        ("POST", "/v1/sync")
            | ("POST", "/v1/wechat/decrypt")
            | ("POST", "/v1/wechat/keys/import-legacy")
            | ("POST", "/v1/llm/test")
            | ("POST", "/v1/reminders/sync")
            | ("POST", "/v1/wechat/image-key/auto")
    );
    if is_long {
        LONG_TIMEOUT
    } else if matches!((upper.as_str(), path_only), ("GET", "/v1/chat/search")) {
        SEARCH_TIMEOUT
    } else {
        DEFAULT_TIMEOUT
    }
}

/// Strict allow-list validation so the webview cannot inject headers or reach
/// arbitrary socket paths.
pub fn validate_method_path(method: &str, path: &str) -> Result<Method, UdsError> {
    let parsed_method = match method.trim().to_ascii_uppercase().as_str() {
        "GET" => Method::GET,
        "POST" => Method::POST,
        "PUT" => Method::PUT,
        "PATCH" => Method::PATCH,
        "DELETE" => Method::DELETE,
        other => return Err(UdsError::BadRequest(format!("不支持的请求方法：{other}"))),
    };
    if !path.starts_with("/v1/") {
        return Err(UdsError::BadRequest("请求路径必须以 /v1/ 开头".into()));
    }
    if path.len() > 2048 {
        return Err(UdsError::BadRequest("请求路径过长".into()));
    }
    if path.contains("..") || path.contains('\\') || path.contains('#') {
        return Err(UdsError::BadRequest("请求路径包含非法字符".into()));
    }
    let lowered = path.to_ascii_lowercase();
    if lowered.contains("%0d") || lowered.contains("%0a") {
        return Err(UdsError::BadRequest("请求路径包含非法编码".into()));
    }
    if path.bytes().any(|b| !(0x21..=0x7e).contains(&b)) {
        return Err(UdsError::BadRequest("请求路径包含空白或控制字符".into()));
    }
    Ok(parsed_method)
}

async fn open_connection(socket: &Path, deadline: Instant) -> Result<UnixStream, UdsError> {
    match timeout_at(deadline, UnixStream::connect(socket)).await {
        Err(_) => Err(UdsError::Timeout("连接核心服务超时".into())),
        Ok(Err(err)) => Err(UdsError::Unavailable(format!(
            "无法连接核心服务（core.sock 不可达）：{err}"
        ))),
        Ok(Ok(stream)) => Ok(stream),
    }
}

/// Read the response body frame by frame, aborting as soon as the accumulated
/// size would exceed `limit`. Dropping the body on error also closes the
/// underlying connection, so an oversized response is never fully buffered.
async fn read_body_limited(
    mut body: hyper::body::Incoming,
    limit: usize,
) -> Result<Vec<u8>, UdsError> {
    let mut bytes: Vec<u8> = Vec::new();
    while let Some(frame) = body.frame().await {
        let frame = frame.map_err(|err| UdsError::Transport(format!("读取核心服务响应失败：{err}")))?;
        let Some(data) = frame.data_ref() else {
            continue;
        };
        if bytes.len().saturating_add(data.len()) > limit {
            return Err(UdsError::Transport("核心服务响应体过大".into()));
        }
        bytes.extend_from_slice(data);
    }
    Ok(bytes)
}

/// Send one HTTP/1.1 request over `socket` and return status + body, enforcing
/// a single overall deadline and a streaming cap of `max_response_bytes`.
pub async fn request_raw_with_limit(
    socket: &Path,
    method: &str,
    path: &str,
    body_bytes: Option<Vec<u8>>,
    timeout_dur: Duration,
    max_response_bytes: usize,
) -> Result<UdsResponse, UdsError> {
    let parsed_method = validate_method_path(method, path)?;
    let deadline = Instant::now() + timeout_dur;
    let stream = open_connection(socket, deadline).await?;
    let io = TokioIo::new(stream);
    let (mut sender, conn) = timeout_at(deadline, http1::handshake(io))
        .await
        .map_err(|_| UdsError::Timeout("与核心服务握手超时".into()))?
        .map_err(|err| UdsError::Transport(format!("与核心服务握手失败：{err}")))?;
    tokio::spawn(async move {
        let _ = conn.await;
    });

    let mut builder = Request::builder()
        .method(parsed_method)
        .uri(path)
        .header("Host", "localhost")
        .header("Accept", "application/json")
        .header("Connection", "close");

    let body = match body_bytes {
        Some(bytes) => {
            builder = builder.header("Content-Type", "application/json");
            Full::new(Bytes::from(bytes))
        }
        None => Full::new(Bytes::new()),
    };

    let request = builder
        .body(body)
        .map_err(|err| UdsError::BadRequest(format!("请求构造失败：{err}")))?;

    let response = timeout_at(deadline, sender.send_request(request))
        .await
        .map_err(|_| UdsError::Timeout("核心服务响应超时".into()))?
        .map_err(|err| UdsError::Unavailable(format!("核心服务请求失败：{err}")))?;

    let status = response.status().as_u16();
    let bytes = timeout_at(
        deadline,
        read_body_limited(response.into_body(), max_response_bytes),
    )
    .await
    .map_err(|_| UdsError::Timeout("读取核心服务响应超时".into()))??;
    let body = String::from_utf8_lossy(&bytes).into_owned();
    Ok(UdsResponse { status, body })
}

/// Send one HTTP/1.1 request over `socket` and return status + body.
pub async fn request_raw(
    socket: &Path,
    method: &str,
    path: &str,
    body_bytes: Option<Vec<u8>>,
    timeout_dur: Duration,
) -> Result<UdsResponse, UdsError> {
    request_raw_with_limit(
        socket,
        method,
        path,
        body_bytes,
        timeout_dur,
        MAX_RESPONSE_BYTES,
    )
    .await
}

/// Convenience wrapper for JSON request bodies.
pub async fn request(
    socket: &Path,
    method: &str,
    path: &str,
    body: Option<&Value>,
    timeout_dur: Duration,
) -> Result<UdsResponse, UdsError> {
    let payload = match body {
        Some(value) => Some(
            serde_json::to_vec(value)
                .map_err(|err| UdsError::BadRequest(format!("请求体序列化失败：{err}")))?,
        ),
        None => None,
    };
    request_raw(socket, method, path, payload, timeout_dur).await
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::ffi::{OsStr, OsString};
    use std::sync::{Arc, Mutex, MutexGuard};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::UnixListener;

    fn lock_socket_env() -> MutexGuard<'static, ()> {
        crate::sidecar::TEST_ENV_LOCK
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    struct SocketEnvGuard {
        name: &'static str,
        previous: Option<OsString>,
    }

    impl SocketEnvGuard {
        fn set(name: &'static str, value: Option<impl AsRef<OsStr>>) -> Self {
            let previous = std::env::var_os(name);
            match value {
                Some(value) => std::env::set_var(name, value),
                None => std::env::remove_var(name),
            }
            Self { name, previous }
        }
    }

    impl Drop for SocketEnvGuard {
        fn drop(&mut self) {
            match self.previous.take() {
                Some(value) => std::env::set_var(self.name, value),
                None => std::env::remove_var(self.name),
            }
        }
    }

    #[test]
    fn mcp_socket_arg_is_default_for_standard_install() {
        let _lock = lock_socket_env();
        let _home = SocketEnvGuard::set("WX_TODO_HOME", None::<&str>);
        let _socket = SocketEnvGuard::set("WX_TODO_SOCKET", None::<&str>);
        assert_eq!(mcp_socket_arg(), McpSocketArg::Default);

        // Setting WX_TODO_HOME to the default location (even with `.`/`..`)
        // still needs no socket pin.
        let default_text = default_app_home_dir().to_string_lossy().into_owned();
        let _home_explicit = SocketEnvGuard::set("WX_TODO_HOME", Some(default_text.clone()));
        assert_eq!(mcp_socket_arg(), McpSocketArg::Default);
        let _home_clean = SocketEnvGuard::set(
            "WX_TODO_HOME",
            Some(format!("{default_text}/./sub/..")),
        );
        let _socket_empty = SocketEnvGuard::set("WX_TODO_SOCKET", Some(""));
        assert_eq!(mcp_socket_arg(), McpSocketArg::Default);
    }

    #[test]
    fn mcp_socket_arg_pins_non_default_home_absolutely() {
        let _lock = lock_socket_env();
        let _socket = SocketEnvGuard::set("WX_TODO_SOCKET", None::<&str>);
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().join("custom home");
        let _home = SocketEnvGuard::set("WX_TODO_HOME", Some(&home));
        let expected = format!("{}/core.sock", home.to_str().unwrap());
        assert_eq!(mcp_socket_arg(), McpSocketArg::Pinned(expected));

        // Relative WX_TODO_HOME is resolved against the current directory and
        // lexically cleaned.
        let _relative = SocketEnvGuard::set(
            "WX_TODO_HOME",
            Some("./wx-todo-relative-home/./nested/.."),
        );
        let cwd = std::env::current_dir().unwrap();
        let expected_rel = cwd.join("wx-todo-relative-home").join("core.sock");
        assert_eq!(
            mcp_socket_arg(),
            McpSocketArg::Pinned(expected_rel.to_str().unwrap().to_string()),
            "relative home must be converted to a clean absolute socket path"
        );
    }

    #[test]
    fn mcp_socket_arg_is_invalid_for_unrepresentable_non_default_home() {
        let _lock = lock_socket_env();
        let _socket = SocketEnvGuard::set("WX_TODO_SOCKET", None::<&str>);
        let _home = SocketEnvGuard::set("WX_TODO_HOME", Some("/tmp/wechime\u{2028}bad-home"));
        assert_eq!(
            mcp_socket_arg(),
            McpSocketArg::Invalid,
            "line-separator home must report Invalid instead of Default"
        );

        let _ctrl_home = SocketEnvGuard::set("WX_TODO_HOME", Some("/tmp/wechime\nbad-home"));
        assert_eq!(mcp_socket_arg(), McpSocketArg::Invalid);
    }

    #[test]
    fn mcp_socket_arg_pins_gui_socket_when_wx_todo_socket_is_inherited() {
        let _lock = lock_socket_env();
        let _home = SocketEnvGuard::set("WX_TODO_HOME", None::<&str>);
        let _socket = SocketEnvGuard::set("WX_TODO_SOCKET", Some("/tmp/hijacked.sock"));
        let expected = crate::sidecar::to_stable_utf8_abs(&default_app_home_dir().join("core.sock"))
            .expect("default socket must be UTF-8");
        let arg = mcp_socket_arg();
        assert_eq!(arg, McpSocketArg::Pinned(expected));
        if let McpSocketArg::Pinned(path) = arg {
            assert!(!path.contains("hijacked"));
        }

        // A non-default home also ignores the inherited WX_TODO_SOCKET and
        // pins the GUI's own home socket.
        let dir = tempfile::tempdir().unwrap();
        let home = dir.path().join("home");
        let _home_override = SocketEnvGuard::set("WX_TODO_HOME", Some(&home));
        let expected_home = format!("{}/core.sock", home.to_str().unwrap());
        assert_eq!(mcp_socket_arg(), McpSocketArg::Pinned(expected_home));
    }

    fn temp_socket() -> (tempfile::TempDir, PathBuf) {
        let dir = tempfile::tempdir().expect("tempdir");
        let sock = dir.path().join("core.sock");
        (dir, sock)
    }

    /// Spawn a one-shot raw HTTP/1.1 server on a Unix socket, capturing the request.
    async fn spawn_once(
        sock: &Path,
        status_line: &'static str,
        body: &'static str,
    ) -> (Arc<Mutex<String>>, tokio::task::JoinHandle<()>) {
        let listener = UnixListener::bind(sock).expect("bind test unix socket");
        let captured = Arc::new(Mutex::new(String::new()));
        let capture = captured.clone();
        let handle = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.expect("accept");
            let mut raw: Vec<u8> = Vec::new();
            let mut buf = [0u8; 4096];
            loop {
                let n = stream.read(&mut buf).await.expect("read request");
                if n == 0 {
                    break;
                }
                raw.extend_from_slice(&buf[..n]);
                if let Some(end) = raw.windows(4).position(|w| w == b"\r\n\r\n") {
                    let head_end = end + 4;
                    let head = String::from_utf8_lossy(&raw[..head_end]).to_ascii_lowercase();
                    let content_length = head
                        .lines()
                        .find_map(|line| line.strip_prefix("content-length:"))
                        .and_then(|value| value.trim().parse::<usize>().ok())
                        .unwrap_or(0);
                    if raw.len() >= head_end + content_length {
                        break;
                    }
                }
            }
            *capture.lock().unwrap() = String::from_utf8_lossy(&raw).into_owned();
            let response = format!(
                "HTTP/1.1 {status_line}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                body.len()
            );
            let _ = stream.write_all(response.as_bytes()).await;
            let _ = stream.shutdown().await;
        });
        (captured, handle)
    }

    #[test]
    fn validates_methods_and_paths() {
        assert_eq!(validate_method_path("get", "/v1/health").unwrap(), Method::GET);
        assert_eq!(validate_method_path("PATCH", "/v1/tasks/abc").unwrap(), Method::PATCH);
        assert_eq!(
            validate_method_path("GET", "/v1/tasks?status=todo&q=%E5%91%A8%E6%8A%A5").unwrap(),
            Method::GET
        );
        assert!(validate_method_path("TRACE", "/v1/health").is_err());
        assert!(validate_method_path("GET", "/health").is_err());
        assert!(validate_method_path("GET", "http://127.0.0.1/v1/health").is_err());
        assert!(validate_method_path("GET", "/v1/health HTTP/1.1\r\nX: y").is_err());
        assert!(validate_method_path("GET", "/v1/../secret").is_err());
        assert!(validate_method_path("GET", "/v1/tasks#frag").is_err());
        assert!(validate_method_path("GET", "/v1/tasks%0d%0aX:1").is_err());
        assert!(validate_method_path("POST", &format!("/v1/{}", "a".repeat(3000))).is_err());
    }

    #[test]
    fn timeout_policy_marks_long_running_endpoints() {
        assert_eq!(request_timeout("POST", "/v1/sync"), LONG_TIMEOUT);
        assert_eq!(request_timeout("POST", "/v1/wechat/decrypt"), LONG_TIMEOUT);
        assert_eq!(request_timeout("POST", "/v1/wechat/keys/import-legacy"), LONG_TIMEOUT);
        assert_eq!(request_timeout("POST", "/v1/llm/test"), LONG_TIMEOUT);
        assert_eq!(request_timeout("POST", "/v1/reminders/sync"), LONG_TIMEOUT);
        assert_eq!(request_timeout("POST", "/v1/wechat/image-key/auto"), LONG_TIMEOUT);
        assert_eq!(request_timeout("post", "/v1/reminders/sync"), LONG_TIMEOUT);
        assert_eq!(request_timeout("GET", "/v1/chat/search"), SEARCH_TIMEOUT);
        assert_eq!(request_timeout("GET", "/v1/chat/search?q=周报&limit=30"), SEARCH_TIMEOUT);
        assert_eq!(request_timeout("get", "/v1/chat/search"), SEARCH_TIMEOUT);
        assert_eq!(SEARCH_TIMEOUT, Duration::from_secs(60));
        assert_eq!(request_timeout("GET", "/v1/health"), DEFAULT_TIMEOUT);
        assert_eq!(request_timeout("POST", "/v1/tasks"), DEFAULT_TIMEOUT);
        assert_eq!(request_timeout("POST", "/v1/chat/search"), DEFAULT_TIMEOUT);
        assert_eq!(request_timeout("GET", "/v1/reminders/sync"), DEFAULT_TIMEOUT);
        assert_eq!(request_timeout("GET", "/v1/wechat/image-key/auto"), DEFAULT_TIMEOUT);
    }

    #[tokio::test]
    async fn get_request_roundtrip_over_uds() {
        let (_dir, sock) = temp_socket();
        let (captured, server) = spawn_once(&sock, "200 OK", r#"{"ok":true,"version":"0.1.0"}"#).await;

        let resp = request_raw(&sock, "GET", "/v1/health", None, Duration::from_secs(2))
            .await
            .expect("request should succeed");
        assert_eq!(resp.status, 200);
        assert_eq!(resp.body, r#"{"ok":true,"version":"0.1.0"}"#);

        let raw = captured.lock().unwrap().clone();
        assert!(raw.starts_with("GET /v1/health HTTP/1.1\r\n"), "request line was: {raw}");
        let lower = raw.to_ascii_lowercase();
        assert!(lower.contains("host: localhost"));
        assert!(lower.contains("accept: application/json"));
        server.await.expect("server task");
    }

    #[tokio::test]
    async fn post_request_sends_json_body() {
        let (_dir, sock) = temp_socket();
        let (captured, server) = spawn_once(&sock, "201 Created", r#"{"id":"tsk_1"}"#).await;

        let resp = request(
            &sock,
            "POST",
            "/v1/tasks",
            Some(&serde_json::json!({ "title": "周五提交周报", "priority": "high" })),
            Duration::from_secs(2),
        )
        .await
        .expect("post should succeed");
        assert_eq!(resp.status, 201);
        assert!(resp.body.contains("tsk_1"));

        let raw = captured.lock().unwrap().clone();
        assert!(raw.starts_with("POST /v1/tasks HTTP/1.1\r\n"), "request line was: {raw}");
        let lower = raw.to_ascii_lowercase();
        assert!(lower.contains("content-type: application/json"));
        assert!(raw.contains("周五提交周报"));
        server.await.expect("server task");
    }

    #[tokio::test]
    async fn non_2xx_status_is_returned_to_caller() {
        let (_dir, sock) = temp_socket();
        let (_captured, server) = spawn_once(&sock, "404 Not Found", r#"{"error":"not found"}"#).await;

        let resp = request_raw(&sock, "DELETE", "/v1/tasks/missing", None, Duration::from_secs(2))
            .await
            .expect("HTTP errors are parsed by the command layer");
        assert_eq!(resp.status, 404);
        assert!(resp.body.contains("not found"));
        server.await.expect("server task");
    }

    #[tokio::test]
    async fn missing_socket_maps_to_unavailable() {
        let (_dir, sock) = temp_socket();
        let err = request_raw(&sock, "GET", "/v1/health", None, Duration::from_millis(500))
            .await
            .expect_err("missing socket must fail");
        assert!(matches!(err, UdsError::Unavailable(_)), "got {err:?}");
        assert!(err.to_wire().starts_with("CORE_UNAVAILABLE:"));
    }

    #[tokio::test]
    async fn silent_server_maps_to_timeout() {
        let (_dir, sock) = temp_socket();
        let listener = UnixListener::bind(&sock).expect("bind");
        let server = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.expect("accept");
            let mut buf = [0u8; 1024];
            let _ = stream.read(&mut buf).await;
            tokio::time::sleep(Duration::from_millis(800)).await;
        });

        let err = request_raw(&sock, "GET", "/v1/health", None, Duration::from_millis(120))
            .await
            .expect_err("silent server must time out");
        assert!(matches!(err, UdsError::Timeout(_)), "got {err:?}");
        assert!(err.to_wire().starts_with("CORE_TIMEOUT:"));
        server.abort();
    }

    #[tokio::test]
    async fn body_limit_accepts_exact_size_and_rejects_one_byte_over() {
        let (_dir, sock) = temp_socket();
        let body = r#"{"ok":true}"#;
        let (_captured, server) = spawn_once(&sock, "200 OK", body).await;
        let resp = request_raw_with_limit(
            &sock,
            "GET",
            "/v1/health",
            None,
            Duration::from_secs(2),
            body.len(),
        )
        .await
        .expect("body at the limit is accepted");
        assert_eq!(resp.status, 200);
        assert_eq!(resp.body, body);
        server.await.expect("server task");

        let (_dir2, sock2) = temp_socket();
        let (_captured2, server2) = spawn_once(&sock2, "200 OK", body).await;
        let err = request_raw_with_limit(
            &sock2,
            "GET",
            "/v1/health",
            None,
            Duration::from_secs(2),
            body.len() - 1,
        )
        .await
        .expect_err("body one byte over the limit must be rejected");
        assert!(matches!(err, UdsError::Transport(_)), "got {err:?}");
        assert!(err.to_wire().contains("响应体过大"), "got {err}");
        let _ = server2.await;
    }

    #[tokio::test]
    async fn oversized_streaming_body_aborts_without_waiting_for_eof() {
        let (_dir, sock) = temp_socket();
        let listener = UnixListener::bind(&sock).expect("bind test unix socket");
        let server = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.expect("accept");
            let mut buf = [0u8; 1024];
            let _ = stream.read(&mut buf).await;
            stream
                .write_all(
                    b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n",
                )
                .await
                .expect("write headers");
            // One chunk larger than the client limit, with no terminating chunk:
            // a buffering client would hang until its timeout.
            let payload = vec![b'a'; 300];
            let head = format!("{:X}\r\n", payload.len());
            stream.write_all(head.as_bytes()).await.expect("write chunk head");
            stream.write_all(&payload).await.expect("write chunk body");
            stream.write_all(b"\r\n").await.expect("write chunk tail");
            let _ = stream.flush().await;
            tokio::time::sleep(Duration::from_secs(4)).await;
        });

        let started = std::time::Instant::now();
        let err = request_raw_with_limit(
            &sock,
            "GET",
            "/v1/health",
            None,
            Duration::from_secs(4),
            128,
        )
        .await
        .expect_err("oversized streaming body must abort");
        let elapsed = started.elapsed();
        assert!(matches!(err, UdsError::Transport(_)), "got {err:?}");
        assert!(err.to_wire().contains("响应体过大"), "got {err}");
        assert!(
            elapsed < Duration::from_secs(1),
            "expected immediate abort on oversize, took {elapsed:?}"
        );
        server.abort();
    }
}
