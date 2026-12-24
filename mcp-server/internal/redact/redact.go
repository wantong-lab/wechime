// Package redact provides defensive secret scrubbing for anything emitted by
// the MCP server (tool results, error messages, status payloads).
//
// The core daemon already masks secrets, but the MCP server is the last hop
// before data reaches an LLM client, so it applies a second layer of defence:
//   - full-length hex keys (Scrub: >= 32 hex chars; Sanitize: 64-96 hex chars)
//   - API-key-looking tokens (sk-...)
//   - Bearer authorization tokens
//   - fields whose names imply secret material are redacted wholesale
//   - field names that explicitly describe masked/counted metadata are kept.
package redact

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	hexSecretPattern     = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{32,}\b`)
	apiKeyPattern        = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)
	generalHexKeyPattern = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{64,96}\b`)
	generalAPIKeyPattern = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{4,}\b`)
	bearerTokenPattern   = regexp.MustCompile(`(?i)\b(Bearer)[ \t]+[A-Za-z0-9._~+/=-]{6,}`)
)

// Scrub removes high-confidence secret patterns from an arbitrary string.
// It is safe to call on paths, IDs, and human-readable error messages: long
// hexadecimal runs (>= 32), sk- API-key tokens, and Bearer tokens are replaced.
func Scrub(s string) string {
	if s == "" {
		return s
	}
	s = hexSecretPattern.ReplaceAllString(s, "[REDACTED]")
	s = apiKeyPattern.ReplaceAllString(s, "sk-[REDACTED]")
	s = bearerTokenPattern.ReplaceAllString(s, "$1 [REDACTED]")
	return s
}

// scrubToolString applies the defense-in-depth scrub used for successful tool
// payloads: 64-96 hex secrets, sk- API keys (shorter prefixes too), and Bearer
// tokens. Shorter hashes, ULIDs, Chinese text, paths, and ordinary prose are
// left unchanged.
func scrubToolString(s string) string {
	if s == "" {
		return s
	}
	s = generalHexKeyPattern.ReplaceAllString(s, "[REDACTED]")
	s = generalAPIKeyPattern.ReplaceAllString(s, "sk-[REDACTED]")
	s = bearerTokenPattern.ReplaceAllString(s, "$1 [REDACTED]")
	return s
}

// sensitiveNames are normalized field names whose scalar values must never be
// exposed, even if the value is shorter than the hex pattern.
var sensitiveNames = map[string]struct{}{
	"key":            {},
	"key_hex":        {},
	"keyhex":         {},
	"keys":           {},
	"raw_key":        {},
	"rawkey":         {},
	"enc_key":        {},
	"encryption_key": {},
	"db_key":         {},
	"db_keys":        {},
	"api_key":        {},
	"llm_api_key":    {},
	"secret":         {},
	"password":       {},
	"passwd":         {},
	"token":          {},
	"access_token":   {},
	"refresh_token":  {},
	"private_key":    {},
}

// safeSuffixes are metadata fields that legitimately describe secret state
// without containing the secret itself (for example key_count or api_key_masked).
var safeSuffixes = []string{
	"_masked",
	"_preview",
	"_set",
	"_count",
	"_present",
	"_configured",
	"_required",
	"_id",
	"_name",
	"_path",
	"_dir",
	"_file",
	"_type",
	"_hint",
	"_length",
	"_bits",
	"_available",
	"_status",
}

func normalizeName(name string) string {
	var b strings.Builder
	var prev rune
	for i, r := range name {
		if r == '-' || r == ' ' || r == '.' {
			b.WriteRune('_')
		} else if i > 0 && unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)) {
			b.WriteRune('_')
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(unicode.ToLower(r))
		}
		prev = r
	}
	return b.String()
}

func isSensitiveName(name string) bool {
	n := normalizeName(name)
	if _, ok := sensitiveNames[n]; ok {
		return true
	}
	for _, suffix := range safeSuffixes {
		if strings.HasSuffix(n, suffix) {
			return false
		}
	}
	return strings.Contains(n, "key") ||
		strings.Contains(n, "secret") ||
		strings.Contains(n, "password") ||
		strings.Contains(n, "passwd") ||
		strings.Contains(n, "token")
}

// Sanitize returns a deep, redacted copy of an arbitrary decoded JSON value.
// It is safe to apply to every successful tool response. Maps and slices are
// copied so the caller's value is never mutated. Fields whose names imply raw
// secret material are replaced with "[REDACTED]" (while masked previews and
// counts are preserved), and every string — including nested ones — is scrubbed
// for sk- keys, Bearer tokens, and 64-96 character hex secrets. ULIDs, Chinese
// text, paths, and ordinary prose are left intact.
func Sanitize(v any) any {
	return sanitizeValue(v)
}

// WechatStatus returns a deep, redacted copy of a decoded /v1/wechat/status
// JSON payload. It shares the same defense-in-depth sanitizer as Sanitize.
func WechatStatus(v any) any {
	return Sanitize(v)
}

func sanitizeValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = sanitizeField(k, val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = sanitizeValue(item)
		}
		return out
	default:
		return sanitizeScalar(v)
	}
}

func sanitizeField(key string, val any) any {
	if isSensitiveName(key) {
		switch x := val.(type) {
		case string:
			if x == "" {
				return ""
			}
			return "[REDACTED]"
		case map[string]any:
			// Keep structure for key maps (e.g. per-database key metadata) but
			// redact every secret-ish leaf inside.
			return sanitizeValue(x)
		case []any:
			out := make([]any, len(x))
			for i, item := range x {
				switch inner := item.(type) {
				case string:
					if inner == "" {
						out[i] = ""
					} else {
						out[i] = "[REDACTED]"
					}
				case map[string]any, []any:
					out[i] = sanitizeValue(inner)
				default:
					out[i] = sanitizeScalar(inner)
				}
			}
			return out
		default:
			return sanitizeScalar(val)
		}
	}
	return sanitizeValue(val)
}

func sanitizeScalar(v any) any {
	if s, ok := v.(string); ok {
		return scrubToolString(s)
	}
	return v
}
