// Package redact provides defensive secret scrubbing for data leaving the
// core daemon (message context, sync alert metadata, error text).
//
// It scrubs high-confidence secret tokens (API-key-looking sk- values, Bearer
// tokens, and long 64-96 character hex keys) without altering ordinary prose,
// ULIDs, file paths, or short hexadecimal identifiers.
package redact

import "regexp"

var (
	hexKeyPattern = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{64,96}\b`)
	apiKeyPattern = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{4,}\b`)
	bearerPattern = regexp.MustCompile(`(?i)\b(Bearer)[ \t]+[A-Za-z0-9._~+/=-]{6,}`)
)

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
