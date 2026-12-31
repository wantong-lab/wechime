package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/store"
)

func v20FinalCreateDeferredFKTrigger(t *testing.T, env *testEnv) {
	t.Helper()
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		stmts := []string{
			`CREATE TABLE fk_guard_target (id TEXT PRIMARY KEY)`,
			`CREATE TABLE fk_guard_child (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				target_id TEXT NOT NULL REFERENCES fk_guard_target(id) DEFERRABLE INITIALLY DEFERRED
			)`,
			`CREATE TRIGGER fail_feedback_commit_final AFTER INSERT ON dismiss_feedback
			 BEGIN
			   INSERT INTO fk_guard_child(target_id) VALUES ('missing-target');
			 END`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("create deferred FK trigger: %v", err)
	}
}

func v20FinalDropDeferredFKTrigger(t *testing.T, env *testEnv) {
	t.Helper()
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DROP TRIGGER fail_feedback_commit_final`)
		return err
	}); err != nil {
		t.Fatalf("drop deferred FK trigger: %v", err)
	}
}

func TestV20FinalDeferredFKCommitFailureConfigAppliedAndReplayContract(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)
	v20FinalCreateDeferredFKTrigger(t, env)
	reqBody := map[string]any{
		"request_id": "req-final-fk-config", "expected_task_revision": rev,
		"reason": "延迟外键失败", "context_mode": "fresh",
		"mute_chat": true, "noise_keyword": "延迟失败关键词",
	}
	for attempt := 1; attempt <= 2; attempt++ {
		status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
		if status != http.StatusInternalServerError || body["code"] != "CONFIG_APPLIED_DISMISS_FAILED" ||
			body["muted_chat"] != testGroupA || body["added_keyword"] != "延迟失败关键词" || body["config_changed"] != true {
			t.Fatalf("commit-failure attempt %d: %d %s", attempt, status, raw)
		}
		if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback`); n != 0 {
			t.Fatalf("attempt %d leaked dismiss_feedback rows: %d", attempt, n)
		}
		if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_operations`); n != 0 {
			t.Fatalf("attempt %d leaked dismiss_operations rows: %d", attempt, n)
		}
		if _, err := env.st.GetTask(context.Background(), task.ID); err != nil {
			t.Fatalf("attempt %d mutated task despite commit failure: %v", attempt, err)
		}
		if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM fk_guard_child`); n != 0 {
			t.Fatalf("attempt %d leaked deferred FK child rows: %d", attempt, n)
		}
	}
	cfg := env.cfgMgr.Current()
	if !containsFold(cfg.IgnoreSessions, testGroupA) || !containsFold(cfg.NoiseKeywords, "延迟失败关键词") {
		t.Fatalf("config effects missing after applied config + failed dismiss: %+v", cfg)
	}
	v20FinalDropDeferredFKTrigger(t, env)
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
	if status != http.StatusOK || body["operation_state"] != "committed" {
		t.Fatalf("retry after trigger removed: %d %s", status, raw)
	}
	opID, _ := body["operation_id"].(string)
	if opID == "" {
		t.Fatalf("missing operation id: %s", raw)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback`); n != 1 {
		t.Fatalf("feedback rows after retry = %d", n)
	}
	status, raw, undoBody := env.request(http.MethodPost, "/v1/dismiss-operations/"+opID+"/undo", map[string]any{})
	if status != http.StatusOK || undoBody["restored"] != true {
		t.Fatalf("undo after retry: %d %s", status, raw)
	}
}

func TestV20FinalDeferredFKCommitFailureWithoutConfigNeverFakeSuccess(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)
	v20FinalCreateDeferredFKTrigger(t, env)
	reqBody := map[string]any{
		"request_id": "req-final-fk-plain", "expected_task_revision": rev,
		"reason": "无配置延迟外键失败", "context_mode": "fresh",
	}
	for attempt := 1; attempt <= 2; attempt++ {
		status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
		if status != http.StatusInternalServerError || body["code"] != "INTERNAL_ERROR" {
			t.Fatalf("plain commit-failure attempt %d: %d %s", attempt, status, raw)
		}
		if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback`); n != 0 {
			t.Fatalf("attempt %d leaked dismiss_feedback rows: %d", attempt, n)
		}
		if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_operations`); n != 0 {
			t.Fatalf("attempt %d leaked dismiss_operations rows: %d", attempt, n)
		}
		if _, err := env.st.GetTask(context.Background(), task.ID); err != nil {
			t.Fatalf("attempt %d deleted task despite failed commit: %v", attempt, err)
		}
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM fk_guard_child`); n != 0 {
		t.Fatalf("plain commit failure leaked fk child rows: %d", n)
	}
	v20FinalDropDeferredFKTrigger(t, env)
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
	if status != http.StatusOK || body["operation_state"] != "committed" {
		t.Fatalf("plain retry after trigger removed: %d %s", status, raw)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback`); n != 1 {
		t.Fatalf("feedback rows after retry = %d", n)
	}
}

func TestV20FinalCommitClockSampledAfterLockWaitGivesFreshUndoWindow(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)
	var offset atomic.Int64
	env.srv.opts.Now = func() time.Time {
		return env.now.Add(time.Duration(offset.Load()) * time.Second)
	}
	unlock := env.srv.requestLocks.lock("req-final-commit-clock")
	respCh := v20AsyncRequest(env.client, http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-final-commit-clock", "expected_task_revision": rev,
		"reason": "锁等待后提交时钟", "context_mode": "fresh",
	})
	time.Sleep(120 * time.Millisecond)
	offset.Store(13)
	unlock()
	res := <-respCh
	if res.status != http.StatusOK || res.body["operation_state"] != "committed" {
		t.Fatalf("dismiss after lock wait: %d %s", res.status, res.raw)
	}
	expectedNow := env.now.Unix() + 13
	serverNow, _ := res.body["server_now"].(float64)
	if int64(serverNow) != expectedNow {
		t.Fatalf("server_now = %v want %d", res.body["server_now"], expectedNow)
	}
	undo, _ := res.body["undo"].(map[string]any)
	expiresAt, _ := undo["expires_at"].(float64)
	if int64(expiresAt) != expectedNow+12 {
		t.Fatalf("undo expires_at = %v want %d", undo["expires_at"], expectedNow+12)
	}
	opID, _ := res.body["operation_id"].(string)
	feedbackID, _ := res.body["feedback_id"].(string)
	if opID == "" || feedbackID == "" {
		t.Fatalf("missing ids: %s", res.raw)
	}
	if got := v20QuerySQLInt(t, env, `SELECT created_at FROM dismiss_feedback WHERE id = ?`, feedbackID); int64(got) != expectedNow {
		t.Fatalf("feedback created_at = %d want %d", got, expectedNow)
	}
	if got := v20QuerySQLInt(t, env, `SELECT created_at FROM dismiss_operations WHERE id = ?`, opID); int64(got) != expectedNow {
		t.Fatalf("operation created_at = %d want %d", got, expectedNow)
	}
	if got := v20QuerySQLInt(t, env, `SELECT undo_expires_at FROM dismiss_operations WHERE id = ?`, opID); int64(got) != expectedNow+12 {
		t.Fatalf("operation undo_expires_at = %d want %d", got, expectedNow+12)
	}
	// Immediate undo at the same post-wait clock must still succeed (fresh window).
	status, raw, undoBody := env.request(http.MethodPost, "/v1/dismiss-operations/"+opID+"/undo", map[string]any{})
	if status != http.StatusOK || undoBody["restored"] != true {
		t.Fatalf("immediate undo after lock wait: %d %s", status, raw)
	}
}

func TestV20FinalConfigPutWaitsForAccountReadLock(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	// Simulate an in-flight dismiss/feedback critical section holding the read
	// side of accountMu; account-switching PUT /v1/config must wait for it.
	env.srv.accountMu.RLock()
	switchCh := v20AsyncRequest(env.client, http.MethodPut, "/v1/config", map[string]any{
		"wechat_account": "wxid_account_switched_api",
	})
	select {
	case res := <-switchCh:
		env.srv.accountMu.RUnlock()
		t.Fatalf("PUT /v1/config completed while account read lock held: %d %s", res.status, res.raw)
	case <-time.After(150 * time.Millisecond):
	}
	if got := env.cfgMgr.Current().WeChatAccount; got != env.acc.Wxid {
		env.srv.accountMu.RUnlock()
		t.Fatalf("account switched while account read lock held: %q", got)
	}
	env.srv.accountMu.RUnlock()
	select {
	case res := <-switchCh:
		if res.status != http.StatusOK {
			t.Fatalf("PUT /v1/config after read lock release: %d %s", res.status, res.raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PUT /v1/config did not complete after read lock release")
	}
	if got := env.cfgMgr.Current().WeChatAccount; got != "wxid_account_switched_api" {
		t.Fatalf("account switch did not apply: %q", got)
	}
}

func v20FinalDismissForLockTest(t *testing.T, env *testEnv, task store.Task) {
	t.Helper()
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-final-undo-lock", "expected_task_revision": rev,
		"reason": "撤销并发测试", "context_mode": "fresh",
	})
	if status != http.StatusOK || body["operation_state"] != "committed" {
		t.Fatalf("seed dismiss: %d %s", status, raw)
	}
}

func v20FinalSeedFeedback(t *testing.T, env *testEnv) store.DismissFeedback {
	t.Helper()
	return v20InsertFeedback(t, env, store.DismissFeedback{
		ID: "fb-final-lock", SourceTaskID: "task-final-lock",
		SourceAccount: env.acc.Wxid, SourceTalker: testGroupA, SourceTalkerName: "项目群",
		SourceSeq: 1, SourceTime: v20GroupAnchorTime(env),
		TaskTitle: "群任务标题", Reason: "原原因",
	})
}

func TestV20FinalFeedbackWritesRejectAccountSwitchAfterLock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		path   func(taskID, feedbackID string) string
		body   any
	}{
		{
			name: "patch", method: http.MethodPatch,
			path: func(_, id string) string { return "/v1/dismiss-feedback/" + id },
			body: map[string]any{"reason": "切换后修改", "revision": 1},
		},
		{
			name: "delete", method: http.MethodDelete,
			path: func(_, id string) string { return "/v1/dismiss-feedback/" + id },
			body: map[string]any{"revision": 1},
		},
		{
			name: "recapture_preview", method: http.MethodGet,
			path: func(_, id string) string { return "/v1/dismiss-feedback/" + id + "/recapture-preview" },
			body: nil,
		},
		{
			name: "recapture_post", method: http.MethodPost,
			path: func(_, id string) string { return "/v1/dismiss-feedback/" + id + "/recapture" },
			body: map[string]any{"revision": 1, "expected_context_digest": "stale-digest"},
		},
		{
			name: "dismiss", method: http.MethodPost,
			path: func(taskID, _ string) string { return "/v1/tasks/" + taskID + "/dismiss-with-feedback" },
		},
		{
			name: "undo", method: http.MethodPost,
			path: func(_, _ string) string { return "/v1/dismiss-operations/op-final-lock/undo" },
			body: map[string]any{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, envOptions{noLLM: true})
			task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
			rev := v20TaskRevFromAPIRaw(t, env, task.ID)
			fb := v20FinalSeedFeedback(t, env)
			var body any = tc.body
			switch tc.name {
			case "dismiss":
				body = map[string]any{
					"request_id": "req-final-lock-acct", "expected_task_revision": rev,
					"reason": "切号并发", "context_mode": "fresh", "mute_chat": true, "noise_keyword": "旧账号词",
				}
			case "undo":
				// Create a real committed dismiss operation and target it.
				v20FinalDismissForLockTest(t, env, task)
				op := v20QuerySQLString(t, env, `SELECT id FROM dismiss_operations LIMIT 1`)
				if op == "" {
					t.Fatal("missing seeded dismiss operation")
				}
				tc.path = func(_, _ string) string { return "/v1/dismiss-operations/" + op + "/undo" }
			}
			env.srv.accountMu.Lock()
			reqCh := v20AsyncRequest(env.client, tc.method, tc.path(task.ID, fb.ID), body)
			time.Sleep(120 * time.Millisecond)
			if _, err := env.cfgMgr.Update(func(c *config.Config) error {
				c.WeChatAccount = "wxid_account_switched_lock"
				return nil
			}); err != nil {
				env.srv.accountMu.Unlock()
				t.Fatal(err)
			}
			env.srv.accountMu.Unlock()
			res := <-reqCh
			if res.status != http.StatusConflict || res.body["code"] != "ACCOUNT_CHANGED" {
				t.Fatalf("%s after switch: %d %s", tc.name, res.status, res.raw)
			}
			if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback WHERE id = ?`, fb.ID); n != 1 {
				t.Fatalf("%s mutated/deleted feedback: %d", tc.name, n)
			}
			if got := v20QuerySQLString(t, env, `SELECT reason FROM dismiss_feedback WHERE id = ?`, fb.ID); got != "原原因" {
				t.Fatalf("%s mutated feedback reason: %q", tc.name, got)
			}
			if tc.name == "undo" {
				if _, err := env.st.GetTask(context.Background(), task.ID); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("undo restored old-account task after switch: %v", err)
				}
				if got := v20QuerySQLString(t, env, `SELECT state FROM dismiss_operations LIMIT 1`); got != store.DismissOperationCommitted {
					t.Fatalf("undo changed operation state after switch: %q", got)
				}
			} else {
				if _, err := env.st.GetTask(context.Background(), task.ID); err != nil {
					t.Fatalf("%s deleted old-account task: %v", tc.name, err)
				}
				if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_operations`); n != 0 {
					t.Fatalf("%s created dismiss operation: %d", tc.name, n)
				}
			}
			cfg := env.cfgMgr.Current()
			if len(cfg.IgnoreSessions) != 0 || len(cfg.NoiseKeywords) != 0 {
				t.Fatalf("%s leaked config effects: %+v", tc.name, cfg)
			}
		})
	}
}

func TestV20FinalServeShutdownMaintenanceLifecycleRace(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	sock := filepath.Join(filepath.Dir(env.sockPath), "maint-race.sock")
	for i := 0; i < 12; i++ {
		srv, err := NewServer(serverOptionsFor(env, sock, nil))
		if err != nil {
			t.Fatalf("iteration %d NewServer: %v", i, err)
		}
		if err := srv.Listen(); err != nil {
			t.Fatalf("iteration %d Listen: %v", i, err)
		}
		serveCh := make(chan error, 1)
		go func() { serveCh <- srv.Serve() }()
		shutdownDone := make(chan error, 1)
		start := make(chan struct{})
		go func() {
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			shutdownDone <- srv.Shutdown(ctx)
		}()
		close(start)
		select {
		case err := <-serveCh:
			if err != nil && !strings.Contains(err.Error(), "call Listen before Serve") &&
				!strings.Contains(err.Error(), "server already shut down") {
				t.Fatalf("iteration %d Serve: %v", i, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("iteration %d Serve did not return", i)
		}
		select {
		case err := <-shutdownDone:
			if err != nil {
				t.Fatalf("iteration %d Shutdown: %v", i, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("iteration %d Shutdown did not return", i)
		}
	}
}
