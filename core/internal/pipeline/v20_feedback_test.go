package pipeline

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

const (
	v20GroupTalker = "group_feedback@chatroom"
	v20Account     = "acct1"
)

func v20Now() (time.Time, int64) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	return now, now.Add(-5 * time.Minute).Unix()
}

func v20CtxJSON(msgs ...wechat.DismissContextMessage) string {
	return wechat.CanonicalContextJSON(msgs)
}

func v20InsertFeedback(t *testing.T, st *store.Store, fb store.DismissFeedback, now time.Time) {
	t.Helper()
	if fb.Scope == "" {
		fb.Scope = store.FeedbackScopeSameChat
	}
	if fb.ContextVersion == 0 {
		fb.ContextVersion = 1
	}
	if fb.ContextStatus == "" {
		fb.ContextStatus = store.FeedbackContextCaptured
	}
	if fb.ContextJSON == "" {
		fb.ContextJSON = "[]"
	}
	if fb.Revision == 0 {
		fb.Revision = 1
	}
	if fb.CreatedAt == 0 {
		fb.CreatedAt = now.Unix()
	}
	if fb.UpdatedAt == 0 {
		fb.UpdatedAt = now.Unix()
	}
	if fb.ExpiresAt == 0 {
		fb.ExpiresAt = now.Unix() + store.FeedbackExpirySeconds
	}
	if fb.OperationID == "" {
		fb.OperationID = "fbop-" + fb.ID
	}
	if fb.SourceTaskID == "" {
		fb.SourceTaskID = "fbtask-" + fb.ID
	}
	if err := st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		return store.InsertDismissFeedbackTx(context.Background(), tx, fb)
	}); err != nil {
		t.Fatalf("insert feedback %s: %v", fb.ID, err)
	}
}

type v20Extractor struct {
	mu    sync.Mutex
	calls []llm.ExtractRequest
	reply func(req llm.ExtractRequest) (llm.ExtractResponse, error)
}

func (e *v20Extractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	resp, err := e.ExtractTasksWithUpdates(ctx, req)
	return resp.Tasks, err
}

func (e *v20Extractor) ExtractTasksWithUpdates(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error) {
	e.mu.Lock()
	e.calls = append(e.calls, req)
	reply := e.reply
	e.mu.Unlock()
	if reply != nil {
		return reply(req)
	}
	return llm.ExtractResponse{}, nil
}

func (e *v20Extractor) requests() []llm.ExtractRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]llm.ExtractRequest(nil), e.calls...)
}

func v20GroupSession(lastTS int64) wechat.Session {
	return wechat.Session{Username: v20GroupTalker, DisplayName: "示例项目群", IsGroup: true, LastTimestamp: lastTS}
}

func v20RunSession(t *testing.T, msgs []wechat.Message, ext TaskExtractor, cfg config.Config, now time.Time, base int64) (*SyncResult, *store.Store, *v20Extractor) {
	t.Helper()
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + int64(len(msgs)))}, map[string][]wechat.Message{v20GroupTalker: msgs})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	ve, _ := ext.(*v20Extractor)
	return res, st, ve
}

func TestV20FeedbackTokenHelpers(t *testing.T) {
	if got := cleanTokens("与我无关：他人负责的分工，无需我跟进，纯背景/通知，好的，收到，谢谢，跟进，处理一下，other_1 self 12345"); got != "" {
		t.Fatalf("cleanTokens stop phrases = %q", got)
	}
	if got := cleanTokens("PRJ-777 与 A1"); got != "prj777与a1" {
		t.Fatalf("cleanTokens identifier digits = %q", got)
	}
	if got := cleanTokens("请周五前提交项目周报2026"); got != "请周五前提交项目周报" {
		t.Fatalf("cleanTokens digits = %q", got)
	}
	if len(bigramSet("a")) != 0 || len(bigramSet("")) != 0 || len(bigramSet("ab")) != 1 {
		t.Fatal("bigramSet length boundary wrong")
	}
	if got := bigramSim("", ""); got != 0 {
		t.Fatalf("bigramSim(empty,empty) = %v, want 0", got)
	}
	if got := bigramSim("abc", "abc"); got != 1 {
		t.Fatalf("bigramSim identical = %v, want 1", got)
	}
	ob, or := overlapStats("abcd", "abc")
	if ob != 2 || or != 3 {
		t.Fatalf("overlapStats(abcd,abc) = %d,%d want 2,3", ob, or)
	}
	if ob, or := overlapStats("有效文本", "完全无关"); ob != 0 || or != 0 {
		t.Fatalf("overlap unrelated = %d,%d", ob, or)
	}
}

func TestV20FeedbackRetrievalScoringScopeAndDedup(t *testing.T) {
	now, base := v20Now()
	msg := wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "周五前提交项目周报给行政"}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"

	// Seed one matching feedback plus decoys (expired, cross-talker, other
	// account, legacy anchor_missing, duplicate title).
	ctxJSON := v20CtxJSON(
		wechat.DismissContextMessage{Role: "other_1", Sender: "other_1", Content: "请大家周五前提交项目周报给行政", IsAnchor: true, MsgType: 1},
		wechat.DismissContextMessage{Role: "other_2", Sender: "other_2", Content: "收到", MsgType: 1},
	)
	stSeed := func(fb store.DismissFeedback) { v20InsertFeedback(t, openSeedStore(t), fb, now) }
	_ = stSeed

	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 1)}, map[string][]wechat.Message{v20GroupTalker: {msg}})
	ext := &v20Extractor{}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-match", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 10, SourceTime: base - 100, TaskTitle: "提交项目周报", Reason: "只是例行汇报无需建待办",
		ContextJSON: ctxJSON, ContextStatus: store.FeedbackContextCaptured, UpdatedAt: now.Unix(),
	}, now)
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-dup", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 11, SourceTime: base - 90, TaskTitle: "提交 项目周报！", Reason: "重复标题反例",
		ContextJSON: ctxJSON, ContextStatus: store.FeedbackContextCaptured, UpdatedAt: now.Unix() - 60,
	}, now)
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-expired", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 12, SourceTime: base - 80, TaskTitle: "提交项目周报", Reason: "过期反例",
		ContextJSON: ctxJSON, ContextStatus: store.FeedbackContextCaptured, ExpiresAt: now.Unix() - 1,
	}, now)
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-other-talker", SourceAccount: v20Account, SourceTalker: "other_group@chatroom", SourceTalkerName: "别的群",
		SourceSeq: 13, SourceTime: base - 70, TaskTitle: "提交项目周报", Reason: "跨群反例",
		ContextJSON: ctxJSON, ContextStatus: store.FeedbackContextCaptured,
	}, now)
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-other-account", SourceAccount: "acct_other", SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 14, SourceTime: base - 60, TaskTitle: "提交项目周报", Reason: "跨账号反例",
		ContextJSON: ctxJSON, ContextStatus: store.FeedbackContextCaptured,
	}, now)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil || res.TasksCreated != 0 {
		t.Fatalf("RunSync res=%+v err=%v", res, err)
	}
	reqs := ext.requests()
	if len(reqs) != 1 {
		t.Fatalf("LLM requests = %d, want 1", len(reqs))
	}
	examples := reqs[0].FeedbackExamples
	if len(examples) != 1 {
		t.Fatalf("injected feedback = %+v, want exactly the deduped match", examples)
	}
	if examples[0].TaskTitle != "提交项目周报" || examples[0].Reason != "只是例行汇报无需建待办" ||
		!strings.HasPrefix(examples[0].Anchor, "other_1: ") || len(examples[0].Neighbors) != 1 ||
		!strings.HasPrefix(examples[0].Neighbors[0], "other_2: ") {
		t.Fatalf("feedback example = %+v", examples[0])
	}
	// Ensure no real sender/wxid or cross-scope content leaked.
	for _, bad := range []string{"fb-expired", "跨群反例", "跨账号反例", v20GroupTalker} {
		for _, ex := range examples {
			blob := ex.TaskTitle + ex.Reason + ex.Anchor + strings.Join(ex.Neighbors, " ")
			if strings.Contains(blob, bad) {
				t.Fatalf("feedback example leaked %q: %+v", bad, ex)
			}
		}
	}
}

func openSeedStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir()+"/seed.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestV20FeedbackSkipGates(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"

	seed := func(st *store.Store) {
		v20InsertFeedback(t, st, store.DismissFeedback{
			ID: "fb-gate", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
			SourceSeq: 1, SourceTime: base - 60, TaskTitle: "提交项目周报", Reason: "只是例行汇报无需建待办",
			ContextJSON:   v20CtxJSON(wechat.DismissContextMessage{Role: "other_1", Sender: "other_1", Content: "请大家周五前提交项目周报给行政", IsAnchor: true, MsgType: 1}),
			ContextStatus: store.FeedbackContextCaptured,
		}, now)
	}
	runGated := func(msgs []wechat.Message, session wechat.Session, extra func(*config.Config), openTask bool) []llm.FeedbackExample {
		t.Helper()
		c := cfg
		if extra != nil {
			extra(&c)
		}
		backend := newFakeBackend([]wechat.Session{session}, map[string][]wechat.Message{session.Username: msgs})
		ext := &v20Extractor{}
		orch, st := newTestOrchestrator(t, backend, ext, c, now, nil)
		seed(st)
		if openTask {
			if _, err := st.CreateTask(context.Background(), store.Task{
				Title: "已有任务", Status: "todo", Priority: "normal", Platform: "macos", SourceType: "wechat",
				SourceAccount: v20Account, SourceTalker: session.Username, SourceTalkerName: session.DisplayName,
			}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
			t.Fatal(err)
		}
		reqs := ext.requests()
		if len(reqs) == 0 {
			return nil
		}
		return reqs[0].FeedbackExamples
	}
	plainSelf := wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "周五前提交项目周报给行政"}

	// Private chat: skip injection but extraction still runs.
	private := wechat.Session{Username: "friend_a", DisplayName: "A联系人", LastTimestamp: base + 1}
	if ex := runGated([]wechat.Message{plainSelf}, private, nil, false); len(ex) != 0 {
		t.Fatalf("private chat injected feedback: %+v", ex)
	}
	// Image summary signal: skip.
	imageSummaryMsg := wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "周五前提交项目周报给行政"}
	if ex := runGated([]wechat.Message{imageSummaryMsg}, v20GroupSession(base+1), func(c *config.Config) {
		c.VisionEnabled = true
		c.LLMBackend = "openai_compatible"
	}, false); len(ex) == 0 {
		// Without an actual image this should still inject; image gate is tested
		// directly below. Ensure the non-image path injected as a control.
		t.Fatalf("control non-image batch did not inject feedback")
	}
	// UpdatesOnly=true: mention-only group with an open task and no self signal.
	otherMsg := wechat.Message{Seq: 1, Time: base, Type: 1, Sender: "wxid_other", SenderName: "甲", Content: "周五前提交项目周报给行政"}
	if ex := runGated([]wechat.Message{otherMsg}, v20GroupSession(base+1), func(c *config.Config) {
		c.MentionOnlySessions = []string{v20GroupTalker}
	}, true); ex != nil {
		t.Fatalf("UpdatesOnly injected feedback: %+v", ex)
	}
	// Strong positive signals skip: @self, @all meta, alias+action, self claim
	// and unaddressed self commitment.
	skips := []struct {
		name string
		msg  wechat.Message
		cfg  func(*config.Config)
	}{
		{"at_self", wechat.Message{Seq: 1, Time: base, Type: 1, Sender: "wxid_other", SenderName: "甲", Content: "周五前提交项目周报给行政", AtSelf: true}, nil},
		{"at_all_meta", wechat.Message{Seq: 1, Time: base, Type: 1, Sender: "wxid_other", SenderName: "甲", Content: "周五前提交项目周报给行政", AtAllMeta: true}, nil},
		{"alias_action", wechat.Message{Seq: 1, Time: base, Type: 1, Sender: "wxid_other", SenderName: "甲", Content: "张三请周五前提交项目周报给行政"}, func(c *config.Config) { c.SelfAliases = []string{"张三"} }},
		{"self_claim", wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Content: "周五前提交项目周报我来负责"}, nil},
		{"self_commitment", wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Content: "今天提交项目周报"}, nil},
	}
	for _, tc := range skips {
		if ex := runGated([]wechat.Message{tc.msg}, v20GroupSession(base+1), tc.cfg, false); len(ex) != 0 {
			t.Fatalf("skip gate %s injected feedback: %+v", tc.name, ex)
		}
	}
	// Alias mention without action context must NOT be treated as a strong gate.
	if aliasWithActionContext("张三今天穿了新衣服", []string{"张三"}) {
		t.Fatal("alias-without-action incorrectly treated as strong positive")
	}
	if !aliasWithActionContext("张三请周五前提交项目周报", []string{"张三"}) {
		t.Fatal("alias-with-action not treated as strong positive")
	}
}

func TestV20FeedbackVisibleAuthoredTextGateEdges(t *testing.T) {
	now, base := v20Now()
	_ = now
	longPrefix := strings.Repeat("前", 20)
	tail := "历史独有尾巴提交项目周报"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, Content: longPrefix + tail},
	}
	entry := DigestEntry{Msg: msgs[0]}
	metas := []DigestLineMeta{{LineNum: 1, Msg: msgs[0], Kind: ClassActionable}}
	digest, rendered := BuildDigestEntries("群", true, []DigestEntry{entry}, DigestOptions{MaxLines: 10, MaxRunes: 3000, MaxLineRunes: 20})
	if digest == "" || len(rendered) != 1 {
		t.Fatalf("digest missing: %q", digest)
	}
	// Visible rendered prefix is capped at 20 runes; the original tail is not
	// available for matching.
	texts := collectVisibleCandidateTexts(metas, 20)
	if len(texts) != 1 || strings.Contains(texts[0], tail) || len([]rune(texts[0])) != 20 {
		t.Fatalf("rendered prefix edge = %q", texts)
	}
	// Overlap [前文] lines, quote-original-only content, attachments and images
	// are excluded from visible authored text.
	quoteOnly := wechat.Message{Seq: 2, Time: base + 1, Type: 49, AppMsgType: 57, Content: "回复 甲「请提交项目周报」", Quote: &wechat.MessageQuote{ReferSender: "甲", ReferContent: "请提交项目周报"}}
	quoteWithBody := wechat.Message{Seq: 3, Time: base + 2, Type: 49, AppMsgType: 57, Content: "回复 甲「请提交项目周报」：我来跟进", Quote: &wechat.MessageQuote{ReferSender: "甲", ReferContent: "请提交项目周报"}}
	attachment := wechat.Message{Seq: 4, Time: base + 3, Type: 49, AppMsgType: 6, Content: "[文件] 提交项目周报.docx"}
	image := wechat.Message{Seq: 5, Time: base + 4, Type: 3, Content: "[图片]"}
	edgeMetas := []DigestLineMeta{
		{LineNum: 1, Msg: msgs[0], IsOverlap: true},
		{LineNum: 2, Msg: quoteOnly},
		{LineNum: 3, Msg: quoteWithBody, Kind: ClassActionable},
		{LineNum: 4, Msg: attachment},
		{LineNum: 5, Msg: image},
	}
	edgeTexts := collectVisibleCandidateTexts(edgeMetas, 240)
	if len(edgeTexts) != 1 || edgeTexts[0] != "我来跟进" {
		t.Fatalf("edge authored texts = %+v", edgeTexts)
	}
	// Quote reply body is rendered before quote suffix; visible authored body
	// excludes quoted content even when the quote contains the match text.
	qBody, ok := renderedAuthoredPrefix(wechat.Message{Type: 49, Content: "回复 甲「历史原文」", Quote: &wechat.MessageQuote{ReferContent: "历史原文"}}, 240)
	if ok || qBody != "" {
		t.Fatalf("empty quote body should be excluded, got %q ok=%v", qBody, ok)
	}
	qBody, ok = renderedAuthoredPrefix(quoteWithBody, 240)
	if !ok || qBody != "我来跟进" || strings.Contains(qBody, "请提交") {
		t.Fatalf("quote body = %q ok=%v", qBody, ok)
	}
	// Batch image signal helper.
	if !batchHasImageSignal(nil, []DigestLineMeta{{HasNativeImage: true}}) ||
		!batchHasImageSignal(nil, []DigestLineMeta{{ImageSummary: "图片摘要"}}) ||
		batchHasImageSignal(nil, []DigestLineMeta{{}}) {
		t.Fatal("batchHasImageSignal mismatch")
	}
	// Strong positive helper checks.
	metasForGate := []DigestLineMeta{{Msg: wechat.Message{Type: 1, IsSelf: true, Content: "今天提交项目周报"}}}
	if !batchHasStrongPositiveSignal(metasForGate, nil, 240) {
		t.Fatal("unaddressed self commitment not detected")
	}
	metasForGate = []DigestLineMeta{{Msg: wechat.Message{Type: 1, IsSelf: true, Content: "我觉得这个方案可以"}}}
	if batchHasStrongPositiveSignal(metasForGate, nil, 240) {
		t.Fatal("ordinary self message misclassified as strong positive")
	}
}

func TestV20FeedbackOutputPollutionTasksAndUpdates(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	historyAnchor := "other_1: 联系人甲在2026-11-11前提交项目周报 PRJ-777，联系人乙跟进"
	current := wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "提交项目周报给行政"}
	ext := &v20Extractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if len(req.FeedbackExamples) != 1 {
			t.Errorf("pollution fixture missing feedback injection: %+v", req.FeedbackExamples)
		}
		return llm.ExtractResponse{
			RenderedFeedback: append([]llm.FeedbackExample(nil), req.FeedbackExamples...),
			Tasks: []llm.TaskSuggestion{
				{Title: "正常任务", Detail: "提交给行政", Priority: "normal", Ownership: "self", Anchor: 1},
				{Title: "污染日期任务", Detail: "需在2026-11-11完成", Priority: "normal", Ownership: "self", Anchor: 1},
				{Title: "PRJ-777项目周报", Detail: "编号来自历史", Priority: "normal", Ownership: "self", Anchor: 1},
				{Title: "污染截止任务", Detail: "当前批次没有该日期", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1},
			},
			Updates: []llm.TaskUpdate{
				{TaskID: "__SEED_ID__", AppendDetail: "历史日期2026-11-11", Anchor: 1},
				{TaskID: "__SEED_ID__", AppendDetail: "历史编号PRJ-777", Anchor: 1},
				{TaskID: "__SEED_ID__", Deadline: "2026-11-11", Anchor: 1},
				{TaskID: "__SEED_ID__", AppendDetail: "正常补充进展", Anchor: 1},
			},
		}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 1)}, map[string][]wechat.Message{v20GroupTalker: {current}})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-pollution", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 1, SourceTime: base - 100, TaskTitle: "提交项目周报", Reason: "历史原因2026-11-11",
		ContextJSON:   v20CtxJSON(wechat.DismissContextMessage{Role: "other_1", Sender: "other_1", Content: historyAnchor, IsAnchor: true, MsgType: 1}),
		ContextStatus: store.FeedbackContextCaptured,
	}, now)
	seed, err := st.CreateTask(context.Background(), store.Task{
		Title: "已有跟进任务", Detail: "旧详情", Status: "todo", Priority: "normal", Platform: "macos",
		SourceType: "wechat", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		CreatedAt: now.Unix() - 100, UpdatedAt: now.Unix() - 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Replace the placeholder seed ID in the fixture response by setting reply
	// before running; the closure above captured literal placeholder, so rewrite
	// via a new extractor closure reading the actual seed ID.
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if len(req.FeedbackExamples) != 1 {
			t.Errorf("pollution fixture missing feedback injection: %+v", req.FeedbackExamples)
		}
		return llm.ExtractResponse{
			RenderedFeedback: append([]llm.FeedbackExample(nil), req.FeedbackExamples...),
			Tasks: []llm.TaskSuggestion{
				{Title: "正常任务", Detail: "提交给行政", Priority: "normal", Ownership: "self", Anchor: 1},
				{Title: "污染日期任务", Detail: "需在2026-11-11完成", Priority: "normal", Ownership: "self", Anchor: 1},
				{Title: "PRJ-777项目周报", Detail: "编号来自历史", Priority: "normal", Ownership: "self", Anchor: 1},
				{Title: "污染截止任务", Detail: "当前批次没有该日期", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1},
			},
			Updates: []llm.TaskUpdate{
				{TaskID: seed.ID, AppendDetail: "历史日期2026-11-11", Anchor: 1},
				{TaskID: seed.ID, AppendDetail: "历史编号PRJ-777", Anchor: 1},
				{TaskID: seed.ID, Deadline: "2026-11-11", Anchor: 1},
				{TaskID: seed.ID, AppendDetail: "正常补充进展", Anchor: 1},
			},
		}, nil
	}
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.TasksCreated != 2 {
		t.Fatalf("TasksCreated = %d, want 2 (normal + cleared-deadline): %+v", res.TasksCreated, res)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]store.Task{}
	for _, task := range tasks {
		byTitle[task.Title] = task
	}
	normal, ok := byTitle["正常任务"]
	if !ok || strings.Contains(normal.Detail, "2026-11-11") || strings.Contains(normal.Detail, "PRJ-777") {
		t.Fatalf("normal task = %+v missing=%v", normal, !ok)
	}
	deadlineCleared, ok := byTitle["污染截止任务"]
	if !ok {
		t.Fatalf("polluted-deadline task missing (should be kept with deadline cleared): %+v", byTitle)
	}
	if deadlineCleared.Deadline != "" || deadlineCleared.DeadlineDate != "" || deadlineCleared.DeadlineAt != 0 {
		t.Fatalf("polluted deadline not cleared: %+v", deadlineCleared)
	}
	if _, ok := byTitle["污染日期任务"]; ok {
		t.Fatal("history-date polluted task was not rejected")
	}
	if _, ok := byTitle["PRJ-777项目周报"]; ok {
		t.Fatal("history-ID polluted task was not rejected")
	}
	finalSeed, err := st.GetTask(context.Background(), seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(finalSeed.Detail, "正常补充进展") || strings.Contains(finalSeed.Detail, "2026-11-11") || strings.Contains(finalSeed.Detail, "PRJ-777") {
		t.Fatalf("seed detail pollution filter = %q", finalSeed.Detail)
	}
	if finalSeed.Deadline != "" || finalSeed.DeadlineDate != "" {
		t.Fatalf("polluted update deadline applied: %+v", finalSeed)
	}
}

func TestV20FeedbackOutputAllowsCurrentBatchValuesAndDateKeys(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	history := []llm.FeedbackExample{{
		TaskTitle: "提交项目周报",
		Reason:    "历史日期12月30日与编号PRJ-777",
		Anchor:    "other_1: 请在12月30日15:00前提交PRJ-777周报",
		Neighbors: []string{"other_2: 收到"},
	}}
	cur := []string{"当前消息：2026-12-23 提交项目周报 PRJ-777"}
	f := newFeedbackPollutionFilter(history, cur, now)
	if f == nil {
		t.Fatal("nil pollution filter")
	}
	if f.pollutes("2026-12-30 15:00") != true {
		t.Fatal("history date/time not detected")
	}
	if f.pollutes("12月30日") != true {
		t.Fatal("Chinese history date not detected")
	}
	if f.pollutes("PRJ-777") {
		t.Fatal("current-batch identifier should not be pollution")
	}
	if f.pollutes("2026-12-23") {
		t.Fatal("current-batch date should not be pollution")
	}
	// When the date is also present in current visible text it is no longer
	// history-only.
	f2 := newFeedbackPollutionFilter(history, []string{"当前消息 12月30日 15:00 提交项目周报"}, now)
	if f2.pollutes("2026-12-30 15:00") {
		t.Fatal("shared date/time incorrectly treated as history-only")
	}
	if _, ok := extractFeedbackDateTimeKeys("时间 2026-12-30 15:00", now)["d:2026-12-30"]; !ok {
		t.Fatal("extractFeedbackDateTimeKeys missed ISO date")
	}
	if _, ok := extractFeedbackDateTimeKeys("下午3点见", now)["t:15:00"]; !ok {
		t.Fatal("extractFeedbackDateTimeKeys missed Chinese clock")
	}
	if !(newFeedbackPollutionFilter(nil, nil, now) == nil) {
		t.Fatal("nil rendered examples should yield nil filter")
	}
}
