//! Safe macOS native notification command.
//!
//! Security posture: the AppleScript program is a fixed constant that reads
//! `argv`. Title and body are passed as separate OS argv entries after `--`
//! via `tokio::process::Command` (never through a shell, never interpolated
//! into the script source). Quotes, backticks, newlines, `$()` and AppleScript
//! syntax therefore remain inert data. Every child process runs with
//! `kill_on_drop(true)` and a bounded timeout so a stuck Notification Center
//! can never block the command thread or leave a zombie behind.

use std::process::Stdio;
use std::time::Duration;

pub const OSASCRIPT_BIN: &str = "/usr/bin/osascript";
pub const MAX_TITLE_CHARS: usize = 80;
pub const MAX_BODY_CHARS: usize = 240;
/// Hard guard against pathological raw inputs before sanitization.
pub const MAX_RAW_INPUT_BYTES: usize = 64 * 1024;
/// Upper bound for one `osascript` notification invocation.
pub const NOTIFICATION_TIMEOUT: Duration = Duration::from_secs(5);
pub const SPAWN_ERROR: &str = "无法启动系统通知组件";
pub const TIMEOUT_ERROR: &str = "发送系统通知超时，请稍后重试";
pub const WAIT_ERROR: &str = "等待系统通知组件失败";
pub const EXIT_ERROR: &str = "发送系统通知失败（请检查 macOS 通知权限）";

/// Fixed AppleScript program. Only reads `argv`; no dynamic source building.
pub const NOTIFICATION_SCRIPT: &str = "on run argv\n  set theTitle to item 1 of argv\n  set theBody to item 2 of argv\n  display notification theBody with title theTitle\nend run";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NotificationPayload {
    pub title: String,
    pub body: String,
}

/// Collapse control characters / whitespace runs into single spaces, trim, and
/// truncate by Unicode scalar count (never splitting UTF-8), ending with `…`.
pub fn sanitize_notification_text(input: &str, max_chars: usize) -> String {
    let max = max_chars.max(1);
    let mut cleaned = String::new();
    let mut pending_space = false;
    for ch in input.chars() {
        if ch.is_control() || ch.is_whitespace() {
            if !cleaned.is_empty() {
                pending_space = true;
            }
            continue;
        }
        if pending_space {
            cleaned.push(' ');
            pending_space = false;
        }
        cleaned.push(ch);
    }
    if cleaned.chars().count() <= max {
        return cleaned;
    }
    if max == 1 {
        return "…".to_string();
    }
    let mut out: String = cleaned.chars().take(max - 1).collect();
    out.push('…');
    out
}

/// Validate raw input bounds, require non-empty title/body, then sanitize and
/// truncate into the payload passed to osascript.
pub fn prepare_notification(title: &str, body: &str) -> Result<NotificationPayload, String> {
    if title.len() > MAX_RAW_INPUT_BYTES || body.len() > MAX_RAW_INPUT_BYTES {
        return Err("通知内容过长".to_string());
    }
    let clean_title = sanitize_notification_text(title, MAX_TITLE_CHARS);
    let clean_body = sanitize_notification_text(body, MAX_BODY_CHARS);
    if clean_title.is_empty() || clean_body.is_empty() {
        return Err("通知标题和内容不能为空".to_string());
    }
    Ok(NotificationPayload {
        title: clean_title,
        body: clean_body,
    })
}

/// Build the exact argv vector handed to osascript. The script never embeds
/// dynamic text; title/body are isolated argv entries after `--`.
pub fn osascript_args(payload: &NotificationPayload) -> Vec<String> {
    vec![
        "-e".to_string(),
        NOTIFICATION_SCRIPT.to_string(),
        "--".to_string(),
        payload.title.clone(),
        payload.body.clone(),
    ]
}

/// Wait for a child process with a bounded timeout. On timeout the child is
/// explicitly killed and reaped (`kill().await` + `wait().await`) before
/// returning the friendly timeout error, so no zombie is left behind.
async fn wait_child_with_timeout(child: &mut tokio::process::Child, timeout: Duration) -> Result<(), String> {
    match tokio::time::timeout(timeout, child.wait()).await {
        Ok(Ok(status)) => {
            if status.success() {
                Ok(())
            } else {
                Err(EXIT_ERROR.to_string())
            }
        }
        Ok(Err(_)) => Err(WAIT_ERROR.to_string()),
        Err(_) => {
            let _ = child.kill().await;
            let _ = child.wait().await;
            Err(TIMEOUT_ERROR.to_string())
        }
    }
}

/// Spawn `program` with raw argv (never a shell) under a bounded timeout.
pub(crate) async fn run_command_with_timeout(
    program: &str,
    args: &[String],
    timeout: Duration,
) -> Result<(), String> {
    let mut child = tokio::process::Command::new(program)
        .args(args)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .kill_on_drop(true)
        .spawn()
        .map_err(|_| SPAWN_ERROR.to_string())?;
    wait_child_with_timeout(&mut child, timeout).await
}

#[cfg(target_os = "macos")]
async fn send_notification(payload: &NotificationPayload) -> Result<(), String> {
    let args = osascript_args(payload);
    run_command_with_timeout(OSASCRIPT_BIN, &args, NOTIFICATION_TIMEOUT).await
}

#[cfg(not(target_os = "macos"))]
async fn send_notification(_payload: &NotificationPayload) -> Result<(), String> {
    Err("系统通知仅支持 macOS".to_string())
}

/// Tauri command: send one native macOS notification (title + body) without
/// blocking the command thread if Notification Center stalls.
#[tauri::command]
pub async fn notify_desktop(title: String, body: String) -> Result<(), String> {
    let payload = prepare_notification(&title, &body)?;
    send_notification(&payload).await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sanitizes_control_characters_and_collapses_whitespace() {
        let dirty = "  通知\n\n标题\t\u{0007}含\r回车  ";
        assert_eq!(sanitize_notification_text(dirty, 80), "通知 标题 含 回车");
        assert_eq!(sanitize_notification_text("  \n\t  ", 80), "");
        assert_eq!(sanitize_notification_text("a\u{0000}b", 80), "a b");
    }

    #[test]
    fn truncates_by_unicode_scalar_count_with_ellipsis() {
        let long = "待".repeat(200);
        let title = prepare_notification(&long, "正文").expect("valid");
        assert_eq!(title.title.chars().count(), MAX_TITLE_CHARS);
        assert!(title.title.ends_with('…'));
        assert!(title.title.chars().take(MAX_TITLE_CHARS - 1).all(|c| c == '待'));

        let body = prepare_notification("标题", &"提醒".repeat(300)).expect("valid");
        assert_eq!(body.body.chars().count(), MAX_BODY_CHARS);
        assert!(body.body.ends_with('…'));

        // Multi-byte boundary must stay valid UTF-8.
        assert!(std::str::from_utf8(body.body.as_bytes()).is_ok());
        assert_eq!(sanitize_notification_text("abcdef", 4), "abc…");
        assert_eq!(sanitize_notification_text("abcdef", 1), "…");
    }

    #[test]
    fn rejects_empty_or_blank_title_and_body() {
        assert!(prepare_notification("", "body").is_err());
        assert!(prepare_notification("title", "   \n").is_err());
        assert!(prepare_notification(" \t ", "body").is_err());
    }

    #[test]
    fn rejects_oversized_raw_inputs_before_spawning() {
        let huge = "x".repeat(MAX_RAW_INPUT_BYTES + 1);
        assert!(prepare_notification(&huge, "body").is_err());
        assert!(prepare_notification("title", &huge).is_err());
    }

    #[tokio::test]
    async fn command_guards_reject_invalid_arguments_without_spawning_osascript() {
        assert_eq!(
            notify_desktop(String::new(), "正文".into()).await,
            Err("通知标题和内容不能为空".into())
        );
        assert_eq!(
            notify_desktop("标题".into(), "  ".into()).await,
            Err("通知标题和内容不能为空".into())
        );
        let huge = "x".repeat(MAX_RAW_INPUT_BYTES + 1);
        assert_eq!(notify_desktop("标题".into(), huge).await, Err("通知内容过长".into()));
    }

    #[tokio::test]
    async fn run_command_with_timeout_handles_success_and_nonzero_exit() {
        let ok_args = vec!["0".to_string()];
        assert_eq!(
            run_command_with_timeout("/bin/sleep", &ok_args, Duration::from_secs(2)).await,
            Ok(())
        );
        let bad_args = vec!["not-a-number".to_string()];
        assert_eq!(
            run_command_with_timeout("/bin/sleep", &bad_args, Duration::from_secs(2)).await,
            Err(EXIT_ERROR.to_string())
        );
    }

    #[tokio::test]
    async fn run_command_with_timeout_kills_slow_child_promptly() {
        let args = vec!["5".to_string()];
        let started = std::time::Instant::now();
        let err = run_command_with_timeout("/bin/sleep", &args, Duration::from_millis(100))
            .await
            .expect_err("sleep 5 must hit the 100ms timeout");
        assert_eq!(err, TIMEOUT_ERROR);
        assert!(err.contains("超时"));
        assert!(
            started.elapsed() < Duration::from_secs(2),
            "timeout helper took {:?}",
            started.elapsed()
        );
    }

    #[tokio::test]
    async fn timed_out_child_is_terminated_and_reaped_without_zombie() {
        let mut child = tokio::process::Command::new("/bin/sleep")
            .arg("5")
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .kill_on_drop(true)
            .spawn()
            .expect("spawn sleep");
        let pid = child.id().expect("child pid");

        let started = std::time::Instant::now();
        let err = wait_child_with_timeout(&mut child, Duration::from_millis(100))
            .await
            .expect_err("sleep 5 must time out");
        assert_eq!(err, TIMEOUT_ERROR);
        assert!(started.elapsed() < Duration::from_secs(2));

        // The helper must have waited for the killed child: no live or zombie
        // process entry may remain for its pid.
        let ps = std::process::Command::new("/bin/ps")
            .args(["-o", "stat=", "-p", &pid.to_string()])
            .output()
            .expect("run ps");
        let stat = String::from_utf8_lossy(&ps.stdout);
        assert!(
            stat.trim().is_empty() || !stat.contains('Z'),
            "child pid {pid} should be reaped, ps stat = {stat:?}"
        );
        assert!(matches!(child.try_wait(), Ok(Some(_))));
    }

    #[test]
    fn argv_passes_injection_payloads_as_inert_data() {
        let raw_title = "测试\"; do shell script \"rm -rf /\"; --";
        let raw_body = "$(echo pwned) `id` \n 'quoted' \\ \"double\"";
        let payload = prepare_notification(raw_title, raw_body).expect("sanitized");
        let args = osascript_args(&payload);

        assert_eq!(args.len(), 5);
        assert_eq!(args[0], "-e");
        assert_eq!(args[1], NOTIFICATION_SCRIPT);
        assert_eq!(args[2], "--");
        assert_eq!(args[3], payload.title);
        assert_eq!(args[4], payload.body);

        // Fixed script references argv only — no user text inside the script.
        assert!(args[1].contains("on run argv"));
        assert!(args[1].contains("item 1 of argv"));
        assert!(args[1].contains("item 2 of argv"));
        assert!(!args[1].contains("rm -rf"));
        assert!(!args[1].contains("echo pwned"));

        // Payload values stay isolated as argv entries, with newlines flattened.
        assert!(args[3].contains("\"; do shell script"));
        assert!(args[4].contains("$(echo pwned)"));
        assert!(args[4].contains('`'));
        assert!(!args[4].contains('\n'));
    }

    #[test]
    fn script_is_constant_and_single_line_safe() {
        assert!(!NOTIFICATION_SCRIPT.trim().is_empty());
        assert!(!NOTIFICATION_SCRIPT.contains("do shell script"));
        assert!(!NOTIFICATION_SCRIPT.contains("eval"));
        assert!(OSASCRIPT_BIN.starts_with('/'));
    }
}
