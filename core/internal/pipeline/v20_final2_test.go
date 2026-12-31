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

func TestV20Final2RestoredDeadlineUsesSharedScrubberAndCleanDatePhrase(t *testing.T) {
	now, base := v20Now()
	loc := time.FixedZone("CST", 8*3600)
	longAnchor := "请提交项目周报 " + strings.Repeat("补充说明", 35) + " 临时密码：Ab~12?3 后天前完成"
	msg := wechat.Message{
		Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: longAnchor,
	}
	excerpt, ref := visibleDeadlineFromOriginal(msg, nil, loc, 80)
	if excerpt != "后天" {
		t.Fatalf("restored deadline phrase = %q, want canonical 后天 only", excerpt)
	}
	if strings.ContainsAny(excerpt, "~?") || strings.Contains(excerpt, "Ab") || ref.Unix() != base {
		t.Fatalf("restored phrase leaked credential or bad ref: excerpt=%q ref=%v", excerpt, ref)
	}

	// Grouped verification code and spaced-hyphen code near a date are scrubbed
	// through ScrubChatText and never leak into the restored deadline phrase.
	grouped := wechat.Message{
		Seq: 2, Time: base + 1, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我",
		Content: "提交周报 验证码：1 2 3 4 5 6 校验码：12 - 34 - 56 截止 2026-12-31 15:00 临时密码：Ab~12?3",
	}
	got, _ := visibleDeadlineFromOriginal(grouped, nil, loc, 80)
	if got != "2026-12-31 15:00" {
		t.Fatalf("grouped-code deadline phrase = %q, want canonical date/time", got)
	}
	if strings.ContainsAny(got, "~?") || strings.Contains(got, "123456") {
		t.Fatalf("credential leaked into deadline phrase: %q", got)
	}

	// End-to-end RunSync restore must also keep task.deadline clean.
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "deepseek"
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
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v err=%v", tasks, err)
	}
	task := tasks[0]
	if strings.TrimSpace(task.Deadline) != "后天" || task.DeadlineDate != "2026-12-25" {
		t.Fatalf("restored task deadline = %q date=%q, want 后天 / 2026-12-25", task.Deadline, task.DeadlineDate)
	}
	if strings.ContainsAny(task.Deadline, "~?") || strings.Contains(task.Deadline, "Ab") {
		t.Fatalf("task deadline leaked password-like token: %q", task.Deadline)
	}
}

func TestV20Final2RelativeDayAfterTomorrowAndDayAfterRestored(t *testing.T) {
	now, base := v20Now()
	for _, tc := range []struct {
		literal string
		want    string
	}{
		{"后天", "2026-12-25"},
		{"大后天", "2026-12-26"},
	} {
		t.Run(tc.literal, func(t *testing.T) {
			cfg := config.Default()
			cfg.LookbackHours = 3
			cfg.LLMBackend = "deepseek"
			longAnchor := "请提交项目周报 " + strings.Repeat("补充说明", 35) + tc.literal + "前完成" + strings.Repeat("补充说明", 20)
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
			if err != nil || len(tasks) != 1 {
				t.Fatalf("tasks = %+v err=%v", tasks, err)
			}
			task := tasks[0]
			if !strings.Contains(task.Deadline, tc.literal) || task.DeadlineDate != tc.want {
				t.Fatalf("long anchor middle %s restored = %q date=%q, want %s", tc.literal, task.Deadline, task.DeadlineDate, tc.want)
			}
		})
	}
}

func TestV20Final2FiveDigitPrefixedOrderIDsAndPollution(t *testing.T) {
	for _, raw := range []string{"SO-12345", "PO-12345", "订单号 12345", "订单号 SO-12345", "单号 PO-12345"} {
		ids := extractFeedbackIdentifierTokens(raw)
		if _, ok := ids["12345"]; !ok {
			t.Fatalf("%q missing prefixed 5-digit core ID in %v", raw, ids)
		}
	}
	// Bare short numeric values without an order/ID label must not become IDs.
	for _, raw := range []string{"今天走了 12345 步", "total 12345 steps", "v12345"} {
		ids := extractFeedbackIdentifierTokens(raw)
		if _, ok := ids["12345"]; ok {
			t.Fatalf("%q falsely extracted bare 5-digit ID: %v", raw, ids)
		}
	}

	now, _ := v20Now()
	for _, tc := range []struct {
		historyAnchor string
		output        string
	}{
		{"other_1: 订单号 12345 后天截止", "订单号 12345"},
		{"other_1: 订单号 12345 后天截止", "SO-12345"},
		{"other_1: SO-12345 后天截止", "订单号 12345"},
		{"other_1: PO-12345 后天截止", "订单号 12345"},
	} {
		history := []llm.FeedbackExample{{
			TaskTitle: "核对订单",
			Reason:    "历史订单无需建待办",
			Anchor:    tc.historyAnchor,
		}}
		f := newFeedbackPollutionFilter(history, []string{"当前消息：明天整理材料"}, now)
		if f == nil {
			t.Fatal("nil pollution filter")
		}
		if !f.pollutes(tc.output) {
			t.Fatalf("pollutes(%q) = false for history %q; ids=%v", tc.output, tc.historyAnchor, f.ids)
		}
		if f.pollutes("今天走了 12345 步") {
			t.Fatalf("ordinary bare 5-digit number falsely polluted; ids=%v", f.ids)
		}
	}
}

func TestV20Final2StableIgnoreSessionIDsOnlyMatchUsername(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		session  wechat.Session
		want     bool
	}{
		{
			"chatroom_id_equal_to_display_name",
			[]string{"group_a@chatroom"},
			wechat.Session{Username: "group_b@chatroom", DisplayName: "group_a@chatroom"},
			false,
		},
		{
			"wxid_equal_to_display_name",
			[]string{"wxid_ab"},
			wechat.Session{Username: "wxid_other", DisplayName: "wxid_ab"},
			false,
		},
		{
			"openim_equal_to_display_name",
			[]string{"team@openim"},
			wechat.Session{Username: "other@openim", DisplayName: "team@openim"},
			false,
		},
		{
			"chatroom_id_in_display_name_substring",
			[]string{"group_a@chatroom"},
			wechat.Session{Username: "group_b@chatroom", DisplayName: "alias group_a@chatroom alias"},
			false,
		},
		{
			"stable_id_exact_username",
			[]string{"group_a@chatroom"},
			wechat.Session{Username: "group_a@chatroom", DisplayName: "别的展示名"},
			true,
		},
		{
			"display_pattern_still_matches_display_name",
			[]string{"项目群甲"},
			wechat.Session{Username: "group_b@chatroom", DisplayName: "项目群甲"},
			true,
		},
	}
	for _, tc := range cases {
		if got := sessionMatchesAny(normalizeSessionPatterns(tc.patterns), tc.session); got != tc.want {
			t.Fatalf("%s: patterns=%v session=%+v got=%v want=%v", tc.name, tc.patterns, tc.session, got, tc.want)
		}
		// Raw (not pre-normalized) stable ID patterns must be safe too.
		if tc.patterns[0] == "group_a@chatroom" && tc.session.Username != "group_a@chatroom" {
			if sessionMatchesAny([]string{"GROUP_A@CHATROOM"}, tc.session) {
				t.Fatalf("%s: raw uppercase stable ID falsely matched", tc.name)
			}
		}
	}
}
