package redact

import (
	"strings"
	"testing"
)

func TestV20Final6InvalidShortDateRemainsCredentialGroup(t *testing.T) {
	cleaned := ScrubChatText("验证码：12 02-31 15:00")
	if strings.Contains(cleaned, "02-31") {
		t.Fatalf("invalid date-shaped continuation group leaked in %q", cleaned)
	}
	if cleaned != ChatCredentialPlaceholder+" 15:00" {
		t.Fatalf("scrub = %q, want placeholder plus trailing clock", cleaned)
	}
}
