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

func TestV20Final3VisibleDeadlineUsesFullContextValidTime(t *testing.T) {
	now, base := v20Now()
	loc := now.Location()
	for _, tc := range []struct {
		name         string
		content      string
		wantPhrase   string
		wantTime     string
		wantDatePart string
	}{
		{
			name:         "skip_publish_timestamp",
			content:      "明天 09:00 发布，18:00 前提交报告",
			wantPhrase:   "明天 18:00",
			wantTime:     "18:00",
			wantDatePart: "明天",
		},
		{
			name:         "keep_clock_after_latest_word",
			content:      "后天最晚 15:00 前提交报告",
			wantPhrase:   "后天 15:00",
			wantTime:     "15:00",
			wantDatePart: "后天",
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
			if ref.Unix() != base {
				t.Fatalf("restored deadline ref = %v, want %v", ref, time.Unix(base, 0).In(loc))
			}
			lt := ParseLeadTime(excerpt, "", "", ref, now)
			if !lt.HasDeadline || lt.DeadlineTime != tc.wantTime || !strings.Contains(lt.DeadlineDisplay, tc.wantTime) {
				t.Fatalf("parsed lead time = %+v, want time %s", lt, tc.wantTime)
			}
		})
	}
}

func TestV20Final3CredentialBeforeDateTimeRestoresDeadline(t *testing.T) {
	now, base := v20Now()
	loc := now.Location()
	msg := wechat.Message{
		Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我",
		Content: "临时密码：Ab~12?3 2026-12-31 15:00 前提交报告",
	}
	excerpt, _ := visibleDeadlineFromOriginal(msg, nil, loc, 80)
	if excerpt != "2026-12-31 15:00" {
		t.Fatalf("restored deadline phrase = %q, want 2026-12-31 15:00", excerpt)
	}
	if strings.ContainsAny(excerpt, "~?") || strings.Contains(excerpt, "Ab") {
		t.Fatalf("credential leaked into restored deadline phrase: %q", excerpt)
	}
}

func TestV20Final3RestoredDeadlineCreateSkipsPublishTimeAndKeepsValidClock(t *testing.T) {
	now, base := v20Now()
	for _, tc := range []struct {
		name         string
		content      string
		wantDeadline string
		wantDate     string
		wantTime     string
	}{
		{
			name:         "skip_publish_timestamp",
			content:      "明天 09:00 发布，18:00 前提交项目周报",
			wantDeadline: "明天 18:00",
			wantDate:     "2026-12-24",
			wantTime:     "18:00",
		},
		{
			name:         "keep_clock_after_latest_word",
			content:      "后天最晚 15:00 前提交项目周报",
			wantDeadline: "后天 15:00",
			wantDate:     "2026-12-25",
			wantTime:     "15:00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.LookbackHours = 3
			cfg.LLMBackend = "deepseek"
			msgs := []wechat.Message{
				{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: tc.content},
			}
			ext := &v20Extractor{}
			ext.reply = func(_ llm.ExtractRequest) (llm.ExtractResponse, error) {
				return llm.ExtractResponse{
					RenderedFeedback: []llm.FeedbackExample{{
						TaskTitle: "提交项目周报",
						Reason:    "历史原因2026-11-11",
						Anchor:    "other_1: 联系人甲在2026-11-11前提交项目周报，联系人乙跟进",
					}},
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
			if err != nil || len(tasks) != 1 {
				t.Fatalf("tasks = %+v err=%v", tasks, err)
			}
			task := tasks[0]
			if task.Deadline != tc.wantDeadline || task.DeadlineDate != tc.wantDate || task.DeadlineTime != tc.wantTime {
				t.Fatalf("restored task deadline=%q date=%q time=%q, want %q / %q / %q",
					task.Deadline, task.DeadlineDate, task.DeadlineTime, tc.wantDeadline, tc.wantDate, tc.wantTime)
			}
		})
	}
}

func TestV20Final3RestoredDeadlineUpdateSkipsPublishTimeAndKeepsValidClock(t *testing.T) {
	now, base := v20Now()
	for _, tc := range []struct {
		name         string
		content      string
		wantDeadline string
		wantDate     string
		wantTime     string
	}{
		{
			name:         "skip_publish_timestamp",
			content:      "明天 09:00 发布，18:00 前提交项目周报",
			wantDeadline: "明天 18:00",
			wantDate:     "2026-12-24",
			wantTime:     "18:00",
		},
		{
			name:         "keep_clock_after_latest_word",
			content:      "后天最晚 15:00 前提交项目周报",
			wantDeadline: "后天 15:00",
			wantDate:     "2026-12-25",
			wantTime:     "15:00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.LookbackHours = 3
			cfg.LLMBackend = "deepseek"
			msgs := []wechat.Message{
				{Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: tc.content},
			}
			seedID := ""
			ext := &v20Extractor{}
			ext.reply = func(_ llm.ExtractRequest) (llm.ExtractResponse, error) {
				return llm.ExtractResponse{
					RenderedFeedback: []llm.FeedbackExample{{
						TaskTitle: "提交项目周报",
						Reason:    "历史原因2026-11-11",
						Anchor:    "other_1: 联系人甲在2026-11-11前提交项目周报，联系人乙跟进",
					}},
					Updates: []llm.TaskUpdate{
						{TaskID: seedID, Deadline: "2026-11-11 15:00", Anchor: 1},
					},
				}, nil
			}
			backend := newFakeBackend([]wechat.Session{v20GroupSession(base + 3)}, map[string][]wechat.Message{v20GroupTalker: msgs})
			orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
			v20FinalSeedPollutionFeedback(t, st, base)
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
			if task.Deadline != tc.wantDeadline || task.DeadlineDate != tc.wantDate || task.DeadlineTime != tc.wantTime {
				t.Fatalf("restored update deadline=%q date=%q time=%q, want %q / %q / %q",
					task.Deadline, task.DeadlineDate, task.DeadlineTime, tc.wantDeadline, tc.wantDate, tc.wantTime)
			}
		})
	}
}
