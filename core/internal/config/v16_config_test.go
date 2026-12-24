package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestV16SelfAliasesAndMentionOnlyDefaultsNormalize(t *testing.T) {
	cfg := Default()
	if cfg.SelfAliases == nil || len(cfg.SelfAliases) != 0 {
		t.Fatalf("default self_aliases = %#v, want empty non-nil", cfg.SelfAliases)
	}
	if cfg.MentionOnlySessions == nil || len(cfg.MentionOnlySessions) != 0 {
		t.Fatalf("default mention_only_sessions = %#v, want empty non-nil", cfg.MentionOnlySessions)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config invalid: %v", err)
	}

	cfg.SelfAliases = []string{" 皖桐 ", "皖桐", "ALIAS", "alias", "吾\x00名\n字", "", "   "}
	cfg.MentionOnlySessions = []string{" 53620460222@chatroom ", "53620460222@chatroom", "", "123@chatroom"}
	cfg.Normalize()
	if len(cfg.SelfAliases) != 3 || cfg.SelfAliases[0] != "皖桐" || cfg.SelfAliases[1] != "ALIAS" || cfg.SelfAliases[2] != "吾名字" {
		// Control chars are stripped (not replaced with spaces).
		t.Fatalf("normalized self_aliases = %#v", cfg.SelfAliases)
	}
	if len(cfg.MentionOnlySessions) != 2 || cfg.MentionOnlySessions[0] != "53620460222@chatroom" || cfg.MentionOnlySessions[1] != "123@chatroom" {
		t.Fatalf("normalized mention_only_sessions = %#v", cfg.MentionOnlySessions)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate normalized: %v", err)
	}

	// Limits: max 16 self aliases, <=32 runes each, max 200 mention-only.
	tooMany := Default()
	for i := 0; i < MaxSelfAliases+1; i++ {
		tooMany.SelfAliases = append(tooMany.SelfAliases, "别名"+string(rune('A'+i)))
	}
	if err := tooMany.Validate(); err == nil || !strings.Contains(err.Error(), "self_aliases") {
		t.Fatalf(">%d self aliases should fail: %v", MaxSelfAliases, err)
	}
	tooLong := Default()
	tooLong.SelfAliases = []string{strings.Repeat("长", MaxSelfAliasRunes+1)}
	if err := tooLong.Validate(); err == nil || !strings.Contains(err.Error(), "self alias") {
		t.Fatalf("overlong self alias should fail: %v", err)
	}
	okLong := Default()
	okLong.SelfAliases = []string{strings.Repeat("长", MaxSelfAliasRunes)}
	if err := okLong.Validate(); err != nil {
		t.Fatalf("max-length self alias should validate: %v", err)
	}
	tooManyMention := Default()
	tooManyMention.MentionOnlySessions = make([]string, 0, MaxMentionOnlySessions+1)
	for i := 0; i < MaxMentionOnlySessions+1; i++ {
		tooManyMention.MentionOnlySessions = append(tooManyMention.MentionOnlySessions, "talker-"+string(rune('a'+i%26))+string(rune('A'+i/26)))
	}
	if err := tooManyMention.Validate(); err == nil || !strings.Contains(err.Error(), "mention_only_sessions") {
		t.Fatalf(">%d mention_only_sessions should fail: %v", MaxMentionOnlySessions, err)
	}
}

func TestV16ConfigManagerPersistenceAndDeepCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	mgr, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := mgr.Update(func(c *Config) error {
		c.SelfAliases = []string{" 皖桐 ", "alice", "ALICE"}
		c.MentionOnlySessions = []string{"53620460222@chatroom", " 123@chatroom ", ""}
		return nil
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if len(updated.SelfAliases) != 2 || updated.SelfAliases[0] != "皖桐" || updated.SelfAliases[1] != "alice" {
		t.Fatalf("updated self_aliases = %#v", updated.SelfAliases)
	}
	if len(updated.MentionOnlySessions) != 2 || updated.MentionOnlySessions[0] != "53620460222@chatroom" || updated.MentionOnlySessions[1] != "123@chatroom" {
		t.Fatalf("updated mention_only_sessions = %#v", updated.MentionOnlySessions)
	}
	// Deep copy on Current.
	got := mgr.Current()
	got.SelfAliases[0] = "hacked"
	got.MentionOnlySessions[0] = "hacked"
	cur := mgr.Current()
	if cur.SelfAliases[0] != "皖桐" || cur.MentionOnlySessions[0] != "53620460222@chatroom" {
		t.Fatalf("Current did not deep-copy new slices: %+v", cur)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"self_aliases"`, `"mention_only_sessions"`, "53620460222@chatroom"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("config.json missing %q: %s", want, raw)
		}
	}
	mgr2, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := mgr2.Current()
	if len(reloaded.SelfAliases) != 2 || len(reloaded.MentionOnlySessions) != 2 {
		t.Fatalf("reloaded config = %+v", reloaded)
	}
}
