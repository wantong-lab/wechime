// Package redact provides defensive secret scrubbing for data leaving the
// core daemon (message context, sync alert metadata, error text).
//
// It scrubs high-confidence secret tokens (API-key-looking sk- values, Bearer
// tokens, and long 64+ character hex keys) without altering ordinary prose,
// ULIDs, file paths, or short hexadecimal identifiers.
package redact

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	apiKeyPattern = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{4,}`)
	bearerPattern = regexp.MustCompile(`(?i)\b(Bearer)\s+[A-Za-z0-9._~+/=-]{6,}`)

	// Labelled credential rules shared with the image-summary sanitizer:
	// remote-assist codes, verification codes and temporary passwords
	// (including signed/parenthesised labels). This pattern matches only the
	// label prefix; scrubLabelledCredentials bounds the following value so
	// multi-group codes stay short and a trailing date/time is never swallowed.
	credentialPattern   = regexp.MustCompile(`(?i)(?:(?:签名)?(?:远程(?:协助|控制|桌面)?(?:码|密码|口令)|(?:短信)?验证码|校验码|动态(?:码|密码)|一次性(?:密码|口令)|临时(?:登录)?(?:密码|口令)|提取码|登录码|签名密码|签名口令|签名)\s*(?:[（(][^）)\r\n]{0,24}[）)])?\s*(?:是|为)?\s*[:：]?\s*)`)
	isoCredentialDateRe = regexp.MustCompile(`^\d{4}[-/]\d{1,2}[-/]\d{1,2}$`)
	clockCredentialRe   = regexp.MustCompile(`^\d{1,2}[:：]\d{2}$`)
	// Phone values accept ASCII digits only; hyphen/space separated variants
	// such as 138-0013-8000 and 138 0013 8000 are matched as one number.
	phonePattern    = regexp.MustCompile(`(?:\+?86[-\s]?)?1[3-9]\d(?:[-\s]?\d){8}`)
	emailPattern    = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	wxidPattern     = regexp.MustCompile(`(?i)\bwxid_[A-Za-z0-9_-]+`)
	imageMarkerOpen = map[rune]rune{'[': ']', '［': '］', '【': '】'}
)

// ChatCredentialPlaceholder replaces labelled verification/remote-assist codes
// and temporary passwords in chat text.
const ChatCredentialPlaceholder = "已提供远程/临时凭证（请查看原图）"

const credentialPunctuation = "!@#$%^&*()_-+=[]{}|\\:;\"'<>,.?/~"

func isCredentialTokenByte(b byte) bool {
	return isASCIIWordByte(b) || strings.IndexByte(credentialPunctuation, b) >= 0
}

func isASCIIAlnumByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func looksLikeDateTimeToken(token string) bool {
	core := strings.TrimRight(token, ".,;!?")
	return isoCredentialDateRe.MatchString(core) || clockCredentialRe.MatchString(core)
}

// isCredentialGroupBoundary reports whether a short continuation group ends at
// a real token boundary. Colon/slash/hyphen and Chinese date/time units are
// excluded so clock and ISO date fragments can never be consumed piecemeal.
func isCredentialGroupBoundary(s string, pos int) bool {
	if pos >= len(s) {
		return true
	}
	b := s[pos]
	if b >= utf8.RuneSelf {
		r, _ := utf8.DecodeRuneInString(s[pos:])
		switch r {
		case '年', '月', '日', '号', '時', '时', '点', '點', '分', '秒', '钟', '鐘', '：':
			return false
		default:
			return true
		}
	}
	switch b {
	case ' ', '\t', ',', '.', ';', '!', '?', ')', ']', '}', '"', '\'':
		if (b == '.' || b == ',' || b == ';') && pos+1 < len(s) && isASCIIAlnumByte(s[pos+1]) {
			return false
		}
		return true
	default:
		return false
	}
}

// isShortDateClockBoundary reports whether the token s[start:end] is a valid
// short MM-DD date immediately followed by an explicit HH:MM clock (for
// example "12-31 15:00"). Such trailing date/time expressions must never be
// swallowed as credential continuation groups.
func isShortDateClockBoundary(s string, start, end int) bool {
	token := s[start:end]
	parts := strings.Split(token, "-")
	if len(parts) != 2 || len(parts[0]) < 1 || len(parts[0]) > 2 || len(parts[1]) < 1 || len(parts[1]) > 2 {
		return false
	}
	for _, part := range parts {
		for i := 0; i < len(part); i++ {
			if !isDigitByte(part[i]) {
				return false
			}
		}
	}
	month, err1 := strconv.Atoi(parts[0])
	day, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || month < 1 || month > 12 || day < 1 || day > 31 {
		return false
	}
	// Validate the calendar date against a leap-year reference so impossible
	// forms such as "02-31" remain credential continuation groups.
	probe := time.Date(2024, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if probe.Month() != time.Month(month) || probe.Day() != day {
		return false
	}
	i := end
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	hourStart := i
	for i < len(s) && isDigitByte(s[i]) && i-hourStart < 2 {
		i++
	}
	if i == hourStart || i >= len(s) {
		return false
	}
	hour, _ := strconv.Atoi(s[hourStart:i])
	if s[i] == ':' {
		i++
	} else if strings.HasPrefix(s[i:], "：") {
		i += len("：")
	} else {
		return false
	}
	minuteStart := i
	for i < len(s) && isDigitByte(s[i]) && i-minuteStart < 2 {
		i++
	}
	if i-minuteStart != 2 || (i < len(s) && isDigitByte(s[i])) {
		return false
	}
	minute, _ := strconv.Atoi(s[minuteStart:i])
	return hour >= 0 && hour <= 23 && minute >= 0 && minute <= 59
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

// continuationCredentialTokenEnd consumes one short grouped code fragment
// after the labelled first value. Hyphens may join alphanumeric chunks (for
// example "34-56" in "12 34-56"), while ISO dates, short dates followed by an
// explicit clock and standalone clock tokens are rejected.
func continuationCredentialTokenEnd(s string, start int) (int, int, bool) {
	j := start
	chunks := 0
	for {
		chunkStart := j
		for j < len(s) && isASCIIAlnumByte(s[j]) {
			j++
		}
		if j-chunkStart < 1 || j-chunkStart > 4 {
			return start, 0, false
		}
		chunks++
		if j < len(s) && s[j] == '-' && j+1 < len(s) && isASCIIAlnumByte(s[j+1]) {
			j++
			continue
		}
		break
	}
	if looksLikeDateTimeToken(s[start:j]) || isShortDateClockBoundary(s, start, j) || !isCredentialGroupBoundary(s, j) {
		return start, 0, false
	}
	return j, chunks, true
}

// credentialValueEnd always consumes the credential first value immediately
// after its label, even when it looks like a date. Only additional grouped
// fragments are bounded against following dates/times and ordinary prose.
func credentialValueEnd(s string, start int) (int, bool) {
	if start >= len(s) || !isCredentialTokenByte(s[start]) {
		return 0, false
	}
	i := start
	for i < len(s) && isCredentialTokenByte(s[i]) {
		i++
	}
	end := i
	totalGroups := 0
	for totalGroups < 15 {
		j := end
		if j >= len(s) || (s[j] != ' ' && s[j] != '\t') {
			break
		}
		for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		if j < len(s) && s[j] == '-' {
			j++
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
		}
		if j >= len(s) || !isASCIIAlnumByte(s[j]) {
			break
		}
		groupEnd, chunks, ok := continuationCredentialTokenEnd(s, j)
		if !ok || chunks > 15-totalGroups {
			break
		}
		end = groupEnd
		totalGroups += chunks
	}
	return end, true
}

// scrubLabelledCredentials replaces labelled credential values without letting
// the value matcher cross into following dates, times or ordinary prose.
func scrubLabelledCredentials(s string) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	last := 0
	search := 0
	changed := false
	for search < len(s) {
		loc := credentialPattern.FindStringIndex(s[search:])
		if loc == nil {
			break
		}
		labelStart := search + loc[0]
		valueStart := search + loc[1]
		end, ok := credentialValueEnd(s, valueStart)
		if !ok {
			next := valueStart
			if next <= labelStart {
				next = labelStart + 1
			}
			search = next
			continue
		}
		if !changed {
			b.Grow(len(s))
			changed = true
		}
		b.WriteString(s[last:labelStart])
		b.WriteString(ChatCredentialPlaceholder)
		last = end
		search = end
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// Scrub replaces accidental secret tokens in s with [REDACTED] markers.
// It is safe to call on chat message content, task titles, and other
// human-readable strings.
func Scrub(s string) string {
	if s == "" {
		return s
	}
	s = scrubHexKeys(s)
	s = apiKeyPattern.ReplaceAllString(s, "sk-[REDACTED]")
	s = bearerPattern.ReplaceAllString(s, "$1 [REDACTED]")
	return s
}

func isASCIIWordByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isASCIIHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// scrubHexKeys removes complete 64+ hex-character key tokens (with optional
// 0x prefix). Matching the full bounded word avoids leaving a surviving tail
// on overlong keys. The 64 KiB upper bound keeps multi-megabyte plain
// alphabetic payloads (uploaded text blobs) from being misread as one key.
func scrubHexKeys(s string) string {
	const maxHexKeyTokenBytes = 64 * 1024
	if len(s) < 64 {
		return s
	}
	var b strings.Builder
	last := 0
	changed := false
	for i := 0; i < len(s); {
		if i > 0 && isASCIIWordByte(s[i-1]) {
			i++
			continue
		}
		start := i
		j := i
		if j+1 < len(s) && s[j] == '0' && (s[j+1] == 'x' || s[j+1] == 'X') {
			j += 2
		}
		hexStart := j
		for j < len(s) && isASCIIHexByte(s[j]) {
			j++
		}
		hexLen := j - hexStart
		if hexLen >= 64 && hexLen <= maxHexKeyTokenBytes && (j == len(s) || !isASCIIWordByte(s[j])) {
			if !changed {
				b.Grow(len(s))
				changed = true
			}
			b.WriteString(s[last:start])
			b.WriteString("[REDACTED]")
			last = j
			i = j
			continue
		}
		i++
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// ScrubChatText is the shared low-level sanitizer for persisted dismiss
// feedback (titles, reasons, context previews, edits and recaptures). It must
// run BEFORE any rune truncation so a partially cut token can never survive.
//
// Order: strip forged digest line prefixes, remove control/format characters
// and collapse every Unicode whitespace run, strip forged image markers
// (including full-width/variant brackets), then scrub labelled credentials,
// API keys/Bearer/hex secrets, high-confidence phone numbers, emails and
// wxid_ identifiers.
func ScrubChatText(raw string) string {
	if raw == "" {
		return ""
	}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	for i, line := range lines {
		lines[i] = stripDigestLinePrefix(line)
	}
	s := strings.Join(lines, " ")
	// Remove control/format characters (including BOM and zero-width
	// separators) and collapse every Unicode whitespace run into one space.
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		// Convert whitespace (including tab/line separators) to a single space
		// before dropping control/format characters so tokens separated by a
		// tab (e.g. "Bearer\t...") can never concatenate into an unscrubbable
		// token.
		if unicode.IsSpace(r) || unicode.In(r, unicode.Zs) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r == '\ufeff' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	s = strings.TrimSpace(b.String())
	if s == "" {
		return ""
	}
	s = stripForgedImageMarkers(s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	// Labelled credentials -> fixed placeholder phrase, then general secrets.
	s = scrubLabelledCredentials(s)
	s = Scrub(s)
	s = scrubPhones(s)
	s = emailPattern.ReplaceAllString(s, "[REDACTED]")
	s = wxidPattern.ReplaceAllString(s, "[REDACTED]")
	return strings.Join(strings.Fields(s), " ")
}

// foldMarkerRune folds full-width ASCII variants (and full-width spaces) for
// structural marker detection only; original content is never rewritten.
func foldMarkerRune(r rune) rune {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E:
		return r - 0xFEE0
	case unicode.IsSpace(r) || unicode.In(r, unicode.Zs):
		return ' '
	default:
		return r
	}
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

func foldDigit(r rune) rune {
	if r >= '０' && r <= '９' {
		return '0' + (r - '０')
	}
	return r
}

func skipForgedSpace(r []rune, i int) int {
	for i < len(r) {
		rr := r[i]
		if rr == '\ufeff' || unicode.IsSpace(rr) || unicode.In(rr, unicode.Zs) || unicode.Is(unicode.Cf, rr) {
			i++
			continue
		}
		break
	}
	return i
}

// stripDigestLinePrefix strips a forged digest evidence prefix such as "#12 ",
// "# 12 ", "＃１２ " or "  #٣" (with Unicode/full-width whitespace). Only a
// line-leading # followed by digits is removed.
func stripDigestLinePrefix(line string) string {
	r := []rune(line)
	i := skipForgedSpace(r, 0)
	if i >= len(r) || (r[i] != '#' && r[i] != '＃') {
		return line
	}
	j := skipForgedSpace(r, i+1)
	digits := 0
	for j < len(r) && isASCIIDigit(foldDigit(r[j])) {
		digits++
		j++
	}
	if digits == 0 {
		return line
	}
	j = skipForgedSpace(r, j)
	return string(r[j:])
}

func markerStartsImage(inner []rune) bool {
	folded := make([]rune, 0, len(inner))
	for _, r := range inner {
		folded = append(folded, foldMarkerRune(r))
	}
	i := 0
	for i < len(folded) && folded[i] == ' ' {
		i++
	}
	if i >= len(folded) || folded[i] != '附' {
		return false
	}
	i++
	for i < len(folded) && folded[i] == ' ' {
		i++
	}
	return i < len(folded) && folded[i] == '图'
}

// stripForgedImageMarkers removes bracketed image markers (ASCII or full-width
// / lenticular brackets) whose inner text starts with 附图, including variants
// with extra spaces/fields. Iterates runes so multibyte widths never corrupt
// the output.
func stripForgedImageMarkers(s string) string {
	r := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(r); {
		closeRune, isOpen := imageMarkerOpen[r[i]]
		if isOpen {
			closeIdx := -1
			limit := i + 1 + 160
			if limit > len(r) {
				limit = len(r)
			}
			for j := i + 1; j < limit; j++ {
				if r[j] == closeRune {
					closeIdx = j
					break
				}
			}
			var inner []rune
			if closeIdx >= 0 {
				inner = r[i+1 : closeIdx]
			} else {
				end := i + 1 + 48
				if end > len(r) {
					end = len(r)
				}
				inner = r[i+1 : end]
			}
			if markerStartsImage(inner) {
				if closeIdx >= 0 {
					i = closeIdx + 1
					if b.Len() > 0 {
						b.WriteRune(' ')
					}
					continue
				}
				break
			}
		}
		b.WriteRune(r[i])
		i++
	}
	return b.String()
}

// scrubPhones rewrites phone numbers (including hyphen/space separated forms)
// while refusing matches embedded inside longer digit runs.
func scrubPhones(s string) string {
	locs := phonePattern.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	out := make([]byte, 0, len(s))
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if start > 0 {
			b := s[start-1]
			if b >= '0' && b <= '9' {
				continue
			}
		}
		if end < len(s) {
			b := s[end]
			if b >= '0' && b <= '9' {
				continue
			}
		}
		out = append(out, s[last:start]...)
		out = append(out, "[REDACTED]"...)
		last = end
	}
	out = append(out, s[last:]...)
	return string(out)
}
