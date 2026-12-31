package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestV20BindUniqueWeChatAccountSingleAccount(t *testing.T) {
	root := t.TempDir()
	v20WriteAccountFixture(t, root, "wxid_auto_bind_single_1a2b", 128)
	svc := v20NewWeChatService(t, root)
	mgr, cfgPath := v20NewConfigManager(t, "")
	var logs bytes.Buffer

	bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs))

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
	bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&bytes.Buffer{}))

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

	bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs))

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

	bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs))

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

	bindUniqueWeChatAccount(context.Background(), mgr, svc, v20TestLogger(&logs))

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
