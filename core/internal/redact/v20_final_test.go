package redact

import (
	"strings"
	"testing"
)

func TestV20FinalCredentialCharsetGroupedCodesAndBearerTab(t *testing.T) {
	raw := "临时密码：Ab~12?3。验证码 123 456。校验码：12-34-56。动态码：987 654。" +
		"Bearer\tsecretToken12345"
	got := ScrubChatText(raw)
	for _, leak := range []string{
		"Ab~12?3", "123 456", "12-34-56", "987 654",
		"secretToken12345", "\t",
	} {
		if strings.Contains(got, leak) {
			t.Fatalf("ScrubChatText leaked %q in %q", leak, got)
		}
	}
	if !strings.Contains(got, ChatCredentialPlaceholder) {
		t.Fatalf("credential placeholder missing in %q", got)
	}
	if !strings.Contains(got, "Bearer [REDACTED]") {
		t.Fatalf("Bearer tab not scrubbed in %q", got)
	}
	// Scrub itself (not only the chat sanitizer) must scrub a tab-separated token.
	if direct := Scrub("Authorization: Bearer\tsecretToken12345 tail"); strings.Contains(direct, "secretToken12345") {
		t.Fatalf("Scrub leaked Bearer tab token: %q", direct)
	}
	// Common prose containing ~ and ? must not be altered when not labelled.
	if prose := ScrubChatText("流程配置 v2.0 是否完成？"); prose != "流程配置 v2.0 是否完成？" {
		t.Fatalf("ordinary prose mutated: %q", prose)
	}
}

func TestV20Final2GroupedCodesAllDigitsScrubbed(t *testing.T) {
	raw := "验证码：1 2 3 4 5 6。校验码 1 2 3 4 5 6 7 8。" +
		"动态码：12 - 34 - 56 - 78。临时密码：Ab~12?3。"
	got := ScrubChatText(raw)
	for _, leak := range []string{
		"1 2 3 4", "5 6", "7 8", "12 - 34", "56", "78", "Ab~12?3",
	} {
		if strings.Contains(got, leak) {
			t.Fatalf("ScrubChatText leaked grouped code fragment %q in %q", leak, got)
		}
	}
	if strings.ContainsAny(got, "0123456789") {
		t.Fatalf("grouped codes left trailing digits in %q", got)
	}
	if n := strings.Count(got, ChatCredentialPlaceholder); n != 4 {
		t.Fatalf("credential placeholder count = %d in %q, want 4", n, got)
	}
}
