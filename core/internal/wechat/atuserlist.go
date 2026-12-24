package wechat

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"wx-todo-studio/core/internal/redact"
)

const (
	maxAtOthersNames = 6
	maxAtOthersRunes = 120
)

// parseAtUserList deterministically decodes WeChat 4.x <msgsource><atuserlist>
// mention metadata (comma-separated wxids). It returns AtSelf/AtAll flags and
// a bounded, scrubbed, human-readable list of other mentioned members joined
// by "、". Raw wxids never appear in AtOthers.
func parseAtUserList(sourceXML, selfWxid string, resolve func(string) string) (atSelf, atAll bool, atOthers string) {
	s := strings.TrimSpace(strings.TrimPrefix(sourceXML, "\ufeff"))
	if s == "" {
		return false, false, ""
	}
	if len(s) > maxSysMsgXMLBytes {
		s = s[:maxSysMsgXMLBytes]
	}
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "<atuserlist") {
		return false, false, ""
	}
	raw := extractElementOrRoot(s, "atuserlist")
	if raw == "" {
		return false, false, ""
	}
	list := cleanSysMsgText(raw)
	if list == "" {
		return false, false, ""
	}
	self := strings.TrimSpace(selfWxid)
	names := make([]string, 0, maxAtOthersNames)
	seen := make(map[string]struct{}, maxAtOthersNames)
	usedRunes := 0

	for _, token := range splitAtUserTokens(list) {
		if token == "" {
			continue
		}
		if self != "" && token == self {
			atSelf = true
			continue
		}
		if strings.EqualFold(token, "announcement@all") || strings.EqualFold(token, "notify@all") {
			atAll = true
			continue
		}
		name := token
		if resolve != nil {
			if resolved := cleanSysMsgText(resolve(token)); resolved != "" {
				name = resolved
			}
		}
		name = cleanSysMsgText(name)
		name = redact.Scrub(name)
		if name == "" || isRawWeChatIdentifier(name) {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		if len(names) >= maxAtOthersNames {
			break
		}
		extra := utf8.RuneCountInString(name)
		if len(names) > 0 {
			extra++ // "、" separator
		}
		if usedRunes+extra > maxAtOthersRunes {
			if len(names) == 0 {
				name = clampSysMsgRunes(name, maxAtOthersRunes)
				names = append(names, name)
				seen[key] = struct{}{}
			}
			break
		}
		seen[key] = struct{}{}
		names = append(names, name)
		usedRunes += extra
	}
	return atSelf, atAll, strings.Join(names, "、")
}

// splitAtUserTokens splits comma/semicolon/whitespace separated mention ids.
func splitAtUserTokens(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool {
		switch r {
		case ',', '，', ';', '；':
			return true
		}
		return unicode.IsSpace(r)
	})
}

// containsAtAllText reports whether plain message text explicitly mentions
// everyone (@所有人), covering clients that omit announcement@all.
func containsAtAllText(content string) bool {
	return strings.Contains(content, "@所有人")
}
