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

func TestV20Final4VisibleDeadlinePrefersDateClauseTime(t *testing.T) {
	now, base := v20Now()
	loc := now.Location()
	for _, tc := range []struct {
		name       string
		content    string
		wantPhrase string
		wantTime   string
	}{
		{
			name:       "clause_time_beats_earlier_clause",
			content:    "09:00 开会，明天 18:00 前提交报告",
			wantPhrase: "明天 18:00",
			wantTime:   "18:00",
		},
		{
			name:       "skip_publish_and_use_next_valid_time",
			content:    "明天 09:00 发布，18:00 前提交报告",
			wantPhrase: "明天 18:00",
			wantTime:   "18:00",
		},
		{
			name:       "keep_clock_after_latest_word",
			content:    "后天最晚 15:00 前提交报告",
			wantPhrase: "后天 15:00",
			wantTime:   "15:00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := wechat.Message{
				Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: tc.content,
			}
			excerpt, ref := visibleDeadlineFromOriginal(msg, nil, loc, 80)
			if excerpt != tc.wantPhrase {
				t.Fatalf("restored deadline phrase = %q, want %q", excerpt, tc.wantPhrase)
			}
			lt := ParseLeadTime(excerpt, "", "", ref, now)
			if !lt.HasDeadline || lt.DeadlineTime != tc.wantTime {
				t.Fatalf("parsed lead time = %+v, want time %s", lt, tc.wantTime)
			}
		})
	}
}

func v20Final4PollutedFeedbackExample() []llm.FeedbackExample {
	return []llm.FeedbackExample{{
		TaskTitle: "提交项目周报",
		Reason:    "历史原因2026-11-11",
		Anchor:    "other_1: 联系人甲在2026-11-11前提交项目周报，联系人乙跟进",
	}}
}

func TestV20Final4RestoredDeadlineCreateUsesDateClauseTime(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "09:00 开会，明天 18:00 前提交项目周报"},
	}
	ext := &v20Extractor{}
	ext.reply = func(_ llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{
			RenderedFeedback: v20Final4PollutedFeedbackExample(),
			Tasks: []llm.TaskSuggestion{
				{Title: "提交项目周报", Detail: "提交材料", Deadline: "2026-11-11 15:00", Priority: "normal", Ownership: "self", Anchor: 1},
			},
		}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 3)}, map[string][]wechat.Message{v20GroupTalker: msgs})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v err=%v", tasks, err)
	}
	task := tasks[0]
	if task.Deadline != "明天 18:00" || task.DeadlineDate != "2026-12-24" || task.DeadlineTime != "18:00" {
		t.Fatalf("restored create deadline=%q date=%q time=%q, want 明天 18:00 / 2026-12-24 / 18:00",
			task.Deadline, task.DeadlineDate, task.DeadlineTime)
	}
}

func TestV20Final4RestoredDeadlineUpdateUsesDateClauseTime(t *testing.T) {
	now, base := v20Now()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: "09:00 开会，明天 18:00 前提交项目周报"},
	}
	seedID := ""
	ext := &v20Extractor{}
	ext.reply = func(_ llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{
			RenderedFeedback: v20Final4PollutedFeedbackExample(),
			Updates: []llm.TaskUpdate{
				{TaskID: seedID, Deadline: "2026-11-11 15:00", Anchor: 1},
			},
		}, nil
	}
	backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 3)}, map[string][]wechat.Message{v20GroupTalker: msgs})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	seed, err := st.CreateTask(context.Background(), store.Task{
		Title: "提交项目周报", Detail: "旧详情", Status: "todo", Priority: "normal", Platform: "macos",
		SourceType: "wechat", SourceAccount: v20Account, SourceTalker: v20GroupTalker, SourceTalkerName: "示例项目群",
		CreatedAt: now.Unix() - 100, UpdatedAt: now.Unix() - 100,
	})
	if err != nil {
		t.Fatalf("seed task: %v", err)
	}
	seedID = seed.ID
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	task, err := st.GetTask(context.Background(), seed.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Deadline != "明天 18:00" || task.DeadlineDate != "2026-12-24" || task.DeadlineTime != "18:00" {
		t.Fatalf("restored update deadline=%q date=%q time=%q, want 明天 18:00 / 2026-12-24 / 18:00",
			task.Deadline, task.DeadlineDate, task.DeadlineTime)
	}
	if strings.Contains(task.Deadline, "09:00") {
		t.Fatalf("earlier clause time leaked into update deadline: %q", task.Deadline)
	}
}
