package config

import (
	"strings"
	"testing"
)

func TestRemindersConfigDefaultsNormalizeAndValidate(t *testing.T) {
	cfg := Default()
	if cfg.RemindersEnabled {
		t.Fatal("reminders_enabled must default to false (opt-in)")
	}
	if cfg.RemindersListName != "微信待办" {
		t.Fatalf("default reminders_list_name = %q", cfg.RemindersListName)
	}
	cfg.RemindersListName = "  工作 待办\n列表\x00 "
	cfg.Normalize()
	if cfg.RemindersListName != "工作 待办 列表" {
		t.Fatalf("normalized reminders_list_name = %q", cfg.RemindersListName)
	}
	cfg.RemindersListName = "   \n\t "
	cfg.Normalize()
	if cfg.RemindersListName != DefaultRemindersListName {
		t.Fatalf("blank reminders_list_name = %q, want default", cfg.RemindersListName)
	}
	// 64 runes is allowed, 65 is rejected.
	cfg.RemindersListName = strings.Repeat("名", MaxRemindersListNameRunes)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("64-rune list name rejected: %v", err)
	}
	cfg.RemindersListName = strings.Repeat("名", MaxRemindersListNameRunes+1)
	if err := cfg.Validate(); err == nil {
		t.Fatal("65-rune list name should be rejected")
	}
	// Raw control characters are rejected even before Normalize.
	cfg = Default()
	cfg.RemindersListName = "bad\nname"
	if err := cfg.Validate(); err == nil {
		t.Fatal("control characters in raw list name should be rejected")
	}
}
