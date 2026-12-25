package wechat

import (
	"context"
	"errors"
	"sort"
	"strings"

	"wx-todo-studio/core/internal/redact"
)

const maxContextWindow = 20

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
	talkerID = strings.TrimSpace(talkerID)
	if talkerID == "" {
		return nil, ErrInvalidTalker
	}
	before = clampContextWindowTo(before, maxWindow)
	after = clampContextWindowTo(after, maxWindow)
	msgDBs := r.messageDBs()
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
	r, acc, err := s.ReaderFor(wxid)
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
