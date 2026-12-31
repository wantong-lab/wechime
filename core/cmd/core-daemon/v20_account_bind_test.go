package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/wechat"
)

func v20WriteAccountFixture(t *testing.T, root, folder string, size int) {
	t.Helper()
	contactDir := filepath.Join(root, folder, "db_storage", "contact")
	if err := os.MkdirAll(contactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contactDir, "contact.db"), bytes.Repeat([]byte{0x5a}, size), 0o600); err != nil {
		t.Fatal(err)
	}
}

func v20NewWeChatService(t *testing.T, root string) *wechat.Service {
	t.Helper()
	svc := wechat.NewService(wechat.ServiceOptions{
		WeChatRoot:    root,
		DecryptedRoot: t.TempDir(),
		SnapshotRoot:  t.TempDir(),
	})
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func v20NewConfigManager(t *testing.T, wechatAccount string) (*config.Manager, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	raw, err := json.Marshal(map[string]string{"wechat_account": wechatAccount})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := config.NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	return mgr, path
}

func v20LoadWeChatAccount(t *testing.T, path string) string {
	t.Helper()
	mgr, err := config.NewManager(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	return mgr.Current().WeChatAccount
}

func v20TestLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

type v20SpyConfigManager struct {
	inner        *config.Manager
	currentCalls int
	updateCalls  int
}

func (s *v20SpyConfigManager) Current() config.Config {
	s.currentCalls++
	return s.inner.Current()
}

func (s *v20SpyConfigManager) Update(fn func(*config.Config) error) (config.Config, error) {
	s.updateCalls++
	return s.inner.Update(fn)
}

type v20SpyWeChatService struct {
	inner *wechat.Service
	calls int
}

func (s *v20SpyWeChatService) AccountsContext(ctx context.Context) ([]wechat.Account, error) {
	s.calls++
	return s.inner.AccountsContext(ctx)
}

type v20ConcurrentSetConfigManager struct {
	inner   *config.Manager
	updates int
}

func (s *v20ConcurrentSetConfigManager) Current() config.Config {
	cfg := s.inner.Current()
	cfg.WeChatAccount = ""
	return cfg
}

func (s *v20ConcurrentSetConfigManager) Update(fn func(*config.Config) error) (config.Config, error) {
	s.updates++
	// Simulate a concurrent config write landing before the callback re-check.
	if _, err := s.inner.Update(func(c *config.Config) error {
		c.WeChatAccount = "wxid_concurrent_explicit"
		return nil
	}); err != nil {
		return config.Config{}, err
	}
	return s.inner.Update(fn)
}

type v20StubDiscoverer struct {
	accounts []wechat.Account
	err      error
}

func (s v20StubDiscoverer) AccountsContext(context.Context) ([]wechat.Account, error) {
	return s.accounts, s.err
}

type v20StubConfigManager struct {
	cfg config.Config
	err error
}

func (m *v20StubConfigManager) Current() config.Config { return m.cfg }

func (m *v20StubConfigManager) Update(fn func(*config.Config) error) (config.Config, error) {
	if m.err != nil {
		return config.Config{}, m.err
	}
	next := m.cfg
	if err := fn(&next); err != nil {
		return config.Config{}, err
	}
	m.cfg = next
	return next, nil
}

func TestV20BindUniqueWeChatAccountSingleAccount(t *testing.T) {
	root := t.TempDir()
	v20WriteAccountFixture(t, root, "wxid_auto_bind_single_1a2b", 128)
	svc := v20NewWeChatService(t, root)
	mgr, cfgPath := v20NewConfigManager(t, "")
	var logs bytes.Buffer

	if !bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs)) {
		t.Fatal("expected unique account bind to persist")
	}

	const want = "wxid_auto_bind_single"
	if got := mgr.Current().WeChatAccount; got != want {
		t.Fatalf("WeChatAccount = %q, want %q", got, want)
	}
	if got := v20LoadWeChatAccount(t, cfgPath); got != want {
		t.Fatalf("persisted WeChatAccount = %q, want %q", got, want)
	}
}

func TestV20BindUniqueWeChatAccountMultipleAccountsDoesNotGuessLargest(t *testing.T) {
	root := t.TempDir()
	v20WriteAccountFixture(t, root, "wxid_small_acct_aaaa", 16)
	v20WriteAccountFixture(t, root, "wxid_large_acct_bbbb", 4096)
	svc := v20NewWeChatService(t, root)

	accounts, err := svc.AccountsContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || accounts[0].Wxid != "wxid_large_acct" {
		t.Fatalf("fixture must discover the large account first, got %+v", accounts)
	}

	mgr, cfgPath := v20NewConfigManager(t, "")
	if bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&bytes.Buffer{})) {
		t.Fatal("must not bind on multi-account host")
	}

	if got := mgr.Current().WeChatAccount; got != "" {
		t.Fatalf("WeChatAccount = %q, want empty on multi-account host", got)
	}
	if got := v20LoadWeChatAccount(t, cfgPath); got != "" {
		t.Fatalf("persisted WeChatAccount = %q, want empty on multi-account host", got)
	}
}

func TestV20BindUniqueWeChatAccountNoAccounts(t *testing.T) {
	root := t.TempDir()
	svc := v20NewWeChatService(t, root)
	mgr, cfgPath := v20NewConfigManager(t, "")
	var logs bytes.Buffer

	if bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs)) {
		t.Fatal("must not bind with zero accounts")
	}

	if got := mgr.Current().WeChatAccount; got != "" {
		t.Fatalf("WeChatAccount = %q, want empty with zero accounts", got)
	}
	if got := v20LoadWeChatAccount(t, cfgPath); got != "" {
		t.Fatalf("persisted WeChatAccount = %q, want empty with zero accounts", got)
	}
	if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("zero accounts should not log warnings or errors: %s", logs.String())
	}
}

func TestV20BindUniqueWeChatAccountKeepsExplicitAccount(t *testing.T) {
	root := t.TempDir()
	v20WriteAccountFixture(t, root, "wxid_local_other_1a2b", 128)
	svc := &v20SpyWeChatService{inner: v20NewWeChatService(t, root)}
	innerMgr, cfgPath := v20NewConfigManager(t, "wxid_explicit_account")
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	mgr := &v20SpyConfigManager{inner: innerMgr}
	var logs bytes.Buffer

	if bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs)) {
		t.Fatal("must not bind when explicit account is configured")
	}

	if got := innerMgr.Current().WeChatAccount; got != "wxid_explicit_account" {
		t.Fatalf("WeChatAccount = %q, want explicit value preserved", got)
	}
	if mgr.currentCalls < 1 {
		t.Fatal("expected Current() to read the explicit config")
	}
	if mgr.updateCalls != 0 {
		t.Fatalf("Update calls = %d, want 0 for explicit account", mgr.updateCalls)
	}
	if svc.calls != 0 {
		t.Fatalf("AccountsContext calls = %d, want 0 for explicit account", svc.calls)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("config file changed for explicit account:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestV20BindUniqueWeChatAccountRechecksConfigInsideUpdate(t *testing.T) {
	root := t.TempDir()
	v20WriteAccountFixture(t, root, "wxid_auto_bind_single_1a2b", 128)
	svc := v20NewWeChatService(t, root)
	innerMgr, cfgPath := v20NewConfigManager(t, "")
	mgr := &v20ConcurrentSetConfigManager{inner: innerMgr}
	var logs bytes.Buffer

	if bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs)) {
		t.Fatal("must not overwrite a concurrently configured account")
	}

	if mgr.updates != 1 {
		t.Fatalf("Update calls = %d, want 1", mgr.updates)
	}
	if got := innerMgr.Current().WeChatAccount; got != "wxid_concurrent_explicit" {
		t.Fatalf("WeChatAccount = %q, want concurrent explicit value preserved", got)
	}
	if got := v20LoadWeChatAccount(t, cfgPath); got != "wxid_concurrent_explicit" {
		t.Fatalf("persisted WeChatAccount = %q, want concurrent explicit value preserved", got)
	}
	if strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("concurrently configured account must not log a bind failure: %s", logs.String())
	}
}

func TestV20BindUniqueWeChatAccountLogsNeverLeakWxidPaths(t *testing.T) {
	const secretPath = "/tmp/wxid_leak_secret_9z8y/db_storage/config.json"
	cases := []struct {
		name       string
		discoverer wechatAccountService
		cfgMgr     wechatAccountConfigManager
		reason     string
	}{
		{
			name:       "discover_failed",
			discoverer: v20StubDiscoverer{err: fmt.Errorf("read %s: %w", secretPath, os.ErrPermission)},
			cfgMgr:     &v20StubConfigManager{},
			reason:     "discover_failed",
		},
		{
			name:       "save_config_failed",
			discoverer: v20StubDiscoverer{accounts: []wechat.Account{{Wxid: "wxid_auto_bind_single"}}},
			cfgMgr:     &v20StubConfigManager{err: fmt.Errorf("write %s: %w", secretPath, os.ErrPermission)},
			reason:     "save_config_failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			if bindUniqueWeChatAccount(context.Background(), tc.cfgMgr, tc.discoverer, v20TestLogger(&logs)) {
				t.Fatal("expected bind to fail")
			}
			out := logs.String()
			if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "reason="+tc.reason) {
				t.Fatalf("missing redacted warn with reason %q: %s", tc.reason, out)
			}
			lower := strings.ToLower(out)
			for _, forbidden := range []string{"wxid", "xwechat", "permission denied"} {
				if strings.Contains(lower, forbidden) {
					t.Fatalf("bind failure log leaked %q: %s", forbidden, out)
				}
			}
			if strings.Contains(out, secretPath) {
				t.Fatalf("bind failure log leaked error path: %s", out)
			}
		})
	}
}

// TestV20DaemonChildHelper is re-executed in a subprocess by the daemon
// integration tests below.
func TestV20DaemonChildHelper(t *testing.T) {
	if os.Getenv("V20_DAEMON_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	switch os.Getenv("V20_BIND_CHILD_MODE") {
	case "slow":
		marker := os.Getenv("V20_BIND_MARKER")
		canceled := os.Getenv("V20_BIND_CANCELED")
		discoverAccountsForBind = func(ctx context.Context, _ wechatAccountService) ([]wechat.Account, error) {
			if marker != "" {
				_ = os.WriteFile(marker, []byte("started"), 0o600)
			}
			<-ctx.Done()
			if canceled != "" {
				_ = os.WriteFile(canceled, []byte(ctx.Err().Error()), 0o600)
			}
			return nil, ctx.Err()
		}
	case "slow-resolve":
		marker := os.Getenv("V20_RESOLVE_MARKER")
		canceled := os.Getenv("V20_RESOLVE_CANCELED")
		discoverAccountsForBind = func(context.Context, wechatAccountService) ([]wechat.Account, error) {
			return []wechat.Account{}, nil
		}
		resolveAccountForPrewarm = func(ctx context.Context, _ contactPrewarmService, _ string) (*wechat.Account, error) {
			status := "bounded"
			if _, ok := ctx.Deadline(); !ok {
				status = "unbounded"
			}
			if marker != "" {
				_ = os.WriteFile(marker, []byte(status), 0o600)
			}
			<-ctx.Done()
			if canceled != "" {
				_ = os.WriteFile(canceled, []byte(ctx.Err().Error()), 0o600)
			}
			return nil, ctx.Err()
		}
	case "controlled":
		marker := os.Getenv("V20_BIND_MARKER")
		release := os.Getenv("V20_BIND_RELEASE")
		discoverAccountsForBind = func(ctx context.Context, _ wechatAccountService) ([]wechat.Account, error) {
			if marker != "" {
				_ = os.WriteFile(marker, []byte("started"), 0o600)
			}
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				if release != "" {
					if _, err := os.Stat(release); err == nil {
						return []wechat.Account{{Wxid: "wxid_controlled_bind"}}, nil
					}
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-ticker.C:
				}
			}
		}
	}
	os.Args = []string{"core-daemon", "--home", os.Getenv("V20_DAEMON_HOME")}
	os.Exit(run())
}

func v20NewDaemonCmd(exe, home, wechatRoot string, extraEnv ...string) (*exec.Cmd, *bytes.Buffer) {
	cmd := exec.Command(exe, "-test.run=^TestV20DaemonChildHelper$")
	env := make([]string, 0, len(os.Environ())+6)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "WX_TODO_") ||
			strings.HasPrefix(kv, "WX_WECHAT_FILES_ROOT=") ||
			strings.HasPrefix(kv, "V20_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"V20_DAEMON_CHILD=1",
		"V20_DAEMON_HOME="+home,
		"WX_TODO_SECRET_BACKEND=memory",
		"WX_TODO_WECHAT_ROOT="+wechatRoot,
	)
	env = append(env, extraEnv...)
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	return cmd, &buf
}

type v20Child struct {
	cmd    *exec.Cmd
	out    *bytes.Buffer
	waited bool
}

func v20StartDaemon(t *testing.T, exe, home, wechatRoot string, extraEnv ...string) *v20Child {
	t.Helper()
	cmd, out := v20NewDaemonCmd(exe, home, wechatRoot, extraEnv...)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	c := &v20Child{cmd: cmd, out: out}
	t.Cleanup(func() {
		if c.waited || c.cmd.Process == nil {
			return
		}
		_ = c.cmd.Process.Kill()
		_ = c.cmd.Wait()
		c.waited = true
	})
	return c
}

func (c *v20Child) waitExit(timeout time.Duration) (bool, error) {
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()
	select {
	case err := <-done:
		c.waited = true
		return true, err
	case <-time.After(timeout):
		_ = c.cmd.Process.Kill()
		err := <-done
		c.waited = true
		return false, err
	}
}

func (c *v20Child) terminate(timeout time.Duration) (bool, error) {
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return false, err
	}
	return c.waitExit(timeout)
}

func v20WaitSocket(sock string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if conn, err := net.DialTimeout("unix", sock, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

func v20WaitFile(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func v20WaitFileText(path string, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(raw)) > 0 {
			return string(bytes.TrimSpace(raw)), true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return "", false
}

type v20SpyPrewarmService struct {
	resolveCalls   int
	resolveWxid    string
	resolveBounded bool
	warmCalls      int
	warmWxid       string
}

func (s *v20SpyPrewarmService) ResolveAccountContext(ctx context.Context, wxid string) (*wechat.Account, error) {
	s.resolveCalls++
	s.resolveWxid = wxid
	_, s.resolveBounded = ctx.Deadline()
	return &wechat.Account{Wxid: "wxid_prewarm_resolved"}, nil
}

func (s *v20SpyPrewarmService) WarmContactCache(_ context.Context, accountWxid string) bool {
	s.warmCalls++
	s.warmWxid = accountWxid
	return true
}

func TestV20WarmContactCacheSkipsCanceledContext(t *testing.T) {
	svc := &v20SpyPrewarmService{}
	mgr := &v20StubConfigManager{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	warmContactCache(ctx, mgr, svc)

	if svc.resolveCalls != 0 || svc.warmCalls != 0 {
		t.Fatalf("canceled context still scanned: resolve=%d warm=%d", svc.resolveCalls, svc.warmCalls)
	}
}

func TestV20WarmContactCacheUsesBoundedResolveContext(t *testing.T) {
	svc := &v20SpyPrewarmService{}
	mgr := &v20StubConfigManager{}

	warmContactCache(context.Background(), mgr, svc)

	if svc.resolveCalls != 1 || svc.resolveWxid != "" {
		t.Fatalf("resolve calls=%d wxid=%q, want one empty-account resolution", svc.resolveCalls, svc.resolveWxid)
	}
	if !svc.resolveBounded {
		t.Fatal("resolve context was not bounded")
	}
	if svc.warmCalls != 1 || svc.warmWxid != "wxid_prewarm_resolved" {
		t.Fatalf("warm calls=%d wxid=%q, want resolved account", svc.warmCalls, svc.warmWxid)
	}
}

func TestV20DaemonSecondInstanceDoesNotTouchLockedConfig(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "wxv20d-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	wechatRoot1 := filepath.Join(root, "wechat1")
	if err := os.MkdirAll(wechatRoot1, 0o700); err != nil {
		t.Fatal(err)
	}
	wechatRoot2 := filepath.Join(root, "wechat2")
	v20WriteAccountFixture(t, wechatRoot2, "wxid_second_instance_1a2b", 128)
	cfgPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"sync_enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	child1 := v20StartDaemon(t, exe, root, wechatRoot1)
	sock := filepath.Join(root, "core.sock")
	if !v20WaitSocket(sock, 8*time.Second) {
		t.Fatalf("daemon 1 did not listen on socket: %s", child1.out.String())
	}
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	// Daemon 2 points at a different single-account root while daemon 1 holds
	// the exclusive socket lock. It must exit without binding or rewriting a
	// stale config.json snapshot.
	child2 := v20StartDaemon(t, exe, root, wechatRoot2)
	exited, waitErr := child2.waitExit(6 * time.Second)
	if !exited {
		t.Fatalf("second daemon did not exit promptly: %s", child2.out.String())
	}
	if waitErr == nil {
		t.Fatalf("second daemon unexpectedly started/exit 0: %s", child2.out.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("second instance mutated config.json before exiting:\nbefore=%s\nafter=%s", before, after)
	}

	exited, stopErr := child1.terminate(8 * time.Second)
	if !exited || stopErr != nil {
		t.Fatalf("daemon 1 shutdown: exited=%v err=%v output=%s", exited, stopErr, child1.out.String())
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket left behind after daemon shutdown: %v", err)
	}
	afterStop, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, afterStop) {
		t.Fatalf("config.json changed after first daemon shutdown:\nbefore=%s\nafter=%s", before, afterStop)
	}
}

func TestV20DaemonSlowBindDoesNotBlockStartupOrGracefulShutdown(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "wxv20s-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	wechatRoot := filepath.Join(root, "wechat")
	if err := os.MkdirAll(wechatRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"sync_enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "bind-started")
	canceled := filepath.Join(root, "bind-canceled")
	child := v20StartDaemon(t, exe, root, wechatRoot,
		"V20_BIND_CHILD_MODE=slow",
		"V20_BIND_MARKER="+marker,
		"V20_BIND_CANCELED="+canceled,
	)

	if !v20WaitFile(marker, 5*time.Second) {
		t.Fatalf("slow bind goroutine did not start: %s", child.out.String())
	}
	// Bind may only begin after the exclusive socket lock is listening.
	sock := filepath.Join(root, "core.sock")
	conn, dialErr := net.DialTimeout("unix", sock, 500*time.Millisecond)
	if dialErr != nil {
		t.Fatalf("account bind started before exclusive socket was listening: %v", dialErr)
	}
	_ = conn.Close()

	start := time.Now()
	exited, waitErr := child.terminate(3 * time.Second)
	if !exited {
		t.Fatalf("slow account enumeration blocked graceful shutdown: %s", child.out.String())
	}
	if waitErr != nil {
		t.Fatalf("daemon exit err=%v output=%s", waitErr, child.out.String())
	}
	cancelReason, err := os.ReadFile(canceled)
	if err != nil {
		t.Fatalf("slow discovery was not canceled on shutdown: %v", err)
	}
	if strings.TrimSpace(string(cancelReason)) != context.Canceled.Error() {
		t.Fatalf("slow discovery canceled with %q, want %q (shutdown must cancel instead of waiting for timeout)", cancelReason, context.Canceled.Error())
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("graceful shutdown with slow bind took %v", elapsed)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket left behind after daemon shutdown: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "wechat_account") {
		t.Fatalf("canceled slow bind must not persist an account: %s", raw)
	}
}

func TestV20DaemonShutdownCancelsSlowPrewarmResolve(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "wxv20r-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	wechatRoot := filepath.Join(root, "wechat")
	if err := os.MkdirAll(wechatRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"sync_enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "resolve-started")
	canceled := filepath.Join(root, "resolve-canceled")
	child := v20StartDaemon(t, exe, root, wechatRoot,
		"V20_BIND_CHILD_MODE=slow-resolve",
		"V20_RESOLVE_MARKER="+marker,
		"V20_RESOLVE_CANCELED="+canceled,
	)

	status, ok := v20WaitFileText(marker, 5*time.Second)
	if !ok {
		t.Fatalf("slow prewarm resolve did not start: %s", child.out.String())
	}
	if status != "bounded" {
		t.Fatalf("prewarm account resolution context = %q, want bounded", status)
	}
	sock := filepath.Join(root, "core.sock")
	if !v20WaitSocket(sock, 5*time.Second) {
		t.Fatalf("daemon did not listen while prewarm resolve was pending: %s", child.out.String())
	}

	start := time.Now()
	exited, waitErr := child.terminate(3 * time.Second)
	if !exited {
		t.Fatalf("slow prewarm account resolution blocked graceful shutdown: %s", child.out.String())
	}
	if waitErr != nil {
		t.Fatalf("daemon exit err=%v output=%s", waitErr, child.out.String())
	}
	cancelReason, err := os.ReadFile(canceled)
	if err != nil {
		t.Fatalf("slow prewarm resolution was not canceled on shutdown: %v", err)
	}
	if strings.TrimSpace(string(cancelReason)) != context.Canceled.Error() {
		t.Fatalf("slow prewarm resolution canceled with %q, want %q", cancelReason, context.Canceled.Error())
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("graceful shutdown with slow prewarm resolve took %v", elapsed)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket left behind after daemon shutdown: %v", err)
	}
}

type v20SSEEvent struct {
	name string
	data string
}

func v20ReadSSEEvents(r *bufio.Scanner, out chan<- v20SSEEvent) {
	defer close(out)
	var name, data string
	for r.Scan() {
		line := r.Text()
		if line == "" {
			if name != "" {
				out <- v20SSEEvent{name: name, data: data}
			}
			name, data = "", ""
			continue
		}
		if v, ok := strings.CutPrefix(line, "event:"); ok {
			name = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			data = strings.TrimSpace(v)
		}
	}
}

func TestV20DaemonBindPublishesConfigChanged(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "wxv20b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	wechatRoot := filepath.Join(root, "wechat")
	if err := os.MkdirAll(wechatRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"sync_enabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "bind-started")
	release := filepath.Join(root, "bind-release")
	child := v20StartDaemon(t, exe, root, wechatRoot,
		"V20_BIND_CHILD_MODE=controlled",
		"V20_BIND_MARKER="+marker,
		"V20_BIND_RELEASE="+release,
	)

	if !v20WaitFile(marker, 5*time.Second) {
		t.Fatalf("controlled bind goroutine did not start: %s", child.out.String())
	}
	sock := filepath.Join(root, "core.sock")
	if !v20WaitSocket(sock, 5*time.Second) {
		t.Fatalf("daemon did not listen while bind was pending: %s", child.out.String())
	}

	sseCtx, cancelSSE := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelSSE()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", sock)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, "http://unix/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("connect SSE: %v output=%s", err, child.out.String())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	events := make(chan v20SSEEvent, 16)
	go v20ReadSSEEvents(scanner, events)
	waitEvent := func(name string, timeout time.Duration) (v20SSEEvent, bool) {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case ev, ok := <-events:
				if !ok {
					return v20SSEEvent{}, false
				}
				if ev.name == name {
					return ev, true
				}
			case <-timer.C:
				return v20SSEEvent{}, false
			}
		}
	}
	if _, ok := waitEvent("hello", 3*time.Second); !ok {
		t.Fatalf("missing SSE hello event: %s", child.out.String())
	}
	if err := os.WriteFile(release, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	ev, ok := waitEvent("config.changed", 5*time.Second)
	if !ok {
		t.Fatalf("missing config.changed after auto-bind: %s", child.out.String())
	}
	if !strings.Contains(ev.data, `"wechat_account":"wxid_controlled_bind"`) {
		t.Fatalf("config.changed missing bound account: %s", ev.data)
	}
	if got := v20LoadWeChatAccount(t, cfgPath); got != "wxid_controlled_bind" {
		t.Fatalf("persisted WeChatAccount = %q, want wxid_controlled_bind", got)
	}

	cancelSSE()
	_ = resp.Body.Close()
	exited, stopErr := child.terminate(5 * time.Second)
	if !exited || stopErr != nil {
		t.Fatalf("daemon shutdown: exited=%v err=%v output=%s", exited, stopErr, child.out.String())
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket left behind after daemon shutdown: %v", err)
	}
}
