package redact

import (
	"strings"
	"testing"
)

func TestV20Final5ShortDateClockStopsCredentialContinuation(t *testing.T) {
	cleaned := ScrubChatText("临时密码：Ab~12?3 12-31 15:00 前提交报告")
	if strings.Contains(cleaned, "Ab~12?3") {
		t.Fatalf("credential first value leaked in %q", cleaned)
	}
	if !strings.Contains(cleaned, ChatCredentialPlaceholder) {
		t.Fatalf("credential placeholder missing in %q", cleaned)
	}
	if !strings.Contains(cleaned, "12-31 15:00 前提交报告") {
		t.Fatalf("short date + explicit clock swallowed as continuation group: %q", cleaned)
	}

	// Invalid month/day with a clock is not a date boundary and remains a
	// grouped credential continuation.
	grouped := ScrubChatText("验证码：12 34-56 15:00")
	if grouped != ChatCredentialPlaceholder+" 15:00" {
		t.Fatalf("grouped credential scrub = %q, want placeholder plus clock", grouped)
	}
}
