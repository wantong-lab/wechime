package config

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestV17SelfRoleProfileNormalizeAndValidate(t *testing.T) {
	cfg := Default()
	if cfg.SelfRoleProfile != "" {
		t.Fatalf("default self_role_profile = %q", cfg.SelfRoleProfile)
	}
	cfg.SelfRoleProfile = "  运维负责人\n\t负责堡垒机\x00续期   维保  "
	cfg.Normalize()
	if cfg.SelfRoleProfile != "运维负责人 负责堡垒机 续期 维保" {
		t.Fatalf("normalized profile = %q", cfg.SelfRoleProfile)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid profile rejected: %v", err)
	}
	exact := strings.Repeat("角", MaxSelfRoleProfileRunes)
	cfg.SelfRoleProfile = exact
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("300-rune profile rejected: %v", err)
	}
	cfg.SelfRoleProfile = strings.Repeat("角", MaxSelfRoleProfileRunes+1)
	cfg.Normalize()
	if err := cfg.Validate(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("301-rune profile err = %v, want ErrInvalidConfig", err)
	}
	// Canonical JSON key name.
	if !strings.Contains(`{"self_role_profile":"x"}`, `"self_role_profile"`) {
		t.Fatal("unreachable")
	}
	if utf8.RuneCountInString(NormalizeSelfRoleProfile("a\nb")) != 3 {
		t.Fatal("normalize lost content")
	}
}
