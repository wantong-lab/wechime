package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func TestV20FinalFeedbackIDsExcludeISODatesAndIncludePrefixedCoreIDs(t *testing.T) {
	text := "2026-12-31 2026/12/31 2026-12-31T15:00:00 2026年12月31日 " +
		"订单号 ORD-20269988 编号 NO.20269988 单号：2026-12-31"
	ids := extractFeedbackIdentifierTokens(text)
	for tok := range ids {
		if strings.Contains(tok, "2026") && !strings.Contains(tok, "20269988") {
			t.Fatalf("ISO date/datetime leaked into identifier tokens: %q in %v", tok, ids)
		}
		if tok == "2026" || tok == "12" || tok == "31" || strings.Contains(tok, "2026-12-31") || strings.Contains(tok, "2026/12/31") {
			t.Fatalf("date fragment leaked into identifier tokens: %q in %v", tok, ids)
		}
	}
	for _, want := range []string{"ord-20269988", "20269988"} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("prefixed/order core ID %q missing from %v", want, ids)
		}
	}
	// Model stripping a prefix must still match the history-only core ID.
	now, _ := v20Now()
	history := []llm.FeedbackExample{{
		TaskTitle: "核对订单",
		Reason:    "历史订单无需建待办",
		Anchor:    "other_1: 订单号 ORD-20269988 截止 2026-12-31",
	}}
	f := newFeedbackPollutionFilter(history, []string{"当前消息：明天整理材料"}, now)
	if f == nil {
		t.Fatal("nil pollution filter")
	}
	if !f.pollutes("订单号 20269988") {
		t.Fatalf("unprefixed core ID bypassed pollution detection: %v", f.ids)
	}
	if !f.pollutes("ORD-20269988") {
		t.Fatalf("full prefixed order ID bypassed pollution detection: %v", f.ids)
	}
	if f.pollutes("请整理材料 2026-12-31") {
		// Dates may still be tracked as date evidence, but the date itself must
		// not be present as an identifier token.
		if _, isID := f.ids["2026-12-31"]; isID {
			t.Fatalf("ISO date present in ids: %v", f.ids)
		}
	}
}

func TestV20FinalIgnoreSessionExactIDsNoSubstringMuting(t *testing.T) {
	exact := func(patterns []string, s wechat.Session) bool {
		return sessionMatchesAny(normalizeSessionPatterns(patterns), s)
	}
	for _, tc := range []struct {
		name     string
		patterns []string
		session  wechat.Session
		want     bool
	}{
		{"wxid_substring", []string{"wxid_ab"}, wechat.Session{Username: "wxid_abcdef"}, false},
		{"wxid_exact", []string{"wxid_abcdef"}, wechat.Session{Username: "wxid_abcdef"}, true},
		{"chatroom_suffix_only", []string{"@chatroom"}, wechat.Session{Username: "group_a@chatroom"}, false},
		{"chatroom_prefix_substring", []string{"group_a@chatroom"}, wechat.Session{Username: "group_ab@chatroom"}, false},
		{"chatroom_exact", []string{"group_a@chatroom"}, wechat.Session{Username: "group_a@chatroom"}, true},
		{"chatroom_exact_case_folded", []string{"GROUP_A@CHATROOM"}, wechat.Session{Username: "group_a@chatroom"}, true},
		{"openim_substring", []string{"team@openim"}, wechat.Session{Username: "team_2@openim"}, false},
		{"openim_suffix_only", []string{"@openim"}, wechat.Session{Username: "team@openim"}, false},
		{"openim_exact", []string{"team@openim"}, wechat.Session{Username: "team@openim"}, true},
		{"openim_exact_case_folded", []string{"Team@OpenIM"}, wechat.Session{Username: "team@openim"}, true},
	} {
		if got := exact(tc.patterns, tc.session); got != tc.want {
			t.Fatalf("%s: patterns=%v session=%q got=%v want=%v", tc.name, tc.patterns, tc.session.Username, got, tc.want)
		}
	}
	// Also ensure raw (not normalized) patterns passed directly are safe.
	if sessionMatchesAny([]string{"GROUP_A@CHATROOM"}, wechat.Session{Username: "group_ab@chatroom"}) {
		t.Fatal("uppercase exact group ID substring-muted another chatroom")
	}
	if sessionMatchesAny([]string{"wxid_ab"}, wechat.Session{Username: "wxid_abcdef"}) {
		t.Fatal("wxid pattern substring-muted another account")
	}
}

func TestV20FinalDeadlineExcerptPreservesTrailingDate(t *testing.T) {
	long := strings.Repeat("项目周报补充说明", 12) + "，截止 2026-12-31 15:00"
	excerpt := deadlineEvidenceExcerpt(long, 80)
	if n := len([]rune(excerpt)); n > 80 {
		t.Fatalf("excerpt runes = %d > 80: %q", n, excerpt)
	}
	if !strings.Contains(excerpt, "2026-12-31") || !hasTimeEvidence(excerpt) {
		t.Fatalf("excerpt lost trailing date evidence: %q", excerpt)
	}
}

func v20FinalSeedPollutionFeedback(t *testing.T, st *store.Store, nowTime int64) {
	t.Helper()
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-final-pollution", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 1, SourceTime: nowTime - 100, TaskTitle: "提交项目周报",
		Reason: "历史原因2026-11-11",
		ContextJSON: v20CtxJSON(wechat.DismissContextMessage{
			Role: "other_1", Sender: "other_1",
			Content: "other_1: 联系人甲在2026-11-11前提交项目周报，联系人乙跟进", IsAnchor: true, MsgType: 1,
		}),
		ContextStatus: store.FeedbackContextCaptured,
	}, time.Unix(nowTime, 0).In(time.FixedZone("CST", 8*3600)))
}

func TestV20FinalPollutedDeadlineNotRestoredFromUnrelatedSameBatchMessage(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "请整理这份项目周报"},
		{Seq: 2, Time: base + 2, Type: 1, Sender: "wxid_other", SenderName: "对方", Content: "我明天去开会"},
	}
	ext := &v20Extractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{
			RenderedFeedback: append([]llm.FeedbackExample(nil), req.FeedbackExamples...),
			Tasks: []llm.TaskSuggestion{
				{Title: "整理项目周报", Detail: "整理材料", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1},
			},
		}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 3)}, map[string][]wechat.Message{v20GroupTalker: msgs})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	v20FinalSeedPollutionFeedback(t, st, base)
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	task := tasks[0]
	if strings.Contains(task.Deadline, "2026-11-11") || strings.Contains(task.Deadline, "明天") || task.DeadlineDate == "2026-12-24" {
		t.Fatalf("unrelated same-batch 明天 leaked into restored deadline: %+v", task)
	}
	if strings.TrimSpace(task.Deadline) != "" {
		t.Fatalf("expected empty deadline after clearing pollution without native time, got %+v", task)
	}
}

func TestV20FinalPollutedDeadlineRestoredFromCitedSupportLine(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "请整理这份项目周报"},
		{Seq: 2, Time: base + 2, Type: 1, Sender: "wxid_other", SenderName: "对方", Content: "这个项目周报明天要交"},
	}
	ext := &v20Extractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{
			RenderedFeedback: append([]llm.FeedbackExample(nil), req.FeedbackExamples...),
			Tasks: []llm.TaskSuggestion{
				{Title: "整理项目周报", Detail: "整理材料", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1, Support: []int{2}},
			},
		}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 3)}, map[string][]wechat.Message{v20GroupTalker: msgs})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	v20FinalSeedPollutionFeedback(t, st, base)
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	task := tasks[0]
	if !strings.Contains(task.Deadline, "明天") || task.DeadlineDate != "2026-12-24" {
		t.Fatalf("cited support deadline not restored: %+v", task)
	}
}

func TestV20FinalPollutedDeadlinePreservesLongAnchorTrailingDate(t *testing.T) {
	now, base := v20Now()
	loc := time.FixedZone("CST", 8*3600)
	longISO := "请提交项目周报 " + strings.Repeat("补充说明", 40) + "，截止 2026-12-31 15:00"
	excerpt, ref := visibleDeadlineFromOriginal(wechat.Message{
		Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: longISO,
	}, nil, loc, 80)
	if !strings.Contains(excerpt, "2026-12-31") || len([]rune(excerpt)) > 80 || !hasTimeEvidence(excerpt) || ref.Unix() != base {
		t.Fatalf("long ISO excerpt lost trailing date: excerpt=%q ref=%v", excerpt, ref)
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	longAnchor := "请提交项目周报 " + strings.Repeat("补充说明", 40) + "，明天前完成"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: longAnchor},
	}
	ext := &v20Extractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{
			RenderedFeedback: append([]llm.FeedbackExample(nil), req.FeedbackExamples...),
			Tasks: []llm.TaskSuggestion{
				{Title: "提交项目周报", Detail: "提交材料", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1},
			},
		}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 3)}, map[string][]wechat.Message{v20GroupTalker: msgs})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	v20FinalSeedPollutionFeedback(t, st, base)
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	task := tasks[0]
	if !strings.Contains(task.Deadline, "明天") || task.DeadlineDate != "2026-12-24" {
		t.Fatalf("long anchor trailing deadline lost: %+v", task)
	}
}
