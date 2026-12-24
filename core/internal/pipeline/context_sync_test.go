package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

type captureSink struct {
	mu        sync.Mutex
	events    []string
	completed []map[string]any
}

func (s *captureSink) Publish(event string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	if event != "sync.completed" {
		return
	}
	if m, ok := data.(map[string]any); ok {
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		s.completed = append(s.completed, cp)
	}
}

func (s *captureSink) lastCompleted() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.completed) == 0 {
		return nil
	}
	return s.completed[len(s.completed)-1]
}

func seedTask(t *testing.T, st *store.Store, now time.Time, task store.Task) store.Task {
	t.Helper()
	if task.Status == "" {
		task.Status = "todo"
	}
	if task.Priority == "" {
		task.Priority = "normal"
	}
	if task.Platform == "" {
		task.Platform = "macos"
	}
	if task.SourceType == "" {
		task.SourceType = "manual"
	}
	task.CreatedAt = now.Unix()
	task.UpdatedAt = now.Unix()
	ApplyLeadTime(&task, now)
	created, err := st.CreateTask(context.Background(), task)
	if err != nil {
		t.Fatalf("seed task %q: %v", task.Title, err)
	}
	return created
}

func TestFilterSessionsIgnorePrecedence(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	orch, _ := newTestOrchestrator(t, newFakeBackend(nil, nil), &fakeExtractor{}, config.Default(), now, nil)

	sessions := []wechat.Session{
		{Username: "wxid_keep", DisplayName: "架构评审群", LastTimestamp: 500},
		{Username: "wxid_drop_id", DisplayName: "普通群", LastTimestamp: 499},
		{Username: "wxid_drop_name", DisplayName: "敏感话题群", LastTimestamp: 498},
		{Username: "wxid_drop_ci", DisplayName: "Team Delivery", LastTimestamp: 497},
		{Username: "wxid_hidden", DisplayName: "隐藏群", IsHidden: true, LastTimestamp: 496},
		{Username: "gh_official", DisplayName: "官方活动号", LastTimestamp: 495},
	}

	// ignore_sessions takes precedence over watch_sessions (both talker ID and
	// display-name matching) so an ignored chat can never be synced.
	cfg := config.Default()
	cfg.WatchSessions = []string{"wxid_keep", "wxid_drop_id", "wxid_drop_name"}
	cfg.IgnoreSessions = []string{"WXID_DROP_ID", "敏感", "team delivery"}
	out := orch.filterSessions(sessions, cfg)
	if len(out) != 1 || out[0].Username != "wxid_keep" {
		t.Fatalf("ignore precedence failed: %+v", out)
	}

	// Ignoring the only watched session yields no sessions at all.
	cfg = config.Default()
	cfg.WatchSessions = []string{"wxid_keep"}
	cfg.IgnoreSessions = []string{"wxid_keep"}
	if out := orch.filterSessions(sessions, cfg); len(out) != 0 {
		t.Fatalf("ignored watched session survived: %+v", out)
	}

	// Default rules (no watch list): ignore list matches talker substring and
	// display name, while hidden and official accounts remain excluded.
	cfg = config.Default()
	cfg.MaxSessions = 50
	cfg.IgnoreSessions = []string{"drop_id", "普通", "敏感话题", "DELIVERY"}
	out = orch.filterSessions(sessions, cfg)
	if len(out) != 1 || out[0].Username != "wxid_keep" {
		t.Fatalf("default ignore filtering = %+v", out)
	}

	// watch_sessions retains exact talker-ID matching semantics (no accidental
	// substring matches such as wxid_keep matching wxid_keep_extra).
	withExtra := append(append([]wechat.Session(nil), sessions...),
		wechat.Session{Username: "wxid_keep_extra", DisplayName: "另一个群", LastTimestamp: 494},
	)
	cfg = config.Default()
	cfg.WatchSessions = []string{"wxid_keep"}
	out = orch.filterSessions(withExtra, cfg)
	if len(out) != 1 || out[0].Username != "wxid_keep" {
		t.Fatalf("watch exact talker match failed: %+v", out)
	}
}

func TestSyncCompletedAlertTasks(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()

	sessions := []wechat.Session{
		{Username: "talk_high", DisplayName: "高优群", LastTimestamp: base + 4},
		{Username: "talk_advance", DisplayName: "预警群", LastTimestamp: base + 4},
		{Username: "talk_normal", DisplayName: "普通群", LastTimestamp: base + 4},
		{Username: "talk_secret", DisplayName: "安全群", LastTimestamp: base + 4},
	}
	messages := map[string][]wechat.Message{
		"talk_high":    {{Seq: 1, Time: base, Content: "明天下午三点前提交安全报告"}},
		"talk_advance": {{Seq: 1, Time: base, Content: "本周五前提交项目报告"}},
		"talk_normal":  {{Seq: 1, Time: base, Content: "下个月有空一起吃个饭"}},
		"talk_secret":  {{Seq: 1, Time: base, Content: "请尽快更新接口密钥"}},
	}
	secretHex := strings.Repeat("cd", 32)
	const secretAPIKey = "sk-live-verysecret123456"
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		switch {
		case strings.Contains(req.Digest, "高优群"):
			return []llm.TaskSuggestion{{
				Title:    "明天提交安全报告",
				Detail:   "原始聊天正文SECRET_BODY_MUST_NOT_APPEAR",
				Deadline: "2026-12-24 18:00",
				Priority: "high",
			}}, nil
		case strings.Contains(req.Digest, "预警群"):
			return []llm.TaskSuggestion{{
				Title:    "提交项目报告",
				Detail:   "advance detail body",
				Deadline: "2026-12-25 18:00",
				Priority: "normal",
			}}, nil
		case strings.Contains(req.Digest, "普通群"):
			return []llm.TaskSuggestion{{
				Title:    "下月聚餐报名",
				Deadline: "2027-01-30",
				Priority: "normal",
			}}, nil
		case strings.Contains(req.Digest, "安全群"):
			return []llm.TaskSuggestion{{
				Title:    "更新密钥 " + secretAPIKey + " 和 " + secretHex,
				Detail:   "密钥正文 " + secretAPIKey,
				Deadline: "2026-12-24 12:00",
				Priority: "high",
			}}, nil
		default:
			return []llm.TaskSuggestion{}, nil
		}
	}}
	backend := newFakeBackend(sessions, messages)
	cfg := config.Default()
	cfg.LookbackHours = 3
	sink := &captureSink{}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, sink)

	// Seed an existing active advance-window task (must alert), an existing
	// high-priority non-advance task (must not alert), and a completed
	// advance-window task (must not alert).
	existingAdvance := seedTask(t, st, now, store.Task{
		Title:    "项目答辩提醒",
		Deadline: "2026-12-24 18:00",
		Priority: "normal",
	})
	seedTask(t, st, now, store.Task{
		Title:    "远期高优手动事项",
		Deadline: "2027-02-15 18:00",
		Priority: "high",
	})
	seedTask(t, st, now, store.Task{
		Title:    "已完成项目报告",
		Deadline: "2026-12-24 18:00",
		Priority: "high",
		Status:   "done",
	})

	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.Status != "completed" || res.TasksCreated != 4 {
		t.Fatalf("sync result = %+v", res)
	}

	payload := sink.lastCompleted()
	if payload == nil {
		t.Fatalf("sync.completed event missing: %v", sink.events)
	}
	alerts, ok := payload["alert_tasks"].([]alertTask)
	if !ok {
		t.Fatalf("alert_tasks type = %T, want []alertTask", payload["alert_tasks"])
	}
	if len(alerts) != 4 {
		t.Fatalf("alert_tasks len = %d, want 4: %+v", len(alerts), alerts)
	}
	byTitle := map[string]alertTask{}
	for _, a := range alerts {
		byTitle[a.Title] = a
		if a.ID == "" || a.Priority == "" || a.Deadline == "" {
			t.Fatalf("alert missing metadata: %+v", a)
		}
	}
	high, ok := byTitle["明天提交安全报告"]
	if !ok || high.Priority != "high" || high.Deadline != "2026-12-24 18:00" ||
		high.SourceTalkerName != "高优群" || high.AdvanceBucket == "" || high.AdvanceBadge == "" {
		t.Fatalf("high alert = %+v, all=%+v", high, alerts)
	}
	advance, ok := byTitle["提交项目报告"]
	if !ok || advance.Priority != "normal" || advance.SourceTalkerName != "预警群" ||
		advance.AdvanceBucket != "advance" {
		t.Fatalf("advance alert = %+v", advance)
	}
	if _, ok := byTitle["下月聚餐报名"]; ok {
		t.Fatalf("normal non-advance task should not alert: %+v", alerts)
	}
	if old, ok := byTitle["项目答辩提醒"]; !ok || old.ID != existingAdvance.ID || old.AdvanceBucket != "advance" {
		t.Fatalf("existing active advance task alert = %+v", old)
	}
	if _, ok := byTitle["远期高优手动事项"]; ok {
		t.Fatalf("existing non-advance high task should not alert: %+v", alerts)
	}
	if _, ok := byTitle["已完成项目报告"]; ok {
		t.Fatalf("done task should not alert: %+v", alerts)
	}

	// Secrets are scrubbed from alert metadata and raw details never appear.
	rawAlerts, err := json.Marshal(alerts)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		secretAPIKey, secretHex, "SECRET_BODY_MUST_NOT_APPEAR",
		"原始聊天正文", "advance detail body", "密钥正文",
	} {
		if strings.Contains(string(rawAlerts), forbidden) {
			t.Fatalf("alert_tasks leaked %q: %s", forbidden, rawAlerts)
		}
	}
	secretAlert, ok := byTitle["更新密钥 sk-[REDACTED] 和 [REDACTED]"]
	if !ok {
		t.Fatalf("secret alert title not scrubbed: %s", rawAlerts)
	}
	if secretAlert.Priority != "high" || secretAlert.SourceTalkerName != "安全群" {
		t.Fatalf("secret alert metadata = %+v", secretAlert)
	}

	// JSON shape contains only the frozen sanitized metadata keys.
	var decoded []map[string]any
	if err := json.Unmarshal(rawAlerts, &decoded); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"id", "title", "priority", "deadline", "advance_bucket", "advance_badge", "source_talker_name"}
	for i, item := range decoded {
		if len(item) != len(wantKeys) {
			t.Fatalf("alert[%d] keys = %v, want %v", i, item, wantKeys)
		}
		for _, k := range wantKeys {
			if _, ok := item[k]; !ok {
				t.Fatalf("alert[%d] missing key %q: %v", i, k, item)
			}
		}
	}
}

func TestSyncCompletedAlertTasksBounded(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()

	const n = 12
	sessions := make([]wechat.Session, 0, n)
	messages := make(map[string][]wechat.Message, n)
	for i := 0; i < n; i++ {
		talker := fmt.Sprintf("talker_%02d", i)
		sessions = append(sessions, wechat.Session{
			Username: talker, DisplayName: fmt.Sprintf("高优群%02d", i), LastTimestamp: base + 1,
		})
		messages[talker] = []wechat.Message{{Seq: 1, Time: base, Content: "明天前完成紧急高优事项"}}
	}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "紧急高优任务", Deadline: "2026-12-24 18:00", Priority: "high"}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	sink := &captureSink{}
	orch, _ := newTestOrchestrator(t, newFakeBackend(sessions, messages), ext, cfg, now, sink)

	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.TasksCreated != n {
		t.Fatalf("tasks created = %d, want %d", res.TasksCreated, n)
	}
	payload := sink.lastCompleted()
	alerts, ok := payload["alert_tasks"].([]alertTask)
	if !ok {
		t.Fatalf("alert_tasks missing/type: %T", payload["alert_tasks"])
	}
	if len(alerts) != 10 {
		t.Fatalf("alert_tasks len = %d, want capped 10", len(alerts))
	}
	seen := map[string]struct{}{}
	for _, a := range alerts {
		if _, dup := seen[a.ID]; dup {
			t.Fatalf("duplicate alert task id %s", a.ID)
		}
		seen[a.ID] = struct{}{}
		if a.Title != "紧急高优任务" || a.Priority != "high" {
			t.Fatalf("unexpected alert = %+v", a)
		}
	}
}
