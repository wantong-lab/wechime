package wechat

import (
	"context"
	"strings"
	"unicode"

	"wx-todo-studio/core/internal/redact"
)

// MaxSelfAliases bounds the merged signed-in account alias list rendered into
// prompts (display cap).
const MaxSelfAliases = 8

// MaxSelfAliasesMatch bounds local self-signal matching so all configured
// aliases (config allows up to 16) participate even though prompts render 8.
const MaxSelfAliasesMatch = 16

const maxSelfAliasRunes = 32

// MergeSelfAliases merges user-configured self aliases and WeChat-derived
// aliases with strict priority (configured first, then the provider order),
// deduplicating case-insensitively and capping at MaxSelfAliases. Raw wxid
// identifiers, generic "我" labels and scrubbed-empty entries are never emitted.
func MergeSelfAliases(configured, derived []string) []string {
	return mergeSelfAliasesLimit(configured, derived, MaxSelfAliases)
}

// MergeSelfAliasesForMatching merges configured and derived aliases for local
// self-signal / mention-only matching with the 16-entry matching cap. All
// configured aliases (up to 16) are preserved; prompt rendering still caps at
// 8 via the prompt formatters.
func MergeSelfAliasesForMatching(configured, derived []string) []string {
	return mergeSelfAliasesLimit(configured, derived, MaxSelfAliasesMatch)
}

func mergeSelfAliasesLimit(configured, derived []string, limit int) []string {
	if limit <= 0 {
		limit = MaxSelfAliases
	}
	out := make([]string, 0, limit)
	seen := make(map[string]struct{}, limit)
	add := func(raw string) {
		if len(out) >= limit {
			return
		}
		stripped := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, raw)
		name := cleanSysMsgText(stripped)
		name = redact.Scrub(name)
		if r := []rune(name); len(r) > maxSelfAliasRunes {
			name = strings.TrimSpace(string(r[:maxSelfAliasRunes]))
		}
		if name == "" || name == "我" || isRawWeChatIdentifier(name) {
			return
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, name)
	}
	for _, raw := range configured {
		add(raw)
	}
	for _, raw := range derived {
		add(raw)
	}
	return out
}

// SelfAliases returns up to MaxSelfAliases deduplicated, scrubbed
// human-readable aliases for the signed-in account in deterministic priority:
//  1. chat_room group card nickname for selfWxid (when in a group chat)
//  2. contact.db nickname / remark / display name for selfWxid
//
// Raw wxid identifiers and generic "我" labels are never emitted.
func (r *Reader) SelfAliases(ctx context.Context, talkerID string) []string {
	if r == nil {
		return nil
	}
	self := strings.TrimSpace(r.SelfWxid)
	if self == "" {
		return nil
	}
	r.ensureCaches(ctx)
	r.cacheMu.RLock()
	ce, hasContact := r.contacts[self]
	card := ""
	if room := strings.TrimSpace(talkerID); room != "" {
		if members, ok := r.roomMembers[room]; ok {
			card = strings.TrimSpace(members[self])
		}
	}
	r.cacheMu.RUnlock()

	candidates := make([]string, 0, 4)
	if card != "" {
		candidates = append(candidates, card)
	}
	if hasContact {
		candidates = append(candidates, ce.nickname, ce.remark, ce.display)
	}
	return MergeSelfAliases(nil, candidates)
}

// SelfAliases resolves the account reader and returns human-readable aliases
// for the signed-in account, optionally contextualized by the group talker.
func (s *Service) SelfAliases(ctx context.Context, wxid, talkerID string) []string {
	if s == nil {
		return nil
	}
	r, _, err := s.ReaderForContext(ctx, wxid)
	if err != nil || r == nil {
		return nil
	}
	return r.SelfAliases(ctx, talkerID)
}
