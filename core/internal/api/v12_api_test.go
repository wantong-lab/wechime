package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/store"
)

func TestWeChatKeysPassphraseDerivation(t *testing.T) {
	passHex := strings.Repeat("5a", 32)
	env := newTestEnv(t, envOptions{
		noLLM:                true,
		masterPassphraseHex:  passHex,
		masterPassphraseIter: 64000,
	})
	secretsToProtect := []string{passHex, "sk-secret-e2e-key-4321"}
	for _, k := range env.acc.Keys {
		secretsToProtect = append(secretsToProtect, k)
	}

	// One 64-hex master passphrase unlocks all core DBs at once.
	status, raw, body := env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid,
		"key":  passHex,
	})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("passphrase key import: %d %s", status, raw)
	}
	if body["derivation_method"] != "pbkdf2_64000" {
		t.Fatalf("derivation_method = %v, want pbkdf2_64000", body["derivation_method"])
	}
	saved, _ := body["saved"].([]any)
	if len(saved) != 3 {
		t.Fatalf("saved = %v, want 3 core DBs", saved)
	}
	for _, sec := range secretsToProtect {
		if strings.Contains(string(raw), sec) {
			t.Fatalf("key response leaked secret: %s", raw)
		}
	}
	stored, err := env.mem.GetWeChatKeys(context.Background(), env.acc.Wxid)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range env.acc.Keys {
		if stored[rel] != want {
			t.Fatalf("stored derived key for %s mismatch", rel)
		}
	}

	// Persisted derived 32-byte raw keys decrypt correctly.
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{"force": true})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("decrypt after passphrase import: %d %s", status, raw)
	}
	for _, sec := range secretsToProtect {
		if strings.Contains(string(raw), sec) {
			t.Fatalf("decrypt response leaked secret: %s", raw)
		}
	}

	// db-scoped form validates only that DB.
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid,
		"key":  passHex,
		"db":   "contact/contact.db",
	})
	if status != http.StatusOK || body["ok"] != true || body["derivation_method"] != "pbkdf2_64000" {
		t.Fatalf("db-scoped passphrase import: %d %s", status, raw)
	}
	saved, _ = body["saved"].([]any)
	if len(saved) != 1 || saved[0] != "contact/contact.db" {
		t.Fatalf("db-scoped saved = %v", saved)
	}

	// Wrong passphrase rejected without echoing any key.
	wrongPass := strings.Repeat("00", 32)
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid,
		"key":  wrongPass,
	})
	if status != http.StatusBadRequest || body["ok"] != false {
		t.Fatalf("wrong passphrase: %d %s", status, raw)
	}
	for _, sec := range append(secretsToProtect, wrongPass) {
		if strings.Contains(string(raw), sec) {
			t.Fatalf("wrong passphrase response leaked secret: %s", raw)
		}
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid, "key": "not-64-hex",
	}); status != http.StatusBadRequest {
		t.Fatalf("invalid key format status = %d", status)
	}
}

func TestConfigStrictnessAndNoiseKeywordsAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})

	status, raw, body := env.request(http.MethodGet, "/v1/config", nil)
	if status != http.StatusOK || body["extract_strictness"] != "balanced" {
		t.Fatalf("default config: %d %s", status, raw)
	}
	if kws, ok := body["noise_keywords"].([]any); !ok || len(kws) != 0 {
		t.Fatalf("default noise_keywords = %v", body["noise_keywords"])
	}

	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"extract_strictness": " STRICT ",
		"noise_keywords":     []string{" 拼多多 ", "AD", "ad", "", "广告"},
	})
	if status != http.StatusOK || body["extract_strictness"] != "strict" {
		t.Fatalf("put strictness: %d %s", status, raw)
	}
	kws := body["noise_keywords"].([]any)
	if len(kws) != 3 || kws[0] != "拼多多" || kws[1] != "AD" || kws[2] != "广告" {
		t.Fatalf("normalized noise_keywords = %v", kws)
	}

	// Delimited string form matching watch/ignore session style.
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"extract_strictness": "relaxed",
		"noise_keywords":     "促销, 广告\n砍价，AD",
	})
	if status != http.StatusOK || body["extract_strictness"] != "relaxed" {
		t.Fatalf("put string noise_keywords: %d %s", status, raw)
	}
	kws = body["noise_keywords"].([]any)
	want := []string{"促销", "广告", "砍价", "AD"}
	if len(kws) != len(want) {
		t.Fatalf("string noise_keywords = %v, want %v", kws, want)
	}
	for i := range want {
		if kws[i] != want[i] {
			t.Fatalf("string noise_keywords = %v, want %v", kws, want)
		}
	}

	// Invalid strictness rejected without mutating state.
	status, raw, _ = env.request(http.MethodPut, "/v1/config", map[string]any{"extract_strictness": "loose"})
	if status != http.StatusBadRequest {
		t.Fatalf("invalid strictness status = %d %s", status, raw)
	}
	// Over-long keyword and too many keywords rejected.
	status, raw, _ = env.request(http.MethodPut, "/v1/config", map[string]any{
		"noise_keywords": []string{strings.Repeat("长", 65)},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("over-long keyword status = %d %s", status, raw)
	}
	many := make([]string, 0, 101)
	for i := 0; i < 101; i++ {
		many = append(many, "kw"+strings.Repeat("x", i%4)+string(rune('a'+i%26))+string(rune('A'+i/26)))
	}
	status, raw, _ = env.request(http.MethodPut, "/v1/config", map[string]any{"noise_keywords": many})
	if status != http.StatusBadRequest {
		t.Fatalf("too many keywords status = %d %s", status, raw)
	}
	_, _, got := env.request(http.MethodGet, "/v1/config", nil)
	if got["extract_strictness"] != "relaxed" {
		t.Fatalf("invalid config update mutated strictness: %v", got)
	}
}

func TestBulkTaskUpdateAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	t1 := createTaskDirect(t, env, store.Task{Title: "批量任务一"})
	t2 := createTaskDirect(t, env, store.Task{Title: "批量任务二"})
	t3 := createTaskDirect(t, env, store.Task{Title: "批量任务三"})

	// Validation.
	for _, payload := range []map[string]any{
		{"ids": []string{}, "action": "done"},
		{"ids": []string{"a"}, "action": "bogus"},
		{"ids": []string{"a"}, "status": "bogus"},
		{"ids": []string{""}, "action": "done"},
		{"ids": []string{"a"}, "status": "delete"},
	} {
		if status, raw, _ := env.request(http.MethodPost, "/v1/tasks/bulk", payload); status != http.StatusBadRequest {
			t.Fatalf("bulk invalid payload %v: %d %s", payload, status, raw)
		}
	}
	tooMany := make([]string, 201)
	for i := range tooMany {
		tooMany[i] = "id"
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{"ids": tooMany, "action": "done"}); status != http.StatusBadRequest {
		t.Fatalf("bulk >200 ids status = %d", status)
	}

	// Duplicate IDs are deduplicated; status alias accepted.
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{
		"ids": []string{t1.ID, t2.ID, t1.ID}, "status": "done",
	})
	if status != http.StatusOK || body["ok"] != true || body["affected"].(float64) != 2 || body["action"] != "done" {
		t.Fatalf("bulk done: %d %s", status, raw)
	}
	for _, id := range []string{t1.ID, t2.ID} {
		got, err := env.st.GetTask(context.Background(), id)
		if err != nil || got.Status != "done" || got.CompletedAt <= 0 {
			t.Fatalf("task %s after bulk done = %+v %v", id, got, err)
		}
	}
	t3Got, _ := env.st.GetTask(context.Background(), t3.ID)
	if t3Got.Status != "todo" {
		t.Fatalf("t3 unexpectedly changed: %+v", t3Got)
	}

	ev, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "task.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "bulk" && m["op"] == "done" && m["affected"].(float64) == 2
	})
	if !ok {
		t.Fatalf("missing bulk SSE event: %+v", sse.snapshot())
	}
	_ = ev

	// Reopen with "todo" action.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{
		"ids": []string{t1.ID, t2.ID}, "action": "todo",
	})
	if status != http.StatusOK || body["affected"].(float64) != 2 || body["action"] != "todo" {
		t.Fatalf("bulk todo: %d %s", status, raw)
	}
	for _, id := range []string{t1.ID, t2.ID} {
		got, _ := env.st.GetTask(context.Background(), id)
		if got.Status != "todo" || got.CompletedAt != 0 {
			t.Fatalf("task %s after bulk todo = %+v", id, got)
		}
	}

	// Delete action; missing IDs are ignored.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{
		"ids": []string{t1.ID, t2.ID, t2.ID, "missing-id"}, "action": "delete",
	})
	if status != http.StatusOK || body["affected"].(float64) != 2 || body["action"] != "delete" {
		t.Fatalf("bulk delete: %d %s", status, raw)
	}
	if _, err := env.st.GetTask(context.Background(), t1.ID); err == nil {
		t.Fatal("t1 not deleted")
	}
	if _, err := env.st.GetTask(context.Background(), t2.ID); err == nil {
		t.Fatal("t2 not deleted")
	}
	if _, err := env.st.GetTask(context.Background(), t3.ID); err != nil {
		t.Fatalf("t3 should survive: %v", err)
	}
}

func TestDismissTaskAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	task1 := createTaskDirect(t, env, store.Task{
		Title: "群里闲聊", SourceType: "wechat", SourceTalker: testGroupA, SourceTalkerName: "项目群",
	})
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task1.ID+"/dismiss", map[string]any{
		"mute_chat": true, "noise_keyword": " 拼多多 ",
	})
	if status != http.StatusOK || body["ok"] != true || body["dismissed"] != true || body["id"] != task1.ID ||
		body["muted_chat"] != "项目群" || body["added_keyword"] != "拼多多" {
		t.Fatalf("dismiss: %d %s", status, raw)
	}
	if _, err := env.st.GetTask(context.Background(), task1.ID); err == nil {
		t.Fatal("dismissed task still exists")
	}
	cfg := env.cfgMgr.Current()
	if len(cfg.IgnoreSessions) != 1 || cfg.IgnoreSessions[0] != "项目群" {
		t.Fatalf("ignore_sessions = %v", cfg.IgnoreSessions)
	}
	if len(cfg.NoiseKeywords) != 1 || cfg.NoiseKeywords[0] != "拼多多" {
		t.Fatalf("noise_keywords = %v", cfg.NoiseKeywords)
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "task.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "deleted" && m["dismissed"] == true && m["id"] == task1.ID
	}); !ok {
		t.Fatalf("missing dismissed SSE event: %+v", sse.snapshot())
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" }); !ok {
		t.Fatalf("missing config.changed SSE event: %+v", sse.snapshot())
	}

	// Empty body allowed; no chat metadata means muted_chat="" and config unchanged.
	task2 := createTaskDirect(t, env, store.Task{Title: "手动任务"})
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+task2.ID+"/dismiss", nil)
	if status != http.StatusOK || body["ok"] != true || body["muted_chat"] != "" || body["added_keyword"] != "" {
		t.Fatalf("dismiss empty body: %d %s", status, raw)
	}

	// Fallback to SourceTalker when SourceTalkerName is empty.
	task3 := createTaskDirect(t, env, store.Task{
		Title: "无名称会话", SourceType: "wechat", SourceTalker: "wxid_only_talker",
	})
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+task3.ID+"/dismiss", map[string]any{"mute_chat": true})
	if status != http.StatusOK || body["muted_chat"] != "wxid_only_talker" {
		t.Fatalf("dismiss fallback talker: %d %s", status, raw)
	}
	cfg = env.cfgMgr.Current()
	foundFallback := false
	for _, s := range cfg.IgnoreSessions {
		if s == "wxid_only_talker" {
			foundFallback = true
		}
	}
	if !foundFallback {
		t.Fatalf("fallback talker not added to ignore_sessions: %v", cfg.IgnoreSessions)
	}

	// Keyword is bounded to 64 runes; invalid JSON and missing task handled.
	task4 := createTaskDirect(t, env, store.Task{Title: "长关键词任务"})
	longKw := strings.Repeat("长", 70)
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+task4.ID+"/dismiss", map[string]any{"noise_keyword": longKw})
	if status != http.StatusOK {
		t.Fatalf("dismiss long keyword: %d %s", status, raw)
	}
	if added := body["added_keyword"].(string); len([]rune(added)) != 64 || added != strings.Repeat("长", 64) {
		t.Fatalf("added_keyword length = %d", len([]rune(added)))
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/tasks/DOESNOTEXIST/dismiss", map[string]any{}); status != http.StatusNotFound {
		t.Fatalf("dismiss missing status = %d", status)
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/tasks/"+task4.ID+"/dismiss", "bad-json"); status != http.StatusBadRequest {
		t.Fatalf("dismiss invalid json status = %d", status)
	}
}

func TestDismissConfigUpdateFailureKeepsTask(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	task := createTaskDirect(t, env, store.Task{
		Title: "配置写入失败任务", SourceType: "wechat", SourceTalker: testGroupA, SourceTalkerName: "项目群",
	})

	// A config manager whose target path is a directory makes saveAtomic's
	// rename fail, exercising the Config.Update error path.
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	failingMgr, err := config.NewManager(cfgPath)
	if err != nil {
		t.Fatalf("new failing config manager: %v", err)
	}
	if err := os.Mkdir(cfgPath, 0o700); err != nil {
		t.Fatal(err)
	}
	env.srv.opts.Config = failingMgr

	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss", map[string]any{
		"mute_chat": true, "noise_keyword": "拼多多",
	})
	if status != http.StatusInternalServerError || body["ok"] != false || !strings.Contains(string(raw), "save config failed") {
		t.Fatalf("dismiss config failure: %d %s", status, raw)
	}
	// Task must remain untouched and no SSE events may be emitted.
	got, gerr := env.st.GetTask(context.Background(), task.ID)
	if gerr != nil || got == nil || got.Title != "配置写入失败任务" {
		t.Fatalf("task deleted despite config update failure: task=%+v err=%v", got, gerr)
	}
	if cfg := failingMgr.Current(); len(cfg.IgnoreSessions) != 0 || len(cfg.NoiseKeywords) != 0 {
		t.Fatalf("failing config manager mutated: %+v", cfg)
	}
	for _, ev := range sse.snapshot() {
		if ev.name == "task.changed" || ev.name == "config.changed" {
			t.Fatalf("unexpected SSE event on failed dismiss: %+v", ev)
		}
	}
	if _, ok := sse.waitFor(120*time.Millisecond, func(ev sseEvent) bool {
		return ev.name == "task.changed" || ev.name == "config.changed"
	}); ok {
		t.Fatalf("unexpected delayed SSE event on failed dismiss: %+v", sse.snapshot())
	}
}

func TestRestoreTaskAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	orig := createTaskDirect(t, env, store.Task{
		Title:            "提交项目报告",
		Detail:           "周五前提交",
		Deadline:         "2026-12-25 18:00",
		Priority:         "high",
		SourceType:       "wechat",
		SourceAccount:    env.acc.Wxid,
		SourceTalker:     testFriendA,
		SourceTalkerName: "A联系人",
		SourceSeq:        42,
		SourceTime:       1798000000,
	})
	if status, _, _ := env.request(http.MethodDelete, "/v1/tasks/"+orig.ID, nil); status != http.StatusOK {
		t.Fatalf("delete before restore status = %d", status)
	}
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}

	status, raw, body := env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"id":               orig.ID,
		"title":            orig.Title,
		"detail":           orig.Detail,
		"deadline_raw":     orig.Deadline,
		"priority":         "high",
		"status":           "todo",
		"platform":         "macos",
		"source_type":      "wechat",
		"source_account":   env.acc.Wxid,
		"source_talker":    testFriendA,
		"source_chat_name": "A联系人",
		"source_sender":    "wxid_sender",
		"source_msg_seq":   42,
		"source_time":      int64(1798000000),
	})
	if status != http.StatusCreated || body["ok"] != true {
		t.Fatalf("restore: %d %s", status, raw)
	}
	restored := body["task"].(map[string]any)
	if restored["id"] != orig.ID || restored["title"] != orig.Title || restored["detail"] != orig.Detail ||
		restored["deadline_date"] != "2026-12-25" || restored["lead_days"].(float64) != 7 ||
		restored["source_talker"] != testFriendA || restored["source_talker_name"] != "A联系人" ||
		restored["source_seq"].(float64) != 42 || restored["source_time"].(float64) != 1798000000 ||
		restored["status"] != "todo" {
		t.Fatalf("restored task = %s", raw)
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "task.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "created" && m["restored"] == true && m["task"] != nil
	}); !ok {
		t.Fatalf("missing restored SSE event: %+v", sse.snapshot())
	}

	// ID conflict falls back to a fresh ULID.
	existing, err := env.st.CreateTask(context.Background(), store.Task{
		ID: "fixed-restore-id", Title: "占用ID", Status: "todo", Priority: "normal",
		Platform: "macos", SourceType: "manual", CreatedAt: env.now.Unix(), UpdatedAt: env.now.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"id": existing.ID, "title": "冲突恢复",
	})
	if status != http.StatusCreated {
		t.Fatalf("restore conflict: %d %s", status, raw)
	}
	conflict := body["task"].(map[string]any)
	if conflict["id"] == existing.ID || len(conflict["id"].(string)) < 20 {
		t.Fatalf("conflict restore did not allocate new ULID: %v", conflict["id"])
	}

	// Missing ID allocates ULID; done status sets completed_at; aliases work.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"title": "已完成恢复", "status": "done", "deadline": "2026-12-30",
		"source_talker_name": "B联系人", "source_seq": 7,
	})
	if status != http.StatusCreated {
		t.Fatalf("restore done: %d %s", status, raw)
	}
	done := body["task"].(map[string]any)
	if done["id"] == "" || done["status"] != "done" || done["completed_at"].(float64) <= 0 ||
		done["source_talker_name"] != "B联系人" || done["source_seq"].(float64) != 7 {
		t.Fatalf("restored done task = %s", raw)
	}

	// Validation.
	for _, payload := range []map[string]any{
		{"title": "  "},
		{"title": "x", "status": "bogus"},
		{"title": "x", "source_msg_seq": -1},
	} {
		if status, raw, _ := env.request(http.MethodPost, "/v1/tasks/restore", payload); status != http.StatusBadRequest {
			t.Fatalf("restore invalid %v: %d %s", payload, status, raw)
		}
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/tasks/restore", "bad"); status != http.StatusBadRequest {
		t.Fatalf("restore bad json status = %d", status)
	}
}

func TestTasksDigestAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	now := env.now // 2026-12-23 10:00 +08:00
	createTaskDirect(t, env, store.Task{
		Title: "逾期提交报告", Deadline: "2026-12-22 18:00", Priority: "high",
		SourceTalkerName: "项目群", Detail: "原始聊天正文SECRET_BODY_MUST_NOT_APPEAR",
	})
	createTaskDirect(t, env, store.Task{
		Title: "今天提交材料", Deadline: "2026-12-23 18:00", Priority: "normal",
		SourceTalkerName: "A联系人",
	})
	createTaskDirect(t, env, store.Task{
		Title: "两天后提交任务", Deadline: "2026-12-25 18:00", Priority: "high",
	})
	createTaskDirect(t, env, store.Task{
		Title: "项目答辩", Deadline: "2026-12-29 18:00", Priority: "normal",
	})
	createTaskDirect(t, env, store.Task{
		Title: "远期规划", Deadline: "2027-01-15 10:00", Priority: "normal",
	})
	createTaskDirect(t, env, store.Task{Title: "无期限任务", Priority: "low"})
	createTaskDirect(t, env, store.Task{
		Title: "跟进 sk-live-secret123456 事项", Deadline: "2027-02-01", Priority: "normal",
	})
	createTaskDirect(t, env, store.Task{
		Title: "今日完成事项", Status: "done", SourceTalkerName: "项目群",
		CompletedAt: now.Unix(),
	})
	old := now.AddDate(0, 0, -2)
	if _, err := env.st.CreateTask(context.Background(), store.Task{
		Title: "历史完成事项", Status: "done", Priority: "normal", Platform: "macos",
		SourceType: "manual", CreatedAt: old.Unix(), UpdatedAt: old.Unix(), CompletedAt: old.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	status, raw, body := env.request(http.MethodGet, "/v1/tasks/digest", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("digest: %d %s", status, raw)
	}
	if body["generated_at"] != now.Format(time.RFC3339) {
		t.Fatalf("generated_at = %v, want %v", body["generated_at"], now.Format(time.RFC3339))
	}
	counts, ok := body["counts"].(map[string]any)
	if !ok {
		t.Fatalf("counts missing: %s", raw)
	}
	wantCounts := map[string]float64{"overdue": 1, "today": 1, "upcoming": 2, "later": 3, "done_today": 1}
	for k, want := range wantCounts {
		if counts[k] != want {
			t.Fatalf("counts[%s] = %v, want %v (all=%v)", k, counts[k], want, counts)
		}
	}
	md, _ := body["markdown"].(string)
	if md == "" {
		t.Fatal("markdown empty")
	}
	for _, heading := range []string{"# 待办摘要（2026-12-23）", "## 已逾期（1）", "## 今天截止（1）", "## 即将到期（2）", "## 稍后（3）", "## 今日完成（1）"} {
		if !strings.Contains(md, heading) {
			t.Fatalf("markdown missing heading %q:\n%s", heading, md)
		}
	}
	for _, want := range []string{
		"逾期提交报告", "[高]", "项目群", "截止：2026-12-22 18:00",
		"今天提交材料", "A联系人", "两天后提交任务", "项目答辩", "远期规划", "无期限任务",
		"今日完成事项", "跟进 sk-[REDACTED] 事项",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown missing %q:\n%s", want, md)
		}
	}
	for _, forbidden := range []string{"sk-live-secret123456", "SECRET_BODY_MUST_NOT_APPEAR", "历史完成事项", "原始聊天正文"} {
		if strings.Contains(md, forbidden) || strings.Contains(string(raw), forbidden) {
			t.Fatalf("digest leaked forbidden text %q: %s", forbidden, raw)
		}
	}
	if strings.Contains(string(raw), "sk-live-secret123456") {
		t.Fatalf("digest response leaked raw secret: %s", raw)
	}

	// Empty digest still returns valid structure.
	env2 := newTestEnv(t, envOptions{noLLM: true})
	status, raw, body = env2.request(http.MethodGet, "/v1/tasks/digest", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("empty digest: %d %s", status, raw)
	}
	for k, key := range map[string]string{"overdue": "overdue", "today": "today", "upcoming": "upcoming", "later": "later", "done_today": "done_today"} {
		if body["counts"].(map[string]any)[key].(float64) != 0 {
			t.Fatalf("empty digest count %s = %v", k, body["counts"].(map[string]any)[key])
		}
	}
	if md, _ := body["markdown"].(string); !strings.Contains(md, "> 待办 0 · 今日完成 0") || !strings.Contains(md, "暂无待办事项") {
		t.Fatalf("empty digest markdown = %q", md)
	}
	// Ensure config file / snapshots untouched by digest tests.
	if _, err := os.Stat(env.home.SnapshotRoot); err != nil {
		t.Fatal(err)
	}
}

func TestTasksDigestMoreThan200ActiveTasks(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	const total = 201
	for i := 0; i < total; i++ {
		status := "todo"
		if i == total-1 {
			status = "doing"
		}
		createTaskDirect(t, env, store.Task{
			Title:  fmt.Sprintf("批量待办 %03d", i+1),
			Status: status,
		})
	}

	status, raw, body := env.request(http.MethodGet, "/v1/tasks/digest", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("digest: %d %s", status, raw)
	}
	counts, ok := body["counts"].(map[string]any)
	if !ok {
		t.Fatalf("digest counts missing: %s", raw)
	}
	if counts["later"].(float64) != total {
		t.Fatalf("later = %v, want %d (counts=%v)", counts["later"], total, counts)
	}
	for _, key := range []string{"overdue", "today", "upcoming", "done_today"} {
		if counts[key].(float64) != 0 {
			t.Fatalf("counts[%s] = %v, want 0 (counts=%v)", key, counts[key], counts)
		}
	}
	md, _ := body["markdown"].(string)
	if !strings.Contains(md, fmt.Sprintf("## 稍后（%d）", total)) {
		t.Fatalf("markdown missing full later count %d:\n%s", total, md)
	}
}

func TestTasksDigestDoneTodayConservation(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	now := env.now
	old := now.AddDate(0, 0, -2)

	// Use a store with a clock aligned to the server clock so PATCH updates
	// deterministically land on env.now's local date.
	fixedStore, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "digest-fixed.db"), store.Options{
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("open fixed store: %v", err)
	}
	t.Cleanup(func() { _ = fixedStore.Close() })
	env.srv.opts.Store = fixedStore

	digest := func() (map[string]any, string) {
		t.Helper()
		status, raw, body := env.request(http.MethodGet, "/v1/tasks/digest", nil)
		if status != http.StatusOK || body["ok"] != true {
			t.Fatalf("digest: %d %s", status, raw)
		}
		counts, ok := body["counts"].(map[string]any)
		if !ok {
			t.Fatalf("digest counts missing: %s", raw)
		}
		md, _ := body["markdown"].(string)
		return counts, md
	}

	edited, err := fixedStore.CreateTask(context.Background(), store.Task{
		Title: "历史完成事项（今日编辑）", Status: "done", Priority: "normal", Platform: "macos",
		SourceType: "manual", CreatedAt: old.Unix(), UpdatedAt: old.Unix(), CompletedAt: old.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := fixedStore.CreateTask(context.Background(), store.Task{
		Title: "历史完成事项（再次完成）", Status: "done", Priority: "normal", Platform: "macos",
		SourceType: "manual", CreatedAt: old.Unix(), UpdatedAt: old.Unix(), CompletedAt: old.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Editing an old completed task today must not move its completion date.
	status, raw, body := env.request(http.MethodPatch, "/v1/tasks/"+edited.ID, map[string]any{
		"title": "历史完成事项（今日编辑）修订",
	})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("edit old completed: %d %s", status, raw)
	}
	updatedTask := body["task"].(map[string]any)
	if updatedTask["completed_at"].(float64) != float64(old.Unix()) {
		t.Fatalf("edit changed completed_at = %v, want %d", updatedTask["completed_at"], old.Unix())
	}
	if updatedTask["updated_at"].(float64) != float64(now.Unix()) {
		t.Fatalf("edit updated_at = %v, want %d", updatedTask["updated_at"], now.Unix())
	}
	counts, md := digest()
	if counts["done_today"].(float64) != 0 || strings.Contains(md, "历史完成事项（今日编辑）修订") {
		t.Fatalf("edited old completed task inflated done_today: counts=%v md=\n%s", counts, md)
	}

	// 2. Restoring a completed task with an old completed_at must keep that date.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"title": "恢复的历史完成事项", "status": "done", "created_at": old.Unix(), "completed_at": old.Unix(),
	})
	if status != http.StatusCreated || body["ok"] != true {
		t.Fatalf("restore old completed: %d %s", status, raw)
	}
	restored := body["task"].(map[string]any)
	if restored["completed_at"].(float64) != float64(old.Unix()) ||
		restored["updated_at"].(float64) != float64(now.Unix()) {
		t.Fatalf("restore timestamps = completed:%v updated:%v", restored["completed_at"], restored["updated_at"])
	}
	counts, md = digest()
	if counts["done_today"].(float64) != 0 || strings.Contains(md, "恢复的历史完成事项") {
		t.Fatalf("restored old completed task inflated done_today: counts=%v md=\n%s", counts, md)
	}

	// 3. Repeat completion of an old done task preserves original CompletedAt.
	status, raw, body = env.request(http.MethodPatch, "/v1/tasks/"+repeated.ID, map[string]any{"status": "done"})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("repeat complete: %d %s", status, raw)
	}
	repeatedTask := body["task"].(map[string]any)
	if repeatedTask["completed_at"].(float64) != float64(old.Unix()) {
		t.Fatalf("repeat completion changed completed_at = %v, want %d", repeatedTask["completed_at"], old.Unix())
	}
	counts, md = digest()
	if counts["done_today"].(float64) != 0 || strings.Contains(md, "历史完成事项（再次完成）") {
		t.Fatalf("repeat completion inflated done_today: counts=%v md=\n%s", counts, md)
	}

	// Bulk repeat completion preserves CompletedAt as well.
	secondOld, err := fixedStore.CreateTask(context.Background(), store.Task{
		Title: "历史完成事项（批量再次完成）", Status: "done", Priority: "normal", Platform: "macos",
		SourceType: "manual", CreatedAt: old.Unix(), UpdatedAt: old.Unix(), CompletedAt: old.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{
		"ids": []string{secondOld.ID}, "action": "done",
	})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("bulk repeat complete: %d %s", status, raw)
	}
	afterBulk, err := fixedStore.GetTask(context.Background(), secondOld.ID)
	if err != nil || afterBulk.CompletedAt != old.Unix() || afterBulk.UpdatedAt != now.Unix() {
		t.Fatalf("bulk repeat completion timestamps = %+v err=%v", afterBulk, err)
	}
	counts, md = digest()
	if counts["done_today"].(float64) != 0 || strings.Contains(md, "历史完成事项（批量再次完成）") {
		t.Fatalf("bulk repeat completion inflated done_today: counts=%v md=\n%s", counts, md)
	}

	// Positive control: a task actually completed today is counted exactly once.
	if _, err := fixedStore.CreateTask(context.Background(), store.Task{
		Title: "今日真正完成事项", Status: "done", Priority: "normal", Platform: "macos",
		SourceType: "manual", CreatedAt: now.Unix(), UpdatedAt: now.Unix(), CompletedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	counts, md = digest()
	if counts["done_today"].(float64) != 1 || !strings.Contains(md, "## 今日完成（1）") ||
		!strings.Contains(md, "今日真正完成事项") {
		t.Fatalf("today completed task not counted: counts=%v md=\n%s", counts, md)
	}
	for _, stale := range []string{
		"历史完成事项（今日编辑）修订",
		"恢复的历史完成事项",
		"历史完成事项（再次完成）",
		"历史完成事项（批量再次完成）",
	} {
		if strings.Contains(md, stale) {
			t.Fatalf("digest listed stale completed task %q in done_today:\n%s", stale, md)
		}
	}
}

func TestBuildTaskDigestLegacyZeroCompletedAtFallback(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	old := now.AddDate(0, 0, -2)
	tasks := []store.Task{
		{
			ID: "legacy-zero-completed", Title: "旧数据今日完成", Status: "done", Priority: "normal",
			Platform: "macos", SourceType: "manual",
			CreatedAt: now.Unix(), UpdatedAt: now.Unix(), CompletedAt: 0,
		},
		{
			ID: "old-completed-edited-today", Title: "旧完成今日被编辑", Status: "done", Priority: "normal",
			Platform: "macos", SourceType: "manual",
			CreatedAt: old.Unix(), UpdatedAt: now.Unix(), CompletedAt: old.Unix(),
		},
		{
			ID: "old-completed-stale", Title: "旧完成未编辑", Status: "done", Priority: "normal",
			Platform: "macos", SourceType: "manual",
			CreatedAt: old.Unix(), UpdatedAt: old.Unix(), CompletedAt: old.Unix(),
		},
	}
	digest := buildTaskDigest(tasks, now)
	if digest.Counts.DoneToday != 1 {
		t.Fatalf("done_today = %d, want 1", digest.Counts.DoneToday)
	}
	if !strings.Contains(digest.Markdown, "## 今日完成（1）") || !strings.Contains(digest.Markdown, "旧数据今日完成") {
		t.Fatalf("legacy zero-CompletedAt task missing from done_today:\n%s", digest.Markdown)
	}
	for _, stale := range []string{"旧完成今日被编辑", "旧完成未编辑"} {
		if strings.Contains(digest.Markdown, stale) {
			t.Fatalf("stale done task %q leaked into done_today:\n%s", stale, digest.Markdown)
		}
	}
}
