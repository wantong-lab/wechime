package redact

import (
	"strings"
	"testing"
)

func TestScrubSecretTokens(t *testing.T) {
	hex64 := strings.Repeat("ab", 32)
	hex96 := strings.Repeat("cd", 48)
	raw := "key=" + hex64 + " 0x" + hex96 +
		" api=sk-live-abcdef123456 auth=Bearer eyJhbGciOiJIUzI1NiJ9.payload " +
		"id=01HQZK9X8V7Y6W5T4S3R2Q1P0N 短hash=deadbeef 普通中文文本"
	got := Scrub(raw)
	for _, secret := range []string{hex64, hex96, "sk-live-abcdef123456", "eyJhbGciOiJIUzI1NiJ9.payload"} {
		if strings.Contains(got, secret) {
			t.Fatalf("Scrub leaked %q: %q", secret, got)
		}
	}
	for _, want := range []string{"[REDACTED]", "sk-[REDACTED]", "Bearer [REDACTED]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("Scrub result %q missing %q", got, want)
		}
	}
	for _, keep := range []string{"01HQZK9X8V7Y6W5T4S3R2Q1P0N", "deadbeef", "普通中文文本"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("Scrub altered innocuous text %q: %q", keep, got)
		}
	}
	if Scrub("") != "" {
		t.Fatal("empty input should stay empty")
	}
}
