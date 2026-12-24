package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
)

func TestV17ConfigSelfRoleProfileAndQuietHours(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	status, raw, body := env.request(http.MethodGet, "/v1/config", nil)
	if status != http.StatusOK || body["self_role_profile"] != "" {
		t.Fatalf("initial config: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"self_role_profile": " 示例集团 运维负责人\n\t负责堡垒机续期  ",
	})
	if status != http.StatusOK || body["self_role_profile"] != "示例集团 运维负责人 负责堡垒机续期" {
		t.Fatalf("put profile: %d %s", status, raw)
	}
	if env.cfgMgr.Current().SelfRoleProfile != "示例集团 运维负责人 负责堡垒机续期" {
		t.Fatalf("persisted profile = %q", env.cfgMgr.Current().SelfRoleProfile)
	}
	// Omitted in PUT keeps the existing value.
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{"lookback_hours": 4})
	if status != http.StatusOK || body["self_role_profile"] != "示例集团 运维负责人 负责堡垒机续期" {
		t.Fatalf("put omit profile: %d %s", status, raw)
	}
	// Overlong profile is rejected atomically and keeps prior value.
	long := make([]rune, config.MaxSelfRoleProfileRunes+1)
	for i := range long {
		long[i] = '角'
	}
	status, raw, _ = env.request(http.MethodPut, "/v1/config", map[string]any{"self_role_profile": string(long), "lookback_hours": 9})
	if status != http.StatusBadRequest {
		t.Fatalf("overlong profile status = %d %s", status, raw)
	}
	if env.cfgMgr.Current().LookbackHours != 4 || env.cfgMgr.Current().SelfRoleProfile != "示例集团 运维负责人 负责堡垒机续期" {
		t.Fatalf("rejected profile mutated config: %+v", env.cfgMgr.Current())
	}
	// Empty string clears.
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{"self_role_profile": ""})
	if status != http.StatusOK || body["self_role_profile"] != "" {
		t.Fatalf("clear profile: %d %s", status, raw)
	}

	// #38: non-zero minutes rejected, not truncated.
	for _, payload := range []map[string]any{
		{"quiet_hours_start": "22:30"},
		{"quiet_hours_end": "6:15"},
		{"quiet_hours_start": "23:59:00"},
	} {
		status, raw, _ = env.request(http.MethodPut, "/v1/config", payload)
		if status != http.StatusBadRequest {
			t.Fatalf("quiet hours payload %v status = %d %s, want 400", payload, status, raw)
		}
	}
	if env.cfgMgr.Current().QuietHoursStart != 23 || env.cfgMgr.Current().QuietHoursEnd != 6 {
		t.Fatalf("rejected quiet hours mutated config: %+v", env.cfgMgr.Current())
	}
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"quiet_hours_start": "22:00",
		"quiet_hours_end":   "6:00",
	})
	if status != http.StatusOK || body["quiet_hours_start"].(float64) != 22 || body["quiet_hours_end"].(float64) != 6 {
		t.Fatalf("whole hour strings: %d %s", status, raw)
	}
}

func taskListFromBody(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, _ := body["tasks"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("task item type %T", item)
		}
		out = append(out, m)
	}
	return out
}

func TestV17TaskListSourceTypePaginationDoneTotalAndBulkIDs(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})

	// Pagination default 200 and max 1000.
	manualIDs := make([]string, 0, 205)
	for i := 0; i < 205; i++ {
		created := createTaskDirect(t, env, store.Task{
			Title:      fmt.Sprintf("手动任务-%03d", i),
			SourceType: "manual",
		})
		manualIDs = append(manualIDs, created.ID)
	}
	// WeChat tasks: 2 open + 1 done.
	w1 := createTaskDirect(t, env, store.Task{Title: "微信任务A", SourceType: "wechat", SourceTalker: "talkerA"})
	createTaskDirect(t, env, store.Task{Title: "微信任务B", SourceType: "wechat", SourceTalker: "talkerB"})
	w3 := createTaskDirect(t, env, store.Task{Title: "微信任务C", SourceType: "wechat", SourceTalker: "talkerC"})
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{"ids": []string{w3.ID}, "action": "done"})
	if status != http.StatusOK {
		t.Fatalf("mark wechat done: %d %s", status, raw)
	}

	status, raw, body = env.request(http.MethodGet, "/v1/tasks", nil)
	if status != http.StatusOK {
		t.Fatalf("list default: %d %s", status, raw)
	}
	if len(taskListFromBody(t, body)) != 200 || body["total"].(float64) != 208 || body["done_total"].(float64) != 1 {
		t.Fatalf("list default totals: count=%d total=%v done_total=%v", len(taskListFromBody(t, body)), body["total"], body["done_total"])
	}

	status, raw, body = env.request(http.MethodGet, "/v1/tasks?source_type=wechat&limit=10", nil)
	if status != http.StatusOK {
		t.Fatalf("list wechat: %d %s", status, raw)
	}
	wechatTasks := taskListFromBody(t, body)
	if len(wechatTasks) != 3 || body["total"].(float64) != 3 || body["done_total"].(float64) != 1 {
		t.Fatalf("wechat list: count=%d total=%v done_total=%v", len(wechatTasks), body["total"], body["done_total"])
	}
	for _, task := range wechatTasks {
		if task["source_type"] != "wechat" {
			t.Fatalf("source_type filter leaked task: %+v", task)
		}
	}

	status, raw, body = env.request(http.MethodGet, "/v1/tasks?source_type=manual&limit=2&offset=1", nil)
	if status != http.StatusOK {
		t.Fatalf("list manual paged: %d %s", status, raw)
	}
	if len(taskListFromBody(t, body)) != 2 || body["total"].(float64) != 205 || body["done_total"].(float64) != 1 {
		t.Fatalf("manual paged: count=%d total=%v done_total=%v", len(taskListFromBody(t, body)), body["total"], body["done_total"])
	}

	status, _, body = env.request(http.MethodGet, "/v1/tasks?limit=5000", nil)
	if status != http.StatusOK || len(taskListFromBody(t, body)) != 208 {
		t.Fatalf("limit clamp: status=%d count=%d", status, len(taskListFromBody(t, body)))
	}
	for _, path := range []string{
		"/v1/tasks?source_type=unknown",
		"/v1/tasks?limit=-1",
		"/v1/tasks?offset=-1",
	} {
		if status, raw, _ := env.request(http.MethodGet, path, nil); status != http.StatusBadRequest {
			t.Fatalf("GET %s status = %d %s, want 400", path, status, raw)
		}
	}

	// Bulk reports affected_ids for actually modified rows only.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{
		"ids": []string{w1.ID, "missing-id", w1.ID}, "action": "done",
	})
	if status != http.StatusOK || body["affected"].(float64) != 1 {
		t.Fatalf("bulk done: %d %s", status, raw)
	}
	affectedIDs, _ := body["affected_ids"].([]any)
	if len(affectedIDs) != 1 || affectedIDs[0] != w1.ID {
		t.Fatalf("bulk done affected_ids = %v", body["affected_ids"])
	}
	// Missing-only IDs yield an empty affected_ids slice (not absent).
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{"ids": []string{"missing-id"}, "action": "done"})
	if status != http.StatusOK || body["affected"].(float64) != 0 {
		t.Fatalf("bulk missing only: %d %s", status, raw)
	}
	if ids, ok := body["affected_ids"].([]any); !ok || len(ids) != 0 {
		t.Fatalf("missing-only affected_ids = %#v", body["affected_ids"])
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/bulk", map[string]any{"ids": []string{w1.ID, "missing-id"}, "action": "delete"})
	if status != http.StatusOK || body["affected"].(float64) != 1 {
		t.Fatalf("bulk delete: %d %s", status, raw)
	}
	ids, _ := body["affected_ids"].([]any)
	if len(ids) != 1 || ids[0] != w1.ID {
		t.Fatalf("bulk delete affected_ids = %v", body["affected_ids"])
	}
}

func TestV17RestorePreservesTimestampsSourceAndDeadlineDate(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	loc := time.FixedZone("CST", 8*3600)
	created := time.Date(2026, 12, 20, 10, 0, 0, 0, loc).Unix()
	completed := time.Date(2026, 12, 22, 18, 0, 0, 0, loc).Unix()

	status, raw, body := env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"title":            "续期堡垒机维保",
		"status":           "done",
		"deadline":         "明天 10:00",
		"source_type":      "wechat",
		"source_account":   "acct_restore",
		"source_talker":    "talkerX",
		"source_chat_name": "港务群",
		"created_at":       created,
		"completed_at":     completed,
	})
	if status != http.StatusCreated {
		t.Fatalf("restore: %d %s", status, raw)
	}
	task, _ := body["task"].(map[string]any)
	if task["created_at"].(float64) != float64(created) || task["completed_at"].(float64) != float64(completed) ||
		task["source_account"] != "acct_restore" || task["deadline_date"] != "2026-12-21" {
		t.Fatalf("restored task timestamps/source/deadline = %s", raw)
	}

	// Explicit deadline_date is preserved even when the raw deadline text is
	// relative to the supplied created_at.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"title":         "显式截止日期",
		"deadline":      "明天",
		"deadline_date": "2027-01-05",
		"created_at":    created,
	})
	if status != http.StatusCreated {
		t.Fatalf("restore explicit date: %d %s", status, raw)
	}
	task, _ = body["task"].(map[string]any)
	if task["deadline_date"] != "2027-01-05" || task["created_at"].(float64) != float64(created) {
		t.Fatalf("explicit deadline_date override = %s", raw)
	}

	// Completed timestamp without explicit status restores as a done snapshot.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"title": "完成态推断", "created_at": created, "completed_at": completed,
	})
	if status != http.StatusCreated {
		t.Fatalf("restore inferred done: %d %s", status, raw)
	}
	task, _ = body["task"].(map[string]any)
	if task["status"] != "done" || task["completed_at"].(float64) != float64(completed) {
		t.Fatalf("completed_at not preserved with inferred done: %s", raw)
	}

	for _, payload := range []map[string]any{
		{"title": "x", "created_at": -1},
		{"title": "x", "completed_at": -1},
	} {
		if status, raw, _ := env.request(http.MethodPost, "/v1/tasks/restore", payload); status != http.StatusBadRequest {
			t.Fatalf("negative restore %v: %d %s", payload, status, raw)
		}
	}
}

func TestV17UpdateTaskRelativeDeadlineEditTimeAndClear(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	loc := time.FixedZone("CST", 8*3600)
	oldCreated := time.Date(2026, 12, 18, 10, 0, 0, 0, loc).Unix()
	// Create via restore with an old created_at, then update relative deadline
	// against edit time (env.now = 2026-12-23 10:00 CST) -> 2026-12-24.
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"title":      "明天提交周报",
		"detail":     "明天之前完成",
		"created_at": oldCreated,
	})
	if status != http.StatusCreated {
		t.Fatalf("seed restore: %d %s", status, raw)
	}
	id := body["task"].(map[string]any)["id"].(string)

	status, raw, body = env.request(http.MethodPatch, "/v1/tasks/"+id, map[string]any{"deadline": "明天 10:00"})
	if status != http.StatusOK {
		t.Fatalf("patch relative deadline: %d %s", status, raw)
	}
	task := body["task"].(map[string]any)
	if task["deadline_date"] != "2026-12-24" || task["created_at"].(float64) != float64(oldCreated) {
		t.Fatalf("relative deadline not anchored to edit time: %s", raw)
	}

	// Explicit deadline "" clears derived metadata without re-inferring 明天
	// from the existing title/detail, even when title is edited in same PATCH.
	status, raw, body = env.request(http.MethodPatch, "/v1/tasks/"+id, map[string]any{
		"deadline": "",
		"title":    "明天提交新周报",
	})
	if status != http.StatusOK {
		t.Fatalf("clear deadline: %d %s", status, raw)
	}
	task = body["task"].(map[string]any)
	if task["deadline"] != "" {
		t.Fatalf("explicit clear left deadline: %s", raw)
	}
	cleared, err := env.st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Deadline != "" || cleared.DeadlineAt != 0 || cleared.DeadlineDate != "" ||
		cleared.DeadlineTime != "" || cleared.LeadDays != 0 || cleared.LeadCategory != "none" ||
		cleared.EarlyStartDate != "" {
		t.Fatalf("explicit clear left derived deadline fields: %+v", cleared)
	}
	// status/priority updates after clear still work.
	status, _, _ = env.request(http.MethodPatch, "/v1/tasks/"+id, map[string]any{"status": "done"})
	if status != http.StatusOK {
		t.Fatalf("patch status after clear = %d", status)
	}
}

type v17FailSecrets struct {
	*secrets.MemoryStore
	mu        sync.Mutex
	failSave  bool
	saveCalls int
}

func (s *v17FailSecrets) SaveLLMAPIKey(ctx context.Context, key string) error {
	s.mu.Lock()
	s.saveCalls++
	fail := s.failSave
	s.mu.Unlock()
	if fail {
		return errors.New("keychain unavailable")
	}
	return s.MemoryStore.SaveLLMAPIKey(ctx, key)
}

func (s *v17FailSecrets) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveCalls
}

func TestV17PutConfigKeychainBeforeConfigAndRollbackSafety(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	failSec := &v17FailSecrets{MemoryStore: env.mem, failSave: true}

	// Build a second server on a fresh socket sharing the same config/store.
	dir, err := os.MkdirTemp("", "wxfail-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := dir + "/core.sock"
	hub := NewHub()
	srv, err := NewServer(Options{
		SocketPath:   sock,
		Store:        env.st,
		Orchestrator: env.orch,
		WeChat:       env.svc,
		Secrets:      failSec,
		Config:       env.cfgMgr,
		Events:       hub,
		Version:      "test-version",
		Now:          func() time.Time { return env.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatal(err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		select {
		case <-serveErr:
		case <-time.After(3 * time.Second):
		}
	})
	req := func(method, path string, payload any) (int, map[string]any) {
		t.Helper()
		var data []byte
		if payload != nil {
			data, _ = json.Marshal(payload)
		}
		r, err := http.NewRequest(method, "http://unix"+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		resp, err := unixClient(sock, 5*time.Second).Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var parsed map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&parsed)
		return resp.StatusCode, parsed
	}

	before := env.cfgMgr.Current()
	if before.LLMBackend != "openai_compatible" {
		t.Fatalf("unexpected initial backend %q", before.LLMBackend)
	}
	// Invalid config must be rejected BEFORE touching Keychain.
	status, _ := req(http.MethodPut, "/v1/config", map[string]any{
		"llm_backend": "deepseek", "llm_api_key": "sk-should-not-save", "lookback_hours": 0,
	})
	if status != http.StatusBadRequest || failSec.calls() != 0 {
		t.Fatalf("invalid config: status=%d keychain calls=%d", status, failSec.calls())
	}
	// Keychain failure must not persist the provider/config switch.
	status, _ = req(http.MethodPut, "/v1/config", map[string]any{
		"llm_backend": "deepseek", "llm_api_key": "sk-should-not-save", "lookback_hours": 5,
	})
	if status != http.StatusInternalServerError {
		t.Fatalf("keychain failure status = %d, want 500", status)
	}
	after := env.cfgMgr.Current()
	if after.LLMBackend != before.LLMBackend || after.LookbackHours != before.LookbackHours {
		t.Fatalf("config mutated despite keychain failure: before=%+v after=%+v", before, after)
	}
	key, err := env.mem.GetLLMAPIKey(context.Background())
	if err != nil || key != "sk-secret-e2e-key-4321" {
		t.Fatalf("api key mutated on failure: %q %v", key, err)
	}

	// Once Keychain works, the update succeeds and saves both.
	failSec.mu.Lock()
	failSec.failSave = false
	failSec.mu.Unlock()
	status, _ = req(http.MethodPut, "/v1/config", map[string]any{
		"llm_backend": "deepseek", "llm_api_key": "sk-new-key", "lookback_hours": 5,
	})
	if status != http.StatusOK {
		t.Fatalf("successful config put status = %d", status)
	}
	if env.cfgMgr.Current().LLMBackend != "deepseek" || env.cfgMgr.Current().LookbackHours != 5 {
		t.Fatalf("successful config not persisted: %+v", env.cfgMgr.Current())
	}
	key, _ = env.mem.GetLLMAPIKey(context.Background())
	if key != "sk-new-key" {
		t.Fatalf("new key not saved")
	}
}
