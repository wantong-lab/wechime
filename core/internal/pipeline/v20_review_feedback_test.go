package pipeline

import (
	"context"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func TestV20ReviewAliasDirectActionPhraseSkipsFeedback(t *testing.T) {
	if !aliasWithActionContext("小林，把项目周报发我", []string{"小林"}) {
		t.Fatal("alias + 发我 direct action phrase must qualify as strong positive gate")
	}
	for _, body := range []string{"小林，把项目周报发给我", "小林，给一下项目周报", "小林，整理项目周报", "小林，提交项目周报", "小林，处理确认一下项目周报"} {
		if !aliasWithActionContext(body, []string{"小林"}) {
			t.Fatalf("alias + direct action failed: %q", body)
		}
	}
	if aliasWithActionContext("小林今天穿了新衣服", []string{"小林"}) {
		t.Fatal("alias without action phrase must not qualify")
	}
}

func TestV20ReviewHistoryOnlyIDsExcludeGenericChineseCharacters(t *testing.T) {
	ids := extractFeedbackIdentifierTokens("周一前看一下一份周报，甲乙丙丁")
	if len(ids) != 0 {
		t.Fatalf("generic Chinese characters treated as history IDs: %v", ids)
	}
	ids = extractFeedbackIdentifierTokens("PRJ-777 A1 CVE_2026 订单号 12345 编号：A-12 编号 B7")
	for _, want := range []string{"prj-777", "a1", "cve_2026", "12345", "a-12", "b7"} {
		if _, ok := ids[want]; !ok {
			t.Fatalf("high-confidence ID %q missing from %v", want, ids)
		}
	}
	now, _ := v20Now()
	history := []llm.FeedbackExample{{TaskTitle: "一份周报", Reason: "看一下", Anchor: "other_1: 周一前看一下一份周报"}}
	f := newFeedbackPollutionFilter(history, []string{"当前消息 提交项目周报"}, now)
	if f == nil {
		t.Fatal("nil pollution filter")
	}
	if f.pollutes("整理一份周报") {
		t.Fatal("ordinary character 一 from history wrongly polluted a normal task")
	}
}

func TestV20ReviewRepeatedShortPhraseDoesNotQualify(t *testing.T) {
	ob, distinct := overlapStats("报价报价", "报价报")
	if ob != 2 || distinct != 2 {
		t.Fatalf("overlapStats repeated phrase = %d,%d want 2 distinct chars", ob, distinct)
	}
	now, _ := v20Now()
	fb := store.DismissFeedback{
		ID: "fb-repeat", TaskTitle: "报价报", Reason: "不是待办",
		ContextJSON:   `[{"role":"other_1","sender":"other_1","content":"报价报价","is_anchor":true}]`,
		ContextStatus: store.FeedbackContextCaptured, UpdatedAt: now.Unix(),
	}
	if _, _, ok := scoreFeedbackCandidate(fb, []string{"报价报价"}, now); ok {
		t.Fatal("repeated short phrase with only 2 distinct characters falsely qualified")
	}
}

func TestV20ReviewPollutedDeadlineRestoredFromVisibleOriginalText(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	historyAnchor := "other_1: 联系人甲在2026-11-11前提交项目周报 PRJ-777，联系人乙跟进"
	current := wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "明天要交项目周报给行政"}
	ext := &v20Extractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		rendered := append([]llm.FeedbackExample(nil), req.FeedbackExamples...)
		return llm.ExtractResponse{
			RenderedFeedback: rendered,
			Tasks: []llm.TaskSuggestion{
				{Title: "提交项目周报", Detail: "提交给行政", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1},
			},
		}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 1)}, map[string][]wechat.Message{v20GroupTalker: {current}})
	orch, st2 := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	v20InsertFeedback(t, st2, store.DismissFeedback{
		ID: "fb-pollution-visible-2", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 1, SourceTime: base - 100, TaskTitle: "提交项目周报", Reason: "历史原因2026-11-11",
		ContextJSON:   v20CtxJSON(wechat.DismissContextMessage{Role: "other_1", Sender: "other_1", Content: historyAnchor, IsAnchor: true, MsgType: 1}),
		ContextStatus: store.FeedbackContextCaptured,
	}, now)
	res2, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res2.TasksCreated != 1 {
		t.Fatalf("created = %d, want 1", res2.TasksCreated)
	}
	tasks, _, err := st2.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	task := tasks[0]
	if !strings.Contains(task.Deadline, "明天") {
		t.Fatalf("polluted deadline was not restored from visible original text: %+v", task)
	}
	if task.DeadlineDate != "2026-12-24" || strings.Contains(task.Deadline, "2026-11-11") {
		t.Fatalf("restored deadline parsed wrong: %+v", task)
	}
}

func TestV20ReviewLegacyExtractorNilRenderedFeedbackDoesNotFilterOutput(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	historyAnchor := "other_1: 联系人甲在2026-11-11前提交项目周报 PRJ-777，联系人乙跟进"
	current := wechat.Message{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "提交项目周报给行政"}
	ext := &v20Extractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if len(req.FeedbackExamples) == 0 {
			t.Errorf("expected candidate feedback for retrieval path")
		}
		// Legacy extractor omits RenderedFeedback entirely: candidates may
		// never have rendered, so output pollution filtering must not run.
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{
			{Title: "PRJ-777项目周报", Detail: "2026-11-11", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1},
		}}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 1)}, map[string][]wechat.Message{v20GroupTalker: {current}})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	v20InsertFeedback(t, st, store.DismissFeedback{
		ID: "fb-legacy-nil-rendered", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		SourceSeq: 1, SourceTime: base - 100, TaskTitle: "提交项目周报", Reason: "历史原因2026-11-11",
		ContextJSON:   v20CtxJSON(wechat.DismissContextMessage{Role: "other_1", Sender: "other_1", Content: historyAnchor, IsAnchor: true, MsgType: 1}),
		ContextStatus: store.FeedbackContextCaptured,
	}, now)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil || res.TasksCreated != 1 {
		t.Fatalf("legacy nil rendered created=%d err=%v", res.TasksCreated, err)
	}
}
