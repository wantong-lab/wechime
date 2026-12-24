package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultsValidateAndQuietHours(t *testing.T) {
	cfg := Default()
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config invalid: %v", err)
	}
	if cfg.EffectiveConcurrency() != 1 {
		t.Fatalf("ollama default concurrency = %d", cfg.EffectiveConcurrency())
	}
	cfg.LLMBackend = "deepseek"
	if cfg.EffectiveConcurrency() != 4 {
		t.Fatalf("cloud default concurrency = %d", cfg.EffectiveConcurrency())
	}
	cfg.LLMMaxConcurrency = 7
	if cfg.EffectiveConcurrency() != 7 {
		t.Fatalf("override concurrency = %d", cfg.EffectiveConcurrency())
	}

	quiet := Default()
	loc := time.Local
	if !quiet.InQuietHours(time.Date(2026, 1, 1, 23, 30, 0, 0, loc)) {
		t.Fatal("23:30 should be quiet")
	}
	if !quiet.InQuietHours(time.Date(2026, 1, 1, 2, 0, 0, 0, loc)) {
		t.Fatal("02:00 should be quiet (cross-midnight)")
	}
	if quiet.InQuietHours(time.Date(2026, 1, 1, 6, 0, 0, 0, loc)) {
		t.Fatal("06:00 should not be quiet")
	}
	if quiet.InQuietHours(time.Date(2026, 1, 1, 14, 0, 0, 0, loc)) {
		t.Fatal("14:00 should not be quiet")
	}
	quiet.QuietHoursStart = 13
	quiet.QuietHoursEnd = 15
	if !quiet.InQuietHours(time.Date(2026, 1, 1, 14, 0, 0, 0, loc)) {
		t.Fatal("same-day quiet window failed")
	}
	quiet.QuietHoursStart = 5
	quiet.QuietHoursEnd = 5
	if quiet.InQuietHours(time.Date(2026, 1, 1, 5, 0, 0, 0, loc)) {
		t.Fatal("equal quiet bounds should disable quiet hours")
	}

	bad := Default()
	bad.LLMBackend = "unknown"
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "llm_backend") {
		t.Fatalf("expected invalid backend error, got %v", err)
	}
	bad = Default()
	bad.SyncIntervalMin = 0
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid interval")
	}
	bad = Default()
	bad.LLMBaseURL = "ftp://bad"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid base url")
	}
}

func TestManagerAtomicPersistenceAndNoSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("config file should not exist before update")
	}
	updated, err := mgr.Update(func(c *Config) error {
		c.LLMBackend = "OPENAI"
		c.LLMBaseURL = "http://127.0.0.1:9999/"
		c.WatchSessions = []string{" a ", "a", "", "b"}
		c.QuietHoursStart = 22
		return nil
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.LLMBackend != "openai_compatible" || updated.LLMBaseURL != "http://127.0.0.1:9999" {
		t.Fatalf("normalization failed: %+v", updated)
	}
	if len(updated.WatchSessions) != 2 {
		t.Fatalf("watch sessions = %v", updated.WatchSessions)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "api_key") {
		t.Fatalf("config file must never contain api key fields: %s", raw)
	}
	mgr2, err := NewManager(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	got := mgr2.Current()
	if got.SyncIntervalMin != Default().SyncIntervalMin || got.LLMBaseURL != "http://127.0.0.1:9999" {
		t.Fatalf("reload mismatch: %+v", got)
	}
	// Mutating a returned copy must not mutate manager state.
	got.WatchSessions[0] = "hacked"
	if mgr2.Current().WatchSessions[0] == "hacked" {
		t.Fatal("Current did not deep-copy slices")
	}
	// Invalid update must not persist or become visible.
	before := mgr2.Current()
	if _, err := mgr2.Update(func(c *Config) error { c.SyncIntervalMin = -5; return nil }); err == nil {
		t.Fatal("expected validation error")
	}
	if mgr2.Current().SyncIntervalMin != before.SyncIntervalMin {
		t.Fatal("invalid update mutated state")
	}
}

func TestManagerConcurrentReadsWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, err := mgr.Update(func(c *Config) error {
					c.MaxSessions = 10 + ((n + j) % 20)
					return nil
				})
				if err != nil {
					t.Errorf("update: %v", err)
					return
				}
				_ = mgr.Current()
			}
		}(i)
	}
	wg.Wait()
}

func TestResolveHomeOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WX_TODO_HOME", dir)
	h, err := ResolveHome("")
	if err != nil {
		t.Fatal(err)
	}
	if h.Root != dir || h.SocketPath != filepath.Join(dir, "core.sock") || h.AppDBPath != filepath.Join(dir, "app.db") {
		t.Fatalf("unexpected home: %+v", h)
	}
	if err := h.Ensure(); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{h.Root, h.DecryptedDir, h.SnapshotRoot, h.LogsDir} {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			t.Fatalf("missing dir %s", d)
		}
	}
	other, err := ResolveHome(filepath.Join(dir, "custom"))
	if err != nil || other.Root != filepath.Join(dir, "custom") {
		t.Fatalf("override failed: %+v %v", other, err)
	}
}

func TestConfigIgnoreSessionsAndNotifications(t *testing.T) {
	cfg := Default()
	if cfg.IgnoreSessions == nil || len(cfg.IgnoreSessions) != 0 {
		t.Fatalf("default ignore_sessions = %#v, want empty non-nil", cfg.IgnoreSessions)
	}
	if !cfg.NotificationsEnabled {
		t.Fatal("default notifications_enabled should be true")
	}
	cfg.IgnoreSessions = []string{" 群A ", "群A", "", "wxid_x"}
	cfg.Normalize()
	if len(cfg.IgnoreSessions) != 2 || cfg.IgnoreSessions[0] != "群A" || cfg.IgnoreSessions[1] != "wxid_x" {
		t.Fatalf("normalized ignore_sessions = %#v", cfg.IgnoreSessions)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	path := filepath.Join(t.TempDir(), "config.json")
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Update(func(c *Config) error {
		c.IgnoreSessions = []string{"群B", " wxid_y ", "群B"}
		c.NotificationsEnabled = false
		return nil
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	mgr2, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	got := mgr2.Current()
	if len(got.IgnoreSessions) != 2 || got.IgnoreSessions[0] != "群B" || got.IgnoreSessions[1] != "wxid_y" {
		t.Fatalf("reloaded ignore_sessions = %#v", got.IgnoreSessions)
	}
	if got.NotificationsEnabled {
		t.Fatal("reloaded notifications_enabled = true, want false")
	}
	// Mutating a returned copy must not leak into manager state.
	got.IgnoreSessions[0] = "hacked"
	if mgr2.Current().IgnoreSessions[0] == "hacked" {
		t.Fatal("Current did not deep-copy ignore_sessions")
	}
}

func TestConfigStrictnessAndNoiseKeywords(t *testing.T) {
	cfg := Default()
	if cfg.ExtractStrictness != "balanced" {
		t.Fatalf("default extract_strictness = %q, want balanced", cfg.ExtractStrictness)
	}
	if cfg.NoiseKeywords == nil || len(cfg.NoiseKeywords) != 0 {
		t.Fatalf("default noise_keywords = %#v, want empty non-nil", cfg.NoiseKeywords)
	}

	// Trimmed, deduplicated case-insensitively preserving first value.
	cfg.ExtractStrictness = " STRICT "
	cfg.NoiseKeywords = []string{" 拼多多 ", "AD", "ad", "", "拼多多", " 广告 "}
	cfg.Normalize()
	if cfg.ExtractStrictness != "strict" {
		t.Fatalf("normalized strictness = %q", cfg.ExtractStrictness)
	}
	if len(cfg.NoiseKeywords) != 3 || cfg.NoiseKeywords[0] != "拼多多" || cfg.NoiseKeywords[1] != "AD" || cfg.NoiseKeywords[2] != "广告" {
		t.Fatalf("normalized noise_keywords = %#v", cfg.NoiseKeywords)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate valid strictness/noise: %v", err)
	}

	// Empty strictness normalizes to balanced; unknown values fail validation.
	cfg.ExtractStrictness = ""
	cfg.Normalize()
	if cfg.ExtractStrictness != "balanced" {
		t.Fatalf("empty strictness = %q, want balanced", cfg.ExtractStrictness)
	}
	cfg.ExtractStrictness = "aggressive"
	cfg.Normalize()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "extract_strictness") {
		t.Fatalf("unknown strictness should fail validation: %v", err)
	}

	// Keyword rune limit (64) and entry limit (100).
	overLong := Default()
	overLong.NoiseKeywords = []string{strings.Repeat("长", 65)}
	if err := overLong.Validate(); err == nil || !strings.Contains(err.Error(), "noise") {
		t.Fatalf("65-rune keyword should fail validation: %v", err)
	}
	okLong := Default()
	okLong.NoiseKeywords = []string{strings.Repeat("长", 64)}
	if err := okLong.Validate(); err != nil {
		t.Fatalf("64-rune keyword should validate: %v", err)
	}
	tooMany := Default()
	for i := 0; i < 101; i++ {
		tooMany.NoiseKeywords = append(tooMany.NoiseKeywords, "kw"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+string(rune('A'+i/26)))
	}
	tooMany.Normalize()
	if len(tooMany.NoiseKeywords) <= 100 {
		t.Fatalf("test fixture should produce >100 unique keywords, got %d", len(tooMany.NoiseKeywords))
	}
	if err := tooMany.Validate(); err == nil || !strings.Contains(err.Error(), "100") {
		t.Fatalf(">100 keywords should fail validation: %v", err)
	}

	// Manager deep-copy and persistence round trip.
	path := filepath.Join(t.TempDir(), "config.json")
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Update(func(c *Config) error {
		c.ExtractStrictness = "relaxed"
		c.NoiseKeywords = []string{"拼多多", "AD", "ad"}
		return nil
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	got := mgr.Current()
	if got.ExtractStrictness != "relaxed" || len(got.NoiseKeywords) != 2 || got.NoiseKeywords[0] != "拼多多" || got.NoiseKeywords[1] != "AD" {
		t.Fatalf("updated config = %+v", got)
	}
	got.NoiseKeywords[0] = "hacked"
	if cur := mgr.Current(); cur.NoiseKeywords[0] != "拼多多" {
		t.Fatal("Current did not deep-copy noise_keywords")
	}
	mgr2, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded := mgr2.Current(); reloaded.ExtractStrictness != "relaxed" || len(reloaded.NoiseKeywords) != 2 {
		t.Fatalf("reloaded config = %+v", reloaded)
	}
}
