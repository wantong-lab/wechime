package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/store"
)

func createTaskDirect(t *testing.T, env *testEnv, task store.Task) store.Task {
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
	task.CreatedAt = env.now.Unix()
	task.UpdatedAt = env.now.Unix()
	pipeline.ApplyLeadTime(&task, env.now)
	created, err := env.st.CreateTask(context.Background(), task)
	if err != nil {
		t.Fatalf("create task %q: %v", task.Title, err)
	}
	return created
}

func expectEmptyMessages(t *testing.T, body map[string]any) {
	t.Helper()
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) != 0 {
		t.Fatalf("messages = %#v, want empty array", body["messages"])
	}
}

func TestTaskContextEndpoint(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	msgTime := env.now.Unix() - 600

	// Manual task -> 200 available=false reason=manual_task.
	status, raw, body := env.request(http.MethodPost, "/v1/tasks", map[string]any{"title": "手动任务"})
	if status != http.StatusCreated {
		t.Fatalf("create manual task: %d %s", status, raw)
	}
	manualID := body["task"].(map[string]any)["id"].(string)
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+manualID+"/context", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != false ||
		body["reason"] != "manual_task" || body["task_id"] != manualID ||
		body["talker"] != "" || body["talker_name"] != "" {
		t.Fatalf("manual context: %d %s", status, raw)
	}
	expectEmptyMessages(t, body)

	// WeChat source type with missing talker also degrades to manual_task.
	noTalker := createTaskDirect(t, env, store.Task{
		Title: "无会话任务", SourceType: "wechat", SourceTalker: "",
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+noTalker.ID+"/context", nil)
	if status != http.StatusOK || body["available"] != false || body["reason"] != "manual_task" {
		t.Fatalf("wechat empty talker context: %d %s", status, raw)
	}
	expectEmptyMessages(t, body)

	// Unknown task -> 404 task not found.
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/DOESNOTEXIST/context", nil)
	if status != http.StatusNotFound || body["ok"] != false || body["error"] != "task not found" {
		t.Fatalf("missing task context: %d %s", status, raw)
	}

	// Invalid window query params -> 400.
	for _, path := range []string{
		"/v1/tasks/" + manualID + "/context?before=abc",
		"/v1/tasks/" + manualID + "/context?after=1.5",
	} {
		if status, raw, _ := env.request(http.MethodGet, path, nil); status != http.StatusBadRequest {
			t.Fatalf("%s status = %d %s, want 400", path, status, raw)
		}
	}

	// WeChat-derived task before decrypt -> graceful wechat_not_decrypted.
	task := createTaskDirect(t, env, store.Task{
		Title:            "提交项目报告",
		SourceType:       "wechat",
		SourceAccount:    env.acc.Wxid,
		SourceTalker:     testFriendA,
		SourceTalkerName: "A联系人",
		SourceSeq:        1,
		SourceTime:       msgTime,
		Priority:         "high",
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/context", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != false ||
		body["reason"] != "wechat_not_decrypted" || body["task_id"] != task.ID ||
		body["talker"] != testFriendA || body["talker_name"] != "A联系人" {
		t.Fatalf("undecrypted context: %d %s", status, raw)
	}
	expectEmptyMessages(t, body)

	// Decrypt the WeChat copies, then backtrace around source seq 1.
	if status, raw, _ := env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{}); status != http.StatusOK {
		t.Fatalf("decrypt: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/context", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != true ||
		body["task_id"] != task.ID || body["talker"] != testFriendA || body["talker_name"] != "A联系人" {
		t.Fatalf("context: %d %s", status, raw)
	}
	if _, hasReason := body["reason"]; hasReason {
		t.Fatalf("available context should omit reason: %s", raw)
	}
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %v, want 2", body["messages"])
	}
	m0 := msgs[0].(map[string]any)
	if m0["seq"].(float64) != 1 || m0["time"].(float64) != float64(msgTime) ||
		m0["sender"] != testFriendA || m0["sender_name"] != "A联系人" ||
		m0["is_self"] != false || m0["is_anchor"] != true ||
		m0["content"] != "明天下午三点前提交项目报告，别忘了" {
		t.Fatalf("anchor message = %v", m0)
	}
	if iso, _ := m0["time_iso"].(string); iso != time.Unix(msgTime, 0).Format(time.RFC3339) {
		t.Fatalf("time_iso = %q", iso)
	}
	m1 := msgs[1].(map[string]any)
	if m1["seq"].(float64) != 2 || m1["is_self"] != true || m1["is_anchor"] != false ||
		m1["sender"] != "我" || m1["sender_name"] != "我" || m1["content"] != "收到" {
		t.Fatalf("after message = %v", m1)
	}
	if strings.Contains(string(raw), "sk-secret-e2e-key-4321") {
		t.Fatalf("context leaked secret: %s", raw)
	}

	// before/after defaults are 5/3; clamping and zero values work.
	status, _, body = env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/context?before=-2&after=999", nil)
	if status != http.StatusOK || len(body["messages"].([]any)) != 2 {
		t.Fatalf("clamped window: %d %v", status, body)
	}
	status, _, body = env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/context?before=0&after=0", nil)
	msgs = body["messages"].([]any)
	if status != http.StatusOK || len(msgs) != 1 || msgs[0].(map[string]any)["is_anchor"] != true {
		t.Fatalf("zero window: %d %v", status, body)
	}

	// Fallback anchor by timestamp when SourceSeq is 0.
	timeTask := createTaskDirect(t, env, store.Task{
		Title:         "按时间回退",
		SourceType:    "wechat",
		SourceAccount: env.acc.Wxid,
		SourceTalker:  testFriendA,
		SourceSeq:     0,
		SourceTime:    msgTime + 1,
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+timeTask.ID+"/context?before=1&after=1", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("time fallback context: %d %s", status, raw)
	}
	msgs = body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("time fallback msgs = %v", msgs)
	}
	if msgs[0].(map[string]any)["seq"].(float64) != 1 || msgs[0].(map[string]any)["is_anchor"] != true {
		t.Fatalf("time fallback anchor = %v", msgs[0])
	}

	// Unknown SourceSeq also falls back to the timestamp (seq 2 at msgTime+2).
	fallbackTask := createTaskDirect(t, env, store.Task{
		Title:         "未知序号回退",
		SourceType:    "wechat",
		SourceAccount: env.acc.Wxid,
		SourceTalker:  testFriendA,
		SourceSeq:     999,
		SourceTime:    msgTime + 2,
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+fallbackTask.ID+"/context?before=5&after=0", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("seq fallback context: %d %s", status, raw)
	}
	msgs = body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["seq"].(float64) != 1 ||
		msgs[1].(map[string]any)["seq"].(float64) != 2 ||
		msgs[1].(map[string]any)["is_anchor"] != true {
		t.Fatalf("seq fallback msgs = %v", msgs)
	}

	// Group chat: talker name from contact, sender split, zstd content decode.
	groupTask := createTaskDirect(t, env, store.Task{
		Title:            "小组会议",
		SourceType:       "wechat",
		SourceAccount:    env.acc.Wxid,
		SourceTalker:     testGroupA,
		SourceTalkerName: "项目群",
		SourceSeq:        1,
		SourceTime:       msgTime + 3,
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+groupTask.ID+"/context", nil)
	if status != http.StatusOK || body["available"] != true || body["talker_name"] != "项目群" {
		t.Fatalf("group context: %d %s", status, raw)
	}
	msgs = body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("group context msgs = %v", msgs)
	}
	g0 := msgs[0].(map[string]any)
	if g0["sender"] != "张三" || g0["sender_name"] != "张三" || g0["is_anchor"] != true ||
		g0["content"] != "明天晚上七点半小组会议讨论项目报告" {
		t.Fatalf("group anchor = %v", g0)
	}
	g1 := msgs[1].(map[string]any)
	if g1["seq"].(float64) != 2 || g1["content"] != "压缩的会议提醒：周五提交论文" || g1["is_anchor"] != false {
		t.Fatalf("group after = %v", g1)
	}

	// Unknown talker: empty context is still available; stored task talker name
	// is preserved when contacts/DBs have no matching table.
	unknown := createTaskDirect(t, env, store.Task{
		Title:            "未知会话任务",
		SourceType:       "wechat",
		SourceAccount:    env.acc.Wxid,
		SourceTalker:     "wxid_not_present",
		SourceTalkerName: "未知会话",
		SourceSeq:        1,
		SourceTime:       msgTime,
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+unknown.ID+"/context", nil)
	if status != http.StatusOK || body["available"] != true || body["talker"] != "wxid_not_present" ||
		body["talker_name"] != "未知会话" {
		t.Fatalf("unknown talker context: %d %s", status, raw)
	}
	expectEmptyMessages(t, body)
}

func TestWeChatSessionsEndpoint(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	msgTime := env.now.Unix() - 600

	// Before decrypt: graceful available=false (never 500).
	status, raw, body := env.request(http.MethodGet, "/v1/wechat/sessions", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != false {
		t.Fatalf("sessions before decrypt: %d %s", status, raw)
	}
	if sessions, ok := body["sessions"].([]any); !ok || len(sessions) != 0 {
		t.Fatalf("sessions before decrypt = %v", body["sessions"])
	}

	if status, raw, _ := env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{}); status != http.StatusOK {
		t.Fatalf("decrypt: %d %s", status, raw)
	}

	// Default: official gh_* excluded, ordered by last_time desc.
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != true {
		t.Fatalf("sessions: %d %s", status, raw)
	}
	items, ok := body["sessions"].([]any)
	if !ok || len(items) != 4 {
		t.Fatalf("sessions = %v, want 4", body["sessions"])
	}
	if strings.Contains(string(raw), testOfficial) || strings.Contains(string(raw), "官方活动号") {
		t.Fatalf("official session not excluded: %s", raw)
	}
	wantTalkers := []string{testGroupA, testFriendA, testFriendC, testFriendB}
	for i, want := range wantTalkers {
		got := items[i].(map[string]any)
		if got["talker"] != want {
			t.Fatalf("session[%d].talker = %v, want %s (%s)", i, got["talker"], want, raw)
		}
	}
	group := items[0].(map[string]any)
	if group["name"] != "项目群" || group["is_group"] != true ||
		group["last_time"].(float64) != float64(msgTime+5) || group["unread"].(float64) != 0 {
		t.Fatalf("group session = %v", group)
	}
	if iso, _ := group["last_time_iso"].(string); iso != time.Unix(msgTime+5, 0).Format(time.RFC3339) {
		t.Fatalf("group last_time_iso = %q", iso)
	}
	friend := items[1].(map[string]any)
	if friend["name"] != "A联系人" || friend["is_group"] != false {
		t.Fatalf("friend session = %v", friend)
	}

	// q matches name or talker case-insensitively.
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?q="+url.QueryEscape("a联系"), nil)
	if status != http.StatusOK || len(body["sessions"].([]any)) != 1 ||
		body["sessions"].([]any)[0].(map[string]any)["talker"] != testFriendA {
		t.Fatalf("q name filter: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?q="+url.QueryEscape("GROUP_A"), nil)
	if status != http.StatusOK || len(body["sessions"].([]any)) != 1 ||
		body["sessions"].([]any)[0].(map[string]any)["talker"] != testGroupA {
		t.Fatalf("q talker filter: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?q="+url.QueryEscape("不存在"), nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("q miss: %d %s", status, raw)
	}
	if sessions, ok := body["sessions"].([]any); !ok || len(sessions) != 0 {
		t.Fatalf("q miss sessions = %v", body["sessions"])
	}

	// groups_only filter and limit behavior.
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?groups_only=true", nil)
	if status != http.StatusOK || len(body["sessions"].([]any)) != 1 ||
		body["sessions"].([]any)[0].(map[string]any)["talker"] != testGroupA {
		t.Fatalf("groups_only=true: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?groups_only=false", nil)
	if status != http.StatusOK || len(body["sessions"].([]any)) != 4 {
		t.Fatalf("groups_only=false: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?limit=2", nil)
	if status != http.StatusOK || len(body["sessions"].([]any)) != 2 ||
		body["sessions"].([]any)[0].(map[string]any)["talker"] != testGroupA ||
		body["sessions"].([]any)[1].(map[string]any)["talker"] != testFriendA {
		t.Fatalf("limit=2: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?limit=999", nil)
	if status != http.StatusOK || len(body["sessions"].([]any)) != 4 {
		t.Fatalf("limit clamp: %d %s", status, raw)
	}
	for _, qs := range []string{"limit=abc", "limit=-1", "groups_only=maybe"} {
		if status, raw, _ := env.request(http.MethodGet, "/v1/wechat/sessions?"+qs, nil); status != http.StatusBadRequest {
			t.Fatalf("%s status = %d %s, want 400", qs, status, raw)
		}
	}
}

func TestSystemNoiseSessionExclusion(t *testing.T) {
	for _, talker := range []string{
		"gh_123abc", "weixin", "newsapp", "fmessage", "filehelper", "x@openim",
	} {
		if !isSystemNoiseSession(talker) {
			t.Errorf("%q should be excluded", talker)
		}
	}
	for _, talker := range []string{"wxid_friend_a", "123456@chatroom", "wxid_work"} {
		if isSystemNoiseSession(talker) {
			t.Errorf("%q should be included", talker)
		}
	}
}

func TestConfigIgnoreSessionsAndNotifications(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})

	status, raw, body := env.request(http.MethodGet, "/v1/config", nil)
	if status != http.StatusOK || body["notifications_enabled"] != true {
		t.Fatalf("default config: %d %s", status, raw)
	}
	if ign, ok := body["ignore_sessions"].([]any); !ok || len(ign) != 0 {
		t.Fatalf("default ignore_sessions = %v", body["ignore_sessions"])
	}

	// Array form with duplicates/whitespace and notification toggle.
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"ignore_sessions":       []string{" 群A ", "群A", "", "wxid_x"},
		"notifications_enabled": false,
	})
	if status != http.StatusOK || body["ok"] != true || body["notifications_enabled"] != false {
		t.Fatalf("put config: %d %s", status, raw)
	}
	ign := body["ignore_sessions"].([]any)
	if len(ign) != 2 || ign[0] != "群A" || ign[1] != "wxid_x" {
		t.Fatalf("normalized ignore_sessions = %v", ign)
	}
	_, _, got := env.request(http.MethodGet, "/v1/config", nil)
	if got["notifications_enabled"] != false || len(got["ignore_sessions"].([]any)) != 2 {
		t.Fatalf("GET round-trip: %v", got)
	}
	cfgRaw, err := os.ReadFile(env.home.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(cfgRaw, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted["notifications_enabled"] != false {
		t.Fatalf("persisted notifications_enabled = %v", persisted["notifications_enabled"])
	}
	if arr, _ := persisted["ignore_sessions"].([]any); len(arr) != 2 {
		t.Fatalf("persisted ignore_sessions = %v", persisted["ignore_sessions"])
	}

	// String form (comma/newline/Chinese comma delimited).
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"ignore_sessions":       "群B, 群C\n群D，群E",
		"notifications_enabled": true,
	})
	if status != http.StatusOK || body["notifications_enabled"] != true {
		t.Fatalf("put string ignore_sessions: %d %s", status, raw)
	}
	ign = body["ignore_sessions"].([]any)
	want := []string{"群B", "群C", "群D", "群E"}
	if len(ign) != len(want) {
		t.Fatalf("string ignore_sessions = %v", ign)
	}
	for i := range want {
		if ign[i] != want[i] {
			t.Fatalf("string ignore_sessions = %v, want %v", ign, want)
		}
	}

	// Invalid values rejected without mutating.
	if status, raw, _ := env.request(http.MethodPut, "/v1/config", map[string]any{"ignore_sessions": 123}); status != http.StatusBadRequest {
		t.Fatalf("invalid ignore_sessions: %d %s", status, raw)
	}
	if status, raw, _ := env.request(http.MethodPut, "/v1/config", map[string]any{"notifications_enabled": "yes"}); status != http.StatusBadRequest {
		t.Fatalf("invalid notifications_enabled: %d %s", status, raw)
	}
	_, _, nowCfg := env.request(http.MethodGet, "/v1/config", nil)
	if nowCfg["notifications_enabled"] != true || len(nowCfg["ignore_sessions"].([]any)) != 4 {
		t.Fatalf("invalid config update mutated state: %v", nowCfg)
	}
}

func TestSyncCompletedAlertTasksSSE(t *testing.T) {
	env := newTestEnv(t, envOptions{})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	env.llm.setFail("B联系人", true)
	status, raw, body := env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "incremental"})
	if status != http.StatusAccepted {
		t.Fatalf("start sync: %d %s", status, raw)
	}
	runID := body["run_id"].(string)
	run := env.waitSyncRun(runID, 5*time.Second)
	if run["tasks_created"].(float64) != 2 {
		t.Fatalf("sync run counts: %v", run)
	}
	ev, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "sync.completed" })
	if !ok {
		t.Fatalf("sync.completed missing: %+v", sse.snapshot())
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(ev.data), &payload); err != nil {
		t.Fatalf("parse sync.completed: %v (%s)", err, ev.data)
	}
	alerts, ok := payload["alert_tasks"].([]any)
	if !ok || len(alerts) != 1 {
		t.Fatalf("alert_tasks = %v, want 1 high-priority task", payload["alert_tasks"])
	}
	alert := alerts[0].(map[string]any)
	wantKeys := []string{"id", "title", "priority", "deadline", "advance_bucket", "advance_badge", "source_talker_name"}
	if len(alert) != len(wantKeys) {
		t.Fatalf("alert keys = %v, want %v", alert, wantKeys)
	}
	for _, k := range wantKeys {
		if _, ok := alert[k]; !ok {
			t.Fatalf("alert missing %q: %v", k, alert)
		}
	}
	if alert["id"] == "" || alert["title"] != "提交项目报告" || alert["priority"] != "high" ||
		alert["deadline"] != "2026-12-24 15:00" || alert["advance_bucket"] != "advance" ||
		alert["advance_badge"] == "" || alert["source_talker_name"] != "A联系人" {
		t.Fatalf("alert payload = %v", alert)
	}
	// Alert metadata must not leak raw chat bodies, details, or secrets.
	for _, forbidden := range []string{
		"明天下午三点前提交项目报告", "明天下午三点前", "买牛奶",
		"sk-secret-e2e-key-4321", `"detail"`, `"source_talker":`,
	} {
		if strings.Contains(ev.data, forbidden) {
			t.Fatalf("sync.completed leaked %q: %s", forbidden, ev.data)
		}
	}
}
