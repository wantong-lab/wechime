package wechat

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"

	"wx-todo-studio/core/internal/redact"
)

// ErrInvalidContactType indicates an unsupported contact query type filter.
var ErrInvalidContactType = errors.New("wechat: contact type must be all, contact or group")

const (
	maxSearchSessions           = 200
	maxSearchScanPerTalker      = 4000
	maxSearchBroadScanPerTalker = 1000
	maxSearchTotalMatches       = 20000
	maxChatSearchKeywordRunes   = 128
	defaultChatSearchLimit      = 30
	maxChatSearchLimit          = 100
	defaultChatHistoryLimit     = 40
	maxChatHistoryLimit         = 100
	maxChatHistoryWindow        = 30
	maxChatContactLimit         = 100
	defaultChatContactLimit     = 30
)

// ContactMember is one resolved member of a WeChat group in contact queries.
type ContactMember struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
}

// ContactInfo is one sanitized contact or group entry.
type ContactInfo struct {
	Username    string          `json:"username"`
	DisplayName string          `json:"display_name"`
	Remark      string          `json:"remark"`
	Nickname    string          `json:"nickname"`
	IsGroup     bool            `json:"is_group"`
	MemberCount int             `json:"member_count"`
	Members     []ContactMember `json:"members"`
}

// ContactsQuery filters GET /v1/chat/contacts.
type ContactsQuery struct {
	Q              string
	Type           string // all | contact | group
	Limit          int
	IncludeMembers bool
}

// ChatSearchQuery filters Reader.SearchMessages / Service.SearchChat.
type ChatSearchQuery struct {
	Q         string
	Talkers   []string
	Sender    string
	StartTime int64
	EndTime   int64
	Limit     int
}

// ChatSearchHit is one matched message across conversations.
type ChatSearchHit struct {
	Talker         string             `json:"talker"`
	TalkerName     string             `json:"talker_name"`
	IsGroup        bool               `json:"is_group"`
	Seq            int64              `json:"seq"`
	Time           int64              `json:"time"`
	TimeISO        string             `json:"time_iso"`
	Sender         string             `json:"sender"`
	SenderName     string             `json:"sender_name"`
	IsSelf         bool               `json:"is_self"`
	MsgType        int                `json:"msg_type"`
	AppMsgType     int                `json:"app_msg_type"`
	Content        string             `json:"content"`
	ImageID        string             `json:"image_id"`
	ImageAvailable bool               `json:"image_available"`
	Quote          *MessageQuote      `json:"quote"`
	Attachment     *MessageAttachment `json:"attachment"`
	Card           *MessageCard       `json:"card"`
}

// ChatSearchResult is the bounded search outcome.
type ChatSearchResult struct {
	TotalMatched int             `json:"total_matched"`
	Truncated    bool            `json:"truncated"`
	Results      []ChatSearchHit `json:"results"`
}

// ChatHistoryOptions controls chat history window selection.
type ChatHistoryOptions struct {
	HasAnchor bool
	AnchorSeq int64
	Before    int
	After     int
	StartTime int64
	EndTime   int64
	Limit     int
	Latest    bool
}

// ChatHistoryResult is one conversation's chronological message window.
type ChatHistoryResult struct {
	Talker     string           `json:"talker"`
	TalkerName string           `json:"talker_name"`
	IsGroup    bool             `json:"is_group"`
	Messages   []ContextMessage `json:"messages"`
}

func (r *Reader) ensureRootReady() error {
	fi, err := os.Stat(r.Root)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNotDecrypted
		}
		return err
	}
	if !fi.IsDir() {
		return ErrNotDecrypted
	}
	return nil
}

// ListContacts returns sanitized contacts and groups with optional member
// lists resolved through chat_room.ext_buffer + contact + stranger priority.
func (r *Reader) ListContacts(ctx context.Context, q ContactsQuery) ([]ContactInfo, error) {
	if err := r.ensureRootReady(); err != nil {
		return nil, err
	}
	kind := strings.ToLower(strings.TrimSpace(q.Type))
	if kind == "" {
		kind = "all"
	}
	switch kind {
	case "all", "contact", "group":
	default:
		return nil, ErrInvalidContactType
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultChatContactLimit
	}
	if limit > maxChatContactLimit {
		limit = maxChatContactLimit
	}
	needle := strings.ToLower(strings.TrimSpace(q.Q))

	r.ensureCaches(ctx)
	r.cacheMu.RLock()
	allContacts := r.contacts
	strangers := r.strangers
	roomMembers := r.roomMembers
	roomMemberOrder := r.roomMemberOrder
	selfWxid := r.SelfWxid
	contacts := make(map[string]contactEntry, len(allContacts))
	for u, ce := range allContacts {
		contacts[u] = ce
	}
	for room := range roomMembers {
		if _, ok := contacts[room]; !ok {
			contacts[room] = contactEntry{display: room}
		}
	}
	r.cacheMu.RUnlock()

	usernames := make([]string, 0, len(contacts))
	for u := range contacts {
		usernames = append(usernames, u)
	}
	sort.Strings(usernames)

	out := make([]ContactInfo, 0, min(len(usernames), limit))
	for _, u := range usernames {
		ce := contacts[u]
		isGroup := strings.HasSuffix(u, "@chatroom")
		if kind == "contact" && isGroup {
			continue
		}
		if kind == "group" && !isGroup {
			continue
		}
		display := FirstNonEmpty(ce.display, ce.remark, ce.nickname, u)
		if isGroup && (ce.display == "" || ce.display == u) {
			if syn := synthesizeUnnamedRoomNameFromSnapshot(
				allContacts, strangers, roomMembers, roomMemberOrder, selfWxid, u,
			); syn != "" {
				display = syn
			}
		}
		if needle != "" {
			hay := strings.ToLower(strings.Join([]string{u, display, ce.remark, ce.nickname}, "\n"))
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		info := ContactInfo{
			Username:    u,
			DisplayName: redact.Scrub(display),
			Remark:      redact.Scrub(ce.remark),
			Nickname:    redact.Scrub(ce.nickname),
			IsGroup:     isGroup,
			Members:     []ContactMember{},
		}
		if isGroup {
			r.cacheMu.RLock()
			members := r.roomMembers[u]
			info.MemberCount = len(members)
			memberNames := make([]string, 0, len(members))
			for member := range members {
				memberNames = append(memberNames, member)
			}
			r.cacheMu.RUnlock()
			sort.Strings(memberNames)
			if q.IncludeMembers && len(memberNames) > 0 {
				info.Members = make([]ContactMember, 0, len(memberNames))
				for _, member := range memberNames {
					info.Members = append(info.Members, ContactMember{
						Username:    member,
						DisplayName: redact.Scrub(r.ResolveGroupMemberName(ctx, u, member)),
					})
				}
			}
		}
		out = append(out, info)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ListContacts is the account-resolving Service wrapper for contact queries.
func (s *Service) ListContacts(ctx context.Context, wxid string, q ContactsQuery) ([]ContactInfo, error) {
	r, _, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	return r.ListContacts(ctx, q)
}

func chatMessageHaystack(m Message) string {
	parts := []string{m.Content}
	if m.Quote != nil {
		parts = append(parts, m.Quote.ReferSender, m.Quote.ReferContent)
	}
	if m.Card != nil {
		parts = append(parts, m.Card.Title, m.Card.Description, m.Card.AppName)
	}
	if m.Attachment != nil {
		parts = append(parts, m.Attachment.FileName, m.Attachment.FileExt)
	}
	return strings.ToLower(strings.Join(parts, "\n"))
}

func senderAliasesFromDir(dir []talkerDirEntry, contacts map[string]contactEntry, token string) map[string]struct{} {
	aliases := map[string]struct{}{}
	add := func(s string) {
		if t := strings.ToLower(strings.TrimSpace(s)); t != "" {
			aliases[t] = struct{}{}
		}
	}
	add(token)
	if id, name, _, ok := resolveTalkerFromDir(dir, token); ok {
		add(id)
		add(name)
	}
	if ce, ok := contacts[token]; ok {
		add(ce.display)
		add(ce.remark)
		add(ce.nickname)
	}
	lower := strings.ToLower(strings.TrimSpace(token))
	if lower != "" {
		for _, e := range dir {
			if strings.ToLower(e.display) == lower ||
				strings.ToLower(e.remark) == lower ||
				strings.ToLower(e.nickname) == lower {
				add(e.username)
			}
		}
	}
	return aliases
}

func effectiveRawSender(talker string, m Message) string {
	raw := strings.TrimSpace(m.Sender)
	if !m.IsSelf && raw == "" && !strings.HasSuffix(talker, "@chatroom") {
		raw = talker
	}
	return raw
}

func messageMatchesSender(talker string, m Message, token string, aliases map[string]struct{}) bool {
	lowerToken := strings.ToLower(strings.TrimSpace(token))
	if lowerToken == "" {
		return true
	}
	if m.IsSelf && lowerToken == "我" {
		return true
	}
	raw := strings.ToLower(effectiveRawSender(talker, m))
	if raw != "" {
		if raw == lowerToken {
			return true
		}
		if _, ok := aliases[raw]; ok {
			return true
		}
	}
	name := strings.ToLower(strings.TrimSpace(m.SenderName))
	if name != "" {
		if name == lowerToken {
			return true
		}
		if _, ok := aliases[name]; ok {
			return true
		}
	}
	return false
}

func chatSortDesc(a, b Message) bool {
	if a.Time != b.Time {
		return a.Time > b.Time
	}
	if a.Seq != b.Seq {
		return a.Seq > b.Seq
	}
	if a.Talker != b.Talker {
		return a.Talker < b.Talker
	}
	return a.DB > b.DB
}

// SearchMessages performs a bounded, read-only keyword/filter search across
// the requested talkers (or at most 200 recent sessions when Talkers is empty).
// Results are newest-first and all textual fields are scrubbed.
func (r *Reader) SearchMessages(ctx context.Context, q ChatSearchQuery) (*ChatSearchResult, error) {
	if err := r.ensureRootReady(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dbs, derr := r.messageDBsContext(ctx)
	if derr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, derr
	}
	if len(dbs) == 0 {
		return nil, ErrNotDecrypted
	}
	keyword := strings.TrimSpace(q.Q)
	if rn := []rune(keyword); len(rn) > maxChatSearchKeywordRunes {
		keyword = string(rn[:maxChatSearchKeywordRunes])
	}
	lowerKeyword := strings.ToLower(keyword)
	limit := q.Limit
	if limit <= 0 {
		limit = defaultChatSearchLimit
	}
	if limit > maxChatSearchLimit {
		limit = maxChatSearchLimit
	}

	dir := r.talkerDirectory(ctx)
	contacts := r.loadContacts(ctx)
	type candidate struct {
		talker string
		name   string
	}
	var candidates []candidate
	seen := map[string]struct{}{}
	truncated := false
	if len(q.Talkers) > 0 {
		for _, token := range q.Talkers {
			token = strings.TrimSpace(token)
			if token == "" {
				continue
			}
			id, name, isGroup, ok := resolveTalkerFromDir(dir, token)
			if !ok {
				id = token
				name = token
				if ce, ok2 := contacts[token]; ok2 && ce.display != "" {
					name = ce.display
				}
				isGroup = strings.HasSuffix(id, "@chatroom")
			}
			if isGroup && (name == "" || name == id) {
				if syn, okSyn := r.DisplayNameForTalker(ctx, id, name); okSyn {
					name = syn
				}
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			candidates = append(candidates, candidate{talker: id, name: name})
		}
	} else {
		sessions, err := r.ListSessions(ctx)
		if err != nil {
			if !errors.Is(err, ErrNotDecrypted) {
				return nil, err
			}
		} else {
			if len(sessions) > maxSearchSessions {
				sessions = sessions[:maxSearchSessions]
				truncated = true
			}
			for _, sess := range sessions {
				talker := strings.TrimSpace(sess.Username)
				if talker == "" {
					continue
				}
				if q.StartTime > 0 && sess.LastTimestamp > 0 && sess.LastTimestamp < q.StartTime {
					continue
				}
				if _, dup := seen[talker]; dup {
					continue
				}
				seen[talker] = struct{}{}
				name := strings.TrimSpace(sess.DisplayName)
				if name == "" {
					name = talker
				}
				if syn := strings.TrimSpace(sess.SynthesizedDisplayName); syn != "" {
					name = syn
				}
				candidates = append(candidates, candidate{talker: talker, name: name})
			}
		}
	}

	senderToken := strings.TrimSpace(q.Sender)
	var aliases map[string]struct{}
	if senderToken != "" {
		aliases = senderAliasesFromDir(dir, contacts, senderToken)
	}
	if len(candidates) == 0 {
		return &ChatSearchResult{TotalMatched: 0, Truncated: truncated, Results: []ChatSearchHit{}}, nil
	}

	scanCap := maxSearchScanPerTalker
	if len(q.Talkers) == 0 {
		scanCap = maxSearchBroadScanPerTalker
	}

	// Resolve overlapping shards once (newest first) and borrow each cached
	// read-only handle once, reusing preloaded Msg_ table names, Name2Id and
	// per-table metadata across all talkers.
	shardList := r.shardsForRange(ctx, q.StartTime, q.EndTime)
	type searchShard struct {
		lease *shardLease
		sh    *cachedShard
		rel   string
	}
	shards := make([]searchShard, 0, len(shardList))
	defer func() {
		for _, sh := range shards {
			sh.lease.release()
		}
	}()
	for _, mdb := range shardList {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lease, err := r.borrowShard(ctx, mdb.path)
		if err != nil {
			if errors.Is(err, ErrNotDecrypted) {
				continue
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		if len(lease.shard.msgTables) == 0 {
			lease.release()
			continue
		}
		shards = append(shards, searchShard{lease: lease, sh: lease.shard, rel: mdb.rel})
	}

	// Push time-range and keyword filters into SQLite. Rows with any
	// compress_content always pass so zstd decoding stays lossless; the Go
	// haystack check below still verifies every returned row. Epoch-ms tables
	// filter and order by indexed sort_seq so SQLite avoids a full scan/sort.
	keywordClause := ""
	if lowerKeyword != "" {
		keywordClause = "((compress_content IS NOT NULL AND length(compress_content) > 0) OR substr(CAST(message_content AS BLOB), 1, 4) = X'28B52FFD' OR instr(lower(CAST(message_content AS TEXT)), ?) > 0)"
	}
	buildSearchClause := func(epochSort bool) (string, []any) {
		where := make([]string, 0, 3)
		args := make([]any, 0, 3)
		if epochSort {
			if q.StartTime > 0 {
				where = append(where, "sort_seq >= ?")
				args = append(args, q.StartTime*1000)
			}
			if q.EndTime > 0 {
				where = append(where, "sort_seq <= ?")
				args = append(args, q.EndTime*1000+999)
			}
		} else {
			if q.StartTime > 0 {
				where = append(where, "create_time >= ?")
				args = append(args, q.StartTime)
			}
			if q.EndTime > 0 {
				where = append(where, "create_time <= ?")
				args = append(args, q.EndTime)
			}
		}
		if keywordClause != "" {
			where = append(where, keywordClause)
			args = append(args, lowerKeyword)
		}
		if len(where) == 0 {
			return "", args
		}
		return " WHERE " + strings.Join(where, " AND "), args
	}

	queryShard := func(sh *searchShard, table, talkerID string, isChatroom bool, order string, limit int) ([]Message, error) {
		if !sh.sh.msgTables[table] {
			return nil, nil
		}
		tm := sh.sh.tableMetaFor(ctx, table)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		epochSort := tm.epochSort
		clause, args := buildSearchClause(epochSort)
		return r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
			clause, args, order, limit, shardSQLMeta(sh.sh, tm, epochSort))
	}

	var matches []Message
	names := map[string]string{}
	appendMatch := func(talker string, m Message) bool {
		if q.StartTime > 0 && m.Time < q.StartTime {
			return false
		}
		if q.EndTime > 0 && m.Time > q.EndTime {
			return false
		}
		if lowerKeyword != "" && !strings.Contains(chatMessageHaystack(m), lowerKeyword) {
			return false
		}
		if senderToken != "" && !messageMatchesSender(talker, m, senderToken, aliases) {
			return false
		}
		matches = append(matches, m)
		if len(matches) >= maxSearchTotalMatches {
			truncated = true
			return true
		}
		return false
	}

	if len(q.Talkers) == 0 {
		// Broad search: scan shards newest -> oldest. Once enough matches are
		// found in newer shards, older shards (strictly earlier by TimeStamp)
		// cannot contribute newer results, so stop early.
		earlyStopAfter := limit * 3
		if earlyStopAfter < 60 {
			earlyStopAfter = 60
		}
		for si := range shards {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			sh := &shards[si]
			for _, cand := range candidates {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if len(matches) >= maxSearchTotalMatches {
					break
				}
				table := "Msg_" + md5Hex(cand.talker)
				isChatroom := strings.HasSuffix(cand.talker, "@chatroom")
				part, err := queryShard(sh, table, cand.talker, isChatroom, "DESC", scanCap)
				if err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return nil, ctxErr
					}
					return nil, err
				}
				if len(part) >= scanCap {
					truncated = true
				}
				names[cand.talker] = cand.name
				for _, m := range part {
					if appendMatch(cand.talker, m) {
						break
					}
				}
			}
			if len(matches) >= maxSearchTotalMatches {
				truncated = true
				break
			}
			if si < len(shards)-1 && len(matches) >= earlyStopAfter {
				truncated = true
				break
			}
		}
	} else {
		for _, cand := range candidates {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if len(matches) >= maxSearchTotalMatches {
				break
			}
			table := "Msg_" + md5Hex(cand.talker)
			isChatroom := strings.HasSuffix(cand.talker, "@chatroom")
			var msgs []Message
			hitScanCap := false
			for si := range shards {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				sh := &shards[si]
				part, err := queryShard(sh, table, cand.talker, isChatroom, "DESC", scanCap)
				if err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return nil, ctxErr
					}
					return nil, err
				}
				if len(part) >= scanCap {
					hitScanCap = true
				}
				msgs = append(msgs, part...)
			}
			sort.SliceStable(msgs, func(i, j int) bool {
				if msgs[i].Time != msgs[j].Time {
					return msgs[i].Time < msgs[j].Time
				}
				if msgs[i].Seq != msgs[j].Seq {
					return msgs[i].Seq < msgs[j].Seq
				}
				return msgs[i].DB < msgs[j].DB
			})
			if len(msgs) > scanCap {
				msgs = msgs[len(msgs)-scanCap:]
			}
			if hitScanCap || len(msgs) >= scanCap {
				truncated = true
			}
			names[cand.talker] = cand.name
			for _, m := range msgs {
				if appendMatch(cand.talker, m) {
					break
				}
			}
		}
	}

	sort.SliceStable(matches, func(i, j int) bool { return chatSortDesc(matches[i], matches[j]) })
	totalMatched := len(matches)
	if totalMatched > limit {
		truncated = true
		matches = matches[:limit]
	}

	results := make([]ChatSearchHit, 0, len(matches))
	for _, m := range matches {
		isGroup := strings.HasSuffix(m.Talker, "@chatroom")
		cm := r.contextMessageFrom(ctx, m.Talker, isGroup, m, false)
		talkerName := names[m.Talker]
		if talkerName == "" {
			talkerName = m.Talker
		}
		hit := ChatSearchHit{
			Talker:         m.Talker,
			TalkerName:     redact.Scrub(talkerName),
			IsGroup:        isGroup,
			Seq:            cm.Seq,
			Time:           cm.Time,
			TimeISO:        cm.TimeISO,
			Sender:         cm.Sender,
			SenderName:     redact.Scrub(cm.SenderName),
			IsSelf:         cm.IsSelf,
			MsgType:        cm.MsgType,
			AppMsgType:     cm.AppMsgType,
			Content:        cm.Content,
			ImageID:        cm.ImageID,
			ImageAvailable: cm.ImageAvailable,
			Quote:          cm.Quote,
			Attachment:     cm.Attachment,
			Card:           cm.Card,
		}
		results = append(results, hit)
	}
	return &ChatSearchResult{TotalMatched: totalMatched, Truncated: truncated, Results: results}, nil
}

// GetChatHistory returns either the anchored context window around anchor_seq
// (before/after clamped to 0..30) or a chronological time-range/latest window.
func (r *Reader) GetChatHistory(ctx context.Context, talkerID string, opts ChatHistoryOptions) (*ChatHistoryResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	talkerID = strings.TrimSpace(talkerID)
	if talkerID == "" {
		return nil, ErrInvalidTalker
	}
	if opts.HasAnchor && opts.AnchorSeq > 0 {
		res, err := r.getContextAround(ctx, talkerID, opts.AnchorSeq, 0, opts.Before, opts.After, maxChatHistoryWindow)
		if err != nil {
			return nil, err
		}
		msgs := res.Messages
		if msgs == nil {
			msgs = []ContextMessage{}
		}
		return &ChatHistoryResult{
			Talker:     res.Talker,
			TalkerName: redact.Scrub(res.TalkerName),
			IsGroup:    strings.HasSuffix(res.Talker, "@chatroom"),
			Messages:   msgs,
		}, nil
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultChatHistoryLimit
	}
	if limit > maxChatHistoryLimit {
		limit = maxChatHistoryLimit
	}
	msgs, err := r.GetMessages(ctx, talkerID, MessageQuery{
		StartTime: opts.StartTime,
		EndTime:   opts.EndTime,
		Limit:     limit,
		Latest:    opts.Latest,
	})
	if err != nil {
		return nil, err
	}
	talkerName := talkerID
	if ce, ok := r.loadContacts(ctx)[talkerID]; ok && ce.display != "" {
		talkerName = ce.display
	}
	if syn, ok := r.DisplayNameForTalker(ctx, talkerID, talkerName); ok {
		talkerName = syn
	}
	isGroup := strings.HasSuffix(talkerID, "@chatroom")
	out := make([]ContextMessage, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, r.contextMessageFrom(ctx, talkerID, isGroup, m, false))
	}
	return &ChatHistoryResult{
		Talker:     talkerID,
		TalkerName: redact.Scrub(talkerName),
		IsGroup:    isGroup,
		Messages:   out,
	}, nil
}

// SearchChat is the account-resolving Service wrapper for chat search.
func (s *Service) SearchChat(ctx context.Context, wxid string, q ChatSearchQuery) (*ChatSearchResult, error) {
	r, acc, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	res, err := r.SearchMessages(ctx, q)
	if err != nil {
		return nil, err
	}
	s.annotateSearchImages(ctx, acc, res)
	return res, nil
}

// SearchMessages is an alias for SearchChat.
func (s *Service) SearchMessages(ctx context.Context, wxid string, q ChatSearchQuery) (*ChatSearchResult, error) {
	return s.SearchChat(ctx, wxid, q)
}

// GetChatHistory resolves the talker token (wxid or display name), reads the
// requested history window and annotates local image availability.
func (s *Service) GetChatHistory(ctx context.Context, wxid, talkerToken string, opts ChatHistoryOptions) (*ChatHistoryResult, error) {
	r, acc, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	talkerID, resolvedName, resolvedGroup := r.ResolveTalker(ctx, talkerToken)
	if talkerID == "" {
		talkerID = strings.TrimSpace(talkerToken)
	}
	res, err := r.GetChatHistory(ctx, talkerID, opts)
	if err != nil {
		return nil, err
	}
	if res.TalkerName == "" || res.TalkerName == res.Talker {
		if strings.TrimSpace(resolvedName) != "" {
			res.TalkerName = resolvedName
		}
	}
	res.TalkerName = redact.Scrub(res.TalkerName)
	res.IsGroup = res.IsGroup || resolvedGroup || strings.HasSuffix(res.Talker, "@chatroom")
	s.annotateHistoryImages(ctx, acc, res)
	return res, nil
}

func (s *Service) annotateSearchImages(ctx context.Context, acc *Account, res *ChatSearchResult) {
	if acc == nil || res == nil || len(res.Results) == 0 {
		return
	}
	hasImage := false
	for _, h := range res.Results {
		if h.MsgType == 3 && h.ImageID != "" {
			hasImage = true
			break
		}
	}
	if !hasImage {
		return
	}
	keyConfigured := len(s.imageKeyCandidates(ctx, acc.Wxid)) > 0
	for i := range res.Results {
		h := &res.Results[i]
		if h.MsgType != 3 || h.ImageID == "" {
			continue
		}
		path, err := LocateImageDat(acc.AccountDir, h.Talker, h.ImageID, h.Time)
		if err != nil {
			continue
		}
		if !keyConfigured && isV2ImageFile(path) {
			continue
		}
		h.ImageAvailable = true
	}
}

func (s *Service) annotateHistoryImages(ctx context.Context, acc *Account, res *ChatHistoryResult) {
	if acc == nil || res == nil || len(res.Messages) == 0 {
		return
	}
	hasImage := false
	for _, m := range res.Messages {
		if m.MsgType == 3 && m.ImageID != "" {
			hasImage = true
			break
		}
	}
	if !hasImage {
		return
	}
	keyConfigured := len(s.imageKeyCandidates(ctx, acc.Wxid)) > 0
	for i := range res.Messages {
		m := &res.Messages[i]
		if m.MsgType != 3 || m.ImageID == "" {
			continue
		}
		path, err := LocateImageDat(acc.AccountDir, res.Talker, m.ImageID, m.Time)
		if err != nil {
			continue
		}
		if !keyConfigured && isV2ImageFile(path) {
			continue
		}
		m.ImageAvailable = true
	}
}
