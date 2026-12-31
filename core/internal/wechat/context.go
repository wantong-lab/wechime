package wechat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"wx-todo-studio/core/internal/redact"
)

const maxContextWindow = 20

// Strict dismiss-context reader bounds and status values.
const (
	StrictContextTimeout        = 800 * time.Millisecond
	StrictAnchorMaxRunes        = 120
	StrictNeighborMaxRunes      = 80
	StrictTotalBodyMaxRunes     = 300
	StrictNeighborWindowSeconds = int64(600)

	StrictContextCaptured         = "captured"
	StrictContextUnavailable      = "unavailable"
	StrictContextAnchorMissing    = "anchor_missing"
	StrictContextLegacyUnverified = "legacy_unverified"
	StrictContextUnsupported      = "unsupported"
)

// ErrAccountRequired indicates a strict context read without a canonical
// non-empty source account (strict readers never auto-fallback to primary).
var ErrAccountRequired = errors.New("wechat: source_account is required")

// DismissContextMessage is one anonymized, scrubbed snippet stored with a
// dismiss feedback example. Sender/SenderName carry the per-example anonymous
// role ("self", "other_1", "other_2", ...).
type DismissContextMessage struct {
	Role       string `json:"role"`
	Sender     string `json:"sender"`
	SenderName string `json:"sender_name"`
	IsSelf     bool   `json:"is_self"`
	IsAnchor   bool   `json:"is_anchor"`
	Content    string `json:"content"`
	Seq        int64  `json:"seq"`
	Time       int64  `json:"time"`
	TimeISO    string `json:"time_iso,omitempty"`
	MsgType    int    `json:"msg_type"`
	AppMsgType int    `json:"app_msg_type,omitempty"`
}

// StrictContextResult is the outcome of one strict dismiss-context read.
type StrictContextResult struct {
	ContextStatus string                  `json:"context_status"`
	ContextDigest string                  `json:"context_digest"`
	Messages      []DismissContextMessage `json:"messages"`
}

// CanonicalContextJSON renders the deterministic compact JSON array used for
// context_digest and stored context_json without HTML escaping.
func CanonicalContextJSON(messages []DismissContextMessage) string {
	if len(messages) == 0 {
		return "[]"
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(messages); err != nil {
		return "[]"
	}
	return strings.TrimSpace(b.String())
}

// ContextDigest returns sha256(canonical_context_json) as lowercase hex.
func ContextDigest(messages []DismissContextMessage) string {
	sum := sha256.Sum256([]byte(CanonicalContextJSON(messages)))
	return hex.EncodeToString(sum[:])
}

func strictUnavailableResult() *StrictContextResult {
	return &StrictContextResult{
		ContextStatus: StrictContextUnavailable,
		ContextDigest: ContextDigest(nil),
		Messages:      []DismissContextMessage{},
	}
}

func strictAnchorMissingResult() *StrictContextResult {
	return &StrictContextResult{
		ContextStatus: StrictContextAnchorMissing,
		ContextDigest: ContextDigest(nil),
		Messages:      []DismissContextMessage{},
	}
}

func strictTruncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// strictAllowedAuthoredBody extracts only allowed self-authored text: plain
// text (Type 1) or a quote reply (Type 49 subtype 57) author body, scrubbed
// before any truncation.
func strictAllowedAuthoredBody(m Message) (string, bool) {
	var raw string
	switch m.Type {
	case 1:
		raw = m.Content
	case 49:
		if m.AppMsgType != 57 {
			return "", false
		}
		raw = QuoteReplyBody(m.Content, m.Quote)
	default:
		return "", false
	}
	if strings.TrimSpace(raw) == "" {
		return "", false
	}
	cleaned := redact.ScrubChatText(raw)
	if cleaned == "" || strictPlaceholderOnly(cleaned) {
		return "", false
	}
	return cleaned, true
}

// strictWeChatPlaceholders is the exact allowlist of WeChat-rendered media /
// system placeholders that carry no sender-authored text. Arbitrary bracketed
// words such as "[紧急] 今天交周报" are real authored task text and must never
// be rejected by the strict reader.
var strictWeChatPlaceholders = map[string]struct{}{
	"[图片]":      {},
	"[语音]":      {},
	"[视频]":      {},
	"[表情]":      {},
	"[动画表情]":    {},
	"[引用消息]":    {},
	"[应用消息]":    {},
	"[文件]":      {},
	"[链接]":      {},
	"[小程序]":     {},
	"[位置]":      {},
	"[名片]":      {},
	"[转账]":      {},
	"[红包]":      {},
	"[合并转发]":    {},
	"[聊天记录]":    {},
	"[语音/视频通话]": {},
	"[语音通话]":    {},
	"[视频通话]":    {},
	"[通话]":      {},
	"[视频号]":     {},
	"[动态卡片]":    {},
	"[系统消息]":    {},
	"[撤回了一条消息]": {},
	"[群成员变更]":   {},
	"[群置顶消息]":   {},
	"[支付通知]":    {},
	"[拍一拍]":     {},
}

// strictWeChatPlaceholder reports whether one bracketed token is a known
// WeChat media/system rendering placeholder (including duration variants such
// as "[语音 12秒]" / "[视频 5秒]").
func strictWeChatPlaceholder(tok string) bool {
	if _, ok := strictWeChatPlaceholders[tok]; ok {
		return true
	}
	for _, prefix := range []string{"[语音 ", "[视频 "} {
		if strings.HasPrefix(tok, prefix) && strings.HasSuffix(tok, "秒]") {
			mid := strings.TrimSuffix(strings.TrimPrefix(tok, prefix), "秒]")
			if mid == "" {
				continue
			}
			allDigits := true
			for _, r := range mid {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return true
			}
		}
	}
	return false
}

// strictPlaceholderOnly reports whether s consists solely of exact WeChat
// rendering placeholders such as "[引用消息]" / "[图片]" / "[应用消息]". Quote
// replies whose sender-authored body is empty must never fall back to such a
// placeholder and be treated as authored text. Real task text that merely
// starts with or contains brackets (e.g. "[紧急] 今天交周报") is preserved.
func strictPlaceholderOnly(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	for len(s) > 0 {
		if s[0] != '[' {
			return false
		}
		end := strings.IndexByte(s, ']')
		if end <= 1 || end > 80 {
			return false
		}
		tok := s[:end+1]
		if !strictWeChatPlaceholder(tok) {
			return false
		}
		s = strings.TrimSpace(s[end+1:])
	}
	return true
}

// GetStrictContext reads the exact anchor and a bounded ±10 minute window
// using strict dismiss-context rules. Any missing/unreadable shard, query
// error or timeout degrades the whole read to "unavailable". It never reads
// image/media content or mutates WeChat databases.
func (r *Reader) GetStrictContext(ctx context.Context, talkerID string, sourceSeq, sourceTime int64) (*StrictContextResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return strictUnavailableResult(), nil
	}
	talkerID = strings.TrimSpace(talkerID)
	if talkerID == "" {
		return strictUnavailableResult(), ErrInvalidTalker
	}
	// A shallow no-contact reader avoids contact.db I/O while still sharing
	// the read-only shard cache and decoding only message payloads.
	rc := &Reader{
		Root:        r.Root,
		SelfWxid:    r.SelfWxid,
		shardCache:  r.shardCache,
		cacheLoaded: true,
	}
	msgDBs, dbErr := rc.messageDBsContext(ctx)
	if dbErr != nil || ctx.Err() != nil || len(msgDBs) == 0 {
		return strictUnavailableResult(), nil
	}
	table := "Msg_" + md5Hex(talkerID)
	isChatroom := strings.HasSuffix(talkerID, "@chatroom")
	type strictShard struct {
		lease *shardLease
		sh    *cachedShard
		rel   string
		tm    shardTableMeta
	}
	var borrowed []*shardLease
	defer func() {
		for _, l := range borrowed {
			l.release()
		}
	}()
	shards := make([]strictShard, 0, len(msgDBs))
	for _, mdb := range msgDBs {
		lease, err := rc.borrowShard(ctx, mdb.path)
		if err != nil {
			return strictUnavailableResult(), nil
		}
		borrowed = append(borrowed, lease)
		if ctx.Err() != nil {
			return strictUnavailableResult(), nil
		}
		if !lease.shard.msgTables[table] {
			continue
		}
		tm := lease.shard.tableMetaFor(ctx, table)
		if ctx.Err() != nil {
			return strictUnavailableResult(), nil
		}
		shards = append(shards, strictShard{lease: lease, sh: lease.shard, rel: mdb.rel, tm: tm})
	}
	if len(shards) == 0 {
		return strictAnchorMissingResult(), nil
	}
	// Step 1: uniqueness across ALL shards without any message-type filter.
	if sourceSeq <= 0 && sourceTime <= 0 {
		return strictAnchorMissingResult(), nil
	}
	anchorMatches := make([]Message, 0, 2)
	for _, sh := range shards {
		var clause string
		var args []any
		if sourceSeq > 0 {
			if sourceTime > 0 {
				clause = " WHERE sort_seq = ? AND create_time = ?"
				args = []any{sourceSeq, sourceTime}
			} else {
				clause = " WHERE sort_seq = ?"
				args = []any{sourceSeq}
			}
		} else {
			clause = " WHERE create_time = ?"
			args = []any{sourceTime}
		}
		msgs, err := rc.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
			clause, args, "ASC", 2, shardSQLMeta(sh.sh, sh.tm, false))
		if err != nil {
			return strictUnavailableResult(), nil
		}
		anchorMatches = append(anchorMatches, msgs...)
	}
	if len(anchorMatches) != 1 {
		return strictAnchorMissingResult(), nil
	}
	anchor := anchorMatches[0]
	anchorBody, ok := strictAllowedAuthoredBody(anchor)
	if !ok {
		return strictAnchorMissingResult(), nil
	}
	// Step 2: ±10 minute neighbors, logical (create_time, sort_seq) order,
	// before=2 / after=1, valid text/quote-reply bodies only.
	collectSide := func(clause string, args []any, order string, need int) ([]Message, bool) {
		var merged []Message
		for _, sh := range shards {
			msgs, err := rc.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
				clause, args, order, 50, shardSQLMeta(sh.sh, sh.tm, false))
			if err != nil {
				return nil, false
			}
			merged = append(merged, msgs...)
		}
		sort.SliceStable(merged, func(i, j int) bool {
			cmp := compareStrictMessages(merged[i], merged[j])
			if order == "DESC" {
				return cmp > 0
			}
			return cmp < 0
		})
		out := make([]Message, 0, need)
		seen := map[string]struct{}{}
		for _, m := range merged {
			if _, valid := strictAllowedAuthoredBody(m); !valid {
				continue
			}
			key := strictMessageKey(m)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, m)
			if len(out) >= need {
				break
			}
		}
		return out, true
	}
	beforeClause := " WHERE (local_type & 65535) IN (1, 49) AND create_time >= ? AND (create_time < ? OR (create_time = ? AND sort_seq < ?))"
	beforeArgs := []any{anchor.Time - StrictNeighborWindowSeconds, anchor.Time, anchor.Time, anchor.Seq}
	beforeMsgs, ok := collectSide(beforeClause, beforeArgs, "DESC", 2)
	if !ok {
		return strictUnavailableResult(), nil
	}
	afterClause := " WHERE (local_type & 65535) IN (1, 49) AND create_time <= ? AND (create_time > ? OR (create_time = ? AND sort_seq > ?))"
	afterArgs := []any{anchor.Time + StrictNeighborWindowSeconds, anchor.Time, anchor.Time, anchor.Seq}
	afterMsgs, ok := collectSide(afterClause, afterArgs, "ASC", 1)
	if !ok {
		return strictUnavailableResult(), nil
	}
	if ctx.Err() != nil {
		return strictUnavailableResult(), nil
	}
	// Chronological raw window: before..., anchor, after...
	raw := make([]Message, 0, len(beforeMsgs)+1+len(afterMsgs))
	for i := len(beforeMsgs) - 1; i >= 0; i-- {
		raw = append(raw, beforeMsgs[i])
	}
	raw = append(raw, anchor)
	raw = append(raw, afterMsgs...)
	type strictEntry struct {
		msg     Message
		anchor  bool
		content string
		runes   int
	}
	entries := make([]strictEntry, 0, len(raw))
	for _, m := range raw {
		body := anchorBody
		if !sameStrictMessage(m, anchor) {
			b, _ := strictAllowedAuthoredBody(m)
			body = b
		}
		limit := StrictNeighborMaxRunes
		isAnchor := sameStrictMessage(m, anchor)
		if isAnchor {
			limit = StrictAnchorMaxRunes
			body = anchorBody
		}
		clean := strictTruncateRunes(body, limit)
		if clean == "" && !isAnchor {
			continue
		}
		entries = append(entries, strictEntry{msg: m, anchor: isAnchor, content: clean, runes: len([]rune(clean))})
	}
	// Enforce total body budget (<=300 runes) without dropping the anchor.
	total := 0
	for _, e := range entries {
		total += e.runes
	}
	for total > StrictTotalBodyMaxRunes {
		remove := -1
		// Drop farthest neighbor first: trailing after-line, else earliest before-line.
		if len(entries) > 1 && !entries[len(entries)-1].anchor {
			remove = len(entries) - 1
		} else {
			for i := 0; i < len(entries); i++ {
				if !entries[i].anchor {
					remove = i
					break
				}
			}
		}
		if remove < 0 {
			break
		}
		total -= entries[remove].runes
		entries = append(entries[:remove], entries[remove+1:]...)
	}
	// Assign per-example local anonymous roles in chronological order.
	roles := map[string]string{}
	otherN := 0
	out := make([]DismissContextMessage, 0, len(entries))
	for _, e := range entries {
		m := e.msg
		role := "self"
		if !m.IsSelf {
			key := strings.TrimSpace(m.Sender)
			if key == "" {
				key = strings.TrimSpace(m.SenderName)
			}
			if key == "" {
				key = "unknown"
			}
			existing, ok := roles[key]
			if !ok {
				otherN++
				existing = "other_" + strconvItoa(otherN)
				roles[key] = existing
			}
			role = existing
		}
		out = append(out, DismissContextMessage{
			Role:       role,
			Sender:     role,
			SenderName: role,
			IsSelf:     role == "self",
			IsAnchor:   e.anchor,
			Content:    e.content,
			Seq:        m.Seq,
			Time:       m.Time,
			TimeISO:    epochISO(m.Time),
			MsgType:    m.Type,
			AppMsgType: m.AppMsgType,
		})
	}
	return &StrictContextResult{
		ContextStatus: StrictContextCaptured,
		ContextDigest: ContextDigest(out),
		Messages:      out,
	}, nil
}

func compareStrictMessages(a, b Message) int {
	if a.Time != b.Time {
		if a.Time < b.Time {
			return -1
		}
		return 1
	}
	if a.Seq != b.Seq {
		if a.Seq < b.Seq {
			return -1
		}
		return 1
	}
	return strings.Compare(a.DB, b.DB)
}

func strictMessageKey(m Message) string {
	return m.DB + "|" + strconvItoa64(m.Seq) + "|" + strconvItoa64(m.Time)
}

func sameStrictMessage(a, b Message) bool {
	return a.DB == b.DB && a.Seq == b.Seq && a.Time == b.Time
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func strconvItoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [32]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ContextMessage is one message in a task context backtrace.
type ContextMessage struct {
	Seq            int64              `json:"seq"`
	Time           int64              `json:"time"`
	TimeISO        string             `json:"time_iso"`
	Sender         string             `json:"sender"`
	SenderName     string             `json:"sender_name"`
	IsSelf         bool               `json:"is_self"`
	Content        string             `json:"content"`
	IsAnchor       bool               `json:"is_anchor"`
	MsgType        int                `json:"msg_type"`
	ImageID        string             `json:"image_id"`
	ImageAvailable bool               `json:"image_available"`
	AppMsgType     int                `json:"app_msg_type"`
	AppMsgNoise    bool               `json:"app_msg_noise,omitempty"`
	Quote          *MessageQuote      `json:"quote"`
	Attachment     *MessageAttachment `json:"attachment"`
	Card           *MessageCard       `json:"card"`
}

// ContextResult is the surrounding conversation for one talker.
type ContextResult struct {
	Talker     string           `json:"talker"`
	TalkerName string           `json:"talker_name"`
	Messages   []ContextMessage `json:"messages"`
}

func clampContextWindowTo(n, maxWindow int) int {
	if n < 0 {
		return 0
	}
	if maxWindow <= 0 {
		maxWindow = maxContextWindow
	}
	if n > maxWindow {
		return maxWindow
	}
	return n
}

func clampContextWindow(n int) int {
	return clampContextWindowTo(n, maxContextWindow)
}

func absDiff64(a, b int64) int64 {
	if a >= b {
		return a - b
	}
	return b - a
}

func compareContextMessages(a, b Message) int {
	if a.Time != b.Time {
		if a.Time < b.Time {
			return -1
		}
		return 1
	}
	if a.Seq != b.Seq {
		if a.Seq < b.Seq {
			return -1
		}
		return 1
	}
	return strings.Compare(a.DB, b.DB)
}

// GetContextAround reads up to before messages preceding the anchor plus the
// anchor itself plus up to after following messages across all message_<N>.db
// shards. The anchor is resolved by exact sort_seq (when sourceSeq > 0) or,
// falling back, by the nearest message at or before sourceTime. Results are
// ordered chronologically ascending and have secret tokens scrubbed from
// message content. It never mutates the underlying databases.
func (r *Reader) GetContextAround(ctx context.Context, talkerID string, sourceSeq, sourceTime int64, before, after int) (*ContextResult, error) {
	return r.getContextAround(ctx, talkerID, sourceSeq, sourceTime, before, after, maxContextWindow)
}

func (r *Reader) getContextAround(ctx context.Context, talkerID string, sourceSeq, sourceTime int64, before, after, maxWindow int) (*ContextResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	talkerID = strings.TrimSpace(talkerID)
	if talkerID == "" {
		return nil, ErrInvalidTalker
	}
	before = clampContextWindowTo(before, maxWindow)
	after = clampContextWindowTo(after, maxWindow)
	msgDBs, dbErr := r.messageDBsContext(ctx)
	if dbErr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, ErrNotDecrypted
	}
	if len(msgDBs) == 0 {
		return nil, ErrNotDecrypted
	}

	contacts := r.loadContacts(ctx)
	talkerName := talkerID
	if ce, ok := contacts[talkerID]; ok && ce.display != "" {
		talkerName = ce.display
	}
	if syn, ok := r.DisplayNameForTalker(ctx, talkerID, talkerName); ok {
		talkerName = syn
	}
	res := &ContextResult{
		Talker:     talkerID,
		TalkerName: redact.Scrub(talkerName),
		Messages:   []ContextMessage{},
	}

	table := "Msg_" + md5Hex(talkerID)
	isChatroom := strings.HasSuffix(talkerID, "@chatroom")

	type contextShard struct {
		lease *shardLease
		sh    *cachedShard
		rel   string
		tm    shardTableMeta
	}
	var shards []contextShard
	defer func() {
		for _, sh := range shards {
			sh.lease.release()
		}
	}()
	for _, mdb := range msgDBs {
		lease, err := r.borrowShard(ctx, mdb.path)
		if err != nil {
			if errors.Is(err, ErrNotDecrypted) {
				continue
			}
			return nil, err
		}
		if !lease.shard.msgTables[table] {
			lease.release()
			continue
		}
		tm := lease.shard.tableMetaFor(ctx, table)
		if err := ctx.Err(); err != nil {
			lease.release()
			return nil, err
		}
		shards = append(shards, contextShard{lease: lease, sh: lease.shard, rel: mdb.rel, tm: tm})
	}
	if len(shards) == 0 {
		return res, nil
	}

	// Resolve anchor: exact sort_seq when available, else nearest message at or
	// before the task's source timestamp. When the same sort_seq exists across
	// multiple shards and sourceTime is known, prefer the row whose create_time
	// is closest to sourceTime to avoid cross-shard ambiguity.
	var anchor *Message
	if sourceSeq > 0 {
		for _, sh := range shards {
			msgs, err := r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
				" WHERE sort_seq = ?", []any{sourceSeq}, "ASC", 1,
				shardSQLMeta(sh.sh, sh.tm, sh.tm.epochSort))
			if err != nil {
				return nil, err
			}
			for i := range msgs {
				cand := msgs[i]
				if anchor == nil {
					c := cand
					anchor = &c
					continue
				}
				if sourceTime > 0 {
					candDiff := absDiff64(cand.Time, sourceTime)
					anchorDiff := absDiff64(anchor.Time, sourceTime)
					if candDiff < anchorDiff || (candDiff == anchorDiff && compareContextMessages(cand, *anchor) < 0) {
						c := cand
						anchor = &c
					}
					continue
				}
				if compareContextMessages(cand, *anchor) < 0 {
					c := cand
					anchor = &c
				}
			}
		}
	}
	if anchor == nil && sourceTime > 0 {
		for _, sh := range shards {
			var msgs []Message
			var err error
			if sh.tm.epochSort {
				msgs, err = r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
					" WHERE sort_seq <= ?", []any{sourceTime*1000 + 999}, "DESC", 1,
					shardSQLMeta(sh.sh, sh.tm, true))
			} else {
				msgs, err = r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
					" WHERE create_time <= ?", []any{sourceTime}, "DESC", 1,
					shardSQLMeta(sh.sh, sh.tm, false))
			}
			if err != nil {
				return nil, err
			}
			if len(msgs) == 0 {
				continue
			}
			cand := msgs[0]
			if anchor == nil || compareContextMessages(cand, *anchor) > 0 {
				c := cand
				anchor = &c
			}
		}
	}
	if anchor == nil {
		return res, nil
	}

	var beforeMsgs []Message
	if before > 0 {
		for _, sh := range shards {
			var msgs []Message
			var err error
			if sh.tm.epochSort && anchor.Seq >= epochMillisSortSeqMin {
				msgs, err = r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
					" WHERE sort_seq < ?", []any{anchor.Seq}, "DESC", before,
					shardSQLMeta(sh.sh, sh.tm, true))
			} else {
				msgs, err = r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
					" WHERE (create_time < ? OR (create_time = ? AND sort_seq < ?))",
					[]any{anchor.Time, anchor.Time, anchor.Seq}, "DESC", before,
					shardSQLMeta(sh.sh, sh.tm, false))
			}
			if err != nil {
				return nil, err
			}
			beforeMsgs = append(beforeMsgs, msgs...)
		}
		sort.SliceStable(beforeMsgs, func(i, j int) bool {
			return compareContextMessages(beforeMsgs[i], beforeMsgs[j]) < 0
		})
		if len(beforeMsgs) > before {
			beforeMsgs = beforeMsgs[len(beforeMsgs)-before:]
		}
	}

	var afterMsgs []Message
	if after > 0 {
		for _, sh := range shards {
			var msgs []Message
			var err error
			if sh.tm.epochSort && anchor.Seq >= epochMillisSortSeqMin {
				msgs, err = r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
					" WHERE sort_seq > ?", []any{anchor.Seq}, "ASC", after,
					shardSQLMeta(sh.sh, sh.tm, true))
			} else {
				msgs, err = r.queryMessagesSQLWithMeta(ctx, sh.sh.db, table, talkerID, isChatroom, sh.rel,
					" WHERE (create_time > ? OR (create_time = ? AND sort_seq > ?))",
					[]any{anchor.Time, anchor.Time, anchor.Seq}, "ASC", after,
					shardSQLMeta(sh.sh, sh.tm, false))
			}
			if err != nil {
				return nil, err
			}
			afterMsgs = append(afterMsgs, msgs...)
		}
		sort.SliceStable(afterMsgs, func(i, j int) bool {
			return compareContextMessages(afterMsgs[i], afterMsgs[j]) < 0
		})
		if len(afterMsgs) > after {
			afterMsgs = afterMsgs[:after]
		}
	}

	for _, m := range beforeMsgs {
		res.Messages = append(res.Messages, r.contextMessageFrom(ctx, talkerID, isChatroom, m, false))
	}
	res.Messages = append(res.Messages, r.contextMessageFrom(ctx, talkerID, isChatroom, *anchor, true))
	for _, m := range afterMsgs {
		res.Messages = append(res.Messages, r.contextMessageFrom(ctx, talkerID, isChatroom, m, false))
	}
	return res, nil
}

// contextMessageFrom converts one decoded Message into the scrubbed
// ContextMessage shape shared by task context backtraces and chat history.
func (r *Reader) contextMessageFrom(ctx context.Context, talkerID string, isChatroom bool, m Message, isAnchor bool) ContextMessage {
	isSystemNotice := m.Type == 10000 || m.Type == 10002
	sender := strings.TrimSpace(m.Sender)
	isSelf := m.IsSelf
	senderName := sender
	if isSystemNotice {
		isSelf = false
		sender = ""
		senderName = "系统消息"
	} else {
		if isSelf {
			sender = "我"
		} else if sender == "" && !isChatroom {
			sender = talkerID
		}
		senderName = sender
		if isSelf {
			senderName = "我"
		} else if sender != "" {
			senderName = redact.Scrub(r.ResolveSenderDisplayName(ctx, talkerID, sender))
		}
	}
	iso := m.TimeISO
	if iso == "" {
		iso = epochISO(m.Time)
	}
	content := m.Content
	if needsContentFormatting(m.Type, content) {
		content = FormatWeChatMessageContent(m.Type, content, func(member string) string {
			return r.ResolveSenderDisplayName(ctx, talkerID, strings.TrimSpace(member))
		})
	}
	content = redact.Scrub(content)
	if strings.Contains(strings.ToLower(content), "<sysmsg") {
		content = "[系统消息]"
	}
	imageID := ""
	if m.Type == 3 {
		imageID = strings.TrimSpace(m.ImageID)
		if strings.TrimSpace(content) == "" || isWeChatImageXML(content) {
			content = "[图片]"
		}
	}
	return ContextMessage{
		Seq:         m.Seq,
		Time:        m.Time,
		TimeISO:     iso,
		Sender:      sender,
		SenderName:  senderName,
		IsSelf:      isSelf,
		Content:     content,
		IsAnchor:    isAnchor,
		MsgType:     m.Type,
		ImageID:     imageID,
		AppMsgType:  m.AppMsgType,
		AppMsgNoise: m.AppMsgNoise,
		Quote:       scrubMessageQuote(m.Quote),
		Attachment:  scrubMessageAttachment(m.Attachment),
		Card:        scrubMessageCard(m.Card),
	}
}

// GetContextAround reads surrounding conversation for a talker from the
// resolved account's decrypted read-only databases and annotates image
// availability for image messages.
func (s *Service) GetContextAround(ctx context.Context, wxid, talkerID string, sourceSeq, sourceTime int64, before, after int) (*ContextResult, error) {
	r, acc, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	res, err := r.GetContextAround(ctx, talkerID, sourceSeq, sourceTime, before, after)
	if err != nil {
		return nil, err
	}
	s.annotateContextImages(ctx, acc, talkerID, res)
	return res, nil
}

func scrubMessageQuote(q *MessageQuote) *MessageQuote {
	if q == nil {
		return nil
	}
	return &MessageQuote{
		ReferSender:  redact.Scrub(q.ReferSender),
		ReferContent: redact.Scrub(q.ReferContent),
	}
}

func scrubMessageAttachment(a *MessageAttachment) *MessageAttachment {
	if a == nil {
		return nil
	}
	return &MessageAttachment{
		FileName: redact.Scrub(a.FileName),
		FileExt:  redact.Scrub(a.FileExt),
		FileSize: a.FileSize,
	}
}

func scrubMessageCard(c *MessageCard) *MessageCard {
	if c == nil {
		return nil
	}
	return &MessageCard{
		Kind:        redact.Scrub(c.Kind),
		Title:       redact.Scrub(c.Title),
		Description: redact.Scrub(c.Description),
		AppName:     redact.Scrub(c.AppName),
	}
}

// GetStrictDismissContext reads the strict dismiss feedback context for an
// exact canonical account (never auto-falling back to the primary account).
// It enforces an 800ms total timeout, skips image annotation entirely and
// degrades to "unavailable" when any expected message shard is missing,
// unreadable, corrupt, errors or times out.
func (s *Service) GetStrictDismissContext(ctx context.Context, sourceAccount, talkerID string, sourceSeq, sourceTime int64) (*StrictContextResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	account := strings.TrimSpace(sourceAccount)
	if account == "" {
		return strictUnavailableResult(), ErrAccountRequired
	}
	talker := strings.TrimSpace(talkerID)
	if talker == "" {
		return strictUnavailableResult(), ErrInvalidTalker
	}
	strictCtx, cancel := context.WithTimeout(ctx, StrictContextTimeout)
	defer cancel()
	if s == nil {
		return strictUnavailableResult(), nil
	}
	acc, err := s.ResolveAccountContext(strictCtx, account)
	if err != nil || acc == nil || strings.TrimSpace(acc.Wxid) == "" {
		return strictUnavailableResult(), nil
	}
	if strictCtx.Err() != nil {
		return strictUnavailableResult(), nil
	}
	decRoot := filepath.Join(s.decryptedRoot, acc.Wxid)
	if strictExpectedShardMissing(strictCtx, acc, decRoot) {
		return strictUnavailableResult(), nil
	}
	r := s.NewReader(acc.Wxid)
	res, err := r.GetStrictContext(strictCtx, talker, sourceSeq, sourceTime)
	if strictCtx.Err() != nil || ctx.Err() != nil {
		return strictUnavailableResult(), nil
	}
	if err != nil {
		if errors.Is(err, ErrInvalidTalker) {
			return strictUnavailableResult(), err
		}
		return strictUnavailableResult(), nil
	}
	if res == nil {
		return strictUnavailableResult(), nil
	}
	return res, nil
}

// GetStrictContext is an alias for GetStrictDismissContext.
func (s *Service) GetStrictContext(ctx context.Context, sourceAccount, talkerID string, sourceSeq, sourceTime int64) (*StrictContextResult, error) {
	return s.GetStrictDismissContext(ctx, sourceAccount, talkerID, sourceSeq, sourceTime)
}

// strictExpectedShardMissing reports whether the expected encrypted message
// directory/shards are absent, unreadable, or have no readable regular
// decrypted plaintext counterpart. Any such condition must degrade the whole
// strict read to "unavailable". Directory listing is awaited with ctx so the
// strict 800ms timeout also bounds slow/unresponsive filesystems.
func strictExpectedShardMissing(ctx context.Context, acc *Account, decRoot string) bool {
	if acc == nil {
		return true
	}
	ctx = normalizeContext(ctx)
	if ctx.Err() != nil {
		return true
	}
	var srcDir string
	switch {
	case strings.TrimSpace(acc.DBStorageDir) != "":
		srcDir = filepath.Join(acc.DBStorageDir, "message")
	case strings.TrimSpace(acc.AccountDir) != "":
		srcDir = filepath.Join(acc.AccountDir, "db_storage", "message")
	default:
		return true
	}
	decDir := filepath.Join(decRoot, "message")
	srcEntries, err := readDirContext(ctx, srcDir)
	if err != nil || ctx.Err() != nil {
		return true
	}
	decEntries, err := readDirContext(ctx, decDir)
	if err != nil || ctx.Err() != nil {
		return true
	}
	shardNames := func(entries []os.DirEntry) map[string]struct{} {
		out := map[string]struct{}{}
		for _, ent := range entries {
			if ent.IsDir() || !messageDBNameRe.MatchString(ent.Name()) {
				continue
			}
			out[ent.Name()] = struct{}{}
		}
		return out
	}
	srcShards := shardNames(srcEntries)
	decShards := shardNames(decEntries)
	// Bidirectional completeness: both encrypted and decrypted shard sets must
	// be non-empty and identical. A disappeared encrypted shard with a stale
	// plaintext copy (or an extra plaintext shard) must degrade the read rather
	// than report "captured" from an incomplete snapshot.
	if len(srcShards) == 0 || len(decShards) == 0 || len(srcShards) != len(decShards) {
		return true
	}
	for name := range srcShards {
		if ctx.Err() != nil {
			return true
		}
		if _, ok := decShards[name]; !ok {
			return true
		}
		if !strictRegularReadable(ctx, filepath.Join(srcDir, name)) {
			return true
		}
		if !strictRegularReadable(ctx, filepath.Join(decDir, name)) {
			return true
		}
	}
	for name := range decShards {
		if _, ok := srcShards[name]; !ok {
			return true
		}
	}
	return false
}

func strictRegularReadable(ctx context.Context, path string) bool {
	ctx = normalizeContext(ctx)
	if ctx.Err() != nil {
		return false
	}
	check := func() bool {
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() {
			return false
		}
		f, err := os.Open(path)
		if err != nil {
			return false
		}
		_ = f.Close()
		return true
	}
	if ctx.Done() == nil {
		return check()
	}
	ch := make(chan bool, 1)
	go func() { ch <- check() }()
	select {
	case <-ctx.Done():
		return false
	case ok := <-ch:
		return ok
	}
}

func (s *Service) annotateContextImages(ctx context.Context, acc *Account, talkerID string, res *ContextResult) {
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
		path, err := LocateImageDat(acc.AccountDir, talkerID, m.ImageID, m.Time)
		if err != nil {
			continue
		}
		if !keyConfigured && isV2ImageFile(path) {
			continue
		}
		m.ImageAvailable = true
	}
}
