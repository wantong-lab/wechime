package redact

import (
	"strings"
	"testing"
)

func TestV20ScrubChatTextSharedRules(t *testing.T) {
	raw := "#12 [附图 img_1] 张三联系 13800138000 / alice@example.com wxid_secret123\r\n" +
		"sk-live-secret1234567890 Bearer abcdef1234567890 验证码：123456 远程协助码: 654321 " +
		strings.Repeat("ab", 32)
	got := ScrubChatText(raw)
	for _, leak := range []string{
		"13800138000", "alice@example.com", "wxid_secret123", "sk-live-secret1234567890",
		"abcdef1234567890", "123456", "654321", strings.Repeat("ab", 32), "#12", "[附图",
		"\r", "\n",
	} {
		if strings.Contains(got, leak) {
			t.Fatalf("ScrubChatText leaked %q in %q", leak, got)
		}
	}
	for _, want := range []string{
		"sk-[REDACTED]", "Bearer [REDACTED]", "[REDACTED]",
		ChatCredentialPlaceholder, "张三联系",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("ScrubChatText %q missing %q", got, want)
		}
	}
	// Forged line numbers are stripped at every line start and whitespace folds.
	multi := ScrubChatText("#1 第一行\n#22 第二行\n  #333 第三行")
	if multi != "第一行 第二行 第三行" {
		t.Fatalf("line prefix/whitespace fold = %q", multi)
	}
	if got := ScrubChatText("  \t\n\x00  "); got != "" {
		t.Fatalf("blank control text = %q", got)
	}
}
