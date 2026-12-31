package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

const evalAccount = "eval_acct"

type synthBackend struct {
	mu         sync.Mutex
	accountDir string
	sessions   []wechat.Session
	messages   map[string][]wechat.Message
	pre        map[string][]wechat.Message
	images     map[string]*wechat.DecodedImage
}

func (b *synthBackend) ResolveAccount(wxid string) (*wechat.Account, error) {
	return &wechat.Account{Wxid: evalAccount, DBStorageDir: b.accountDir, AccountDir: b.accountDir}, nil
}

func (b *synthBackend) DecryptAccount(ctx context.Context, wxid string, opts wechat.DecryptOptions) (*wechat.DecryptReport, error) {
	return &wechat.DecryptReport{OK: true, Account: evalAccount}, nil
}

func (b *synthBackend) ListSessions(ctx context.Context, wxid string) ([]wechat.Session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]wechat.Session(nil), b.sessions...), nil
}

func (b *synthBackend) GetMessages(ctx context.Context, wxid, talker string, q wechat.MessageQuery) ([]wechat.Message, error) {
	b.mu.Lock()
	msgs := append([]wechat.Message(nil), b.messages[talker]...)
	b.mu.Unlock()
	sort.SliceStable(msgs, func(i, j int) bool {
		if msgs[i].Time != msgs[j].Time {
			return msgs[i].Time < msgs[j].Time
		}
		return msgs[i].Seq < msgs[j].Seq
	})
	out := make([]wechat.Message, 0, len(msgs))
	for _, m := range msgs {
		if q.WatermarkTS > 0 {
			if !(m.Time > q.WatermarkTS || (m.Time == q.WatermarkTS && m.Seq > q.WatermarkSeq)) {
				continue
			}
		}
		if q.AfterSeq > 0 && m.Seq <= q.AfterSeq {
			continue
		}
		if q.StartTime > 0 && m.Time < q.StartTime {
			continue
		}
		if q.EndTime > 0 && m.Time > q.EndTime {
			continue
		}
		out = append(out, m)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		if q.Latest {
			out = out[len(out)-q.Limit:]
		} else {
			out = out[:q.Limit]
		}
	}
	return out, nil
}

func (b *synthBackend) GetMessagesBeforeWatermark(ctx context.Context, wxid, talker string, wmTS, wmSeq, minTS int64, limit int) ([]wechat.Message, error) {
	if wmTS <= 0 || limit <= 0 {
		return nil, nil
	}
	if minTS <= 0 {
		minTS = wmTS - 72*3600
	}
	b.mu.Lock()
	src := append([]wechat.Message(nil), b.pre[talker]...)
	b.mu.Unlock()
	out := make([]wechat.Message, 0, len(src))
	for _, m := range src {
		if m.Time < minTS {
			continue
		}
		if m.Time < wmTS || (m.Time == wmTS && m.Seq <= wmSeq) {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time < out[j].Time
		}
		return out[i].Seq < out[j].Seq
	})
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// syntheticImagePayload deterministically generates a real decodable PNG or
// JPEG image whose dimensions and pixels are distinct per WeChat image ID.
func syntheticImagePayload(imageID string) *wechat.DecodedImage {
	id := strings.ToLower(strings.TrimSpace(imageID))
	sum := sha256.Sum256([]byte("wx-todo-studio-eval-image:" + id))
	w := 8 + int(sum[0]%9) // 8..16 px
	h := 8 + int(sum[1]%9)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c1 := color.RGBA{R: sum[2], G: sum[3], B: sum[4], A: 255}
	c2 := color.RGBA{R: sum[5], G: sum[6], B: sum[7], A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x+y)%2 == 0 {
				img.SetRGBA(x, y, c1)
			} else {
				img.SetRGBA(x, y, c2)
			}
		}
	}
	var buf bytes.Buffer
	if sum[8]%2 == 0 {
		_ = png.Encode(&buf, img)
		return &wechat.DecodedImage{Data: buf.Bytes(), Format: "png", MIME: "image/png", Encryption: "plaintext"}
	}
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 75})
	return &wechat.DecodedImage{Data: buf.Bytes(), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"}
}

func (b *synthBackend) ReadDecryptedImage(ctx context.Context, wxid, imageID, talkerID string, ts int64) (*wechat.DecodedImage, error) {
	if !wechat.IsValidImageID(imageID) {
		return nil, wechat.ErrInvalidImageID
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.images == nil {
		b.images = map[string]*wechat.DecodedImage{}
	}
	cached, ok := b.images[imageID]
	if !ok {
		cached = syntheticImagePayload(imageID)
		b.images[imageID] = cached
	}
	cp := *cached
	cp.Data = append([]byte(nil), cached.Data...)
	return &cp, nil
}

func (b *synthBackend) SelfAliases(ctx context.Context, wxid, talkerID string) []string { return nil }

func parseCaseTime(raw string, fallback time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid RFC3339 time %q", raw)
	}
	return t, nil
}

func toWechatMessage(cm CaseMessage, now time.Time, sizes map[string]int64) (wechat.Message, error) {
	ts, err := parseCaseTime(cm.Time, now)
	if err != nil {
		return wechat.Message{}, err
	}
	typ := cm.Type
	if typ == 0 {
		typ = 1
	}
	senderName := cm.SenderName
	if senderName == "" {
		senderName = cm.Sender
	}
	m := wechat.Message{
		Talker: cm.Talker, Seq: cm.Seq, Time: ts.Unix(), Type: typ,
		Content: cm.Content, Sender: cm.Sender, SenderName: senderName,
		IsSelf: cm.IsSelf, AppMsgType: cm.AppMsgType, AppMsgNoise: cm.AppMsgNoise,
		AtSelf: cm.AtSelf, AtAll: cm.AtAll, AtAllText: cm.AtAllText,
		AtAllMeta: cm.AtAllMeta, HasOtherMention: cm.HasOtherMention, AtOthers: cm.AtOthers,
	}
	if typ == 3 {
		id := strings.TrimSpace(cm.ImageID)
		if id == "" {
			sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", cm.Talker, cm.Seq)))
			id = hex.EncodeToString(sum[:16])
		}
		m.ImageID = id
	}
	if cm.Quote != nil {
		m.Quote = &wechat.MessageQuote{ReferSender: cm.Quote.ReferSender, ReferContent: cm.Quote.ReferContent}
	}
	if cm.Attachment != nil {
		att := &wechat.MessageAttachment{
			FileName: cm.Attachment.FileName,
			FileExt:  cm.Attachment.FileExt,
			FileSize: cm.Attachment.FileSize,
		}
		if att.FileExt == "" {
			att.FileExt = strings.TrimPrefix(strings.ToLower(filepath.Ext(att.FileName)), ".")
		}
		if att.FileSize <= 0 {
			att.FileSize = sizes[att.FileName]
		}
		m.Attachment = att
	}
	return m, nil
}

func buildDocx(text string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		return nil, err
	}
	var esc bytes.Buffer
	_ = xml.EscapeText(&esc, []byte(text))
	doc := `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>` +
		esc.String() + `</w:t></w:r></w:p></w:body></w:document>`
	if _, err := w.Write([]byte(doc)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeAttachmentFiles(accountDir string, files []CaseAttachmentFile, messages []CaseMessage, now time.Time) (map[string]int64, error) {
	sizes := map[string]int64{}
	if len(files) == 0 {
		return sizes, nil
	}
	msgTimes := map[string]time.Time{}
	for _, m := range messages {
		if m.Attachment == nil || m.Attachment.FileName == "" {
			continue
		}
		ts, err := parseCaseTime(m.Time, now)
		if err != nil {
			return nil, err
		}
		msgTimes[m.Attachment.FileName] = ts
	}
	for _, f := range files {
		name := strings.TrimSpace(f.Name)
		if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
			return nil, fmt.Errorf("invalid synthetic attachment name")
		}
		data, err := buildDocx(f.Content)
		if err != nil {
			return nil, err
		}
		ts := now
		if t, ok := msgTimes[name]; ok {
			ts = t
		}
		// The production locator derives the month directory from the message
		// timestamp using local time, matching monthKey().
		month := time.Unix(ts.Unix(), 0).Format("2006-01")
		dir := filepath.Join(accountDir, "msg", "file", month)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return nil, err
		}
		sizes[name] = int64(len(data))
	}
	return sizes, nil
}

func buildSyntheticBackend(c EvalCase, now time.Time, accountDir string) (*synthBackend, error) {
	sizes, err := writeAttachmentFiles(accountDir, c.AttachmentFiles, c.Messages, now)
	if err != nil {
		return nil, err
	}
	b := &synthBackend{
		accountDir: accountDir,
		messages:   map[string][]wechat.Message{},
		pre:        map[string][]wechat.Message{},
	}
	latest := map[string]int64{}
	for _, cm := range c.Messages {
		m, err := toWechatMessage(cm, now, sizes)
		if err != nil {
			return nil, err
		}
		b.messages[cm.Talker] = append(b.messages[cm.Talker], m)
		if m.Time > latest[cm.Talker] {
			latest[cm.Talker] = m.Time
		}
	}
	for _, cm := range c.PreWatermark {
		m, err := toWechatMessage(cm, now, sizes)
		if err != nil {
			return nil, err
		}
		b.pre[cm.Talker] = append(b.pre[cm.Talker], m)
	}
	for _, cs := range c.Sessions {
		last := latest[cs.Talker]
		if strings.TrimSpace(cs.LastTimestamp) != "" {
			t, err := parseCaseTime(cs.LastTimestamp, now)
			if err != nil {
				return nil, err
			}
			last = t.Unix()
		}
		if last == 0 {
			last = now.Unix()
		}
		b.sessions = append(b.sessions, wechat.Session{
			Username: cs.Talker, DisplayName: cs.DisplayName,
			IsGroup: cs.IsGroup, IsHidden: cs.Hidden, LastTimestamp: last,
		})
	}
	return b, nil
}

func seedCaseState(ctx context.Context, st *store.Store, c EvalCase, now time.Time) ([]store.Task, error) {
	seeds := make([]store.Task, 0, len(c.SeedTasks))
	for i, sd := range c.SeedTasks {
		status := strings.TrimSpace(sd.Status)
		if status == "" {
			status = "todo"
		}
		priority := strings.TrimSpace(sd.Priority)
		if priority == "" {
			priority = "normal"
		}
		account := strings.TrimSpace(sd.SourceAccount)
		if account == "" {
			account = evalAccount
		}
		srcTime := int64(0)
		if strings.TrimSpace(sd.SourceTime) != "" {
			t, err := parseCaseTime(sd.SourceTime, now)
			if err != nil {
				return nil, err
			}
			srcTime = t.Unix()
		}
		createdAt := now.Add(-time.Duration(len(c.SeedTasks)-i) * time.Minute).Unix()
		in := store.Task{
			Title: sd.Title, Detail: sd.Detail, Deadline: sd.Deadline,
			Status: status, Priority: priority, SourceType: "wechat",
			SourceAccount: account, SourceTalker: sd.SourceTalker,
			SourceTalkerName: sd.SourceTalkerName,
			SourceSeq:        sd.SourceSeq, SourceTime: srcTime,
			CreatedAt: createdAt, UpdatedAt: createdAt,
		}
		pipeline.ApplyLeadTime(&in, now)
		task, err := st.CreateTask(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("seed task %d: %w", i, err)
		}
		seeds = append(seeds, task)
	}
	// Broken session states: one failure just before this tick leaves
	// next_retry_at in the future so retry backoff excludes them from slots.
	for _, talker := range c.BrokenSessions {
		if strings.TrimSpace(talker) == "" {
			continue
		}
		if _, err := st.FailSessionSync(ctx, evalAccount, talker, store.SessionErrLLM, now, 0); err != nil {
			return nil, fmt.Errorf("seed broken session: %w", err)
		}
	}
	for _, wm := range c.Watermarks {
		t, err := parseCaseTime(wm.Time, now)
		if err != nil {
			return nil, err
		}
		if _, err := st.AdvanceWatermark(ctx, evalAccount, wm.Talker, wm.Seq, t.Unix()); err != nil {
			return nil, fmt.Errorf("seed watermark: %w", err)
		}
	}
	return seeds, nil
}

func seedCaseFeedback(ctx context.Context, st *store.Store, c EvalCase, now time.Time) error {
	if len(c.SeedFeedback) == 0 {
		return nil
	}
	rows := make([]store.DismissFeedback, 0, len(c.SeedFeedback))
	for i, sf := range c.SeedFeedback {
		id := strings.TrimSpace(sf.ID)
		if id == "" {
			id = fmt.Sprintf("eval-fb-%02d", i)
		}
		account := strings.TrimSpace(sf.SourceAccount)
		if account == "" {
			account = evalAccount
		}
		talker := strings.TrimSpace(sf.SourceTalker)
		if talker == "" {
			return fmt.Errorf("seed_feedback %d: source_talker is required", i)
		}
		title := strings.TrimSpace(sf.TaskTitle)
		if title == "" {
			title = strings.TrimSpace(sf.Title)
		}
		if title == "" || strings.TrimSpace(sf.Reason) == "" {
			return fmt.Errorf("seed_feedback %d: task_title and reason are required", i)
		}
		sourceTime := int64(0)
		if strings.TrimSpace(sf.SourceTime) != "" {
			t, err := parseCaseTime(sf.SourceTime, now)
			if err != nil {
				return fmt.Errorf("seed_feedback %d source_time: %w", i, err)
			}
			sourceTime = t.Unix()
		}
		updatedAt := now.Unix()
		if strings.TrimSpace(sf.UpdatedAt) != "" {
			t, err := parseCaseTime(sf.UpdatedAt, now)
			if err != nil {
				return fmt.Errorf("seed_feedback %d updated_at: %w", i, err)
			}
			updatedAt = t.Unix()
		}
		expiresAt := updatedAt + store.FeedbackExpirySeconds
		if strings.TrimSpace(sf.ExpiresAt) != "" {
			t, err := parseCaseTime(sf.ExpiresAt, now)
			if err != nil {
				return fmt.Errorf("seed_feedback %d expires_at: %w", i, err)
			}
			expiresAt = t.Unix()
		}
		status := strings.TrimSpace(sf.ContextStatus)
		if status == "" {
			status = store.FeedbackContextCaptured
		}
		contextJSON := strings.TrimSpace(sf.ContextJSON)
		if contextJSON == "" {
			msgs := make([]wechat.DismissContextMessage, 0, len(sf.Context))
			for j, cm := range sf.Context {
				role := strings.TrimSpace(cm.Role)
				if role == "" {
					role = strings.TrimSpace(cm.Sender)
				}
				if role == "" {
					if cm.IsSelf {
						role = "self"
					} else {
						role = "other_1"
					}
				}
				if role == "self" || strings.HasPrefix(role, "other_") {
					// canonical anonymous role
				} else if cm.IsSelf {
					role = "self"
				} else {
					role = "other_1"
				}
				name := strings.TrimSpace(cm.SenderName)
				if name == "" {
					name = role
				}
				msgTime := int64(0)
				if strings.TrimSpace(cm.Time) != "" {
					t, err := parseCaseTime(cm.Time, now)
					if err != nil {
						return fmt.Errorf("seed_feedback %d context %d time: %w", i, j, err)
					}
					msgTime = t.Unix()
				}
				msgType := cm.MsgType
				if msgType == 0 {
					msgType = 1
				}
				msgs = append(msgs, wechat.DismissContextMessage{
					Role: role, Sender: role, SenderName: name, IsSelf: cm.IsSelf || role == "self",
					IsAnchor: cm.IsAnchor, Content: cm.Content, Seq: cm.Seq, Time: msgTime,
					MsgType: msgType, AppMsgType: cm.AppMsgType,
				})
			}
			if status == store.FeedbackContextCaptured && len(msgs) > 0 {
				hasAnchor := false
				for _, m := range msgs {
					if m.IsAnchor {
						hasAnchor = true
						break
					}
				}
				if !hasAnchor {
					msgs[0].IsAnchor = true
				}
			}
			contextJSON = wechat.CanonicalContextJSON(msgs)
		}
		scope := strings.TrimSpace(sf.Scope)
		if scope == "" {
			scope = store.FeedbackScopeSameChat
		}
		revision := sf.Revision
		if revision <= 0 {
			revision = 1
		}
		rows = append(rows, store.DismissFeedback{
			ID: id, OperationID: "eval-fbop-" + id, SourceTaskID: "eval-fbtask-" + id,
			SourceAccount: account, SourceTalker: talker, SourceTalkerName: strings.TrimSpace(sf.SourceTalkerName),
			SourceSeq: sf.SourceSeq, SourceTime: sourceTime, TaskTitle: title, Reason: singlespace(sf.Reason),
			Scope: scope, ContextJSON: contextJSON, ContextStatus: status, ContextVersion: 1,
			CreatedAt: updatedAt, UpdatedAt: updatedAt, ExpiresAt: expiresAt, Revision: revision,
		})
	}
	return st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		for _, row := range rows {
			if err := store.InsertDismissFeedbackTx(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	})
}

func singlespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
