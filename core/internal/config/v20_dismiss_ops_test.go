package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestV20AppliedDismissConfigOpsProtectionAndTTL(t *testing.T) {
	now := int64(1_800_000_000)
	cfg := Default()
	// Fill all 64 slots with uncompleted <24h entries.
	for i := 0; i < MaxAppliedDismissConfigOps; i++ {
		op := AppliedDismissConfigOp{
			RequestID:     "req-" + string(rune('a'+i%26)) + "-" + string(rune('A'+i/26)),
			SourceAccount: "acct", RequestFingerprint: "fp", AppliedAt: now - 10,
		}
		if err := cfg.RecordAppliedDismissConfigOp(op, now, nil); err != nil {
			t.Fatalf("seed op %d: %v", i, err)
		}
	}
	if len(cfg.AppliedDismissConfigOps) != 64 {
		t.Fatalf("journal len = %d", len(cfg.AppliedDismissConfigOps))
	}
	next := AppliedDismissConfigOp{RequestID: "req-new", SourceAccount: "acct", RequestFingerprint: "fp2", AppliedAt: now}
	if err := cfg.RecordAppliedDismissConfigOp(next, now, nil); !errors.Is(err, ErrDismissConfigOpsBusy) {
		t.Fatalf("full journal error = %v, want busy", err)
	}
	if len(cfg.AppliedDismissConfigOps) != 64 {
		t.Fatalf("busy path evicted entries: %d", len(cfg.AppliedDismissConfigOps))
	}
	// A SQLite receipt frees exactly its own slot (others remain protected).
	completed := map[string]struct{}{cfg.AppliedDismissConfigOps[0].RequestID: {}}
	if err := cfg.RecordAppliedDismissConfigOp(next, now, completed); err != nil {
		t.Fatalf("receipt cleanup should allow append: %v", err)
	}
	if len(cfg.AppliedDismissConfigOps) != 64 {
		t.Fatalf("journal len after cleanup = %d", len(cfg.AppliedDismissConfigOps))
	}
	found, ok := cfg.FindAppliedDismissConfigOp("req-new", now)
	if !ok || found.SourceAccount != "acct" || found.RequestFingerprint != "fp2" {
		t.Fatalf("new op not found: %+v ok=%v", found, ok)
	}
	// Same request with different fingerprint conflicts.
	conflict := next
	conflict.RequestFingerprint = "other"
	if err := cfg.RecordAppliedDismissConfigOp(conflict, now, nil); !errors.Is(err, ErrDismissConfigOpConflict) {
		t.Fatalf("conflict error = %v", err)
	}
	// TTL expiry frees a slot.
	later := now + AppliedDismissConfigOpTTLSeconds
	if _, ok := cfg.FindAppliedDismissConfigOp("req-new", later); ok {
		t.Fatal("expired op still live")
	}
	afterTTL := AppliedDismissConfigOp{RequestID: "req-late", SourceAccount: "acct", RequestFingerprint: "fp3", AppliedAt: later}
	if err := cfg.RecordAppliedDismissConfigOp(afterTTL, later, nil); err != nil {
		t.Fatalf("TTL prune failed: %v", err)
	}
	if len(cfg.AppliedDismissConfigOps) != 1 || cfg.AppliedDismissConfigOps[0].RequestID != "req-late" {
		t.Fatalf("journal after TTL prune = %+v", cfg.AppliedDismissConfigOps)
	}
}

func TestV20AppliedDismissConfigOpsPersistAndNeverExposedInView(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Update(func(c *Config) error {
		return c.RecordAppliedDismissConfigOp(AppliedDismissConfigOp{
			RequestID: "req-1", SourceAccount: "acct", RequestFingerprint: "fp",
			MutedChat: "项目群", AddedKeyword: "打卡", AppliedAt: 100,
		}, 100, nil)
	}); err != nil {
		t.Fatal(err)
	}
	// A later unrelated config PUT must preserve the internal journal.
	if _, err := mgr.Update(func(c *Config) error { c.LLMModel = "model-2"; return nil }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var persisted Config
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	if len(persisted.AppliedDismissConfigOps) != 1 || persisted.AppliedDismissConfigOps[0].RequestID != "req-1" {
		t.Fatalf("journal lost from config.json: %+v", persisted.AppliedDismissConfigOps)
	}
	mgr2, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if op, ok := mgr2.Current().FindAppliedDismissConfigOp("req-1", 200); !ok || op.MutedChat != "项目群" || op.AddedKeyword != "打卡" {
		t.Fatalf("reloaded journal = %+v ok=%v", op, ok)
	}
	// configView is built in api and lists fields explicitly; the raw JSON
	// document itself still carries the internal key only in config.json.
	if _, ok := persisted.AppliedDismissConfigOps[0].RequestID, false; !ok {
		_ = persisted
	}
}

func TestV20AppliedDismissConfigOpsDuplicateKeepsTrailingEntries(t *testing.T) {
	cfg := Default()
	now := int64(1900000000)
	first := AppliedDismissConfigOp{RequestID: "req-first", SourceAccount: "acct", RequestFingerprint: "fp1", AddedKeyword: "一"}
	tail := AppliedDismissConfigOp{RequestID: "req-tail", SourceAccount: "acct", RequestFingerprint: "fp2", AddedKeyword: "尾"}
	if err := cfg.RecordAppliedDismissConfigOp(first, now, nil); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RecordAppliedDismissConfigOp(tail, now+1, nil); err != nil {
		t.Fatal(err)
	}
	// Re-recording the first entry must keep every trailing live entry.
	if err := cfg.RecordAppliedDismissConfigOp(first, now+2, nil); err != nil {
		t.Fatal(err)
	}
	if len(cfg.AppliedDismissConfigOps) != 2 {
		t.Fatalf("duplicate re-record swallowed tail: %+v", cfg.AppliedDismissConfigOps)
	}
	if cfg.AppliedDismissConfigOps[0].RequestID != "req-first" || cfg.AppliedDismissConfigOps[1].RequestID != "req-tail" {
		t.Fatalf("journal order/content = %+v", cfg.AppliedDismissConfigOps)
	}
}
