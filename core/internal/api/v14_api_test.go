package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/reminders"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/testutil"
)

type fakeReminderEngine struct {
	mu        sync.Mutex
	calls     int
	lastList  string
	lastTasks []store.Task
	report    *reminders.SyncReport
	err       error
}

func (f *fakeReminderEngine) Sync(ctx context.Context, listName string, tasks []store.Task) (*reminders.SyncReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastList = listName
	f.lastTasks = append([]store.Task(nil), tasks...)
	if f.err != nil {
		return &reminders.SyncReport{OK: false, Enabled: true, ListName: listName}, f.err
	}
	if f.report != nil {
		r := *f.report
		r.ListName = listName
		return &r, nil
	}
	return &reminders.SyncReport{OK: true, Enabled: true, ListName: listName, Created: 1}, nil
}

func (f *fakeReminderEngine) snapshot() (int, string, []store.Task) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.lastList, append([]store.Task(nil), f.lastTasks...)
}

func TestConfigRemindersFieldsAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})

	status, raw, body := env.request(http.MethodGet, "/v1/config", nil)
	if status != http.StatusOK {
		t.Fatalf("get config: %d %s", status, raw)
	}
	if body["reminders_enabled"] != false || body["reminders_list_name"] != "微信待办" {
		t.Fatalf("default reminders config = %v", body)
	}

	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"reminders_enabled":   true,
		"reminders_list_name": "  工作 待办\n列表  ",
	})
	if status != http.StatusOK || body["reminders_enabled"] != true || body["reminders_list_name"] != "工作 待办 列表" {
		t.Fatalf("put reminders config: %d %s", status, raw)
	}
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if body["reminders_enabled"] != true || body["reminders_list_name"] != "工作 待办 列表" {
		t.Fatalf("persisted reminders config = %v", body)
	}

	// Blank list name falls back to default; control chars become single spaces.
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"reminders_list_name": "   \n\t ",
	})
	if status != http.StatusOK || body["reminders_list_name"] != "微信待办" {
		t.Fatalf("blank list name normalize: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"reminders_list_name": "待办\x00清单",
	})
	if status != http.StatusOK || body["reminders_list_name"] != "待办 清单" {
		t.Fatalf("control list name normalize: %d %s", status, raw)
	}

	// Invalid updates are rejected and do not mutate persisted config.
	tooLong := strings.Repeat("长", 65)
	for _, bad := range []map[string]any{
		{"reminders_list_name": tooLong},
		{"reminders_enabled": "yes"},
		{"reminders_list_name": 42},
	} {
		status, raw, _ := env.request(http.MethodPut, "/v1/config", bad)
		if status != http.StatusBadRequest {
			t.Fatalf("invalid reminders config %v: %d %s", bad, status, raw)
		}
	}
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if body["reminders_enabled"] != true || body["reminders_list_name"] != "待办 清单" {
		t.Fatalf("config changed after rejected updates: %v", body)
	}
	// Max-length valid list name is accepted.
	exact := strings.Repeat("名", 64)
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"reminders_list_name": exact,
	})
	if status != http.StatusOK || body["reminders_list_name"] != exact {
		t.Fatalf("64-rune list name: %d %s", status, raw)
	}
}

func TestRemindersSyncEndpointDisabledAndEnabled(t *testing.T) {
	engine := &fakeReminderEngine{}
	env := newTestEnv(t, envOptions{noLLM: true, reminders: engine})

	// Disabled by default: no engine call, user-friendly disabled report.
	status, raw, body := env.request(http.MethodPost, "/v1/reminders/sync", nil)
	if status != http.StatusOK {
		t.Fatalf("disabled sync: %d %s", status, raw)
	}
	if body["ok"] != true || body["enabled"] != false || body["list_name"] != "微信待办" ||
		body["created"] != float64(0) || body["updated"] != float64(0) ||
		body["completed"] != float64(0) || body["skipped"] != float64(0) {
		t.Fatalf("disabled report = %v", body)
	}
	if calls, _, _ := engine.snapshot(); calls != 0 {
		t.Fatalf("disabled sync invoked engine %d times", calls)
	}

	// Force overrides the disabled config and runs with all tasks.
	task := createTaskDirect(t, env, store.Task{Title: "提醒镜像任务", Status: "todo"})
	status, raw, body = env.request(http.MethodPost, "/v1/reminders/sync", map[string]any{"force": true})
	if status != http.StatusOK || body["ok"] != true || body["enabled"] != true || body["created"] != float64(1) {
		t.Fatalf("forced sync: %d %s", status, raw)
	}
	calls, lastList, lastTasks := engine.snapshot()
	if calls != 1 || lastList != "微信待办" {
		t.Fatalf("forced engine call: calls=%d list=%q", calls, lastList)
	}
	foundTask := false
	for _, got := range lastTasks {
		if got.ID == task.ID {
			foundTask = true
		}
	}
	if !foundTask {
		t.Fatalf("forced sync tasks missing created task: %+v", lastTasks)
	}

	// Enable config + list name; sync uses persisted values and overrides.
	status, raw, _ = env.request(http.MethodPut, "/v1/config", map[string]any{
		"reminders_enabled":   true,
		"reminders_list_name": "工作待办",
	})
	if status != http.StatusOK {
		t.Fatalf("enable config: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/reminders/sync", map[string]any{})
	if status != http.StatusOK || body["enabled"] != true {
		t.Fatalf("enabled sync: %d %s", status, raw)
	}
	if calls, lastList, _ = engine.snapshot(); calls != 2 || lastList != "工作待办" {
		t.Fatalf("enabled engine call: calls=%d list=%q", calls, lastList)
	}

	status, raw, body = env.request(http.MethodPost, "/v1/reminders/sync", map[string]any{
		"list_name": " 自定义\n列表 ",
	})
	if status != http.StatusOK || body["list_name"] != "自定义 列表" {
		t.Fatalf("list override sync: %d %s", status, raw)
	}
	if calls, lastList, _ = engine.snapshot(); calls != 3 || lastList != "自定义 列表" {
		t.Fatalf("override engine call: calls=%d list=%q", calls, lastList)
	}

	// Overlong override rejected without invoking engine.
	status, raw, _ = env.request(http.MethodPost, "/v1/reminders/sync", map[string]any{
		"list_name": strings.Repeat("超", 65),
	})
	if status != http.StatusBadRequest {
		t.Fatalf("overlong list override: %d %s", status, raw)
	}
	if calls, _, _ = engine.snapshot(); calls != 3 {
		t.Fatalf("overlong override invoked engine: calls=%d", calls)
	}
	status, raw, _ = env.request(http.MethodPost, "/v1/reminders/sync", map[string]any{"force": "yes"})
	if status != http.StatusBadRequest {
		t.Fatalf("invalid force type: %d %s", status, raw)
	}

	// Permission denied maps to 500 with clear Automation hint and no secrets.
	engine.mu.Lock()
	engine.err = reminders.ErrPermissionDenied
	engine.mu.Unlock()
	status, raw, body = env.request(http.MethodPost, "/v1/reminders/sync", nil)
	if status != http.StatusInternalServerError || body["ok"] != false {
		t.Fatalf("permission denied: %d %s", status, raw)
	}
	hint, _ := body["hint"].(string)
	if !strings.Contains(hint, "Automation") || !strings.Contains(hint, "Privacy") {
		t.Fatalf("permission hint = %q", hint)
	}

	// Generic runner error with secret is redacted and still returns hint.
	engine.mu.Lock()
	engine.err = errors.New("osascript failed for sk-secret-leak-999")
	engine.mu.Unlock()
	status, raw, body = env.request(http.MethodPost, "/v1/reminders/sync", nil)
	if status != http.StatusInternalServerError || body["ok"] != false {
		t.Fatalf("runner failure: %d %s", status, raw)
	}
	if strings.Contains(string(raw), "sk-secret-leak-999") {
		t.Fatalf("error response leaked secret: %s", raw)
	}
	if h, _ := body["hint"].(string); !strings.Contains(h, "Automation") {
		t.Fatalf("runner failure hint = %q", h)
	}
}

func TestRemindersSyncEndpointWithoutEngine(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	if status, raw, _ := env.request(http.MethodPut, "/v1/config", map[string]any{"reminders_enabled": true}); status != http.StatusOK {
		t.Fatalf("enable config: %d %s", status, raw)
	}
	status, raw, body := env.request(http.MethodPost, "/v1/reminders/sync", nil)
	if status != http.StatusServiceUnavailable || body["ok"] != false {
		t.Fatalf("missing engine: %d %s", status, raw)
	}
	// Disabled path still succeeds without an engine.
	if status, raw, _ := env.request(http.MethodPut, "/v1/config", map[string]any{"reminders_enabled": false}); status != http.StatusOK {
		t.Fatalf("disable config: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/reminders/sync", nil)
	if status != http.StatusOK || body["ok"] != true || body["enabled"] != false {
		t.Fatalf("disabled without engine: %d %s", status, raw)
	}
}

func apiAppMsgLocalType(subtype int) int {
	return 49 | (subtype << 32)
}

func TestTaskContextStructuredAppMsgFields(t *testing.T) {
	secret := strings.Repeat("cd", 32)
	base := fixedTestNow().Unix() - 500
	synthRows := []testutil.MessageRow{
		{Talker: testFriendA, Seq: 10, Time: base, Type: apiAppMsgLocalType(57), Content: `<msg><appmsg><title>好的收到</title><type>57</type><refermsg><displayname>王工</displayname><content>明天提交报告 key=` + secret + `</content></refermsg></appmsg></msg>`},
		{Talker: testFriendA, Seq: 11, Time: base + 1, Type: apiAppMsgLocalType(6), Content: `<msg><appmsg><title>方案.pdf</title><type>6</type><appattach><fileext>pdf</fileext><totallen>2048</totallen></appattach></appmsg></msg>`},
		{Talker: testFriendA, Seq: 12, Time: base + 2, Type: apiAppMsgLocalType(5), Content: `<msg><appmsg><title>文章标题</title><des>文章摘要</des><appname>来源号</appname><type>5</type></appmsg></msg>`},
		{Talker: testFriendA, Seq: 13, Time: base + 3, Type: apiAppMsgLocalType(33), Content: `<msg><appmsg><title>点餐小程序</title><des>立即点单</des><appname>示例应用</appname><type>33</type></appmsg></msg>`},
		{Talker: testFriendA, Seq: 14, Time: base + 4, Type: apiAppMsgLocalType(19), Content: `<msg><appmsg><title>群聊记录</title><des>明天开会</des><type>19</type></appmsg></msg>`},
		{Talker: testFriendA, Seq: 15, Time: base + 5, Type: apiAppMsgLocalType(2000), Content: `<msg><appmsg><title>转账</title><type>2000</type></appmsg></msg>`},
	}
	env := newTestEnv(t, envOptions{noLLM: true, extraMessages: synthRows})
	if status, raw, body := env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{"force": true}); status != http.StatusOK || body["ok"] != true {
		t.Fatalf("decrypt: %d %s", status, raw)
	}
	task := createTaskDirect(t, env, store.Task{
		Title:         "结构化消息锚点",
		SourceType:    "wechat",
		SourceAccount: env.acc.Wxid,
		SourceTalker:  testFriendA,
		SourceSeq:     10,
		SourceTime:    base,
		Status:        "todo",
	})
	status, raw, body := env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/context?before=0&after=5", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != true {
		t.Fatalf("task context: %d %s", status, raw)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("context leaked structured quote secret: %s", raw)
	}
	if !strings.Contains(string(raw), "[REDACTED]") {
		t.Fatalf("context missing redaction marker: %s", raw)
	}
	msgs, ok := body["messages"].([]any)
	if !ok || len(msgs) != 6 {
		t.Fatalf("context messages = %v, want 6", body["messages"])
	}
	bySeq := map[float64]map[string]any{}
	for _, rawMsg := range msgs {
		m, ok := rawMsg.(map[string]any)
		if !ok {
			t.Fatalf("message type = %T", rawMsg)
		}
		seq, _ := m["seq"].(float64)
		bySeq[seq] = m
	}
	seq := func(n int) map[string]any {
		m, ok := bySeq[float64(n)]
		if !ok {
			t.Fatalf("missing seq %d in context: %v", n, bySeq)
		}
		return m
	}

	m10 := seq(10)
	if m10["app_msg_type"] != float64(57) {
		t.Fatalf("seq10 app_msg_type = %v", m10["app_msg_type"])
	}
	q, _ := m10["quote"].(map[string]any)
	if q == nil || q["refer_sender"] != "王工" {
		t.Fatalf("seq10 quote = %v", m10["quote"])
	}
	if rc, _ := q["refer_content"].(string); !strings.Contains(rc, "[REDACTED]") || strings.Contains(rc, secret) {
		t.Fatalf("seq10 quote refer_content = %q", rc)
	}
	if content, _ := m10["content"].(string); !strings.Contains(content, "回复 王工「") || !strings.Contains(content, "[REDACTED]") {
		t.Fatalf("seq10 content = %q", content)
	}

	m11 := seq(11)
	if m11["app_msg_type"] != float64(6) {
		t.Fatalf("seq11 app_msg_type = %v", m11["app_msg_type"])
	}
	att, _ := m11["attachment"].(map[string]any)
	if att == nil || att["file_name"] != "方案.pdf" || att["file_ext"] != "pdf" || att["file_size"] != float64(2048) {
		t.Fatalf("seq11 attachment = %v", m11["attachment"])
	}
	if m11["content"] != "[文件] 方案.pdf" {
		t.Fatalf("seq11 content = %v", m11["content"])
	}

	m12 := seq(12)
	card, _ := m12["card"].(map[string]any)
	if m12["app_msg_type"] != float64(5) || card == nil || card["kind"] != "link" ||
		card["title"] != "文章标题" || card["description"] != "文章摘要" || card["app_name"] != "来源号" {
		t.Fatalf("seq12 card = %v (type=%v)", m12["card"], m12["app_msg_type"])
	}
	if m12["content"] != "[链接] 文章标题 — 文章摘要" {
		t.Fatalf("seq12 content = %v", m12["content"])
	}

	m13 := seq(13)
	if card, _ := m13["card"].(map[string]any); m13["app_msg_type"] != float64(33) || card == nil || card["kind"] != "miniprogram" {
		t.Fatalf("seq13 mini card = %v type=%v", m13["card"], m13["app_msg_type"])
	}
	m14 := seq(14)
	if card, _ := m14["card"].(map[string]any); m14["app_msg_type"] != float64(19) || card == nil || card["kind"] != "forward" {
		t.Fatalf("seq14 forward card = %v type=%v", m14["card"], m14["app_msg_type"])
	}
	if content, _ := m14["content"].(string); !strings.HasPrefix(content, "[合并转发] 群聊记录") {
		t.Fatalf("seq14 content = %q", content)
	}
	m15 := seq(15)
	if m15["app_msg_type"] != float64(2000) || m15["app_msg_noise"] != true || m15["content"] != "[转账]" {
		t.Fatalf("seq15 noise message = %v", m15)
	}
}

// Fixed helper mirrors newTestEnv's default clock without depending on env
// creation order.
func fixedTestNow() time.Time {
	loc := time.FixedZone("CST", 8*3600)
	return time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
}
