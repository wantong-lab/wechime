package wechat

import (
	"sort"
	"strings"
	"unicode/utf8"

	"wx-todo-studio/core/internal/redact"
)

const (
	// maxUnnamedRoomNameRunes bounds the synthesized group display name
	// including any trailing 等/… suffix.
	maxUnnamedRoomNameRunes = 36
	// maxUnnamedRoomNames is how many distinct readable member names are
	// rendered before the 等 suffix.
	maxUnnamedRoomNames = 3
)

// isUnreadableRoomMemberName reports whether a candidate display string is an
// unreadable raw WeChat identifier or system account that must never surface
// as a synthesized group name.
func isUnreadableRoomMemberName(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return true
	}
	if strings.HasPrefix(t, "wxid_") || strings.HasPrefix(t, "gh_") {
		return true
	}
	if strings.HasSuffix(t, "@chatroom") || strings.HasSuffix(t, "@openim") ||
		strings.HasSuffix(t, "@stranger") || strings.HasSuffix(t, "@im.chatroom") {
		return true
	}
	switch t {
	case "weixin", "filehelper", "fmessage", "medianote", "floatbottle",
		"newsapp", "qmessage", "tmessage", "weibo", "qqmail",
		"notifymessage", "officialaccounts", "mphelper":
		return true
	}
	return false
}

// cleanUnnamedRoomMemberName rejects unreadable identifiers, scrubs secrets,
// collapses whitespace to a single line and re-validates the normalized value.
func cleanUnnamedRoomMemberName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || isUnreadableRoomMemberName(trimmed) {
		return ""
	}
	s := strings.Join(strings.Fields(redact.Scrub(trimmed)), " ")
	if s == "" || isUnreadableRoomMemberName(s) {
		return ""
	}
	return s
}

// synthesizeUnnamedRoomNameFromSnapshot derives a friendly display name for an
// unnamed @chatroom from up to three distinct readable non-self member names in
// immutable snapshot order. Named rooms, non-chatrooms, and rooms with no
// readable members return "".
//
// Eligibility: chatroomID ends with @chatroom and its own contact entry has no
// remark/nickname and no readable display name (missing entry or display equal
// to the raw ID). Per-member resolution priority is:
//
//	contact.remark -> chat_room member display -> contact.nickname
//	-> stranger.remark -> stranger.nickname
//
// Every level is scrubbed, normalized to a single line, and rejected when empty
// or an unreadable identifier. Raw member wxids are never emitted. Self is
// excluded unless zero readable non-self names exist.
func synthesizeUnnamedRoomNameFromSnapshot(
	contacts, strangers map[string]contactEntry,
	roomMembers map[string]map[string]string,
	roomMemberOrder map[string][]string,
	selfWxid, chatroomID string,
) string {
	chatroomID = strings.TrimSpace(chatroomID)
	if chatroomID == "" || !strings.HasSuffix(chatroomID, "@chatroom") {
		return ""
	}
	if ce, ok := contacts[chatroomID]; ok {
		if strings.TrimSpace(ce.remark) != "" || strings.TrimSpace(ce.nickname) != "" {
			return ""
		}
		if d := strings.TrimSpace(ce.display); d != "" && d != chatroomID {
			return ""
		}
	}

	members := roomMembers[chatroomID]
	order := roomMemberOrder[chatroomID]
	if len(order) == 0 && len(members) > 0 {
		order = make([]string, 0, len(members))
		for m := range members {
			order = append(order, m)
		}
		sort.Strings(order)
	}

	readable := func(raw, member string) string {
		n := cleanUnnamedRoomMemberName(raw)
		if n == "" || strings.EqualFold(n, member) || strings.EqualFold(n, chatroomID) {
			return ""
		}
		return n
	}
	resolve := func(member string) string {
		if ce, ok := contacts[member]; ok {
			if n := readable(ce.remark, member); n != "" {
				return n
			}
		}
		if members != nil {
			if n := readable(members[member], member); n != "" {
				return n
			}
		}
		if ce, ok := contacts[member]; ok {
			if n := readable(ce.nickname, member); n != "" {
				return n
			}
		}
		if st, ok := strangers[member]; ok {
			if n := readable(st.remark, member); n != "" {
				return n
			}
			if n := readable(st.nickname, member); n != "" {
				return n
			}
		}
		return ""
	}

	self := strings.TrimSpace(selfWxid)
	names := make([]string, 0, maxUnnamedRoomNames)
	seen := make(map[string]struct{}, maxUnnamedRoomNames+1)
	hasMore := false
	add := func(name string) bool {
		if name == "" {
			return false
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			return false
		}
		seen[key] = struct{}{}
		if len(names) < maxUnnamedRoomNames {
			names = append(names, name)
			return false
		}
		// A 4th distinct readable name exists.
		hasMore = true
		return true
	}
	for _, rawMember := range order {
		member := strings.TrimSpace(rawMember)
		if member == "" {
			continue
		}
		if self != "" && strings.EqualFold(member, self) {
			continue
		}
		if add(resolve(member)) {
			break
		}
	}
	// Fall back to self only when no readable non-self member exists.
	if len(names) == 0 && self != "" {
		add(resolve(self))
	}
	if len(names) == 0 {
		return ""
	}

	joined := strings.Join(names, "、")
	suffix := ""
	if hasMore {
		suffix = "等"
	}
	if utf8.RuneCountInString(joined)+utf8.RuneCountInString(suffix) <= maxUnnamedRoomNameRunes {
		return joined + suffix
	}
	if !hasMore {
		suffix = "…"
	}
	keep := maxUnnamedRoomNameRunes - utf8.RuneCountInString(suffix)
	if keep < 0 {
		keep = 0
	}
	runes := []rune(joined)
	if len(runes) > keep {
		runes = runes[:keep]
	}
	trimmed := strings.TrimRight(string(runes), "、 ")
	if trimmed == "" {
		return ""
	}
	return trimmed + suffix
}
