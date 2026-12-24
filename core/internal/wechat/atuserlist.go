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
// mention metadata (comma-separated wxids). It returns AtSelf, AtAllMeta
// (announcement@all/notify@all), HasOtherMention (true whenever ANY token is
// neither selfWxid nor an @all token, even if unresolved or past the display
// cap) and a bounded, scrubbed, human-readable list of other mentioned members
// joined by "、". Raw wxids never appear in AtOthers.
//
// The token loop always scans every token: the display cap only gates display
// name appending and must never short-circuit AtSelf/AtAllMeta/HasOtherMention.
func parseAtUserList(sourceXML, selfWxid string, resolve func(string) string) (atSelf, atAllMeta, hasOtherMention bool, atOthers string) {
	s := strings.TrimSpace(strings.TrimPrefix(sourceXML, "\ufeff"))
	if s == "" {
		return false, false, false, ""
	}
	if len(s) > maxSysMsgXMLBytes {
		s = s[:maxSysMsgXMLBytes]
	}
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "<atuserlist") {
		return false, false, false, ""
	}
	raw := extractElementOrRoot(s, "atuserlist")
	if raw == "" {
		return false, false, false, ""
	}
	list := cleanSysMsgText(raw)
	if list == "" {
		return false, false, false, ""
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
			atAllMeta = true
			continue
		}
		// Any non-self, non-@all token is an other mention, even when the wxid
		// cannot be resolved or the display list is already full.
		hasOtherMention = true
		if len(names) >= maxAtOthersNames {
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
			continue
		}
		seen[key] = struct{}{}
		names = append(names, name)
		usedRunes += extra
	}
	return atSelf, atAllMeta, hasOtherMention, strings.Join(names, "、")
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
