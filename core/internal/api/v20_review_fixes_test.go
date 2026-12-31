package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/store"
)

type v20AsyncResp struct {
	status int
	raw    []byte
	body   map[string]any
}

func v20AsyncRequest(client *http.Client, method, path string, body any) <-chan v20AsyncResp {
	ch := make(chan v20AsyncResp, 1)
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	go func() {
		req, err := http.NewRequest(method, "http://unix"+path, reader)
		if err != nil {
			ch <- v20AsyncResp{status: -1, raw: []byte(err.Error())}
			return
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			ch <- v20AsyncResp{status: -1, raw: []byte(err.Error())}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var parsed map[string]any
		if len(raw) > 0 && raw[0] == '{' {
			_ = json.Unmarshal(raw, &parsed)
		}
		ch <- v20AsyncResp{status: resp.StatusCode, raw: raw, body: parsed}
	}()
	return ch
}

func TestV20ReviewFeedbackAccountNeverFallsBackToLargestWeChatDB(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	if _, err := env.cfgMgr.Update(func(c *config.Config) error {
		c.WeChatAccount = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/v1/dismiss-feedback", nil},
		{http.MethodGet, "/v1/tasks/" + task.ID + "/dismiss-context", nil},
		{http.MethodPost, "/v1/tasks/" + task.ID + "/dismiss-with-feedback", map[string]any{
			"request_id": "req-no-config-acct", "expected_task_revision": v20TaskRevFromAPIRaw(t, env, task.ID),
			"reason": "无配置账号", "context_mode": "fresh",
		}},
	} {
		status, raw, body := env.request(tc.method, tc.path, tc.body)
		if status != http.StatusBadRequest || body["code"] != "ACCOUNT_UNAVAILABLE" {
			t.Fatalf("no-config-account %s %s: %d %s", tc.method, tc.path, status, raw)
		}
	}
	if _, err := env.st.GetTask(context.Background(), task.ID); err != nil {
		t.Fatalf("no-account request mutated task: %v", err)
	}
}

func v20TaskRevFromAPIRaw(t *testing.T, env *testEnv, id string) string {
	t.Helper()
	task, err := env.st.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return store.ComputeTaskRevision(*task)
}

func TestV20ReviewDismissRechecksAccountAfterTaskLock(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)

	unlock := env.srv.taskLocks.lock(task.ID)
	body := map[string]any{
		"request_id": "req-lock-acct", "expected_task_revision": rev,
		"reason": "锁等待切号", "context_mode": "fresh",
		"mute_chat": true, "noise_keyword": "old-account-keyword",
	}
	respCh := v20AsyncRequest(env.client, http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", body)
	time.Sleep(120 * time.Millisecond)
	if _, err := env.cfgMgr.Update(func(c *config.Config) error {
		c.WeChatAccount = "wxid_switched_during_lock"
		return nil
	}); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	res := <-respCh
	if res.status != http.StatusConflict || res.body["code"] != "ACCOUNT_CHANGED" {
		t.Fatalf("account switch during task lock: %d %s", res.status, res.raw)
	}
	if _, err := env.st.GetTask(context.Background(), task.ID); err != nil {
		t.Fatalf("old-account task was deleted after lock wait: %v", err)
	}
	cfg := env.cfgMgr.Current()
	if len(cfg.IgnoreSessions) != 0 || len(cfg.NoiseKeywords) != 0 {
		t.Fatalf("old-account config write leaked after lock wait: %+v", cfg)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback`); n != 0 {
		t.Fatalf("old-account feedback rows = %d", n)
	}
}

func TestV20ReviewTaskRevisionComputedBeforeEnrich(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)
	task := createTaskDirect(t, env, store.Task{
		Title: "旧日期任务", Detail: "详情", Status: "todo", Priority: "normal", Platform: "macos",
		SourceType: "wechat", SourceAccount: env.acc.Wxid, SourceTalker: testGroupA, SourceTalkerName: "项目群",
		SourceSeq: 1, SourceTime: v20GroupAnchorTime(env),
		OriginSourceSeq: 1, OriginSourceTime: v20GroupAnchorTime(env),
		Deadline: "明天",
	})
	// Simulate an old persisted row carrying relative deadline text without
	// derived deadline columns. List/Enrich must not change its revision.
	v20ExecSQL(t, env,
		`UPDATE tasks SET deadline_date = '', deadline_time = '', deadline_at = 0, lead_days = 0, lead_category = '', early_start_date = '' WHERE id = ?`,
		task.ID)
	raw, err := env.st.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	expectedRev := store.ComputeTaskRevision(*raw)
	if expectedRev == "" {
		t.Fatal("empty revision")
	}
	status, listRaw, list := env.request(http.MethodGet, "/v1/tasks", nil)
	if status != http.StatusOK {
		t.Fatalf("list tasks: %d %s", status, listRaw)
	}
	var listRev string
	for _, rawTask := range list["tasks"].([]any) {
		m := rawTask.(map[string]any)
		if m["id"] == task.ID {
			listRev, _ = m["task_revision"].(string)
			if m["deadline_date"] == "" {
				t.Fatalf("old-date task was not enriched in list: %v", m)
			}
		}
	}
	if listRev != expectedRev {
		t.Fatalf("list revision = %q want pre-Enrich %q", listRev, expectedRev)
	}
	status, ctxRaw, preview := env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/dismiss-context", nil)
	if status != http.StatusOK || preview["task_revision"] != expectedRev {
		t.Fatalf("preview revision mismatch: %d %s", status, ctxRaw)
	}
	status, dismissRaw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-old-date", "expected_task_revision": listRev,
		"reason": "旧日期修订", "context_mode": "fresh",
	})
	if status != http.StatusOK || body["operation_state"] != "committed" {
		t.Fatalf("dismiss with pre-Enrich revision: %d %s", status, dismissRaw)
	}
}

func TestV20ReviewRestoreConsumedRequestIDNeverCreatesSecondTask(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	body := map[string]any{
		"request_id": "restore-consumed-1",
		"id":         "restored-fixed-id",
		"title":      "已消费恢复请求", "status": "todo", "priority": "normal",
		"platform": "wechat", "source_type": "wechat", "source_account": env.acc.Wxid,
		"source_talker": testGroupA, "source_talker_name": "项目群",
	}
	status, raw, resp := env.request(http.MethodPost, "/v1/tasks/restore", body)
	if status != http.StatusCreated {
		t.Fatalf("restore: %d %s", status, raw)
	}
	createdID, _ := resp["task"].(map[string]any)["id"].(string)
	if createdID == "" {
		t.Fatalf("restore missing id: %s", raw)
	}
	status, raw, _ = env.request(http.MethodDelete, "/v1/tasks/"+createdID, nil)
	if status != http.StatusOK {
		t.Fatalf("delete restored task: %d %s", status, raw)
	}
	status, raw, bodyResp := env.request(http.MethodPost, "/v1/tasks/restore", body)
	if status != http.StatusConflict || bodyResp["code"] != "RESTORE_REQUEST_CONSUMED" {
		t.Fatalf("replay after deletion: %d %s", status, raw)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM tasks WHERE title = ?`, "已消费恢复请求"); n != 0 {
		t.Fatalf("replay created duplicate task rows: %d", n)
	}
}

func TestV20ReviewConsecutiveConfigAppliedFailureStillUniform(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER fail_feedback_insert_review BEFORE INSERT ON dismiss_feedback
			BEGIN SELECT RAISE(ABORT, 'forced feedback failure'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reqBody := map[string]any{
		"request_id": "req-repeat-fail", "expected_task_revision": rev,
		"reason": "连续部分失败", "context_mode": "fresh",
		"mute_chat": true, "noise_keyword": "连续失败词",
	}
	countConfigEvents := func() int {
		n := 0
		for _, ev := range sse.snapshot() {
			if ev.name == "config.changed" {
				n++
			}
		}
		return n
	}
	for attempt := 1; attempt <= 2; attempt++ {
		before := countConfigEvents()
		status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
		if status != http.StatusInternalServerError || body["code"] != "CONFIG_APPLIED_DISMISS_FAILED" ||
			body["muted_chat"] != testGroupA || body["added_keyword"] != "连续失败词" || body["config_changed"] != true {
			t.Fatalf("attempt %d: %d %s", attempt, status, raw)
		}
		deadline := time.Now().Add(time.Second)
		for countConfigEvents() <= before && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if countConfigEvents() <= before {
			t.Fatalf("attempt %d did not broadcast config.changed: %+v", attempt, sse.snapshot())
		}
	}
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DROP TRIGGER fail_feedback_insert_review`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
	if status != http.StatusOK || body["operation_state"] != "committed" {
		t.Fatalf("retry after consecutive failures: %d %s", status, raw)
	}
}

func TestV20ReviewUndoExpirySampledInsideTransactionAfterLockWait(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-undo-clock", "expected_task_revision": rev,
		"reason": "撤销时钟测试", "context_mode": "fresh",
	})
	if status != http.StatusOK {
		t.Fatalf("dismiss: %d %s", status, raw)
	}
	opID, _ := body["operation_id"].(string)
	var offsetSeconds atomic.Int64
	env.srv.opts.Now = func() time.Time {
		return env.now.Add(time.Duration(offsetSeconds.Load()) * time.Second)
	}
	unlock := env.srv.requestLocks.lock("undo:" + opID)
	respCh := v20AsyncRequest(env.client, http.MethodPost, "/v1/dismiss-operations/"+opID+"/undo", map[string]any{})
	time.Sleep(120 * time.Millisecond)
	offsetSeconds.Store(13)
	unlock()
	res := <-respCh
	if res.status != http.StatusGone || res.body["code"] != "UNDO_EXPIRED" {
		t.Fatalf("undo after lock-wait expiry: %d %s", res.status, res.raw)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM tasks WHERE id = ?`, task.ID); n != 0 {
		t.Fatalf("expired undo restored task: %d", n)
	}
}

func TestV20ReviewPeriodicMaintenanceTriggeredFromFeedbackRoutes(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	now := env.now.Unix()
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO dismiss_feedback
			(id, operation_id, source_task_id, source_account, source_talker, source_talker_name,
			 source_seq, source_time, task_title, reason, scope, context_json, context_status, context_version,
			 created_at, updated_at, expires_at, revision)
			VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?, 'same_chat', '[]', 'captured', 1, ?, ?, ?, 1)`,
			"fb-review-expired", "op-review-expired", "task-review-expired", env.acc.Wxid,
			testGroupA, "项目群", now-100, "过期标题", "过期原因", now-100, now-100, now-1)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO dismiss_operations
			(id, request_id, task_id, source_account, request_fingerprint, task_snapshot_json,
			 feedback_id, feedback_revision, state, result_json, created_at, undo_expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 1, 'committed', '{}', ?, ?)`,
			"op-review-old", "req-review-old", "task-review-old", env.acc.Wxid, "fp",
			`{"old":"snapshot"}`, "fb-review-old", now-100, now-2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	future := env.now.Add(2 * time.Hour)
	env.srv.opts.Now = func() time.Time { return future }
	status, raw, _ := env.request(http.MethodGet, "/v1/dismiss-feedback", nil)
	if status != http.StatusOK {
		t.Fatalf("list feedback: %d %s", status, raw)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback WHERE id = 'fb-review-expired'`); n != 0 {
		t.Fatalf("expired feedback row survived throttled maintenance: %d", n)
	}
	if snap := v20QuerySQLString(t, env, `SELECT task_snapshot_json FROM dismiss_operations WHERE id = 'op-review-old'`); snap != "" {
		t.Fatalf("expired snapshot survived throttled maintenance: %q", snap)
	}
}
