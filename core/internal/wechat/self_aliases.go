package wechat

import (
	"context"
	"strings"

	"wx-todo-studio/core/internal/redact"
)

const maxSelfAliases = 4

// SelfAliases returns up to 4 deduplicated, scrubbed human-readable aliases
// for the signed-in account: contact.db nickname, remark and display name,
// followed by the current group card nickname (when in a group chat). Raw
// wxid identifiers and generic "我" labels are never emitted.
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
	if hasContact {
		candidates = append(candidates, ce.nickname, ce.remark, ce.display)
	}
	if card != "" {
		candidates = append(candidates, card)
	}
	out := make([]string, 0, maxSelfAliases)
	seen := make(map[string]struct{}, len(candidates))
	for _, raw := range candidates {
		name := cleanSysMsgText(raw)
		name = redact.Scrub(name)
		if name == "" || name == "我" || isRawWeChatIdentifier(name) {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, name)
		if len(out) >= maxSelfAliases {
			break
		}
	}
	return out
}

// SelfAliases resolves the account reader and returns human-readable aliases
// for the signed-in account, optionally contextualized by the group talker.
func (s *Service) SelfAliases(ctx context.Context, wxid, talkerID string) []string {
	if s == nil {
		return nil
	}
	r, _, err := s.ReaderFor(wxid)
	if err != nil || r == nil {
		return nil
	}
	return r.SelfAliases(ctx, talkerID)
}
