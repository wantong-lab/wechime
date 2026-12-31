//! Long-lived SSE bridge: subscribes to `GET /v1/events` over the Unix domain
//! socket with exponential backoff and fans every core event out to all windows.

use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use bytes::Bytes;
use http::{Method, Request, StatusCode};
use http_body_util::{BodyExt, Full};
use hyper::client::conn::http1;
use hyper_util::rt::TokioIo;
use serde_json::{json, Value};
use tauri::{AppHandle, Emitter};
use tokio::net::UnixStream;
use tokio::sync::Notify;
use tokio::time::timeout;

use crate::sse::{
    is_valid_tauri_event_name, map_core_event, reconnect_delay, SseEvent, SseParser,
    CORE_CONNECTION_EVENT,
};
use crate::uds::{self, UdsError};

const CONNECT_TIMEOUT: Duration = Duration::from_secs(4);
const READ_TIMEOUT: Duration = Duration::from_secs(75);

/// Lightweight cooperative shutdown controller for the background SSE bridge.
/// Stored in Tauri managed state and triggered on `RunEvent::Exit`.
#[derive(Clone)]
pub struct ShutdownSignal {
    triggered: Arc<AtomicBool>,
    notify: Arc<Notify>,
}

impl ShutdownSignal {
    pub fn new() -> Self {
        Self {
            triggered: Arc::new(AtomicBool::new(false)),
            notify: Arc::new(Notify::new()),
        }
    }

    pub fn trigger(&self) {
        self.triggered.store(true, Ordering::SeqCst);
        self.notify.notify_waiters();
    }

    pub fn is_triggered(&self) -> bool {
        self.triggered.load(Ordering::SeqCst)
    }

    /// Resolves immediately if already triggered, otherwise as soon as
    /// [`ShutdownSignal::trigger`] is called.
    pub async fn wait(&self) {
        if self.is_triggered() {
            return;
        }
        let notified = self.notify.notified();
        tokio::pin!(notified);
        // Register before re-checking the flag so a trigger between the two
        // cannot be lost.
        let _ = notified.as_mut().enable();
        if self.is_triggered() {
            return;
        }
        notified.await;
    }
}

/// Open one SSE stream, invoking `on_event` for each decoded event and
/// `on_connected` once response headers confirm a live stream. Returns when the
/// stream ends or fails so the caller can reconnect.
pub async fn stream_once<F, C>(socket: &Path, on_event: &mut F, on_connected: &mut C) -> Result<(), UdsError>
where
    F: FnMut(SseEvent),
    C: FnMut(),
{
    let stream = timeout(CONNECT_TIMEOUT, UnixStream::connect(socket))
        .await
        .map_err(|_| UdsError::Timeout("连接事件流超时".into()))?
        .map_err(|err| UdsError::Unavailable(format!("无法连接事件流：{err}")))?;
    let io = TokioIo::new(stream);
    let (mut sender, conn) = timeout(CONNECT_TIMEOUT, http1::handshake(io))
        .await
        .map_err(|_| UdsError::Timeout("事件流握手超时".into()))?
        .map_err(|err| UdsError::Transport(format!("事件流握手失败：{err}")))?;
    tokio::spawn(async move {
        let _ = conn.await;
    });

    let request = Request::builder()
        .method(Method::GET)
        .uri("/v1/events")
        .header("Host", "localhost")
        .header("Accept", "text/event-stream")
        .header("Cache-Control", "no-cache")
        .header("Connection", "close")
        .body(Full::new(Bytes::new()))
        .map_err(|err| UdsError::BadRequest(format!("事件流请求构造失败：{err}")))?;

    let response = timeout(CONNECT_TIMEOUT, sender.send_request(request))
        .await
        .map_err(|_| UdsError::Timeout("等待事件流响应超时".into()))?
        .map_err(|err| UdsError::Unavailable(format!("事件流请求失败：{err}")))?;
    if response.status() != StatusCode::OK {
        return Err(UdsError::Transport(format!(
            "事件流返回 HTTP {}",
            response.status().as_u16()
        )));
    }

    on_connected();
    let mut body = response.into_body();
    let mut parser = SseParser::new();
    loop {
        let frame = timeout(READ_TIMEOUT, body.frame())
            .await
            .map_err(|_| UdsError::Timeout("事件流心跳超时".into()))?;
        match frame {
            Some(Ok(frame)) => {
                if let Some(data) = frame.data_ref() {
                    let events = parser
                        .push(data)
                        .map_err(|err| UdsError::Transport(format!("事件流解析失败：{err}")))?;
                    for event in events {
                        on_event(event);
                    }
                }
            }
            Some(Err(err)) => return Err(UdsError::Transport(format!("事件流读取失败：{err}"))),
            None => return Err(UdsError::Transport("事件流已关闭".into())),
        }
    }
}

/// Spawn the background SSE bridge task for the lifetime of the app.
pub fn spawn(app: AppHandle, shutdown: ShutdownSignal) {
    tauri::async_runtime::spawn(async move {
        let socket = uds::socket_path();
        bridge_loop(&socket, &shutdown, |name, payload| {
            if !is_valid_tauri_event_name(name) {
                eprintln!("[sse] skipping invalid Tauri 2 event name: {name}");
                return;
            }
            if let Err(err) = app.emit(name, payload) {
                eprintln!("[sse] emit {name} failed: {err}");
            }
        })
        .await;
    });
}

/// Reconnect loop for the SSE stream. Stops immediately when `shutdown`
/// triggers while connecting/reading or while waiting between retries.
async fn bridge_loop<F>(socket: &Path, shutdown: &ShutdownSignal, emit: F)
where
    F: FnMut(&str, Value),
{
    let emit = Mutex::new(emit);
    let mut attempt: u32 = 0;
    let mut ever_connected = false;

    loop {
        if shutdown.is_triggered() {
            return;
        }

        let connected_once = Arc::new(AtomicBool::new(false));
        let flag = connected_once.clone();

        let result = {
            let mut on_connected = || {
                flag.store(true, Ordering::SeqCst);
                let mut sink = emit.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
                (&mut *sink)(
                    CORE_CONNECTION_EVENT,
                    json!({ "connected": true, "attempt": 0 }),
                );
            };
            let mut on_event = |event: SseEvent| {
                if let Some((name, payload)) = map_core_event(&event) {
                    let mut sink = emit.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
                    (&mut *sink)(&name, payload);
                }
            };
            tokio::select! {
                _ = shutdown.wait() => return,
                res = stream_once(socket, &mut on_event, &mut on_connected) => res,
            }
        };

        if connected_once.load(Ordering::SeqCst) {
            ever_connected = true;
            attempt = 0;
        }

        let reason = match &result {
            Ok(()) => "核心事件流已结束，正在重连…",
            Err(UdsError::Unavailable(_)) => "核心服务未连接，正在自动重连…",
            Err(UdsError::Timeout(_)) => "核心服务响应超时，正在重连…",
            Err(UdsError::BadRequest(_)) | Err(UdsError::Transport(_)) => {
                if ever_connected {
                    "核心事件流已断开，正在重连…"
                } else {
                    "核心事件流连接失败，正在重连…"
                }
            }
        };
        {
            let mut sink = emit.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
            (&mut *sink)(
                CORE_CONNECTION_EVENT,
                json!({ "connected": false, "reason": reason, "attempt": attempt + 1 }),
            );
        }

        let delay = reconnect_delay(attempt);
        attempt = attempt.saturating_add(1);
        tokio::select! {
            _ = shutdown.wait() => return,
            _ = tokio::time::sleep(delay) => {}
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::UnixListener;

    async fn write_chunk(stream: &mut UnixStream, data: &[u8]) {
        let header = format!("{:X}\r\n", data.len());
        stream.write_all(header.as_bytes()).await.unwrap();
        stream.write_all(data).await.unwrap();
        stream.write_all(b"\r\n").await.unwrap();
    }

    #[tokio::test]
    async fn streams_chunked_sse_events_split_inside_utf8() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("core.sock");
        let listener = UnixListener::bind(&sock).unwrap();

        let server = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.unwrap();
            let mut buf = [0u8; 2048];
            let mut req: Vec<u8> = Vec::new();
            loop {
                let n = stream.read(&mut buf).await.unwrap();
                req.extend_from_slice(&buf[..n]);
                if req.windows(4).any(|w| w == b"\r\n\r\n") {
                    break;
                }
            }
            let head = String::from_utf8_lossy(&req).to_string();
            assert!(head.starts_with("GET /v1/events HTTP/1.1\r\n"), "got: {head}");
            assert!(head.to_ascii_lowercase().contains("accept: text/event-stream"));

            stream
                .write_all(
                    b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n",
                )
                .await
                .unwrap();
            write_chunk(&mut stream, b": ping\n\nevent: hello\ndata: {\"version\":\"0.1.0\"}\n\n").await;

            let payload = "event: task.changed\ndata: {\"title\":\"提交周报\"}\n\n".as_bytes();
            // Split right after the first byte of a multi-byte Chinese character.
            let split = payload.iter().position(|&b| b >= 0x80).unwrap() + 1;
            write_chunk(&mut stream, &payload[..split]).await;
            write_chunk(&mut stream, &payload[split..]).await;
            stream.write_all(b"0\r\n\r\n").await.unwrap();
            let _ = stream.shutdown().await;
        });

        let events = Arc::new(Mutex::new(Vec::<SseEvent>::new()));
        let connected = Arc::new(Mutex::new(0usize));
        let events_ref = events.clone();
        let connected_ref = connected.clone();

        let err = stream_once(
            &sock,
            &mut |event| events_ref.lock().unwrap().push(event),
            &mut || *connected_ref.lock().unwrap() += 1,
        )
        .await
        .expect_err("EOF ends the stream with an error so the bridge reconnects");

        server.await.unwrap();
        assert!(matches!(err, UdsError::Transport(_)), "got {err:?}");
        assert_eq!(*connected.lock().unwrap(), 1);

        let collected = events.lock().unwrap().clone();
        assert_eq!(collected.len(), 2);
        assert_eq!(collected[0].event, "hello");
        assert_eq!(collected[0].data, "{\"version\":\"0.1.0\"}");
        assert_eq!(collected[1].event, "task.changed");
        assert_eq!(collected[1].data, "{\"title\":\"提交周报\"}");

        let (name, mapped) = map_core_event(&collected[1]).unwrap();
        assert_eq!(name, "core:task:changed");
        assert!(crate::sse::is_valid_tauri_event_name(&name));
        assert_eq!(mapped["title"], "提交周报");
    }

    #[tokio::test]
    async fn bridge_loop_emits_only_valid_tauri_2_event_names() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("core.sock");
        let listener = UnixListener::bind(&sock).unwrap();

        let server = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.unwrap();
            let mut buf = [0u8; 1024];
            let _ = stream.read(&mut buf).await;
            stream
                .write_all(
                    b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n",
                )
                .await
                .unwrap();
            let body = concat!(
                "event: hello\ndata: {\"version\":\"0.1.0\"}\n\n",
                "event: task.changed\ndata: {}\n\n",
                "event: sync.progress\ndata: {\"percent\":10}\n\n",
                "event: sync.completed\ndata: {\"tasks_created\":1}\n\n",
                "event: config.changed\ndata: {}\n\n",
                "event: feedback.changed\ndata: {\"action\":\"created\",\"id\":\"f1\",\"revision\":1}\n\n",
                "event: wechat.status\ndata: {}\n\n",
                "event: custom.event\ndata: {}\n\n",
            );
            write_chunk(&mut stream, body.as_bytes()).await;
            stream.write_all(b"0\r\n\r\n").await.unwrap();
            let _ = stream.shutdown().await;
        });

        let shutdown = ShutdownSignal::new();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<String>();
        let emit = move |name: &str, _payload: Value| {
            let _ = tx.send(name.to_string());
        };
        let task_shutdown = shutdown.clone();
        let handle = tokio::spawn(async move {
            bridge_loop(&sock, &task_shutdown, emit).await;
        });

        let mut names = Vec::new();
        while names.len() < 10 {
            let name = tokio::time::timeout(Duration::from_secs(2), rx.recv())
                .await
                .expect("event emission timed out")
                .expect("emit channel closed early");
            names.push(name);
        }
        shutdown.trigger();
        tokio::time::timeout(Duration::from_millis(300), handle)
            .await
            .expect("bridge loop must exit promptly on shutdown")
            .expect("join");
        server.await.unwrap();

        assert_eq!(
            names,
            vec![
                "core:connection",
                "core:connection",
                "core:task:changed",
                "core:sync:progress",
                "core:sync:completed",
                "core:config:changed",
                "core:feedback:changed",
                "core:wechat:status",
                "core:custom:event",
                "core:connection",
            ]
        );
        for name in &names {
            assert!(
                crate::sse::is_valid_tauri_event_name(name),
                "{name} is not a valid Tauri 2 event name"
            );
            assert!(!name.contains('.'), "{name} must not contain a dot");
        }
    }

    #[tokio::test]
    async fn rejects_non_200_event_stream() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("core.sock");
        let listener = UnixListener::bind(&sock).unwrap();

        let server = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.unwrap();
            let mut buf = [0u8; 1024];
            let _ = stream.read(&mut buf).await;
            stream
                .write_all(b"HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
                .await
                .unwrap();
            let _ = stream.shutdown().await;
        });

        let mut connected = 0usize;
        let err = stream_once(&sock, &mut |_| {}, &mut || connected += 1)
            .await
            .expect_err("503 must fail");
        server.await.unwrap();
        assert_eq!(connected, 0);
        assert!(matches!(err, UdsError::Transport(_)), "got {err:?}");
        assert!(err.to_wire().contains("503"));
    }

    #[tokio::test]
    async fn missing_socket_fails_fast_for_backoff() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("missing.sock");
        let err = stream_once(&sock, &mut |_| {}, &mut || {}).await.expect_err("must fail");
        assert!(matches!(err, UdsError::Unavailable(_) | UdsError::Timeout(_)), "got {err:?}");
    }

    #[tokio::test]
    async fn shutdown_signal_wakes_waiter_and_stays_triggered() {
        let shutdown = ShutdownSignal::new();
        assert!(!shutdown.is_triggered());
        let waiter = {
            let shutdown = shutdown.clone();
            tokio::spawn(async move { shutdown.wait().await })
        };
        tokio::time::sleep(Duration::from_millis(20)).await;
        shutdown.trigger();
        tokio::time::timeout(Duration::from_millis(200), waiter)
            .await
            .expect("wait must resolve promptly")
            .expect("join");
        assert!(shutdown.is_triggered());
        tokio::time::timeout(Duration::from_millis(50), shutdown.wait())
            .await
            .expect("wait after trigger must resolve immediately");
    }

    #[tokio::test]
    async fn bridge_loop_exits_promptly_during_reconnect_sleep() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("missing.sock");
        let shutdown = ShutdownSignal::new();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        let emit = move |name: &str, payload: Value| {
            if name == CORE_CONNECTION_EVENT {
                let _ = tx.send(payload);
            }
        };
        let task_shutdown = shutdown.clone();
        let handle = tokio::spawn(async move {
            bridge_loop(&sock, &task_shutdown, emit).await;
        });

        let disconnected = rx.recv().await.expect("disconnect event");
        assert_eq!(disconnected["connected"], false);
        // The loop is now inside its 500ms reconnect sleep; trigger midway.
        tokio::time::sleep(Duration::from_millis(30)).await;
        let triggered = std::time::Instant::now();
        shutdown.trigger();
        tokio::time::timeout(Duration::from_millis(300), handle)
            .await
            .expect("bridge loop must exit promptly during reconnect sleep")
            .expect("join");
        assert!(
            triggered.elapsed() < Duration::from_millis(300),
            "bridge loop took {:?} to exit",
            triggered.elapsed()
        );
    }

    #[tokio::test]
    async fn bridge_loop_exits_promptly_while_stream_is_open() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("core.sock");
        let listener = UnixListener::bind(&sock).unwrap();
        let server = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.unwrap();
            let mut buf = [0u8; 1024];
            let _ = stream.read(&mut buf).await;
            stream
                .write_all(
                    b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n",
                )
                .await
                .unwrap();
            let _ = stream.flush().await;
            // Hold the stream open without sending frames: a 75s read timeout
            // would keep a non-cancellable reader alive for a long time.
            tokio::time::sleep(Duration::from_secs(5)).await;
        });

        let shutdown = ShutdownSignal::new();
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel::<Value>();
        let emit = move |name: &str, payload: Value| {
            if name == CORE_CONNECTION_EVENT {
                let _ = tx.send(payload);
            }
        };
        let task_shutdown = shutdown.clone();
        let handle = tokio::spawn(async move {
            bridge_loop(&sock, &task_shutdown, emit).await;
        });

        let connected = rx.recv().await.expect("connected event");
        assert_eq!(connected["connected"], true);
        let triggered = std::time::Instant::now();
        shutdown.trigger();
        tokio::time::timeout(Duration::from_millis(300), handle)
            .await
            .expect("bridge loop must exit promptly while reading the stream")
            .expect("join");
        assert!(
            triggered.elapsed() < Duration::from_millis(300),
            "bridge loop took {:?} to exit",
            triggered.elapsed()
        );
        server.abort();
    }
}
