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

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt;
    use std::os::unix::net::UnixListener;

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
