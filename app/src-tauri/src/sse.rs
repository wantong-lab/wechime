//! Server-Sent Events decoding + mapping from core event names to the Tauri
//! global events consumed by all three windows.

use std::time::Duration;

use serde_json::{json, Value};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SseEvent {
    pub event: String,
    pub data: String,
    pub id: Option<String>,
}

/// Hard cap for the partial-line buffer and for the accumulated `data:`
/// payload of a single SSE event (1 MiB).
pub const MAX_SSE_BUFFER_BYTES: usize = 1024 * 1024;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SseError {
    /// A partial line or one event's `data:` payload exceeded
    /// [`MAX_SSE_BUFFER_BYTES`].
    LimitExceeded { limit: usize },
}

impl std::fmt::Display for SseError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            SseError::LimitExceeded { limit } => {
                write!(f, "SSE 事件缓冲区超过上限（{limit} 字节）")
            }
        }
    }
}

impl std::error::Error for SseError {}

/// Incremental SSE parser: tolerates arbitrary byte chunk splits (including
/// inside multi-byte UTF-8 characters), CRLF/LF line endings, multi-line
/// `data:` fields, and `: ping` heartbeat comments. All buffers are bounded by
/// [`MAX_SSE_BUFFER_BYTES`].
#[derive(Default)]
pub struct SseParser {
    buf: Vec<u8>,
    event: Option<String>,
    data: Vec<String>,
    data_bytes: usize,
    id: Option<String>,
}

impl SseParser {
    pub fn new() -> Self {
        Self::default()
    }

    /// Feed a raw byte chunk. Returns every complete event decoded so far, or
    /// an error as soon as a partial line or a single event's `data:` payload
    /// would exceed [`MAX_SSE_BUFFER_BYTES`]. The parser resets on error.
    pub fn push(&mut self, chunk: &[u8]) -> Result<Vec<SseEvent>, SseError> {
        let mut events = Vec::new();
        let mut rest = chunk;
        while !rest.is_empty() {
            if let Some(pos) = rest.iter().position(|&byte| byte == b'\n') {
                if self.buf.len().saturating_add(pos) > MAX_SSE_BUFFER_BYTES {
                    return Err(self.reset_with_limit_error());
                }
                self.buf.extend_from_slice(&rest[..pos]);
                rest = &rest[pos + 1..];
                if self.buf.last() == Some(&b'\r') {
                    self.buf.pop();
                }
                let line = String::from_utf8_lossy(&self.buf).into_owned();
                self.buf.clear();
                if let Err(err) = self.process_line(&line, &mut events) {
                    self.reset_state();
                    return Err(err);
                }
            } else {
                if self.buf.len().saturating_add(rest.len()) > MAX_SSE_BUFFER_BYTES {
                    return Err(self.reset_with_limit_error());
                }
                self.buf.extend_from_slice(rest);
                break;
            }
        }
        Ok(events)
    }

    fn reset_state(&mut self) {
        self.buf = Vec::new();
        self.event = None;
        self.data = Vec::new();
        self.data_bytes = 0;
        self.id = None;
    }

    fn reset_with_limit_error(&mut self) -> SseError {
        self.reset_state();
        SseError::LimitExceeded {
            limit: MAX_SSE_BUFFER_BYTES,
        }
    }

    fn process_line(&mut self, line: &str, out: &mut Vec<SseEvent>) -> Result<(), SseError> {
        if line.is_empty() {
            if self.data.is_empty() && self.event.is_none() && self.id.is_none() {
                self.data_bytes = 0;
                return Ok(());
            }
            let event = self.event.take().unwrap_or_else(|| "message".to_string());
            let data = std::mem::take(&mut self.data).join("\n");
            let id = self.id.take();
            self.data_bytes = 0;
            if !(data.is_empty() && event == "message") {
                out.push(SseEvent { event, data, id });
            }
            return Ok(());
        }
        if line.starts_with(':') {
            // Comment / heartbeat (`: ping`) — ignore.
            return Ok(());
        }
        let (field, value) = match line.split_once(':') {
            Some((field, raw_value)) => (field, raw_value.strip_prefix(' ').unwrap_or(raw_value)),
            None => (line, ""),
        };
        match field {
            "event" => self.event = Some(value.to_string()),
            "data" => {
                let separator = if self.data.is_empty() { 0 } else { 1 };
                let next_total = self
                    .data_bytes
                    .saturating_add(separator)
                    .saturating_add(value.len());
                if next_total > MAX_SSE_BUFFER_BYTES {
                    return Err(SseError::LimitExceeded {
                        limit: MAX_SSE_BUFFER_BYTES,
                    });
                }
                self.data_bytes = next_total;
                self.data.push(value.to_string());
            }
            "id" => {
                if !value.contains('\0') {
                    self.id = Some(value.to_string());
                }
            }
            _ => {}
        }
        Ok(())
    }
}

/// Tauri 2 global event name emitted when the core SSE bridge connects or
/// disconnects.
pub const CORE_CONNECTION_EVENT: &str = "core:connection";

/// Tauri 2 rejects event names containing `.` (or spaces/punctuation): see
/// `tauri/src/event/event_name.rs::is_event_name_valid`. Keep this predicate in
/// lockstep with Tauri so every emitted global event passes `EventName::new`.
pub fn is_valid_tauri_event_name(name: &str) -> bool {
    !name.is_empty()
        && name
            .chars()
            .all(|c| c.is_alphanumeric() || matches!(c, '-' | '/' | ':' | '_'))
}

/// Convert a raw SSE event name fragment into a Tauri 2-safe name: dots become
/// colons and any character outside `[A-Za-z0-9-/:_]` becomes `_`.
pub fn sanitize_tauri_event_name(raw: &str) -> String {
    raw.chars()
        .map(|c| match c {
            '.' => ':',
            c if c.is_ascii_alphanumeric() || matches!(c, '-' | '/' | ':' | '_') => c,
            _ => '_',
        })
        .collect()
}

/// Translate a core SSE event into `(tauri_event_name, json_payload)`.
/// Core SSE input names (`task.changed`, ...) stay unchanged; emitted Tauri 2
/// global event names are colon-delimited with zero dots.
/// Returns `None` for unnamed `message` events we don't forward.
pub fn map_core_event(event: &SseEvent) -> Option<(String, Value)> {
    let payload = if event.data.trim().is_empty() {
        Value::Null
    } else {
        serde_json::from_str::<Value>(&event.data).unwrap_or_else(|_| Value::String(event.data.clone()))
    };
    match event.event.as_str() {
        "hello" => Some((
            CORE_CONNECTION_EVENT.to_string(),
            json!({ "connected": true, "attempt": 0, "hello": payload }),
        )),
        "task.changed" => Some(("core:task:changed".to_string(), payload)),
        "sync.progress" => Some(("core:sync:progress".to_string(), payload)),
        "sync.completed" => Some(("core:sync:completed".to_string(), payload)),
        "config.changed" => Some(("core:config:changed".to_string(), payload)),
        "feedback.changed" => Some(("core:feedback:changed".to_string(), payload)),
        "wechat.status" => Some(("core:wechat:status".to_string(), payload)),
        "" | "message" => None,
        other => {
            let sanitized = sanitize_tauri_event_name(other);
            if sanitized.starts_with("core:") {
                Some((sanitized, payload))
            } else {
                Some((format!("core:{sanitized}"), payload))
            }
        }
    }
}

/// Exponential reconnect backoff: 500ms, 1s, 2s, 4s, 8s, then capped at 15s.
pub fn reconnect_delay(attempt: u32) -> Duration {
    let exp = attempt.min(5);
    let millis = 500u64.saturating_mul(1u64 << exp).min(15_000);
    Duration::from_millis(millis)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_single_event_and_ignores_heartbeats() {
        let mut parser = SseParser::new();
        let events = parser.push(b": ping\n\n").expect("push");
        assert!(events.is_empty());

        let events = parser.push(b"event: hello\ndata: {\"ok\":true}\n\n").expect("push");
        assert_eq!(events.len(), 1);
        assert_eq!(events[0].event, "hello");
        assert_eq!(events[0].data, "{\"ok\":true}");
        assert_eq!(events[0].id, None);
    }

    #[test]
    fn handles_crlf_multiline_data_and_ids() {
        let mut parser = SseParser::new();
        let events = parser
            .push(b"id: 42\r\nevent: sync.progress\r\ndata: line1\r\ndata: line2\r\n\r\n")
            .expect("push");
        assert_eq!(events.len(), 1);
        assert_eq!(events[0].event, "sync.progress");
        assert_eq!(events[0].data, "line1\nline2");
        assert_eq!(events[0].id.as_deref(), Some("42"));

        // id does not leak into the next event
        let events = parser.push(b"data: bare\n\n").expect("push");
        assert_eq!(events.len(), 1);
        assert_eq!(events[0].event, "message");
        assert_eq!(events[0].data, "bare");
        assert_eq!(events[0].id, None);
    }

    #[test]
    fn tolerates_arbitrary_chunk_splits_inside_utf8() {
        let raw = "event: task.changed\ndata: {\"title\":\"提交周报\"}\n\n".as_bytes();
        let mut parser = SseParser::new();
        let mut collected = Vec::new();
        // Split into single-byte chunks to break multi-byte characters apart.
        for byte in raw.chunks(1) {
            collected.extend(parser.push(byte).expect("push"));
        }
        assert_eq!(collected.len(), 1);
        assert_eq!(collected[0].event, "task.changed");
        assert_eq!(collected[0].data, "{\"title\":\"提交周报\"}");

        let mapped = map_core_event(&collected[0]).expect("mapped");
        assert_eq!(mapped.0, "core:task:changed");
        assert_eq!(mapped.1["title"], "提交周报");
    }

    #[test]
    fn multiple_events_in_one_chunk() {
        let mut parser = SseParser::new();
        let payload = b"event: sync.progress\ndata: {\"percent\":25}\n\nevent: sync.completed\ndata: {\"tasks_created\":2}\n\n";
        let events = parser.push(payload).expect("push");
        assert_eq!(events.len(), 2);
        assert_eq!(events[0].event, "sync.progress");
        assert_eq!(events[1].event, "sync.completed");
    }

    #[test]
    fn rejects_unterminated_buffer_growth_past_limit() {
        let mut parser = SseParser::new();
        let err = parser
            .push(&vec![b'a'; MAX_SSE_BUFFER_BYTES + 1])
            .expect_err("unterminated chunk past the limit must fail");
        assert!(
            matches!(err, SseError::LimitExceeded { limit } if limit == MAX_SSE_BUFFER_BYTES),
            "got {err:?}"
        );

        // Incremental growth without newlines is bounded too, and the parser
        // resets cleanly so a later valid event still decodes.
        let mut parser = SseParser::new();
        let chunk = vec![b'b'; 64 * 1024];
        let mut hit_limit = false;
        for _ in 0..(MAX_SSE_BUFFER_BYTES / chunk.len() + 2) {
            match parser.push(&chunk) {
                Ok(events) => assert!(events.is_empty()),
                Err(err) => {
                    assert!(matches!(err, SseError::LimitExceeded { .. }), "got {err:?}");
                    hit_limit = true;
                    break;
                }
            }
        }
        assert!(hit_limit, "continuous data without newline must hit the cap");
        let events = parser.push(b"data: ok\n\n").expect("parser is reusable after reset");
        assert_eq!(events.len(), 1);
        assert_eq!(events[0].data, "ok");
    }

    #[test]
    fn rejects_single_event_data_payload_past_limit() {
        let mut parser = SseParser::new();
        let oversized = format!("data: {}\n", "x".repeat(MAX_SSE_BUFFER_BYTES));
        let err = parser.push(oversized.as_bytes()).expect_err("single data line past limit");
        assert!(matches!(err, SseError::LimitExceeded { .. }), "got {err:?}");

        // Multiple smaller data lines that jointly exceed the cap also fail.
        let mut parser = SseParser::new();
        let half = "y".repeat(MAX_SSE_BUFFER_BYTES / 2);
        let line = format!("data: {half}\n");
        let events = parser.push(line.as_bytes()).expect("first half parses");
        assert!(events.is_empty());
        let err = parser
            .push(line.as_bytes())
            .expect_err("combined data payload past limit must fail");
        assert!(matches!(err, SseError::LimitExceeded { .. }), "got {err:?}");
    }

    #[test]
    fn maps_core_event_names_to_tauri_events() {
        let ev = |name: &str, data: &str| SseEvent {
            event: name.to_string(),
            data: data.to_string(),
            id: None,
        };

        let (name, payload) = map_core_event(&ev("hello", r#"{"version":"0.1.0"}"#)).unwrap();
        assert_eq!(name, "core:connection");
        assert_eq!(payload["connected"], true);
        assert_eq!(payload["hello"]["version"], "0.1.0");

        for (core, tauri) in [
            ("task.changed", "core:task:changed"),
            ("sync.progress", "core:sync:progress"),
            ("sync.completed", "core:sync:completed"),
            ("config.changed", "core:config:changed"),
            ("feedback.changed", "core:feedback:changed"),
            ("wechat.status", "core:wechat:status"),
        ] {
            let (mapped, _) = map_core_event(&ev(core, r#"{"x":1}"#)).unwrap();
            assert_eq!(mapped, tauri);
        }

        let (mapped, payload) = map_core_event(&ev("custom.event", "not-json")).unwrap();
        assert_eq!(mapped, "core:custom:event");
        assert_eq!(payload, Value::String("not-json".into()));

        assert!(map_core_event(&ev("message", "ignored")).is_none());
        assert!(map_core_event(&ev("", "ignored")).is_none());
    }

    #[test]
    fn sanitizes_custom_event_names_into_valid_tauri_2_names() {
        assert_eq!(sanitize_tauri_event_name("custom.event"), "custom:event");
        assert_eq!(
            sanitize_tauri_event_name("core:custom.event"),
            "core:custom:event"
        );
        assert_eq!(
            sanitize_tauri_event_name("a.b c!@#/d-e_f:g"),
            "a:b_c___/d-e_f:g"
        );
        assert_eq!(sanitize_tauri_event_name("事件.名称"), "__:__");

        assert!(is_valid_tauri_event_name("core:task:changed"));
        assert!(!is_valid_tauri_event_name("core:task.changed"));
        assert!(!is_valid_tauri_event_name(""));
    }

    #[test]
    fn every_mapped_event_name_is_a_valid_tauri_2_event_name() {
        let ev = |name: &str| SseEvent {
            event: name.to_string(),
            data: r#"{"x":1}"#.to_string(),
            id: None,
        };
        let cases = [
            ("hello", "core:connection"),
            ("task.changed", "core:task:changed"),
            ("sync.progress", "core:sync:progress"),
            ("sync.completed", "core:sync:completed"),
            ("config.changed", "core:config:changed"),
            ("feedback.changed", "core:feedback:changed"),
            ("wechat.status", "core:wechat:status"),
            ("custom.event", "core:custom:event"),
            ("core:custom.event", "core:custom:event"),
            ("weird name!@#$.event", "core:weird_name____:event"),
            ("dot.dot.dot", "core:dot:dot:dot"),
            ("slash/name-and_under:colon", "core:slash/name-and_under:colon"),
        ];
        for (core, expected) in cases {
            let (name, _) = map_core_event(&ev(core)).unwrap_or_else(|| panic!("{core} must map"));
            assert_eq!(name, expected);
            assert!(
                is_valid_tauri_event_name(&name),
                "{core} mapped to invalid Tauri 2 event name {name}"
            );
            assert!(!name.contains('.'), "{name} must contain zero dots");
            // Mirrors Tauri 2 `EventName::new`'s exact character predicate.
            assert!(name
                .chars()
                .all(|c| c.is_alphanumeric() || matches!(c, '-' | '/' | ':' | '_')));
        }
    }

    #[test]
    fn reconnect_backoff_grows_and_caps() {
        let ms = |attempt| reconnect_delay(attempt).as_millis();
        assert_eq!(ms(0), 500);
        assert_eq!(ms(1), 1000);
        assert_eq!(ms(2), 2000);
        assert_eq!(ms(3), 4000);
        assert_eq!(ms(4), 8000);
        assert_eq!(ms(5), 15_000);
        assert_eq!(ms(12), 15_000);
    }
}
