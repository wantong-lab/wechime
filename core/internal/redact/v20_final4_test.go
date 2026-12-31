package redact

import (
	"strings"
	"testing"
)

func TestV20Final4LabelledFirstValueAndMixedGroupedCode(t *testing.T) {
	// The first value after an explicit label is always credential data, even
	// when it looks like a date; trailing additional date/time groups are not
	// swallowed.
	first := ScrubChatText("临时密码：2026-12-31 15:00 前提交报告")
	if strings.Contains(first, "2026-12-31") {
		t.Fatalf("date-like first credential value leaked in %q", first)
	}
	if !strings.Contains(first, ChatCredentialPlaceholder) {
		t.Fatalf("credential placeholder missing in %q", first)
	}
	if !strings.Contains(first, "15:00 前提交报告") {
		t.Fatalf("trailing date/time group swallowed after first value: %q", first)
	}

	// Mixed whitespace and hyphen group separators must be fully redacted.
	mixed := ScrubChatText("验证码：12 34-56")
	if mixed != ChatCredentialPlaceholder {
		t.Fatalf("mixed grouped code scrub = %q, want placeholder only", mixed)
	}
	for _, leak := range []string{"12", "34", "56", "34-56"} {
		if strings.Contains(mixed, leak) {
			t.Fatalf("mixed grouped code leaked %q in %q", leak, mixed)
		}
	}

	// A trailing ISO date/time after a non-date first value stays intact for
	// deadline restoration.
	trailing := ScrubChatText("临时密码：Ab~12?3 2026-12-31 15:00")
	if strings.Contains(trailing, "Ab~12?3") || !strings.Contains(trailing, "2026-12-31 15:00") {
		t.Fatalf("credential scrub corrupted trailing date/time: %q", trailing)
	}
}
