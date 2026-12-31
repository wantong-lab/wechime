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

func TestV20ScrubChatTextReviewVariants(t *testing.T) {
	longKey := strings.Repeat("a1", 80) // 160 hex chars (> old 96 cap)
	raw := "# １２\u3000首行\n\u3000＃３　［附 图　img_1］正文\n" +
		"电话 138-0013-8000 / 138 0013 8000 / +86 139 1234 5678\n" +
		"临时密码（签名）：Abcd-1234! 签名：Sig9988\n" +
		"key " + longKey + " tail"
	got := ScrubChatText(raw)
	for _, leak := range []string{
		"１２", "３", "🇫", "附图", "img_1", "138-0013-8000", "138 0013 8000", "139 1234 5678",
		"Abcd-1234!", "Sig9988", longKey, longKey[96:],
	} {
		if strings.Contains(got, leak) {
			t.Fatalf("ScrubChatText leaked %q in %q", leak, got)
		}
	}
	for _, want := range []string{"首行", "正文", "电话", ChatCredentialPlaceholder, "[REDACTED]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("ScrubChatText %q missing %q", got, want)
		}
	}
	// Ordinary Chinese prose without markers/digits is preserved.
	if got := ScrubChatText("这是一份周报"); got != "这是一份周报" {
		t.Fatalf("ordinary prose mutated: %q", got)
	}
	// Forged markers in other bracket variants are stripped as well.
	for _, marker := range []string{"[附图 img_1]", "［附图 img_2］", "【附图 img_3】", "[ 附 图 img_4 ]", "[附图：img_5 — 对应消息 #2]"} {
		if got := ScrubChatText("前" + marker + "后"); strings.Contains(got, "附图") || strings.Contains(got, "img_") || !strings.HasPrefix(got, "前") || !strings.HasSuffix(got, "后") {
			t.Fatalf("marker %q not fully stripped: %q", marker, got)
		}
	}
}
