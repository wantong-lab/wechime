//! Optional `core-daemon` sidecar lifecycle.
//!
//! Dev mode stays fully usable when the Go daemon is absent: the shell simply
//! reports `missing`/"offline" and the frontend keeps its mock preview banner.

use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

#[derive(Clone)]
pub struct SidecarState {
    inner: Arc<Mutex<SidecarInner>>,
}

struct SidecarInner {
    child: Option<Child>,
    spawned_by_us: bool,
    state: String,
    binary: Option<PathBuf>,
    last_error: Option<String>,
}

impl SidecarState {
    pub fn new() -> Self {
        Self {
            inner: Arc::new(Mutex::new(SidecarInner {
                child: None,
                spawned_by_us: false,
                state: "unknown".to_string(),
                binary: None,
                last_error: None,
            })),
        }
    }

    fn set_state(&self, state: &str, error: Option<String>) {
        if let Ok(mut inner) = self.inner.lock() {
            inner.state = state.to_string();
            inner.last_error = error;
        }
    }

    fn snapshot(&self) -> (String, Option<PathBuf>, Option<String>) {
        match self.inner.lock() {
            Ok(inner) => (inner.state.clone(), inner.binary.clone(), inner.last_error.clone()),
            Err(_) => ("unknown".to_string(), None, None),
        }
    }

    /// Start a bundled/local `core-daemon` if the socket is not already live.
    pub fn ensure_started(&self, home: &Path, socket: &Path) -> Result<(), String> {
        if socket_is_reachable(socket) {
            self.set_state("external", None);
            return Ok(());
        }
        if env_flag("WX_TODO_NO_SIDECAR") {
            self.set_state("disabled", Some("已通过 WX_TODO_NO_SIDECAR 禁用自动启动".into()));
            return Ok(());
        }
        let Some(binary) = find_core_binary() else {
            self.set_state(
                "missing",
                Some("未找到 core-daemon：请先构建 core/bin/core-daemon，或设置 WX_TODO_CORE_BIN 指定路径".into()),
            );
            return Ok(());
        };
        if let Err(err) = std::fs::create_dir_all(home) {
            let message = format!("无法创建数据目录：{err}");
            self.set_state("error", Some(message.clone()));
            return Err(message);
        }

        let child = match Command::new(&binary)
            .env("WX_TODO_HOME", home)
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
        {
            Ok(child) => child,
            Err(err) => {
                let message = format!("启动 core-daemon 失败：{err}");
                self.set_state("error", Some(message.clone()));
                return Err(message);
            }
        };

        if let Ok(mut inner) = self.inner.lock() {
            inner.child = Some(child);
            inner.spawned_by_us = true;
            inner.binary = Some(binary);
            inner.state = "starting".to_string();
            inner.last_error = None;
        }

        // Poll readiness in the background so the UI thread never blocks.
        let state = self.clone();
        let socket = socket.to_path_buf();
        std::thread::spawn(move || {
            let deadline = Instant::now() + Duration::from_secs(6);
            while Instant::now() < deadline {
                let exited = {
                    let mut inner = match state.inner.lock() {
                        Ok(inner) => inner,
                        Err(_) => return,
                    };
                    match inner.child.as_mut() {
                        Some(child) => match child.try_wait() {
                            Ok(Some(_)) => {
                                // Atomically drop the handle and ownership so a
                                // reused PID can never be signalled on shutdown.
                                inner.child = None;
                                inner.spawned_by_us = false;
                                inner.state = "stopped".to_string();
                                inner.last_error = Some("core-daemon 启动后立即退出".into());
                                true
                            }
                            Ok(None) => false,
                            Err(_) => false,
                        },
                        None => {
                            inner.spawned_by_us = false;
                            true
                        }
                    }
                };
                if exited {
                    return;
                }
                if socket_is_reachable(&socket) {
                    state.set_state("running", None);
                    return;
                }
                std::thread::sleep(Duration::from_millis(150));
            }
            if socket_is_reachable(&socket) {
                state.set_state("running", None);
            } else {
                state.set_state("slow", Some("core-daemon 已启动但 socket 尚未就绪".into()));
            }
        });
        Ok(())
    }

    /// Reap an exited child and return the current sidecar state label.
    pub fn label(&self, socket_reachable: bool) -> String {
        let mut inner = match self.inner.lock() {
            Ok(inner) => inner,
            Err(_) => return "unknown".to_string(),
        };
        if let Some(child) = inner.child.as_mut() {
            match child.try_wait() {
                Ok(Some(status)) => {
                    inner.child = None;
                    inner.spawned_by_us = false;
                    inner.state = "stopped".to_string();
                    inner.last_error = Some(format!("core-daemon 已退出（{status}）"));
                }
                Ok(None) => {
                    if socket_reachable && inner.state != "running" {
                        inner.state = "running".to_string();
                    }
                }
                Err(_) => {}
            }
        } else {
            inner.spawned_by_us = false;
        }
        if socket_reachable {
            if inner.spawned_by_us {
                "running".to_string()
            } else {
                "external".to_string()
            }
        } else if inner.state == "running" || inner.state == "external" {
            "stopped".to_string()
        } else {
            inner.state.clone()
        }
    }

    pub fn last_error(&self) -> Option<String> {
        self.snapshot().2
    }

    /// Stop a daemon we spawned ourselves. Never touches externally started ones.
    /// Clears ownership atomically, verifies the child is still alive before
    /// signalling (never signals a reused PID), sends SIGTERM first so
    /// `core-daemon` can flush WAL and unlink `core.sock`, and falls back to
    /// SIGKILL after a bounded wait.
    pub fn stop(&self) {
        if let Ok(mut inner) = self.inner.lock() {
            let owned = if inner.spawned_by_us { inner.child.take() } else { None };
            inner.spawned_by_us = false;
            inner.state = "stopped".to_string();
            if let Some(mut child) = owned {
                // Only signal when the OS confirms the child is still running.
                let still_alive = matches!(child.try_wait(), Ok(None));
                if still_alive {
                    #[cfg(unix)]
                    {
                        let pid = child.id().to_string();
                        let _ = Command::new("/bin/kill")
                            .args(["-TERM", &pid])
                            .stdin(Stdio::null())
                            .stdout(Stdio::null())
                            .stderr(Stdio::null())
                            .status();
                        let deadline = Instant::now() + Duration::from_secs(2);
                        let mut exited = false;
                        while Instant::now() < deadline {
                            match child.try_wait() {
                                Ok(Some(_)) => {
                                    exited = true;
                                    break;
                                }
                                Ok(None) => std::thread::sleep(Duration::from_millis(50)),
                                Err(_) => break,
                            }
                        }
                        if !exited {
                            let _ = child.kill();
                            let _ = child.wait();
                        }
                    }
                    #[cfg(not(unix))]
                    {
                        let _ = child.kill();
                        let _ = child.wait();
                    }
                }
            }
        }
    }
}

impl Default for SidecarState {
    fn default() -> Self {
        Self::new()
    }
}

fn env_flag(name: &str) -> bool {
    match std::env::var(name) {
        Ok(value) => matches!(value.trim().to_ascii_lowercase().as_str(), "1" | "true" | "yes" | "on"),
        Err(_) => false,
    }
}

fn is_executable(path: &Path) -> bool {
    use std::os::unix::fs::PermissionsExt;
    std::fs::metadata(path)
        .map(|meta| meta.is_file() && meta.permissions().mode() & 0o111 != 0)
        .unwrap_or(false)
}

/// True when `path` resolves (following symlinks) to a regular file the current
/// user may execute. Uses POSIX `access(X_OK)` so owner/group/other bits and
/// ACLs are evaluated exactly as the OS would at exec time.
pub fn is_executable_file(path: &Path) -> bool {
    let Ok(meta) = std::fs::metadata(path) else {
        return false;
    };
    if !meta.is_file() {
        return false;
    }
    #[cfg(unix)]
    {
        use std::ffi::CString;
        use std::os::raw::{c_char, c_int};
        use std::os::unix::ffi::OsStrExt;

        extern "C" {
            fn access(path: *const c_char, amode: c_int) -> c_int;
        }
        const X_OK: c_int = 1;

        let Ok(c_path) = CString::new(path.as_os_str().as_bytes()) else {
            return false;
        };
        // SAFETY: `c_path` is a valid NUL-terminated C string and `access` does
        // not retain the pointer or mutate state.
        unsafe { access(c_path.as_ptr(), X_OK) == 0 }
    }
    #[cfg(not(unix))]
    {
        true
    }
}

fn has_forbidden_path_chars(value: &str) -> bool {
    value
        .chars()
        .any(|ch| matches!(ch, '\u{0000}'..='\u{001f}' | '\u{007f}' | '\u{2028}' | '\u{2029}'))
}

fn lexical_clean(path: &Path) -> PathBuf {
    use std::path::Component;
    let mut out = PathBuf::new();
    let mut rooted = false;
    for component in path.components() {
        match component {
            Component::Prefix(prefix) => out.push(prefix.as_os_str()),
            Component::RootDir => {
                out.push(component.as_os_str());
                rooted = true;
            }
            Component::CurDir => {}
            Component::ParentDir => {
                if !out.pop() && !rooted {
                    out.push("..");
                }
            }
            Component::Normal(part) => out.push(part),
        }
    }
    out
}

/// Lossless absolute UTF-8 path with `.`/`..` resolved lexically (symlinks are
/// deliberately NOT resolved so bundle paths stay stable across upgrades).
/// Rejects non-UTF-8 paths and control/line-separator characters.
pub fn to_stable_utf8_abs(path: &Path) -> Option<String> {
    let absolute = if path.is_absolute() {
        path.to_path_buf()
    } else {
        std::env::current_dir().ok()?.join(path)
    };
    let cleaned = lexical_clean(&absolute);
    let text = cleaned.to_str()?;
    if text.is_empty() || has_forbidden_path_chars(text) {
        return None;
    }
    Some(text.to_string())
}

fn target_triple() -> &'static str {
    if cfg!(all(target_os = "macos", target_arch = "aarch64")) {
        "aarch64-apple-darwin"
    } else if cfg!(all(target_os = "macos", target_arch = "x86_64")) {
        "x86_64-apple-darwin"
    } else if cfg!(all(target_os = "macos", target_arch = "x86")) {
        "i686-apple-darwin"
    } else if cfg!(all(target_os = "linux", target_arch = "x86_64")) {
        "x86_64-unknown-linux-gnu"
    } else if cfg!(all(target_os = "linux", target_arch = "aarch64")) {
        "aarch64-unknown-linux-gnu"
    } else {
        "unknown"
    }
}

pub fn socket_is_reachable(socket: &Path) -> bool {
    std::os::unix::net::UnixStream::connect(socket).is_ok()
}

/// Ordered candidate paths for the Go core daemon binary.
pub fn candidate_core_binaries() -> Vec<PathBuf> {
    let mut candidates = Vec::new();
    if let Ok(explicit) = std::env::var("WX_TODO_CORE_BIN") {
        let trimmed = explicit.trim();
        if !trimmed.is_empty() {
            candidates.push(PathBuf::from(trimmed));
            return candidates;
        }
    }
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            // Bundled sidecar next to the main executable.
            candidates.push(dir.join("core-daemon"));
            if let Some(contents) = dir.parent() {
                candidates.push(contents.join("Resources").join("core-daemon"));
                candidates.push(contents.join("MacOS").join("core-daemon"));
            }
            // Repo checkout: walk ancestors looking for core/bin/core-daemon.
            let mut cursor = dir;
            for _ in 0..6 {
                candidates.push(cursor.join("core").join("bin").join("core-daemon"));
                match cursor.parent() {
                    Some(parent) if parent != cursor => cursor = parent,
                    _ => break,
                }
            }
        }
    }
    let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
    candidates.push(manifest_dir.join("..").join("..").join("core").join("bin").join("core-daemon"));
    candidates.push(manifest_dir.join("binaries").join("core-daemon"));
    candidates
}

pub fn find_core_binary() -> Option<PathBuf> {
    for candidate in candidate_core_binaries() {
        if let Ok(resolved) = std::fs::canonicalize(&candidate) {
            if is_executable(&resolved) {
                return Some(resolved);
            }
        }
    }
    None
}

/// Ordered candidate paths for the bundled standalone MCP server binary.
///
/// Repo-checkout fallbacks are compiled in only for debug builds (`cargo test`
/// / `pnpm tauri dev`) so release bundles never reach outside the `.app`.
pub fn candidate_mcp_binaries() -> Vec<PathBuf> {
    let mut candidates = Vec::new();
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            // Bundled sidecar next to the main executable.
            candidates.push(dir.join("wx-todo-mcp"));
            if let Some(contents) = dir.parent() {
                candidates.push(contents.join("MacOS").join("wx-todo-mcp"));
                candidates.push(contents.join("Resources").join("wx-todo-mcp"));
            }
            if cfg!(debug_assertions) {
                // Repo checkout: walk ancestors looking for mcp-server/bin/wx-todo-mcp.
                let mut cursor = dir;
                for _ in 0..6 {
                    candidates.push(cursor.join("mcp-server").join("bin").join("wx-todo-mcp"));
                    match cursor.parent() {
                        Some(parent) if parent != cursor => cursor = parent,
                        _ => break,
                    }
                }
            }
        }
    }
    if cfg!(debug_assertions) {
        let manifest_dir = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
        candidates.push(
            manifest_dir
                .join("..")
                .join("..")
                .join("mcp-server")
                .join("bin")
                .join("wx-todo-mcp"),
        );
        candidates.push(
            manifest_dir
                .join("binaries")
                .join(format!("wx-todo-mcp-{}", target_triple())),
        );
        candidates.push(manifest_dir.join("binaries").join("wx-todo-mcp"));
    }
    candidates
}

/// Serializes env-mutating tests across `sidecar` and `uds` test modules.
#[cfg(test)]
pub(crate) static TEST_ENV_LOCK: std::sync::Mutex<()> = std::sync::Mutex::new(());

fn same_file_identity(a: &Path, b: &Path) -> bool {
    let (Ok(meta_a), Ok(meta_b)) = (std::fs::metadata(a), std::fs::metadata(b)) else {
        return false;
    };
    if !meta_a.is_file() || !meta_b.is_file() {
        return false;
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        meta_a.dev() == meta_b.dev() && meta_a.ino() == meta_b.ino()
    }
    #[cfg(not(unix))]
    {
        meta_a.len() == meta_b.len()
    }
}

fn validated_mcp_binary(path: &Path) -> Option<String> {
    if !is_executable_file(path) {
        return None;
    }
    // A purely lexical clean can diverge from OS path resolution when a
    // symlink is followed by `..` (`link/../bin` resolves through the link
    // target). Only accept the clean path when it resolves to the same file.
    if let Some(cleaned) = to_stable_utf8_abs(path) {
        let cleaned_path = Path::new(&cleaned);
        if is_executable_file(cleaned_path) && same_file_identity(path, cleaned_path) {
            return Some(cleaned);
        }
    }
    // Fall back to the canonicalized target (still lossless UTF-8 + safe).
    let canonical = std::fs::canonicalize(path).ok()?;
    if !is_executable_file(&canonical) {
        return None;
    }
    to_stable_utf8_abs(&canonical)
}

/// Resolve the lossless absolute path of `wx-todo-mcp` for the Settings AI
/// setup prompt. An explicit `WX_TODO_MCP_BIN` is authoritative: if it is set
/// but invalid (including whitespace-only), this returns `None` instead of
/// silently falling back.
pub fn find_mcp_binary() -> Option<String> {
    if let Some(raw) = std::env::var_os("WX_TODO_MCP_BIN") {
        if !raw.is_empty() {
            return validated_mcp_binary(&PathBuf::from(&raw));
        }
    }
    for candidate in candidate_mcp_binaries() {
        if let Some(resolved) = validated_mcp_binary(&candidate) {
            return Some(resolved);
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::ffi::{OsStr, OsString};
    use std::os::unix::ffi::OsStringExt;
    use std::os::unix::fs::PermissionsExt;
    use std::os::unix::net::UnixListener;
    use std::sync::MutexGuard;

    fn lock_mcp_env() -> MutexGuard<'static, ()> {
        TEST_ENV_LOCK.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    struct EnvGuard {
        name: &'static str,
        previous: Option<OsString>,
    }

    impl EnvGuard {
        fn set(name: &'static str, value: impl AsRef<OsStr>) -> Self {
            let previous = std::env::var_os(name);
            std::env::set_var(name, value);
            Self { name, previous }
        }
    }

    impl Drop for EnvGuard {
        fn drop(&mut self) {
            match self.previous.take() {
                Some(value) => std::env::set_var(self.name, value),
                None => std::env::remove_var(self.name),
            }
        }
    }

    fn write_executable(path: &Path) {
        std::fs::write(path, b"#!/bin/sh\nexit 0\n").unwrap();
        let mut perms = std::fs::metadata(path).unwrap().permissions();
        perms.set_mode(0o755);
        std::fs::set_permissions(path, perms).unwrap();
    }

    #[test]
    fn detects_reachable_socket() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("core.sock");
        assert!(!socket_is_reachable(&sock));
        let _listener = UnixListener::bind(&sock).unwrap();
        assert!(socket_is_reachable(&sock));
    }

    #[test]
    fn external_daemon_is_detected_without_spawning() {
        let dir = tempfile::tempdir().unwrap();
        let sock = dir.path().join("core.sock");
        let _listener = UnixListener::bind(&sock).unwrap();
        let state = SidecarState::new();
        assert_eq!(state.label(false), "unknown");
        state.ensure_started(dir.path(), &sock).expect("ensure_started");
        assert_eq!(state.label(true), "external");
        // stop() must never kill an externally owned daemon.
        state.stop();
        assert_eq!(state.label(true), "external");
    }

    #[test]
    fn executable_detection_requires_exec_bit() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("core-daemon");
        std::fs::write(&file, b"#!/bin/sh\n").unwrap();
        assert!(!is_executable(&file));
        let mut perms = std::fs::metadata(&file).unwrap().permissions();
        perms.set_mode(0o755);
        std::fs::set_permissions(&file, perms).unwrap();
        assert!(is_executable(&file));
        assert!(!is_executable(dir.path()));
    }

    #[test]
    fn candidates_cover_bundle_and_repo_layouts() {
        let candidates = candidate_core_binaries();
        assert!(!candidates.is_empty());
        assert!(candidates.iter().any(|p| p.ends_with("core-daemon")));
        assert!(candidates.iter().any(|p| p.to_string_lossy().contains("core/bin/core-daemon")));
        let mcp_candidates = candidate_mcp_binaries();
        assert!(!mcp_candidates.is_empty());
        assert!(mcp_candidates.iter().any(|p| p.ends_with("wx-todo-mcp")));
        if cfg!(debug_assertions) {
            assert!(mcp_candidates
                .iter()
                .any(|p| p.to_string_lossy().contains("mcp-server/bin/wx-todo-mcp")));
            assert!(mcp_candidates
                .iter()
                .any(|p| p.to_string_lossy().contains("binaries/wx-todo-mcp")));
        }
    }

    #[test]
    fn explicit_mcp_bin_is_authoritative_and_never_falls_back() {
        let _lock = lock_mcp_env();
        let dir = tempfile::tempdir().unwrap();
        let valid = dir.path().join("wx-todo-mcp");
        write_executable(&valid);

        // A decoy sidecar beside the test executable proves an invalid explicit
        // path returns None instead of silently falling back to candidates.
        let exe_dir = std::env::current_exe().unwrap().parent().unwrap().to_path_buf();
        let decoy = exe_dir.join("wx-todo-mcp");
        let created_decoy = if !decoy.exists() {
            write_executable(&decoy);
            true
        } else {
            false
        };
        let _decoy_cleanup = DecoyGuard { path: decoy.clone(), remove: created_decoy };

        let _env = EnvGuard::set("WX_TODO_MCP_BIN", &valid);
        assert_eq!(find_mcp_binary().as_deref(), valid.to_str());

        let non_exec = dir.path().join("not-exec");
        std::fs::write(&non_exec, b"plain file").unwrap();
        std::env::set_var("WX_TODO_MCP_BIN", &non_exec);
        assert_eq!(find_mcp_binary(), None, "non-executable explicit path must not fall back");

        std::env::set_var("WX_TODO_MCP_BIN", dir.path());
        assert_eq!(find_mcp_binary(), None, "directory explicit path must not fall back");

        std::env::set_var("WX_TODO_MCP_BIN", dir.path().join("missing"));
        assert_eq!(find_mcp_binary(), None, "missing explicit path must not fall back");

        std::env::set_var("WX_TODO_MCP_BIN", "   ");
        assert_eq!(
            find_mcp_binary(),
            None,
            "whitespace-only explicit override is invalid and must not fall back"
        );
    }

    struct DecoyGuard {
        path: PathBuf,
        remove: bool,
    }

    impl Drop for DecoyGuard {
        fn drop(&mut self) {
            if self.remove {
                let _ = std::fs::remove_file(&self.path);
            }
        }
    }

    #[test]
    fn explicit_mcp_bin_keeps_symlink_path_and_cleans_lexically() {
        let _lock = lock_mcp_env();
        let dir = tempfile::tempdir().unwrap();
        let real_dir = dir.path().join("real");
        let link_dir = dir.path().join("link");
        std::fs::create_dir_all(&real_dir).unwrap();
        std::fs::create_dir_all(&link_dir).unwrap();
        let real_bin = real_dir.join("wx-todo-mcp");
        write_executable(&real_bin);
        let link_bin = link_dir.join("wx-todo-mcp");
        std::os::unix::fs::symlink(&real_bin, &link_bin).unwrap();

        let _env = EnvGuard::set("WX_TODO_MCP_BIN", &link_bin);
        assert_eq!(
            find_mcp_binary().as_deref(),
            link_bin.to_str(),
            "symlink path must be preserved (not canonicalized) for bundle stability"
        );

        // Lexical cleaning does not resolve symlinks and collapses ./ and /..
        let nested = dir.path().join("a").join(".").join("sub").join("..").join("wx-todo-mcp");
        let expected = dir.path().join("a").join("wx-todo-mcp");
        assert_eq!(to_stable_utf8_abs(&nested).as_deref(), expected.to_str());
        assert_eq!(
            to_stable_utf8_abs(Path::new("/../tmp/./x")).as_deref(),
            Some("/tmp/x")
        );
    }

    #[test]
    fn explicit_mcp_bin_symlink_parent_traversal_falls_back_to_canonical_identity() {
        let _lock = lock_mcp_env();
        let dir = tempfile::tempdir().unwrap();
        let target = dir.path().join("target");
        let target_sub = target.join("sub");
        let target_bin_dir = target.join("bin");
        let links_dir = dir.path().join("links");
        std::fs::create_dir_all(&target_sub).unwrap();
        std::fs::create_dir_all(&target_bin_dir).unwrap();
        std::fs::create_dir_all(&links_dir).unwrap();
        let real_bin = target_bin_dir.join("wx-todo-mcp");
        write_executable(&real_bin);
        // `links/link` points at `target/sub`, so `links/link/../bin` resolves
        // through the symlink target to `target/bin` (NOT `links/bin`).
        let link = links_dir.join("link");
        std::os::unix::fs::symlink(&target_sub, &link).unwrap();

        // Decoy at the lexical-clean location to prove identity verification
        // (not mere existence/executability) drives the fallback.
        let decoy_dir = links_dir.join("bin");
        std::fs::create_dir_all(&decoy_dir).unwrap();
        write_executable(&decoy_dir.join("wx-todo-mcp"));

        let traversed = link.join("..").join("bin").join("wx-todo-mcp");
        let canonical = std::fs::canonicalize(&traversed).unwrap();
        assert_eq!(
            canonical.file_name().and_then(|name| name.to_str()),
            Some("wx-todo-mcp")
        );
        assert_ne!(
            canonical,
            std::fs::canonicalize(decoy_dir.join("wx-todo-mcp")).unwrap()
        );

        let _env = EnvGuard::set("WX_TODO_MCP_BIN", &traversed);
        assert_eq!(
            find_mcp_binary().as_deref(),
            canonical.to_str(),
            "symlink + `..` must resolve to the real target, never the lexical decoy"
        );
    }

    #[test]
    fn stable_utf8_abs_rejects_non_utf8_and_control_chars() {
        assert_eq!(to_stable_utf8_abs(Path::new("/tmp/\u{2028}x")), None);
        assert_eq!(to_stable_utf8_abs(Path::new("/tmp/a\nb")), None);
        assert_eq!(to_stable_utf8_abs(Path::new("/tmp/a\u{7f}b")), None);
        let non_utf8 = OsString::from_vec(b"/tmp/bad-\xff-path".to_vec());
        assert_eq!(to_stable_utf8_abs(Path::new(&non_utf8)), None);

        let _lock = lock_mcp_env();
        let dir = tempfile::tempdir().unwrap();
        let mut raw = dir.path().as_os_str().to_os_string().into_vec();
        raw.extend_from_slice(b"/wx-todo-mcp-\xff");
        let bad_path = PathBuf::from(OsString::from_vec(raw));
        // APFS refuses to create non-UTF-8 filenames, so validate the env path
        // itself: find_mcp_binary must reject it without falling back.
        let _env = EnvGuard::set("WX_TODO_MCP_BIN", &bad_path);
        assert_eq!(find_mcp_binary(), None, "non-UTF-8 explicit path must be rejected");
    }

    fn exited_child() -> Child {
        let mut child = Command::new("/bin/sh")
            .args(["-c", "exit 0"])
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .unwrap();
        let deadline = Instant::now() + Duration::from_secs(2);
        loop {
            match child.try_wait() {
                Ok(Some(_)) => return child,
                _ if Instant::now() < deadline => std::thread::sleep(Duration::from_millis(10)),
                _ => return child,
            }
        }
    }

    #[test]
    fn label_reaps_early_exit_and_clears_ownership() {
        let state = SidecarState::new();
        {
            let mut inner = state.inner.lock().unwrap();
            inner.child = Some(exited_child());
            inner.spawned_by_us = true;
            inner.state = "running".to_string();
        }
        assert_eq!(state.label(false), "stopped");
        let inner = state.inner.lock().unwrap();
        assert!(inner.child.is_none());
        assert!(!inner.spawned_by_us);
        assert_eq!(inner.state, "stopped");
    }

    #[test]
    fn stop_clears_flags_for_already_exited_child() {
        let state = SidecarState::new();
        {
            let mut inner = state.inner.lock().unwrap();
            inner.child = Some(exited_child());
            inner.spawned_by_us = true;
            inner.state = "running".to_string();
        }
        state.stop();
        let inner = state.inner.lock().unwrap();
        assert!(inner.child.is_none());
        assert!(!inner.spawned_by_us);
        assert_eq!(inner.state, "stopped");
    }
}
