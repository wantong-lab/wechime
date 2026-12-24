package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/wechat"
)

const (
	maxChatSearchQueryRunes = 128
	maxChatSearchTalkers    = 5
)

type chatSearchResponse struct {
	OK           bool                   `json:"ok"`
	Available    bool                   `json:"available"`
	Reason       string                 `json:"reason"`
	TotalMatched int                    `json:"total_matched"`
	Truncated    bool                   `json:"truncated"`
	Results      []wechat.ChatSearchHit `json:"results"`
}

type chatHistoryResponse struct {
	OK         bool                    `json:"ok"`
	Available  bool                    `json:"available"`
	Reason     string                  `json:"reason"`
	Talker     string                  `json:"talker"`
	TalkerName string                  `json:"talker_name"`
	IsGroup    bool                    `json:"is_group"`
	Messages   []wechat.ContextMessage `json:"messages"`
}

type chatContactsResponse struct {
	OK        bool                 `json:"ok"`
	Available bool                 `json:"available"`
	Reason    string               `json:"reason,omitempty"`
	Contacts  []wechat.ContactInfo `json:"contacts"`
}

func chatWeChatUnavailable(err error) bool {
	return errors.Is(err, wechat.ErrNotDecrypted) ||
		errors.Is(err, wechat.ErrNoAccounts) ||
		errors.Is(err, wechat.ErrAccountNotFound)
}

func (s *Server) chatAccountWxid(r *http.Request) string {
	wxid := strings.TrimSpace(r.URL.Query().Get("wxid"))
	if wxid == "" {
		wxid = strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
	}
	return wxid
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseChatTimeParam accepts unix seconds, YYYY-MM-DD, YYYY-MM-DD/HH:MM (also
// space-separated), or RFC3339. Date-only end values include 23:59:59 local.
func parseChatTimeParam(raw string, isEnd bool) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if isAllDigits(s) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return 0, errors.New("invalid time")
		}
		return n, nil
	}
	loc := time.Local
	if len(s) == 10 {
		if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
			if isEnd {
				t = time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, loc)
			}
			return t.Unix(), nil
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix(), nil
	}
	layouts := []string{
		"2006-01-02/15:04",
		"2006-01-02 15:04",
		"2006-01-02T15:04",
		"2006-01-02/15:04:05",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.Unix(), nil
		}
	}
	return 0, errors.New("invalid time")
}

func parseChatLimitParam(raw string, def, max int) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > max {
		return 0, false
	}
	return n, true
}

func parseChatWindowParam30(raw string, def int) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	if n < 0 {
		n = 0
	}
	if n > 30 {
		n = 30
	}
	return n, true
}

func splitTalkerTokens(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，'
	})
	out := make([]string, 0, len(parts))
	seen := map[string]struct{}{}
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		if _, dup := seen[token]; dup {
			continue
		}
		seen[token] = struct{}{}
		out = append(out, token)
	}
	return out
}

func (s *Server) writeChatSearchUnavailable(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusOK, chatSearchResponse{
		OK:        true,
		Available: false,
		Reason:    reason,
		Results:   []wechat.ChatSearchHit{},
	})
}

func (s *Server) writeChatHistoryUnavailable(w http.ResponseWriter, reason, talker, talkerName string, isGroup bool) {
	writeJSON(w, http.StatusOK, chatHistoryResponse{
		OK:         true,
		Available:  false,
		Reason:     reason,
		Talker:     talker,
		TalkerName: redact.Scrub(talkerName),
		IsGroup:    isGroup,
		Messages:   []wechat.ContextMessage{},
	})
}

func (s *Server) writeChatContactsUnavailable(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusOK, chatContactsResponse{
		OK:        true,
		Available: false,
		Reason:    reason,
		Contacts:  []wechat.ContactInfo{},
	})
}

func (s *Server) handleChatSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	keyword := strings.TrimSpace(q.Get("q"))
	if utf8.RuneCountInString(keyword) > maxChatSearchQueryRunes {
		writeError(w, http.StatusBadRequest, "q must be at most 128 characters")
		return
	}
	talkerRaw := strings.TrimSpace(q.Get("talker"))
	talkers := splitTalkerTokens(talkerRaw)
	if len(talkers) > maxChatSearchTalkers {
		writeError(w, http.StatusBadRequest, "talker accepts at most 5 entries")
		return
	}
	sender := strings.TrimSpace(q.Get("sender"))
	startRaw := strings.TrimSpace(q.Get("start"))
	endRaw := strings.TrimSpace(q.Get("end"))
	if keyword == "" && len(talkers) == 0 && sender == "" && startRaw == "" && endRaw == "" {
		writeError(w, http.StatusBadRequest, "at least one of q, talker, sender, start or end is required")
		return
	}
	startTS, err := parseChatTimeParam(startRaw, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid start time")
		return
	}
	endTS, err := parseChatTimeParam(endRaw, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid end time")
		return
	}
	if startTS > 0 && endTS > 0 && startTS > endTS {
		writeError(w, http.StatusBadRequest, "start must be <= end")
		return
	}
	limit, ok := parseChatLimitParam(q.Get("limit"), 30, 100)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid limit")
		return
	}
	if s.opts.WeChat == nil {
		s.writeChatSearchUnavailable(w, "wechat_not_decrypted")
		return
	}
	res, err := s.opts.WeChat.SearchChat(r.Context(), s.chatAccountWxid(r), wechat.ChatSearchQuery{
		Q:         keyword,
		Talkers:   talkers,
		Sender:    sender,
		StartTime: startTS,
		EndTime:   endTS,
		Limit:     limit,
	})
	if err != nil {
		if chatWeChatUnavailable(err) {
			s.writeChatSearchUnavailable(w, "wechat_not_decrypted")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to search chat messages")
		return
	}
	results := res.Results
	if results == nil {
		results = []wechat.ChatSearchHit{}
	}
	writeJSON(w, http.StatusOK, chatSearchResponse{
		OK:           true,
		Available:    true,
		Reason:       "",
		TotalMatched: res.TotalMatched,
		Truncated:    res.Truncated,
		Results:      results,
	})
}

func (s *Server) handleChatHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	talkerToken := strings.TrimSpace(q.Get("talker"))
	if talkerToken == "" {
		writeError(w, http.StatusBadRequest, "talker is required")
		return
	}
	var anchorSeq int64
	if raw := strings.TrimSpace(q.Get("anchor_seq")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid anchor_seq")
			return
		}
		anchorSeq = n
	}
	before, ok := parseChatWindowParam30(q.Get("before"), 8)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid before")
		return
	}
	after, ok := parseChatWindowParam30(q.Get("after"), 8)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid after")
		return
	}
	startTS, err := parseChatTimeParam(q.Get("start"), false)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid start time")
		return
	}
	endTS, err := parseChatTimeParam(q.Get("end"), true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid end time")
		return
	}
	if startTS > 0 && endTS > 0 && startTS > endTS {
		writeError(w, http.StatusBadRequest, "start must be <= end")
		return
	}
	limit, ok := parseChatLimitParam(q.Get("limit"), 40, 100)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid limit")
		return
	}
	isGroupToken := strings.HasSuffix(talkerToken, "@chatroom")
	if s.opts.WeChat == nil {
		s.writeChatHistoryUnavailable(w, "wechat_not_decrypted", talkerToken, talkerToken, isGroupToken)
		return
	}
	opts := wechat.ChatHistoryOptions{
		HasAnchor: anchorSeq > 0,
		AnchorSeq: anchorSeq,
		Before:    before,
		After:     after,
		StartTime: startTS,
		EndTime:   endTS,
		Limit:     limit,
		Latest:    startTS == 0,
	}
	res, err := s.opts.WeChat.GetChatHistory(r.Context(), s.chatAccountWxid(r), talkerToken, opts)
	if err != nil {
		if chatWeChatUnavailable(err) {
			s.writeChatHistoryUnavailable(w, "wechat_not_decrypted", talkerToken, talkerToken, isGroupToken)
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to read chat history")
		return
	}
	messages := res.Messages
	if messages == nil {
		messages = []wechat.ContextMessage{}
	}
	writeJSON(w, http.StatusOK, chatHistoryResponse{
		OK:         true,
		Available:  true,
		Reason:     "",
		Talker:     res.Talker,
		TalkerName: res.TalkerName,
		IsGroup:    res.IsGroup,
		Messages:   messages,
	})
}

func (s *Server) handleChatContacts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind := strings.ToLower(strings.TrimSpace(q.Get("type")))
	if kind == "" {
		kind = "all"
	}
	switch kind {
	case "all", "contact", "group":
	default:
		writeError(w, http.StatusBadRequest, "type must be all, contact or group")
		return
	}
	limit, ok := parseChatLimitParam(q.Get("limit"), 30, 100)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid limit")
		return
	}
	includeMembers := false
	if raw := strings.TrimSpace(q.Get("include_members")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid include_members")
			return
		}
		includeMembers = b
	}
	if s.opts.WeChat == nil {
		s.writeChatContactsUnavailable(w, "wechat_not_decrypted")
		return
	}
	contacts, err := s.opts.WeChat.ListContacts(r.Context(), s.chatAccountWxid(r), wechat.ContactsQuery{
		Q:              strings.TrimSpace(q.Get("q")),
		Type:           kind,
		Limit:          limit,
		IncludeMembers: includeMembers,
	})
	if err != nil {
		if chatWeChatUnavailable(err) {
			s.writeChatContactsUnavailable(w, "wechat_not_decrypted")
			return
		}
		if errors.Is(err, wechat.ErrInvalidContactType) {
			writeError(w, http.StatusBadRequest, "type must be all, contact or group")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to list chat contacts")
		return
	}
	if contacts == nil {
		contacts = []wechat.ContactInfo{}
	}
	writeJSON(w, http.StatusOK, chatContactsResponse{
		OK:        true,
		Available: true,
		Contacts:  contacts,
	})
}
