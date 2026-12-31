package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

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
