package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/secrets"
)

func TestV20PublishConfigChangedBroadcastsSanitizedView(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatalf("missing hello event: %+v", sse.snapshot())
	}

	if !env.srv.PublishConfigChanged(context.Background()) {
		t.Fatal("PublishConfigChanged returned false")
	}
	ev, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" })
	if !ok {
		t.Fatalf("missing config.changed event: %+v", sse.snapshot())
	}
	if !strings.Contains(ev.data, `"wechat_account":"wxid_e2e_acct"`) {
		t.Fatalf("config.changed missing bound account: %s", ev.data)
	}
	if strings.Contains(ev.data, "sk-secret-e2e-key-4321") {
		t.Fatalf("config.changed leaked raw API key: %s", ev.data)
	}
}

type v20FailKeychainSecrets struct {
	*secrets.MemoryStore
}

func (s *v20FailKeychainSecrets) GetLLMAPIKey(context.Context) (string, error) {
	return "", errors.New("keychain unavailable")
}

func TestV20PublishConfigChangedFallsBackToMinimalAccountOnKeychainError(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	env.srv.opts.Secrets = &v20FailKeychainSecrets{MemoryStore: env.mem}
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatalf("missing hello event: %+v", sse.snapshot())
	}

	if !env.srv.PublishConfigChanged(context.Background()) {
		t.Fatal("PublishConfigChanged returned false on keychain failure")
	}
	ev, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" })
	if !ok {
		t.Fatalf("missing fallback config.changed event: %+v", sse.snapshot())
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(ev.data), &payload); err != nil {
		t.Fatalf("parse fallback config.changed: %v (%s)", err, ev.data)
	}
	if len(payload) != 1 || payload["wechat_account"] != env.acc.Wxid {
		t.Fatalf("fallback config.changed = %s, want only active account %q", ev.data, env.acc.Wxid)
	}
}

type v20BlockingSecrets struct {
	*secrets.MemoryStore
	mu          sync.Mutex
	didBlock    bool
	entered     chan struct{}
	releaseCh   chan struct{}
	releaseOnce sync.Once
}

func newV20BlockingSecrets(base *secrets.MemoryStore) *v20BlockingSecrets {
	return &v20BlockingSecrets{
		MemoryStore: base,
		entered:     make(chan struct{}),
		releaseCh:   make(chan struct{}),
	}
}

func (s *v20BlockingSecrets) GetLLMAPIKey(ctx context.Context) (string, error) {
	s.mu.Lock()
	first := !s.didBlock
	if first {
		s.didBlock = true
	}
	s.mu.Unlock()
	if first {
		close(s.entered)
		select {
		case <-s.releaseCh:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return s.MemoryStore.GetLLMAPIKey(ctx)
}

func (s *v20BlockingSecrets) release() {
	s.releaseOnce.Do(func() { close(s.releaseCh) })
}

func TestV20PublishConfigChangedSerializesWithAccountSwitch(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	blocker := newV20BlockingSecrets(env.mem)
	defer blocker.release()
	env.srv.opts.Secrets = blocker
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatalf("missing hello event: %+v", sse.snapshot())
	}

	oldAccount := env.acc.Wxid
	const newAccount = "wxid_account_switched_serial"
	publishCtx, cancelPublish := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPublish()
	publishDone := make(chan bool, 1)
	go func() { publishDone <- env.srv.PublishConfigChanged(publishCtx) }()
	select {
	case <-blocker.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("PublishConfigChanged did not reach secret lookup")
	}

	switchCh := v20AsyncRequest(env.client, http.MethodPut, "/v1/config", map[string]any{
		"wechat_account": newAccount,
	})
	select {
	case res := <-switchCh:
		t.Fatalf("account switch completed while config.changed snapshot was in flight: %d %s", res.status, res.raw)
	case <-time.After(150 * time.Millisecond):
	}
	if got := env.cfgMgr.Current().WeChatAccount; got != oldAccount {
		t.Fatalf("account switched before in-flight publish finished: %q", got)
	}

	blocker.release()
	select {
	case ok := <-publishDone:
		if !ok {
			t.Fatal("PublishConfigChanged returned false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PublishConfigChanged did not finish after secret lookup release")
	}
	select {
	case res := <-switchCh:
		if res.status != http.StatusOK {
			t.Fatalf("account switch status = %d %s", res.status, res.raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("account switch did not complete after publish released")
	}
	if got := env.cfgMgr.Current().WeChatAccount; got != newAccount {
		t.Fatalf("account switch did not apply: %q", got)
	}

	var events []sseEvent
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events = events[:0]
		for _, ev := range sse.snapshot() {
			if ev.name == "config.changed" {
				events = append(events, ev)
			}
		}
		if len(events) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(events) < 2 {
		t.Fatalf("expected old and new config.changed events, got %+v", sse.snapshot())
	}
	if !strings.Contains(events[0].data, `"wechat_account":"`+oldAccount+`"`) {
		t.Fatalf("first config.changed was not the pre-switch snapshot: %s", events[0].data)
	}
	seenNew := false
	for _, ev := range events {
		if strings.Contains(ev.data, `"wechat_account":"`+newAccount+`"`) {
			seenNew = true
			continue
		}
		if seenNew && strings.Contains(ev.data, `"wechat_account":"`+oldAccount+`"`) {
			t.Fatalf("late old-account config.changed published after switch: %s", ev.data)
		}
	}
	if !seenNew {
		t.Fatalf("missing switched-account config.changed: %+v", events)
	}
}

type v20RollbackBlockingSecrets struct {
	*secrets.MemoryStore
	mu              sync.Mutex
	saveCalls       int
	rollbackEntered chan struct{}
	releaseCh       chan struct{}
	releaseOnce     sync.Once
}

func newV20RollbackBlockingSecrets(base *secrets.MemoryStore) *v20RollbackBlockingSecrets {
	return &v20RollbackBlockingSecrets{
		MemoryStore:     base,
		rollbackEntered: make(chan struct{}),
		releaseCh:       make(chan struct{}),
	}
}

func (s *v20RollbackBlockingSecrets) SaveLLMAPIKey(ctx context.Context, key string) error {
	s.mu.Lock()
	s.saveCalls++
	call := s.saveCalls
	s.mu.Unlock()
	if call == 2 {
		close(s.rollbackEntered)
		select {
		case <-s.releaseCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.MemoryStore.SaveLLMAPIKey(ctx, key)
}

func (s *v20RollbackBlockingSecrets) releaseRollback() {
	s.releaseOnce.Do(func() { close(s.releaseCh) })
}

func TestV20PutConfigHoldsAccountMuDuringKeyRollback(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	const (
		oldKey     = "sk-secret-e2e-key-4321"
		tempKey    = "sk-temporary-rollback-key"
		oldAccount = "wxid_fail_rollback_account"
		newAccount = "wxid_switch_failed_account"
	)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"wechat_account":"`+oldAccount+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	failingMgr, err := config.NewManager(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// A directory at the config path makes saveAtomic's rename fail.
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cfgPath, 0o700); err != nil {
		t.Fatal(err)
	}
	env.srv.opts.Config = failingMgr

	blocker := newV20RollbackBlockingSecrets(env.mem)
	defer blocker.releaseRollback()
	env.srv.opts.Secrets = blocker
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatalf("missing hello event: %+v", sse.snapshot())
	}

	switchCh := v20AsyncRequest(env.client, http.MethodPut, "/v1/config", map[string]any{
		"wechat_account": newAccount,
		"llm_api_key":    tempKey,
	})
	select {
	case <-blocker.rollbackEntered:
	case res := <-switchCh:
		t.Fatalf("PUT /v1/config finished without entering key rollback: %d %s", res.status, res.raw)
	case <-time.After(3 * time.Second):
		t.Fatal("PUT /v1/config did not reach blocked key rollback")
	}
	if got, err := env.mem.GetLLMAPIKey(context.Background()); err != nil || got != tempKey {
		t.Fatalf("secrets key at rollback entry = %q err=%v, want temporary key", got, err)
	}

	publishCtx, cancelPublish := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPublish()
	publishDone := make(chan bool, 1)
	go func() { publishDone <- env.srv.PublishConfigChanged(publishCtx) }()
	select {
	case got := <-publishDone:
		t.Fatalf("PublishConfigChanged bypassed accountMu during blocked rollback: %v", got)
	case <-time.After(150 * time.Millisecond):
	}
	for _, ev := range sse.snapshot() {
		if ev.name == "config.changed" {
			t.Fatalf("config.changed emitted during blocked rollback: %s", ev.data)
		}
	}

	blocker.releaseRollback()
	select {
	case res := <-switchCh:
		if res.status != http.StatusInternalServerError || res.body["error"] != "save config failed" {
			t.Fatalf("PUT failure response = %d %s, want 500 save config failed", res.status, res.raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PUT /v1/config did not complete after rollback release")
	}
	select {
	case ok := <-publishDone:
		if !ok {
			t.Fatal("PublishConfigChanged returned false after rollback")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PublishConfigChanged did not complete after rollback release")
	}
	ev, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" })
	if !ok {
		t.Fatalf("missing config.changed after rollback release: %+v", sse.snapshot())
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(ev.data), &payload); err != nil {
		t.Fatalf("parse config.changed: %v (%s)", err, ev.data)
	}
	if payload["wechat_account"] != oldAccount {
		t.Fatalf("config.changed account = %v, want %q", payload["wechat_account"], oldAccount)
	}
	if payload["api_key_set"] != true || payload["api_key_masked"] != secrets.MaskKey(oldKey) {
		t.Fatalf("config.changed saw unrestored key state: %s, want masked %q", ev.data, secrets.MaskKey(oldKey))
	}
	if strings.Contains(ev.data, tempKey) || strings.Contains(ev.data, secrets.MaskKey(tempKey)) {
		t.Fatalf("config.changed leaked temporary rollback key: %s", ev.data)
	}
}

type v20LockProbeResponseWriter struct {
	header   http.Header
	body     bytes.Buffer
	status   int
	srv      *Server
	lockFree bool
}

func (w *v20LockProbeResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *v20LockProbeResponseWriter) WriteHeader(status int) { w.status = status }

func (w *v20LockProbeResponseWriter) Write(p []byte) (int, error) {
	if w.srv.accountMu.TryLock() {
		w.srv.accountMu.Unlock()
		w.lockFree = true
	}
	return w.body.Write(p)
}

func TestV20PutConfigReleasesAccountMuBeforeResponseWrite(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	req := httptest.NewRequest(http.MethodPut, "/v1/config", strings.NewReader(`{"wechat_account":"wxid_account_lock_probe"}`))
	req.Header.Set("Content-Type", "application/json")
	w := &v20LockProbeResponseWriter{srv: env.srv, header: make(http.Header)}

	env.srv.handlePutConfig(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("PUT /v1/config status = %d body=%s", w.status, w.body.String())
	}
	if !w.lockFree {
		t.Fatal("PUT /v1/config held accountMu across HTTP response write")
	}
	if got := env.cfgMgr.Current().WeChatAccount; got != "wxid_account_lock_probe" {
		t.Fatalf("WeChatAccount = %q, want wxid_account_lock_probe", got)
	}
}

func TestV20PublishConfigChangedCancelsWhileWriterLockHeld(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatalf("missing hello event: %+v", sse.snapshot())
	}

	env.srv.accountMu.Lock()
	locked := true
	defer func() {
		if locked {
			env.srv.accountMu.Unlock()
		}
	}()

	cancelCtx, cancel := context.WithCancel(context.Background())
	canceledDone := make(chan bool, 1)
	go func() { canceledDone <- env.srv.PublishConfigChanged(cancelCtx) }()
	select {
	case got := <-canceledDone:
		t.Fatalf("PublishConfigChanged returned while accountMu write lock held: %v", got)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case got := <-canceledDone:
		if got {
			t.Fatal("canceled PublishConfigChanged reported published")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("PublishConfigChanged did not exit promptly after ctx cancel while write lock held")
	}
	for _, ev := range sse.snapshot() {
		if ev.name == "config.changed" {
			t.Fatalf("canceled publish emitted config.changed: %+v", ev)
		}
	}

	// Normal uncanceled publish must still wait for the held writer lock.
	publishDone := make(chan bool, 1)
	go func() { publishDone <- env.srv.PublishConfigChanged(context.Background()) }()
	select {
	case got := <-publishDone:
		t.Fatalf("uncanceled PublishConfigChanged bypassed held writer lock: %v", got)
	case <-time.After(100 * time.Millisecond):
	}
	locked = false
	env.srv.accountMu.Unlock()
	select {
	case ok := <-publishDone:
		if !ok {
			t.Fatal("uncanceled PublishConfigChanged returned false after writer lock release")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("uncanceled PublishConfigChanged did not complete after writer lock release")
	}
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" }); !ok {
		t.Fatalf("missing config.changed after writer lock release: %+v", sse.snapshot())
	}
}
