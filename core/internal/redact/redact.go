// Package redact provides defensive secret scrubbing for data leaving the
// core daemon (message context, sync alert metadata, error text).
//
// It scrubs high-confidence secret tokens (API-key-looking sk- values, Bearer
// tokens, and long 64-96 character hex keys) without altering ordinary prose,
// ULIDs, file paths, or short hexadecimal identifiers.
package redact

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	hexKeyPattern = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{64,96}\b`)
	apiKeyPattern = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{4,}\b`)
	bearerPattern = regexp.MustCompile(`(?i)\b(Bearer)[ \t]+[A-Za-z0-9._~+/=-]{6,}`)

	// Labelled credential rules shared with the image-summary sanitizer:
	// remote-assist codes, verification codes and temporary passwords.
	credentialPattern = regexp.MustCompile(`(?i)(?:远程(?:协助|控制|桌面)?(?:码|密码|口令)|验证码|校验码|动态码|一次性密码|临时密码|临时口令|提取码|登录码)\s*(?:是|为)?\s*[:：]?\s*[A-Za-z0-9_-](?:\s?[A-Za-z0-9_-]){3,15}`)
	phonePattern      = regexp.MustCompile(`\b(?:\+?86[-\s]?)?1[3-9]\d{9}\b`)
	emailPattern      = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	wxidPattern       = regexp.MustCompile(`(?i)\bwxid_[A-Za-z0-9_-]+`)
	digestLineNumRe   = regexp.MustCompile(`^\s*#\d+\s*`)
	imageMarkerRe     = regexp.MustCompile(`\[附图(?:\s+img_\d+[^\]]*)?\]`)
)

// ChatCredentialPlaceholder replaces labelled verification/remote-assist codes
// and temporary passwords in chat text.
const ChatCredentialPlaceholder = "已提供远程/临时凭证（请查看原图）"

// Scrub replaces accidental secret tokens in s with [REDACTED] markers.
// It is safe to call on chat message content, task titles, and other
// human-readable strings.
func Scrub(s string) string {
	if s == "" {
		return s
	}
	s = hexKeyPattern.ReplaceAllString(s, "[REDACTED]")
	s = apiKeyPattern.ReplaceAllString(s, "sk-[REDACTED]")
	s = bearerPattern.ReplaceAllString(s, "$1 [REDACTED]")
	return s
}

// ScrubChatText is the shared low-level sanitizer for persisted dismiss
// feedback (titles, reasons, context previews, edits and recaptures). It must
// run BEFORE any rune truncation so a partially cut token can never survive.
//
// Order: strip forged digest line prefixes and image markers, remove control
// characters and collapse whitespace, then scrub labelled credentials, API
// keys/Bearer/hex secrets, high-confidence phone numbers, emails and wxid_
// identifiers.
func ScrubChatText(raw string) string {
	if raw == "" {
		return ""
	}
	// Normalize line endings and strip any line-leading forged "#N".
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	for i, line := range lines {
		lines[i] = digestLineNumRe.ReplaceAllString(line, "")
	}
	s := strings.Join(lines, " ")
	// Remove forged native-image markers such as "[附图 img_1]".
	s = imageMarkerRe.ReplaceAllString(s, " ")
	// Remove control characters and collapse every whitespace run into one space.
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if r == '\ufeff' {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	s = strings.TrimSpace(b.String())
	if s == "" {
		return ""
	}
	// Labelled credentials -> fixed placeholder phrase, then general secrets.
	s = credentialPattern.ReplaceAllString(s, ChatCredentialPlaceholder)
	s = Scrub(s)
	s = phonePattern.ReplaceAllString(s, "[REDACTED]")
	s = emailPattern.ReplaceAllString(s, "[REDACTED]")
	s = wxidPattern.ReplaceAllString(s, "[REDACTED]")
	return strings.Join(strings.Fields(s), " ")
}
