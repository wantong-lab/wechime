package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wx-todo-studio/core/internal/store"
)

func TestV17DaemonVersion(t *testing.T) {
	if version != "1.7.0" {
		t.Fatalf("version = %q, want 1.7.0", version)
	}
}

func TestV17DaemonStartupAndShutdownSourceOrdering(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	listen := strings.Index(text, "srv.Listen()")
	failInterrupted := strings.Index(text, "st.FailInterruptedSyncRuns(")
	if listen < 0 || failInterrupted < 0 || listen > failInterrupted {
		t.Fatalf("srv.Listen() must precede FailInterruptedSyncRuns(): listen=%d fail=%d", listen, failInterrupted)
	}
	orchShutdown := strings.Index(text, "orch.Shutdown(")
	srvShutdown := strings.Index(text, "srv.Shutdown(")
	if orchShutdown < 0 || srvShutdown < 0 || orchShutdown > srvShutdown {
		t.Fatalf("orch.Shutdown must precede srv.Shutdown to hold socket lock: orch=%d srv=%d", orchShutdown, srvShutdown)
	}
}

// TestV17DaemonChildHelper is re-executed in a subprocess by the socket lock
// integration test below.
func TestV17DaemonChildHelper(t *testing.T) {
	if os.Getenv("V17_DAEMON_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	os.Args = []string{"core-daemon", "--home", os.Getenv("V17_DAEMON_HOME")}
	os.Exit(run())
}

func TestV17DaemonSocketLockBeforeInterruptedRunCleanup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "wxv17d-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"sync_enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	newChild := func() (*exec.Cmd, *bytes.Buffer) {
		cmd := exec.Command(exe, "-test.run=^TestV17DaemonChildHelper$")
		cmd.Env = append(os.Environ(),
			"V17_DAEMON_CHILD=1",
			"V17_DAEMON_HOME="+root,
			"WX_TODO_SECRET_BACKEND=memory",
		)
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		return cmd, &buf
	}

	child1, out1 := newChild()
	if err := child1.Start(); err != nil {
		t.Fatalf("start daemon 1: %v", err)
	}
	waited := false
	stopChild := func(sig os.Signal) error {
		if child1.Process == nil {
			return nil
		}
		_ = child1.Process.Signal(sig)
		done := make(chan error, 1)
		go func() { done <- child1.Wait() }()
		select {
		case err := <-done:
			waited = true
			return err
		case <-time.After(8 * time.Second):
			_ = child1.Process.Kill()
			<-done
			waited = true
			return nil
		}
	}
	t.Cleanup(func() {
		if !waited {
			_ = stopChild(syscall.SIGKILL)
		}
	})

	sock := filepath.Join(root, "core.sock")
	deadline := time.Now().Add(8 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if conn, derr := net.DialTimeout("unix", sock, 100*time.Millisecond); derr == nil {
			_ = conn.Close()
			ready = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("daemon 1 did not listen on socket: %s", out1.String())
	}

	// Seed a running sync run while the first daemon is alive.
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(root, "app.db"))
	if err != nil {
		t.Fatalf("open store while daemon 1 runs: %v", err)
	}
	seeded, err := st.CreateSyncRun(ctx, store.SyncRun{ID: "v17-running-seeded", Mode: "incremental", Status: "running"})
	if err != nil {
		_ = st.Close()
		t.Fatalf("seed running sync run: %v", err)
	}
	_ = st.Close()

	// Starting a second daemon against the same home must fail the exclusive
	// socket lock BEFORE FailInterruptedSyncRuns can rewrite the seeded row.
	child2, out2 := newChild()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel2()
	child2 = exec.CommandContext(ctx2, exe, "-test.run=^TestV17DaemonChildHelper$")
	child2.Env = append(os.Environ(),
		"V17_DAEMON_CHILD=1",
		"V17_DAEMON_HOME="+root,
		"WX_TODO_SECRET_BACKEND=memory",
	)
	child2.Stdout = out2
	child2.Stderr = out2
	if err := child2.Run(); err == nil {
		t.Fatalf("second daemon unexpectedly started/exit 0; output=%s", out2.String())
	}
	if ctx2.Err() != nil {
		t.Fatalf("second daemon did not exit promptly: %v output=%s", ctx2.Err(), out2.String())
	}

	st2, err := store.Open(ctx, filepath.Join(root, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.GetSyncRun(ctx, seeded.ID)
	_ = st2.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "running" {
		t.Fatalf("second instance mutated seeded running run before acquiring socket lock: status=%q", got.Status)
	}

	// First daemon shuts down cleanly on SIGTERM and releases the socket.
	if err := stopChild(syscall.SIGTERM); err != nil {
		t.Fatalf("daemon 1 shutdown exit err=%v output=%s", err, out1.String())
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket left behind after daemon shutdown: %v", err)
	}
}
