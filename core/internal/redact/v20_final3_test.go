package redact

import (
	"strings"
	"testing"
)

func TestV20Final3CredentialBoundaryPreservesFollowingDateTime(t *testing.T) {
	raw := "临时密码：Ab~12?3 2026-12-31 15:00 前提交报告"
	got := ScrubChatText(raw)
	if strings.Contains(got, "Ab~12?3") {
		t.Fatalf("temp password leaked in %q", got)
	}
	if want := ChatCredentialPlaceholder + " 2026-12-31 15:00 前提交报告"; got != want {
		t.Fatalf("ScrubChatText = %q, want %q", got, want)
	}

	// A grouped code must stop before a following ISO date/time as well.
	grouped := ScrubChatText("验证码：1 2 3 4 5 6 2026-12-31 15:00 前提交报告")
	for _, leak := range []string{"1 2 3 4", "5 6", "123456"} {
		if strings.Contains(grouped, leak) {
			t.Fatalf("grouped code leaked %q in %q", leak, grouped)
		}
	}
	if !strings.Contains(grouped, "2026-12-31 15:00 前提交报告") {
		t.Fatalf("following date/time swallowed by grouped code: %q", grouped)
	}
	if n := strings.Count(grouped, ChatCredentialPlaceholder); n != 1 {
		t.Fatalf("credential placeholder count = %d in %q, want 1", n, grouped)
	}
}
