package secrets

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestKeychainStoreReadCacheHitAndDefensiveCopy(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	kc := newKeychainStoreWithRunner(runner)
	k1 := testKey("a1")

	if err := kc.SaveWeChatKeys(ctx, "wxid_cache", map[string]string{"contact/contact.db": k1}); err != nil {
		t.Fatalf("SaveWeChatKeys: %v", err)
	}
	callsAfterSave := len(runner.seenArgs)
	first, err := kc.GetWeChatKeys(ctx, "wxid_cache")
	if err != nil || len(first) != 1 || first["contact/contact.db"] != k1 {
		t.Fatalf("first GetWeChatKeys = %v %v", first, err)
	}
	second, err := kc.GetWeChatKeys(ctx, "wxid_cache")
	if err != nil || len(second) != 1 || second["contact/contact.db"] != k1 {
		t.Fatalf("second GetWeChatKeys = %v %v", second, err)
	}
	if got := len(runner.seenArgs); got != callsAfterSave {
		t.Fatalf("cached GetWeChatKeys invoked security runner: calls %d -> %d", callsAfterSave, got)
	}
	// Returned map must be a private copy; mutating it must not poison the cache.
	second["contact/contact.db"] = "tampered"
	second["injected/evil.db"] = "evil"
	third, err := kc.GetWeChatKeys(ctx, "wxid_cache")
	if err != nil {
		t.Fatalf("third GetWeChatKeys: %v", err)
	}
	if len(third) != 1 || third["contact/contact.db"] != k1 {
		t.Fatalf("cached map was mutated through caller copy: %v", third)
	}
	if _, ok := third["injected/evil.db"]; ok {
		t.Fatal("caller mutation leaked into cached WeChat keys")
	}

	// LLM key read cache hit.
	if err := kc.SaveLLMAPIKey(ctx, "sk-cache-llm-12345678"); err != nil {
		t.Fatalf("SaveLLMAPIKey: %v", err)
	}
	llmCalls := len(runner.seenArgs)
	for i := 0; i < 2; i++ {
		got, err := kc.GetLLMAPIKey(ctx)
		if err != nil || got != "sk-cache-llm-12345678" {
			t.Fatalf("GetLLMAPIKey[%d] = %q %v", i, got, err)
		}
	}
	if got := len(runner.seenArgs); got != llmCalls {
		t.Fatalf("cached GetLLMAPIKey invoked security runner: calls %d -> %d", llmCalls, got)
	}

	// Image key read cache hit.
	if err := kc.SetWeChatImageKey(ctx, "wxid_cache_img", "img-cache-key-12345678"); err != nil {
		t.Fatalf("SetWeChatImageKey: %v", err)
	}
	imgCalls := len(runner.seenArgs)
	for i := 0; i < 2; i++ {
		got, err := kc.GetWeChatImageKey(ctx, "wxid_cache_img")
		if err != nil || got != "img-cache-key-12345678" {
			t.Fatalf("GetWeChatImageKey[%d] = %q %v", i, got, err)
		}
	}
	if got := len(runner.seenArgs); got != imgCalls {
		t.Fatalf("cached GetWeChatImageKey invoked security runner: calls %d -> %d", imgCalls, got)
	}
}

func TestKeychainStoreWriteThroughRefreshAndDelete(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	kc := newKeychainStoreWithRunner(runner)
	baseTime := time.Unix(1798020000, 0)
	now := baseTime
	kc.now = func() time.Time { return now }
	calls := func() int { return len(runner.seenArgs) }

	// Missing WeChat keys are negative-cached: second read skips the runner.
	if got, err := kc.GetWeChatKeys(ctx, "wxid_wt"); err != nil || len(got) != 0 {
		t.Fatalf("initial missing GetWeChatKeys = %v %v", got, err)
	}
	if calls() != 1 {
		t.Fatalf("missing lookup calls = %d, want 1", calls())
	}
	if got, err := kc.GetWeChatKeys(ctx, "wxid_wt"); err != nil || len(got) != 0 {
		t.Fatalf("cached missing GetWeChatKeys = %v %v", got, err)
	}
	if calls() != 1 {
		t.Fatalf("negative cache hit invoked runner: calls=%d", calls())
	}

	// SaveWeChatKeys uses the cached merge state and writes through: the next
	// read returns the merged keys without a keychain find.
	k1 := testKey("a1")
	if err := kc.SaveWeChatKeys(ctx, "wxid_wt", map[string]string{"contact/contact.db": k1}); err != nil {
		t.Fatalf("SaveWeChatKeys first: %v", err)
	}
	if calls() != 2 {
		t.Fatalf("SaveWeChatKeys calls = %d, want 2 (set only after negative cache)", calls())
	}
	got, err := kc.GetWeChatKeys(ctx, "wxid_wt")
	if err != nil || len(got) != 1 || got["contact/contact.db"] != k1 {
		t.Fatalf("GetWeChatKeys after write = %v %v", got, err)
	}
	if calls() != 2 {
		t.Fatalf("write-through GetWeChatKeys invoked runner: calls=%d", calls())
	}
	k2 := testKey("b2")
	if err := kc.SaveWeChatKeys(ctx, "wxid_wt", map[string]string{"message/message_4.db": k2}); err != nil {
		t.Fatalf("SaveWeChatKeys second: %v", err)
	}
	if calls() != 3 {
		t.Fatalf("second SaveWeChatKeys calls = %d, want 3", calls())
	}
	got, err = kc.GetWeChatKeys(ctx, "wxid_wt")
	if err != nil || len(got) != 2 || got["message/message_4.db"] != k2 {
		t.Fatalf("merged GetWeChatKeys = %v %v", got, err)
	}
	if calls() != 3 {
		t.Fatalf("merged write-through read invoked runner: calls=%d", calls())
	}

	// Write failure invalidates the cache so the next read observes keychain.
	runner.failAdd = true
	k3 := testKey("c3")
	if err := kc.SaveWeChatKeys(ctx, "wxid_wt", map[string]string{"message/message_5.db": k3}); err == nil {
		t.Fatal("expected SaveWeChatKeys failure")
	}
	runner.failAdd = false
	before := calls()
	got, err = kc.GetWeChatKeys(ctx, "wxid_wt")
	if err != nil {
		t.Fatalf("GetWeChatKeys after failed write: %v", err)
	}
	if calls() != before+1 {
		t.Fatalf("failed write did not invalidate cache: calls %d -> %d", before, calls())
	}
	if len(got) != 2 || got["contact/contact.db"] != k1 || got["message/message_5.db"] == k3 {
		t.Fatalf("keys after failed write = %v", got)
	}

	// LLM key write-through, refresh, delete, and error invalidation.
	if err := kc.SaveLLMAPIKey(ctx, "sk-new-llm-0001"); err != nil {
		t.Fatalf("SaveLLMAPIKey 1: %v", err)
	}
	llmCalls := calls()
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "sk-new-llm-0001" {
		t.Fatalf("GetLLMAPIKey 1 = %q %v", v, err)
	}
	if calls() != llmCalls {
		t.Fatalf("LLM write-through read invoked runner: calls=%d", calls())
	}
	if err := kc.SaveLLMAPIKey(ctx, "sk-new-llm-0002"); err != nil {
		t.Fatalf("SaveLLMAPIKey 2: %v", err)
	}
	llmCalls = calls()
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "sk-new-llm-0002" {
		t.Fatalf("GetLLMAPIKey refresh = %q %v", v, err)
	}
	if calls() != llmCalls {
		t.Fatalf("LLM refresh read invoked runner: calls=%d", calls())
	}
	if err := kc.SaveLLMAPIKey(ctx, ""); err != nil {
		t.Fatalf("SaveLLMAPIKey clear: %v", err)
	}
	llmCalls = calls()
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "" {
		t.Fatalf("GetLLMAPIKey after delete = %q %v", v, err)
	}
	if calls() != llmCalls {
		t.Fatalf("LLM delete-through read invoked runner: calls=%d", calls())
	}
	runner.failAdd = true
	if err := kc.SaveLLMAPIKey(ctx, "sk-fail-llm-0003"); err == nil {
		t.Fatal("expected SaveLLMAPIKey failure")
	}
	runner.failAdd = false
	before = calls()
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "" {
		t.Fatalf("GetLLMAPIKey after failed write = %q %v", v, err)
	}
	if calls() != before+1 {
		t.Fatalf("failed LLM write did not invalidate cache: calls %d -> %d", before, calls())
	}

	// Image key write-through, refresh, delete, and error invalidation.
	if err := kc.SetWeChatImageKey(ctx, "wxid_img", "img-key-one"); err != nil {
		t.Fatalf("SetWeChatImageKey 1: %v", err)
	}
	imgCalls := calls()
	if v, err := kc.GetWeChatImageKey(ctx, "wxid_img"); err != nil || v != "img-key-one" {
		t.Fatalf("GetWeChatImageKey 1 = %q %v", v, err)
	}
	if calls() != imgCalls {
		t.Fatalf("image write-through read invoked runner: calls=%d", calls())
	}
	if err := kc.SetWeChatImageKey(ctx, "wxid_img", "img-key-two"); err != nil {
		t.Fatalf("SetWeChatImageKey 2: %v", err)
	}
	imgCalls = calls()
	if v, err := kc.GetWeChatImageKey(ctx, "wxid_img"); err != nil || v != "img-key-two" {
		t.Fatalf("GetWeChatImageKey refresh = %q %v", v, err)
	}
	if calls() != imgCalls {
		t.Fatalf("image refresh read invoked runner: calls=%d", calls())
	}
	if err := kc.DeleteWeChatImageKey(ctx, "wxid_img"); err != nil {
		t.Fatalf("DeleteWeChatImageKey: %v", err)
	}
	imgCalls = calls()
	if v, err := kc.GetWeChatImageKey(ctx, "wxid_img"); err != nil || v != "" {
		t.Fatalf("GetWeChatImageKey after delete = %q %v", v, err)
	}
	if calls() != imgCalls {
		t.Fatalf("image delete-through read invoked runner: calls=%d", calls())
	}

	// Delete failure also invalidates: prime cache, fail delete, next read re-finds.
	if err := kc.SetWeChatImageKey(ctx, "wxid_img", "img-key-three"); err != nil {
		t.Fatalf("SetWeChatImageKey 3: %v", err)
	}
	kc.runner = deleteFailRunner{inner: runner}
	if err := kc.DeleteWeChatImageKey(ctx, "wxid_img"); err == nil {
		t.Fatal("expected DeleteWeChatImageKey failure")
	}
	kc.runner = runner
	before = calls()
	if v, err := kc.GetWeChatImageKey(ctx, "wxid_img"); err != nil || v != "img-key-three" {
		t.Fatalf("GetWeChatImageKey after failed delete = %q %v", v, err)
	}
	if calls() != before+1 {
		t.Fatalf("failed delete did not invalidate cache: calls %d -> %d", before, calls())
	}
}

func TestKeychainStoreCacheTTLExpiry(t *testing.T) {
	ctx := context.Background()
	baseTime := time.Unix(1798020000, 0)

	// Positive TTL 60s.
	runner := &fakeRunner{}
	kc := newKeychainStoreWithRunner(runner)
	now := baseTime
	kc.now = func() time.Time { return now }
	calls := func() int { return len(runner.seenArgs) }

	if err := kc.SaveLLMAPIKey(ctx, "sk-ttl-positive-1234"); err != nil {
		t.Fatalf("SaveLLMAPIKey: %v", err)
	}
	if calls() != 1 {
		t.Fatalf("save calls = %d, want 1", calls())
	}
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "sk-ttl-positive-1234" {
		t.Fatalf("GetLLMAPIKey at t0 = %q %v", v, err)
	}
	if calls() != 1 {
		t.Fatalf("positive cache hit at t0 invoked runner: calls=%d", calls())
	}
	now = baseTime.Add(59 * time.Second)
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "sk-ttl-positive-1234" {
		t.Fatalf("GetLLMAPIKey at t+59s = %q %v", v, err)
	}
	if calls() != 1 {
		t.Fatalf("positive cache expired early at t+59s: calls=%d", calls())
	}
	now = baseTime.Add(60 * time.Second)
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "sk-ttl-positive-1234" {
		t.Fatalf("GetLLMAPIKey at t+60s = %q %v", v, err)
	}
	if calls() != 2 {
		t.Fatalf("positive cache did not expire at t+60s: calls=%d", calls())
	}
	now = baseTime.Add(119 * time.Second)
	if _, err := kc.GetLLMAPIKey(ctx); err != nil {
		t.Fatalf("GetLLMAPIKey at t+119s: %v", err)
	}
	if calls() != 2 {
		t.Fatalf("refreshed positive cache expired early: calls=%d", calls())
	}
	now = baseTime.Add(120 * time.Second)
	if _, err := kc.GetLLMAPIKey(ctx); err != nil {
		t.Fatalf("GetLLMAPIKey at t+120s: %v", err)
	}
	if calls() != 3 {
		t.Fatalf("refreshed positive cache did not expire: calls=%d", calls())
	}

	// Negative TTL 5s picks up an externally saved key.
	runner2 := &fakeRunner{}
	kc2 := newKeychainStoreWithRunner(runner2)
	now = baseTime
	kc2.now = func() time.Time { return now }
	calls2 := func() int { return len(runner2.seenArgs) }
	if got, err := kc2.GetWeChatKeys(ctx, "wxid_neg"); err != nil || len(got) != 0 {
		t.Fatalf("initial missing keys = %v %v", got, err)
	}
	if calls2() != 1 {
		t.Fatalf("initial missing lookup calls = %d, want 1", calls2())
	}
	now = baseTime.Add(4 * time.Second)
	if got, err := kc2.GetWeChatKeys(ctx, "wxid_neg"); err != nil || len(got) != 0 {
		t.Fatalf("cached negative at t+4s = %v %v", got, err)
	}
	if calls2() != 1 {
		t.Fatalf("negative cache expired early at t+4s: calls=%d", calls2())
	}
	// External CLI tool (key-helper) writes a new key while negative is cached.
	kNew := testKey("d4")
	runner2.items = map[string]string{
		"wechat-keys:wxid_neg": `{"contact/contact.db":"` + kNew + `"}`,
	}
	now = baseTime.Add(5 * time.Second)
	got, err := kc2.GetWeChatKeys(ctx, "wxid_neg")
	if err != nil || got["contact/contact.db"] != kNew {
		t.Fatalf("external key after negative TTL = %v %v", got, err)
	}
	if calls2() != 2 {
		t.Fatalf("negative cache did not expire at t+5s: calls=%d", calls2())
	}

	// Negative TTL for LLM key as well.
	runner3 := &fakeRunner{}
	kc3 := newKeychainStoreWithRunner(runner3)
	now = baseTime
	kc3.now = func() time.Time { return now }
	calls3 := func() int { return len(runner3.seenArgs) }
	if v, err := kc3.GetLLMAPIKey(ctx); err != nil || v != "" {
		t.Fatalf("initial missing LLM key = %q %v", v, err)
	}
	now = baseTime.Add(4 * time.Second)
	if v, err := kc3.GetLLMAPIKey(ctx); err != nil || v != "" {
		t.Fatalf("negative LLM at t+4s = %q %v", v, err)
	}
	if calls3() != 1 {
		t.Fatalf("LLM negative cache expired early: calls=%d", calls3())
	}
	now = baseTime.Add(5 * time.Second)
	if _, err := kc3.GetLLMAPIKey(ctx); err != nil {
		t.Fatalf("negative LLM at t+5s: %v", err)
	}
	if calls3() != 2 {
		t.Fatalf("LLM negative cache did not expire at t+5s: calls=%d", calls3())
	}
}

// deleteFailRunner fails `security -i` delete commands while delegating all
// other operations to the wrapped fakeRunner.
type deleteFailRunner struct {
	inner *fakeRunner
}

func (r deleteFailRunner) Run(ctx context.Context, name string, stdin []byte, args ...string) cliResult {
	if bytes.Contains(stdin, []byte("delete-generic-password")) ||
		(len(args) > 0 && args[0] == "delete-generic-password") {
		return cliResult{exitCode: 1, err: errors.New("simulated delete failure")}
	}
	return r.inner.Run(ctx, name, stdin, args...)
}

type countingRunner struct {
	mu    sync.Mutex
	inner *fakeRunner
	calls int
}

func (r *countingRunner) Run(ctx context.Context, name string, stdin []byte, args ...string) cliResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.inner.Run(ctx, name, stdin, args...)
}

func (r *countingRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func TestKeychainStoreCacheConcurrentReads(t *testing.T) {
	ctx := context.Background()
	runner := &countingRunner{inner: &fakeRunner{}}
	kc := newKeychainStoreWithRunner(runner)
	if err := kc.SaveLLMAPIKey(ctx, "sk-concurrent-12345678"); err != nil {
		t.Fatalf("SaveLLMAPIKey: %v", err)
	}
	const workers = 8
	const iterations = 20
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				v, err := kc.GetLLMAPIKey(ctx)
				if err != nil {
					errCh <- err
					return
				}
				if v != "sk-concurrent-12345678" {
					errCh <- errors.New("unexpected cached LLM key value")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent cached read: %v", err)
	}
	if got := runner.count(); got != 1 {
		t.Fatalf("runner invoked %d times, want 1 (save only; all reads cached)", got)
	}
}
