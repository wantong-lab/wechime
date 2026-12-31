package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func v20Decrypt(t *testing.T, env *testEnv) {
	t.Helper()
	report, err := env.svc.DecryptAccount(context.Background(), env.acc.Wxid, wechat.DecryptOptions{})
	if err != nil || !report.OK {
		t.Fatalf("decrypt test account: %+v err=%v", report, err)
	}
}

func v20GroupAnchorTime(env *testEnv) int64 {
	return env.now.Unix() - 600 + 3
}

func v20CreateGroupTask(t *testing.T, env *testEnv, originSeq, originTime int64) store.Task {
	t.Helper()
	task := createTaskDirect(t, env, store.Task{
		Title:            "群任务标题",
		Detail:           "详情",
		Status:           "todo",
		Priority:         "normal",
		Platform:         "macos",
		SourceType:       "wechat",
		SourceAccount:    env.acc.Wxid,
		SourceTalker:     testGroupA,
		SourceTalkerName: "项目群",
		SourceSeq:        originSeq,
		SourceTime:       originTime,
		OriginSourceSeq:  originSeq,
		OriginSourceTime: originTime,
	})
	return task
}

func v20TaskRevFromAPI(t *testing.T, env *testEnv, id string) string {
	t.Helper()
	status, raw, body := env.request(http.MethodGet, "/v1/tasks", nil)
	if status != http.StatusOK {
		t.Fatalf("list tasks: %d %s", status, raw)
	}
	tasks, _ := body["tasks"].([]any)
	for _, rawTask := range tasks {
		m, ok := rawTask.(map[string]any)
		if !ok || m["id"] != id {
			continue
		}
		rev, _ := m["task_revision"].(string)
		if rev == "" {
			t.Fatalf("task_revision missing in list: %s", raw)
		}
		return rev
	}
	t.Fatalf("task %s not found in list: %s", id, raw)
	return ""
}

func v20ExecSQL(t *testing.T, env *testEnv, query string, args ...any) {
	t.Helper()
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		t.Fatalf("exec SQL: %v", err)
	}
}

func v20QuerySQLInt(t *testing.T, env *testEnv, query string, args ...any) int {
	t.Helper()
	var n int
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(query, args...).Scan(&n)
	}); err != nil {
		t.Fatalf("query SQL: %v", err)
	}
	return n
}

func v20QuerySQLString(t *testing.T, env *testEnv, query string, args ...any) string {
	t.Helper()
	var s string
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(query, args...).Scan(&s)
	}); err != nil {
		t.Fatalf("query SQL: %v", err)
	}
	return s
}

func v20InsertFeedback(t *testing.T, env *testEnv, fb store.DismissFeedback) store.DismissFeedback {
	t.Helper()
	if fb.Scope == "" {
		fb.Scope = store.FeedbackScopeSameChat
	}
	if fb.ContextJSON == "" {
		fb.ContextJSON = "[]"
	}
	if fb.ContextStatus == "" {
		fb.ContextStatus = store.FeedbackContextCaptured
	}
	if fb.ContextVersion == 0 {
		fb.ContextVersion = 1
	}
	if fb.Revision == 0 {
		fb.Revision = 1
	}
	if fb.CreatedAt == 0 {
		fb.CreatedAt = env.now.Unix()
	}
	if fb.UpdatedAt == 0 {
		fb.UpdatedAt = env.now.Unix()
	}
	if fb.ExpiresAt == 0 {
		fb.ExpiresAt = env.now.Unix() + store.FeedbackExpirySeconds
	}
	if fb.SourceAccount == "" {
		fb.SourceAccount = env.acc.Wxid
	}
	if fb.SourceTalker == "" {
		fb.SourceTalker = testGroupA
	}
	if fb.SourceTalkerName == "" {
		fb.SourceTalkerName = "项目群"
	}
	if fb.OperationID == "" {
		fb.OperationID = "op-" + fb.ID
	}
	if fb.SourceTaskID == "" {
		fb.SourceTaskID = "task-" + fb.ID
	}
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		return store.InsertDismissFeedbackTx(context.Background(), tx, fb)
	}); err != nil {
		t.Fatalf("insert feedback %s: %v", fb.ID, err)
	}
	return fb
}

func TestV20HealthCapabilitiesAndDismissAtomicFlow(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)

	status, raw, body := env.request(http.MethodGet, "/v1/health", nil)
	if status != http.StatusOK {
		t.Fatalf("health: %d %s", status, raw)
	}
	caps, _ := body["capabilities"].(map[string]any)
	if caps["dismiss_feedback"] != float64(1) || caps["dismiss_undo"] != float64(1) {
		t.Fatalf("health capabilities = %v", body["capabilities"])
	}

	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPI(t, env, task.ID)
	// Origin anchors are always present in task JSON.
	_, raw, listBody := env.request(http.MethodGet, "/v1/tasks", nil)
	if !strings.Contains(string(raw), `"origin_source_seq":1`) || !strings.Contains(string(raw), `"origin_source_time":`) {
		t.Fatalf("task list missing origin anchors: %s", raw)
	}
	_ = listBody

	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}

	reqBody := map[string]any{
		"request_id":              "req-atomic-1",
		"expected_task_revision":  rev,
		"reason":                  "  报价和合同由销售负责 13800138000 wxid_secret  ",
		"context_mode":            "fresh",
		"include_legacy_context":  false,
		"expected_context_digest": "",
		"mute_chat":               true,
		"noise_keyword":           "打卡测试",
	}
	status, raw, resp := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
	if status != http.StatusOK {
		t.Fatalf("dismiss-with-feedback: %d %s", status, raw)
	}
	if resp["ok"] != true || resp["operation_state"] != "committed" || resp["dismissed"] != true {
		t.Fatalf("dismiss response shape = %s", raw)
	}
	opID, _ := resp["operation_id"].(string)
	feedbackID, _ := resp["feedback_id"].(string)
	if opID == "" || feedbackID == "" {
		t.Fatalf("missing ids: %s", raw)
	}
	fbObj, _ := resp["feedback"].(map[string]any)
	if fbObj["id"] != feedbackID || fbObj["revision"] != float64(1) {
		t.Fatalf("feedback object = %v", fbObj)
	}
	undo, _ := resp["undo"].(map[string]any)
	if undo["operation_id"] != opID || undo["expires_at"] != float64(env.now.Unix()+12) {
		t.Fatalf("undo object = %v", undo)
	}
	if resp["server_now"] != float64(env.now.Unix()) || resp["context_status"] != "captured" || resp["context_count"] != float64(2) {
		t.Fatalf("context/server fields = %s", raw)
	}
	if resp["muted_chat"] != testGroupA || resp["added_keyword"] != "打卡测试" || resp["config_changed"] != true {
		t.Fatalf("config fields = %s", raw)
	}

	// Task deleted, feedback + operation + snapshot persisted atomically.
	if _, gerr := env.st.GetTask(context.Background(), task.ID); !errors.Is(gerr, store.ErrNotFound) {
		t.Fatalf("task not deleted: %v", gerr)
	}
	fb, err := env.st.GetDismissFeedback(context.Background(), feedbackID, env.acc.Wxid, env.now.Unix())
	if err != nil {
		t.Fatalf("feedback missing: %v", err)
	}
	if fb.SourceSeq != 1 || fb.SourceTime != v20GroupAnchorTime(env) || fb.OperationID != opID || fb.Revision != 1 ||
		fb.ContextStatus != "captured" || fb.ExpiresAt != env.now.Unix()+store.FeedbackExpirySeconds {
		t.Fatalf("feedback persisted = %+v", fb)
	}
	if strings.Contains(fb.Reason, "13800138000") || strings.Contains(fb.Reason, "wxid_secret") || strings.HasPrefix(fb.Reason, " ") {
		t.Fatalf("reason not scrubbed: %q", fb.Reason)
	}
	if !strings.Contains(fb.ContextJSON, `"sender":"other_1"`) || strings.Contains(fb.ContextJSON, testGroupA) {
		t.Fatalf("context not anonymous: %s", fb.ContextJSON)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_operations WHERE id = ? AND request_id = ? AND feedback_id = ? AND feedback_revision = 1 AND state = 'committed'`, opID, "req-atomic-1", feedbackID); n != 1 {
		t.Fatalf("operation row count = %d", n)
	}
	snapshot := v20QuerySQLString(t, env, `SELECT task_snapshot_json FROM dismiss_operations WHERE id = ?`, opID)
	if !strings.Contains(snapshot, `"origin_source_seq":1`) || !strings.Contains(snapshot, `"source_account":"`+env.acc.Wxid+`"`) {
		t.Fatalf("snapshot missing persisted fields: %s", snapshot)
	}
	resultRaw := v20QuerySQLString(t, env, `SELECT result_json FROM dismiss_operations WHERE id = ?`, opID)
	for _, forbidden := range []string{"群任务标题", "报价和合同", "销售负责"} {
		if strings.Contains(resultRaw, forbidden) {
			t.Fatalf("result_json leaked body %q: %s", forbidden, resultRaw)
		}
	}
	cfg := env.cfgMgr.Current()
	if len(cfg.IgnoreSessions) != 1 || cfg.IgnoreSessions[0] != testGroupA ||
		len(cfg.NoiseKeywords) != 1 || cfg.NoiseKeywords[0] != "打卡测试" {
		t.Fatalf("config not applied once: %+v", cfg)
	}
	if op, ok := cfg.FindAppliedDismissConfigOp("req-atomic-1", env.now.Unix()); !ok || op.RequestID != "req-atomic-1" {
		t.Fatalf("config journal missing: %+v ok=%v", op, ok)
	}

	// Config API view never exposes the internal journal.
	_, cfgRaw, _ := env.request(http.MethodGet, "/v1/config", nil)
	if strings.Contains(string(cfgRaw), "applied_dismiss_config_ops") || strings.Contains(string(cfgRaw), "req-atomic-1") {
		t.Fatalf("config view leaked internal journal: %s", cfgRaw)
	}

	// SSE broadcasts and feedback payload contains zero body text.
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "task.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "deleted" && m["id"] == task.ID && m["dismissed"] == true
	}); !ok {
		t.Fatalf("missing task.changed SSE: %+v", sse.snapshot())
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" }); !ok {
		t.Fatalf("missing config.changed SSE: %+v", sse.snapshot())
	}
	fbEvent, ok := sse.waitFor(time.Second, func(ev sseEvent) bool { return ev.name == "feedback.changed" })
	if !ok {
		t.Fatalf("missing feedback.changed SSE: %+v", sse.snapshot())
	}
	var fbPayload map[string]any
	_ = json.Unmarshal([]byte(fbEvent.data), &fbPayload)
	if fbPayload["action"] != "created" || fbPayload["id"] != feedbackID || fbPayload["revision"] != float64(1) || len(fbPayload) != 3 {
		t.Fatalf("feedback.changed payload = %s", fbEvent.data)
	}

	// Replay same request_id returns the committed receipt without side effects.
	eventCountBefore := len(sse.snapshot())
	status, raw, replay := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", reqBody)
	if status != http.StatusOK || replay["operation_state"] != "committed" || replay["operation_id"] != opID ||
		replay["feedback_id"] != feedbackID || replay["dismissed"] != true ||
		replay["server_now"] != float64(env.now.Unix()) {
		t.Fatalf("replay committed: %d %s", status, raw)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback`); n != 1 {
		t.Fatalf("replay duplicated feedback rows: %d", n)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_operations`); n != 1 {
		t.Fatalf("replay duplicated operation rows: %d", n)
	}
	if len(env.cfgMgr.Current().IgnoreSessions) != 1 || len(env.cfgMgr.Current().NoiseKeywords) != 1 {
		t.Fatalf("replay duplicated config writes: %+v", env.cfgMgr.Current())
	}
	time.Sleep(60 * time.Millisecond)
	if len(sse.snapshot()) != eventCountBefore {
		t.Fatalf("replay emitted duplicate SSE: %+v", sse.snapshot())
	}

	// Same request_id with different fingerprint conflicts globally, even though
	// the task no longer exists and revision is stale.
	conflictBody := map[string]any{
		"request_id": "req-atomic-1", "expected_task_revision": "stale-rev", "reason": "另一个原因",
		"context_mode": "fresh",
	}
	status, raw, conflict := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", conflictBody)
	if status != http.StatusConflict || conflict["code"] != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("idempotency conflict: %d %s", status, raw)
	}
}

func TestV20DismissContextModesLegacyPreviewAndValidation(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)

	// Normal task preview + digest mismatch / invalid mode combinations.
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPI(t, env, task.ID)
	status, raw, preview := env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/dismiss-context", nil)
	if status != http.StatusOK || preview["context_status"] != "captured" || preview["task_revision"] != rev {
		t.Fatalf("dismiss-context: %d %s", status, raw)
	}
	digest, _ := preview["context_digest"].(string)
	if digest == "" || preview["messages"] == nil {
		t.Fatalf("preview missing digest/messages: %s", raw)
	}

	baseReq := func(requestID string) map[string]any {
		return map[string]any{
			"request_id": requestID, "expected_task_revision": rev,
			"reason": "分工原因", "context_mode": "preview_matched",
			"expected_context_digest": digest,
		}
	}
	bad := baseReq("req-pm-bad")
	bad["expected_context_digest"] = "deadbeef"
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", bad)
	if status != http.StatusConflict || body["code"] != "CONTEXT_CHANGED" || body["context_digest"] != digest || body["messages"] == nil {
		t.Fatalf("preview digest mismatch: %d %s", status, raw)
	}
	for _, tc := range []struct {
		name string
		mod  func(map[string]any)
	}{
		{"fresh_with_include_legacy", func(m map[string]any) {
			m["context_mode"] = "fresh"
			m["include_legacy_context"] = true
			m["expected_context_digest"] = ""
		}},
		{"reason_only_with_include_legacy", func(m map[string]any) {
			m["context_mode"] = "reason_only"
			m["include_legacy_context"] = true
			m["expected_context_digest"] = ""
		}},
		{"preview_missing_digest", func(m map[string]any) { m["expected_context_digest"] = "" }},
		{"invalid_mode", func(m map[string]any) { m["context_mode"] = "weird" }},
	} {
		req := baseReq("req-" + tc.name)
		tc.mod(req)
		status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", req)
		if status != http.StatusBadRequest || body["code"] != "INVALID_CONTEXT_MODE" {
			t.Fatalf("%s: %d %s", tc.name, status, raw)
		}
	}
	// Stale task revision / non-group / wrong account / missing account.
	patchStatus, raw, _ := env.request(http.MethodPatch, "/v1/tasks/"+task.ID, map[string]any{"title": "改过的标题"})
	if patchStatus != http.StatusOK {
		t.Fatalf("patch task: %d %s", patchStatus, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", baseReq("req-stale-rev"))
	if status != http.StatusConflict || body["code"] != "TASK_CHANGED" {
		t.Fatalf("stale revision: %d %s", status, raw)
	}
	rev = v20TaskRevFromAPI(t, env, task.ID)
	digest = v20PreviewDigest(t, env, task.ID)
	req := baseReq("req-fresh-ok")
	req["expected_task_revision"] = rev
	req["expected_context_digest"] = digest

	private := createTaskDirect(t, env, store.Task{
		Title: "私聊任务", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testFriendA, SourceSeq: 1, SourceTime: env.now.Unix() - 600,
	})
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+private.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-private", "expected_task_revision": v20TaskRevFromAPI(t, env, private.ID),
		"reason": "x", "context_mode": "fresh",
	})
	if status != http.StatusBadRequest || body["code"] != "UNSUPPORTED_TASK" {
		t.Fatalf("private task: %d %s", status, raw)
	}
	otherTask := createTaskDirect(t, env, store.Task{
		Title: "别的账号", SourceType: "wechat", SourceAccount: "other_acct",
		SourceTalker: testGroupA, SourceTalkerName: "项目群", SourceSeq: 1, SourceTime: v20GroupAnchorTime(env),
		OriginSourceSeq: 1, OriginSourceTime: v20GroupAnchorTime(env),
	})
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+otherTask.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-other-acct", "expected_task_revision": v20TaskRevFromAPI(t, env, otherTask.ID),
		"reason": "x", "context_mode": "fresh",
	})
	if status != http.StatusNotFound {
		t.Fatalf("cross-account task: %d %s", status, raw)
	}

	// Successful preview_matched on the normal task.
	status, raw, resp := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", req)
	if status != http.StatusOK || resp["context_status"] != "captured" || resp["feedback_id"] == "" {
		t.Fatalf("preview_matched success: %d %s", status, raw)
	}

	// Legacy task: preview returns legacy_unverified; fresh strips old snippet and
	// records zero anchor; preview_matched + include_legacy persists old anchor.
	legacy := v20CreateGroupTask(t, env, 0, 0)
	legacy.SourceSeq = 1
	legacy.SourceTime = v20GroupAnchorTime(env)
	legacy.OriginSourceSeq = 0
	legacy.OriginSourceTime = 0
	if _, err := env.st.UpdateTaskWith(context.Background(), legacy.ID, func(task *store.Task) error {
		task.SourceSeq = 1
		task.SourceTime = v20GroupAnchorTime(env)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacyRev := v20TaskRevFromAPI(t, env, legacy.ID)
	status, raw, legPreview := env.request(http.MethodGet, "/v1/tasks/"+legacy.ID+"/dismiss-context", nil)
	if status != http.StatusOK || legPreview["context_status"] != "legacy_unverified" || legPreview["context_digest"] == "" || legPreview["messages"] == nil {
		t.Fatalf("legacy preview: %d %s", status, raw)
	}
	// fresh on legacy -> legacy_unverified, empty context, zero anchors.
	status, raw, resp = env.request(http.MethodPost, "/v1/tasks/"+legacy.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-legacy-fresh", "expected_task_revision": legacyRev,
		"reason": "旧任务仅原因", "context_mode": "fresh",
	})
	if status != http.StatusOK || resp["context_status"] != "legacy_unverified" || resp["context_count"] != float64(0) {
		t.Fatalf("legacy fresh: %d %s", status, raw)
	}
	fbLegacyFresh, err := env.st.GetDismissFeedback(context.Background(), resp["feedback_id"].(string), env.acc.Wxid, env.now.Unix())
	if err != nil || fbLegacyFresh.ContextStatus != "legacy_unverified" || fbLegacyFresh.SourceSeq != 0 || fbLegacyFresh.SourceTime != 0 || fbLegacyFresh.ContextJSON != "[]" {
		t.Fatalf("legacy fresh feedback = %+v err=%v", fbLegacyFresh, err)
	}

	legacy2 := v20CreateGroupTask(t, env, 0, 0)
	if _, err := env.st.UpdateTaskWith(context.Background(), legacy2.ID, func(task *store.Task) error {
		task.SourceSeq = 1
		task.SourceTime = v20GroupAnchorTime(env)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacy2Rev := v20TaskRevFromAPI(t, env, legacy2.ID)
	_, _, leg2Preview := env.request(http.MethodGet, "/v1/tasks/"+legacy2.ID+"/dismiss-context", nil)
	status, raw, resp = env.request(http.MethodPost, "/v1/tasks/"+legacy2.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-legacy-include", "expected_task_revision": legacy2Rev,
		"reason": "旧任务附带片段", "context_mode": "preview_matched",
		"expected_context_digest": leg2Preview["context_digest"], "include_legacy_context": true,
	})
	if status != http.StatusOK || resp["context_status"] != "legacy_unverified" || resp["context_count"] != float64(2) {
		t.Fatalf("legacy include: %d %s", status, raw)
	}
	fbLegacyInc, err := env.st.GetDismissFeedback(context.Background(), resp["feedback_id"].(string), env.acc.Wxid, env.now.Unix())
	if err != nil || fbLegacyInc.ContextStatus != "legacy_unverified" || fbLegacyInc.SourceSeq != 1 || fbLegacyInc.SourceTime != v20GroupAnchorTime(env) || fbLegacyInc.ContextJSON == "[]" {
		t.Fatalf("legacy include feedback = %+v err=%v", fbLegacyInc, err)
	}

	// Preview matched without include_legacy on legacy strips snippet and anchors.
	legacy3 := v20CreateGroupTask(t, env, 0, 0)
	if _, err := env.st.UpdateTaskWith(context.Background(), legacy3.ID, func(task *store.Task) error {
		task.SourceSeq = 1
		task.SourceTime = v20GroupAnchorTime(env)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	legacy3Rev := v20TaskRevFromAPI(t, env, legacy3.ID)
	_, _, leg3Preview := env.request(http.MethodGet, "/v1/tasks/"+legacy3.ID+"/dismiss-context", nil)
	status, raw, resp = env.request(http.MethodPost, "/v1/tasks/"+legacy3.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-legacy-noinclude", "expected_task_revision": legacy3Rev,
		"reason": "旧任务不附带", "context_mode": "preview_matched",
		"expected_context_digest": leg3Preview["context_digest"], "include_legacy_context": false,
	})
	if status != http.StatusOK || resp["context_count"] != float64(0) {
		t.Fatalf("legacy no include: %d %s", status, raw)
	}
	fbLegacyNo, _ := env.st.GetDismissFeedback(context.Background(), resp["feedback_id"].(string), env.acc.Wxid, env.now.Unix())
	if fbLegacyNo.SourceSeq != 0 || fbLegacyNo.SourceTime != 0 || fbLegacyNo.ContextJSON != "[]" {
		t.Fatalf("legacy no-include persisted snippet: %+v", fbLegacyNo)
	}

	// reason_only records origin anchor but stores no context.
	reasonTask := v20CreateGroupTask(t, env, 2, env.now.Unix()-600+5)
	status, raw, resp = env.request(http.MethodPost, "/v1/tasks/"+reasonTask.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-reason-only", "expected_task_revision": v20TaskRevFromAPI(t, env, reasonTask.ID),
		"reason": "仅保存原因", "context_mode": "reason_only",
	})
	if status != http.StatusOK || resp["context_count"] != float64(0) || resp["context_status"] != "unavailable" {
		t.Fatalf("reason_only: %d %s", status, raw)
	}
	fbReason, _ := env.st.GetDismissFeedback(context.Background(), resp["feedback_id"].(string), env.acc.Wxid, env.now.Unix())
	if fbReason.SourceSeq != 2 || fbReason.SourceTime != env.now.Unix()-600+5 || fbReason.ContextJSON != "[]" {
		t.Fatalf("reason_only feedback = %+v", fbReason)
	}

	// anchor_missing persists title/reason and origin anchor.
	anchorMissing := v20CreateGroupTask(t, env, 999, v20GroupAnchorTime(env))
	status, raw, resp = env.request(http.MethodPost, "/v1/tasks/"+anchorMissing.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-anchor-missing", "expected_task_revision": v20TaskRevFromAPI(t, env, anchorMissing.ID),
		"reason": "锚点丢失", "context_mode": "fresh",
	})
	if status != http.StatusOK || resp["context_status"] != "anchor_missing" || resp["context_count"] != float64(0) {
		t.Fatalf("anchor_missing: %d %s", status, raw)
	}

	// Unavailable strict read still dismisses with status unavailable.
	unavail := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	msgDir := env.home.DecryptedDir + "/" + env.acc.Wxid + "/message"
	if err := v20Rename(msgDir, msgDir+".v20hide"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v20Rename(msgDir+".v20hide", msgDir) }()
	status, raw, resp = env.request(http.MethodPost, "/v1/tasks/"+unavail.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-unavailable", "expected_task_revision": v20TaskRevFromAPI(t, env, unavail.ID),
		"reason": "片段不可用", "context_mode": "fresh",
	})
	if status != http.StatusOK || resp["context_status"] != "unavailable" || resp["context_count"] != float64(0) {
		t.Fatalf("unavailable: %d %s", status, raw)
	}
}

func v20PreviewDigest(t *testing.T, env *testEnv, taskID string) string {
	t.Helper()
	status, raw, body := env.request(http.MethodGet, "/v1/tasks/"+taskID+"/dismiss-context", nil)
	if status != http.StatusOK {
		t.Fatalf("preview: %d %s", status, raw)
	}
	d, _ := body["context_digest"].(string)
	return d
}

func TestV20UndoFlowIdempotencyConflictAndKeepFeedback(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}

	dismiss := func(task store.Task, requestID string, opts ...func(map[string]any)) (map[string]any, string, string) {
		t.Helper()
		body := map[string]any{
			"request_id": requestID, "expected_task_revision": v20TaskRevFromAPI(t, env, task.ID),
			"reason": "原因 " + requestID, "context_mode": "fresh",
		}
		if len(opts) > 0 {
			opts[0](body)
		}
		status, raw, resp := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", body)
		if status != http.StatusOK {
			t.Fatalf("dismiss %s: %d %s", requestID, status, raw)
		}
		return resp, resp["operation_id"].(string), resp["feedback_id"].(string)
	}

	// Successful undo restores exact original ID + origin/source/completed fields.
	task := createTaskDirect(t, env, store.Task{
		Title: "待撤销任务", Detail: "原始详情", Status: "done", Priority: "high", Platform: "macos",
		SourceType: "wechat", SourceAccount: env.acc.Wxid, SourceTalker: testGroupA, SourceTalkerName: "项目群",
		SourceSeq: 5, SourceTime: 100, OriginSourceSeq: 1, OriginSourceTime: 50,
		Deadline: "2026-12-30", DeadlineDate: "2026-12-30", DeadlineTime: "18:00", LeadDays: 7, LeadCategory: "competition",
		DeadlineAt: env.now.Add(48 * time.Hour).Unix(), CompletedAt: env.now.Unix() - 50,
	})
	// Ensure completed_at remains explicit snapshot value.
	_, opID, fbID := dismiss(task, "req-undo-1", func(m map[string]any) {
		m["mute_chat"] = true
		m["noise_keyword"] = "撤销关键词"
	})
	if env.cfgMgr.Current().IgnoreSessions[0] != testGroupA || env.cfgMgr.Current().NoiseKeywords[0] != "撤销关键词" {
		t.Fatalf("dismiss config not applied")
	}
	status, raw, undo := env.request(http.MethodPost, "/v1/dismiss-operations/"+opID+"/undo", map[string]any{})
	if status != http.StatusOK || undo["ok"] != true || undo["operation_state"] != "undone" ||
		undo["already_undone"] != false || undo["restored"] != true || undo["feedback_removed"] != true {
		t.Fatalf("undo success: %d %s", status, raw)
	}
	restoredObj, _ := undo["task"].(map[string]any)
	if restoredObj["id"] != task.ID || restoredObj["title"] != "待撤销任务" ||
		restoredObj["origin_source_seq"] != float64(1) || restoredObj["origin_source_time"] != float64(50) ||
		restoredObj["source_seq"] != float64(5) || restoredObj["source_time"] != float64(100) ||
		restoredObj["status"] != "done" || restoredObj["completed_at"] == nil || restoredObj["completed_at"] == float64(0) ||
		restoredObj["source_account"] != env.acc.Wxid {
		t.Fatalf("restored task = %s", raw)
	}
	if _, err := env.st.GetDismissFeedback(context.Background(), fbID, env.acc.Wxid, env.now.Unix()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("undo did not remove feedback: %v", err)
	}
	if state := v20QuerySQLString(t, env, `SELECT state FROM dismiss_operations WHERE id = ?`, opID); state != "undone" {
		t.Fatalf("op state = %q", state)
	}
	if snap := v20QuerySQLString(t, env, `SELECT task_snapshot_json FROM dismiss_operations WHERE id = ?`, opID); snap != "" {
		t.Fatalf("undo did not clear snapshot: %q", snap)
	}
	// Undo leaves independently added mute/keyword in config.
	if len(env.cfgMgr.Current().IgnoreSessions) != 1 || len(env.cfgMgr.Current().NoiseKeywords) != 1 {
		t.Fatalf("undo mutated config: %+v", env.cfgMgr.Current())
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "task.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "created" && m["restored"] == true
	}); !ok {
		t.Fatalf("missing restored task.changed: %+v", sse.snapshot())
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "feedback.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "deleted" && m["id"] == fbID
	}); !ok {
		t.Fatalf("missing feedback deleted SSE: %+v", sse.snapshot())
	}

	// Replayed undo is idempotent even after the window; no duplicate task.
	v20ExecSQL(t, env, `UPDATE dismiss_operations SET undo_expires_at = ? WHERE id = ?`, env.now.Unix()-100, opID)
	status, raw, dupUndo := env.request(http.MethodPost, "/v1/dismiss-operations/"+opID+"/undo", map[string]any{})
	if status != http.StatusOK || dupUndo["already_undone"] != true || dupUndo["restored"] != false ||
		dupUndo["feedback_removed"] != false || dupUndo["operation_state"] != "undone" || dupUndo["operation_id"] != opID {
		t.Fatalf("duplicate undo: %d %s", status, raw)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM tasks WHERE id = ?`, task.ID); n != 1 {
		t.Fatalf("duplicate undo created extra tasks: %d", n)
	}

	// Expired boundary (now >= undo_expires_at) -> 410.
	expTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	_, expOp, _ := dismiss(expTask, "req-undo-expired")
	v20ExecSQL(t, env, `UPDATE dismiss_operations SET undo_expires_at = ? WHERE id = ?`, env.now.Unix(), expOp)
	status, raw, expBody := env.request(http.MethodPost, "/v1/dismiss-operations/"+expOp+"/undo", map[string]any{})
	if status != http.StatusGone || expBody["code"] != "UNDO_EXPIRED" {
		t.Fatalf("expired undo: %d %s", status, raw)
	}

	// Wrong account -> 404.
	if _, err := env.cfgMgr.Update(func(c *config.Config) error { c.WeChatAccount = "other_account"; return nil }); err != nil {
		t.Fatal(err)
	}
	status, raw, _ = env.request(http.MethodPost, "/v1/dismiss-operations/"+expOp+"/undo", map[string]any{})
	if status != http.StatusNotFound {
		t.Fatalf("cross-account undo: %d %s", status, raw)
	}
	if _, err := env.cfgMgr.Update(func(c *config.Config) error { c.WeChatAccount = env.acc.Wxid; return nil }); err != nil {
		t.Fatal(err)
	}

	// FEEDBACK_CHANGED without keep_feedback; keep_feedback restores and keeps.
	conflictTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	_, conflictOp, conflictFB := dismiss(conflictTask, "req-undo-conflict")
	status, raw, _ = env.request(http.MethodPatch, "/v1/dismiss-feedback/"+conflictFB, map[string]any{
		"reason": "编辑后的原因", "revision": 1,
	})
	if status != http.StatusOK {
		t.Fatalf("patch feedback: %d %s", status, raw)
	}
	status, raw, body := env.request(http.MethodPost, "/v1/dismiss-operations/"+conflictOp+"/undo", map[string]any{})
	if status != http.StatusConflict || body["code"] != "FEEDBACK_CHANGED" {
		t.Fatalf("undo with changed feedback: %d %s", status, raw)
	}
	if _, err := env.st.GetTask(context.Background(), conflictTask.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("conflicted undo restored task: %v", err)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-operations/"+conflictOp+"/undo", map[string]any{"keep_feedback": true})
	if status != http.StatusOK || body["restored"] != true || body["feedback_removed"] != false {
		t.Fatalf("keep_feedback undo: %d %s", status, raw)
	}
	if _, err := env.st.GetDismissFeedback(context.Background(), conflictFB, env.acc.Wxid, env.now.Unix()); err != nil {
		t.Fatalf("keep_feedback removed feedback: %v", err)
	}

	// Revision unchanged + keep_feedback still deletes the feedback.
	sameTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	_, sameOp, sameFB := dismiss(sameTask, "req-undo-keep-same")
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-operations/"+sameOp+"/undo", map[string]any{"keep_feedback": true})
	if status != http.StatusOK || body["feedback_removed"] != true {
		t.Fatalf("keep_feedback same revision: %d %s", status, raw)
	}
	if _, err := env.st.GetDismissFeedback(context.Background(), sameFB, env.acc.Wxid, env.now.Unix()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("same revision feedback survived keep_feedback: %v", err)
	}

	// Task ID conflict and active duplicate conflict.
	conflictIDTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	_, idOp, _ := dismiss(conflictIDTask, "req-undo-id-conflict")
	blocker := conflictIDTask
	blocker.ID = conflictIDTask.ID
	blocker.Title = "占用原ID"
	blocker.DedupHash = ""
	if _, err := env.st.CreateTask(context.Background(), blocker); err != nil {
		t.Fatalf("create blocker task: %v", err)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-operations/"+idOp+"/undo", map[string]any{})
	if status != http.StatusConflict || body["code"] != "TASK_CONFLICT" {
		t.Fatalf("task id conflict undo: %d %s", status, raw)
	}

	dupTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	if _, err := env.st.UpdateTaskWith(context.Background(), dupTask.ID, func(task *store.Task) error {
		task.DedupHash = "dup-hash-v20"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, dupOp, _ := dismiss(dupTask, "req-undo-dup-conflict")
	dupOther := createTaskDirect(t, env, store.Task{
		Title: "另一活动重复任务", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testGroupA, DedupHash: "dup-hash-v20",
	})
	_ = dupOther
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-operations/"+dupOp+"/undo", map[string]any{})
	if status != http.StatusConflict || body["code"] != "DUPLICATE_ACTIVE_TASK" {
		t.Fatalf("duplicate active undo: %d %s", status, raw)
	}

	// Feedback already deleted -> undo still restores task.
	delFbTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	_, delOp, delFB := dismiss(delFbTask, "req-undo-fb-deleted")
	status, raw, _ = env.request(http.MethodDelete, "/v1/dismiss-feedback/"+delFB, map[string]any{"revision": 1})
	if status != http.StatusOK {
		t.Fatalf("delete feedback: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-operations/"+delOp+"/undo", map[string]any{})
	if status != http.StatusOK || body["restored"] != true || body["feedback_removed"] != false {
		t.Fatalf("undo after feedback delete: %d %s", status, raw)
	}
}

func TestV20DismissSharedTaskLockWithLegacyRoute(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)
	rawPost := func(path string, body any) int {
		data, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPost, "http://unix"+path, strings.NewReader(string(data)))
		if err != nil {
			return -1
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := env.client.Do(req)
		if err != nil {
			return -1
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	for i := 0; i < 8; i++ {
		task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
		rev := v20TaskRevFromAPI(t, env, task.ID)
		var wg sync.WaitGroup
		statuses := make([]int, 2)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			statuses[0] = rawPost("/v1/tasks/"+task.ID+"/dismiss", map[string]any{})
		}()
		go func() {
			defer wg.Done()
			<-start
			statuses[1] = rawPost("/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
				"request_id": fmt.Sprintf("req-lock-%d", i), "expected_task_revision": rev,
				"reason": "并发锁测试", "context_mode": "reason_only",
			})
		}()
		close(start)
		wg.Wait()
		okCount := 0
		for _, st := range statuses {
			if st == http.StatusOK {
				okCount++
			}
		}
		if okCount != 1 {
			t.Fatalf("iteration %d statuses=%v, want exactly one 200", i, statuses)
		}
		if _, err := env.st.GetTask(context.Background(), task.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("task %d survived concurrent dismiss: %v", i, err)
		}
		var fbCount, opCount int
		if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
			if err := tx.QueryRow(`SELECT COUNT(*) FROM dismiss_feedback WHERE source_task_id = ?`, task.ID).Scan(&fbCount); err != nil {
				return err
			}
			return tx.QueryRow(`SELECT COUNT(*) FROM dismiss_operations WHERE task_id = ?`, task.ID).Scan(&opCount)
		}); err != nil {
			t.Fatal(err)
		}
		if fbCount != opCount || fbCount > 1 {
			t.Fatalf("task %d orphan feedback/op: fb=%d op=%d", i, fbCount, opCount)
		}
	}
}

func v20Rename(from, to string) error { return os.Rename(from, to) }

func TestV20FeedbackManagementListPatchDeleteAndRecapture(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	now := env.now.Unix()
	anchor := v20GroupAnchorTime(env)
	expired := v20InsertFeedback(t, env, store.DismissFeedback{
		ID: "fb-expired", TaskTitle: "过期记录", Reason: "过期", SourceSeq: 1, SourceTime: anchor,
		ExpiresAt: now - 1,
	})
	other := v20InsertFeedback(t, env, store.DismissFeedback{
		ID: "fb-other", TaskTitle: "别的账号", Reason: "其他", SourceAccount: "other_acct",
		SourceTalker: testGroupA, SourceSeq: 1, SourceTime: anchor,
	})
	fb1 := v20InsertFeedback(t, env, store.DismissFeedback{
		ID: "fb-list-1", TaskTitle: "会议通知", Reason: "只是通知", SourceTalker: testGroupA,
		SourceTalkerName: "项目群", SourceSeq: 1, SourceTime: anchor, UpdatedAt: now - 5,
		ContextJSON: `[{"role":"other_1","content":"只是通知"}]`,
	})
	fb2 := v20InsertFeedback(t, env, store.DismissFeedback{
		ID: "fb-list-2", TaskTitle: "拼单接龙", Reason: "拼单不算任务", SourceTalker: testGroupA,
		SourceTalkerName: "项目群", SourceSeq: 1, SourceTime: anchor, UpdatedAt: now - 10,
	})
	fb3 := v20InsertFeedback(t, env, store.DismissFeedback{
		ID: "fb-list-3", TaskTitle: "活动海报", Reason: "宣传不建待办", SourceTalker: "group_b@chatroom",
		SourceTalkerName: "测试群B", SourceSeq: 0, SourceTime: 0, UpdatedAt: now - 20,
	})
	_ = expired
	_ = other
	_ = fb1

	// List: only valid same-account rows count; talks is always full and unfiltered.
	status, raw, list := env.request(http.MethodGet, "/v1/dismiss-feedback?limit=1&offset=0", nil)
	if status != http.StatusOK || list["total"] != float64(3) || list["limit"] != float64(1) || list["offset"] != float64(0) {
		t.Fatalf("list first page: %d %s", status, raw)
	}
	items, _ := list["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != fb1.ID {
		t.Fatalf("list first page items = %s", raw)
	}
	firstItem := items[0].(map[string]any)
	if firstItem["context_digest"] == "" || firstItem["messages"] == nil {
		t.Fatalf("list item missing view fields: %s", raw)
	}
	talks, _ := list["talks"].([]any)
	if len(talks) != 2 {
		t.Fatalf("talks len = %d: %s", len(talks), raw)
	}
	seenTalk := map[string]float64{}
	for _, tr := range talks {
		tm := tr.(map[string]any)
		seenTalk[tm["talker"].(string)] = tm["count"].(float64)
	}
	if seenTalk[testGroupA] != 2 || seenTalk["group_b@chatroom"] != 1 {
		t.Fatalf("talk counts = %v: %s", seenTalk, raw)
	}
	// Filter by talker + query; total reflects filter, talks remains full account list.
	status, raw, filtered := env.request(http.MethodGet, "/v1/dismiss-feedback?talker=group_b%40chatroom&q=宣传", nil)
	if status != http.StatusOK || filtered["total"] != float64(1) {
		t.Fatalf("filtered list: %d %s", status, raw)
	}
	if len(filtered["talks"].([]any)) != 2 {
		t.Fatalf("filtered list talks truncated: %s", raw)
	}
	status, raw, _ = env.request(http.MethodGet, "/v1/dismiss-feedback?limit=51", nil)
	if status != http.StatusOK || len(raw) == 0 {
		t.Fatalf("limit clamp: %d %s", status, raw)
	}
	status, raw, _ = env.request(http.MethodGet, "/v1/dismiss-feedback?limit=0", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("limit 0: %d %s", status, raw)
	}
	status, raw, _ = env.request(http.MethodGet, "/v1/dismiss-feedback?offset=-1", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("negative offset: %d %s", status, raw)
	}

	// Get enforces account + expiry.
	status, raw, got := env.request(http.MethodGet, "/v1/dismiss-feedback/"+fb1.ID, nil)
	if status != http.StatusOK || got["item"].(map[string]any)["id"] != fb1.ID {
		t.Fatalf("get feedback: %d %s", status, raw)
	}
	for _, id := range []string{expired.ID, other.ID, "missing"} {
		status, raw, _ = env.request(http.MethodGet, "/v1/dismiss-feedback/"+id, nil)
		if status != http.StatusNotFound {
			t.Fatalf("get %s: %d %s", id, status, raw)
		}
	}

	// PATCH validation, stale revision, success + SSE + refresh expiry.
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"empty reason", map[string]any{"reason": "   ", "revision": 1}},
		{"revision zero", map[string]any{"reason": "有效", "revision": 0}},
		{"too long", map[string]any{"reason": strings.Repeat("长", 161), "revision": 1}},
	} {
		status, raw, _ = env.request(http.MethodPatch, "/v1/dismiss-feedback/"+fb1.ID, tc.body)
		if status != http.StatusBadRequest {
			t.Fatalf("patch %s: %d %s", tc.name, status, raw)
		}
	}
	v20ExecSQL(t, env, `UPDATE dismiss_feedback SET expires_at = ? WHERE id = ?`, now-1, fb1.ID)
	status, raw, _ = env.request(http.MethodPatch, "/v1/dismiss-feedback/"+fb1.ID, map[string]any{"reason": "已过期", "revision": 1})
	if status != http.StatusNotFound {
		t.Fatalf("patch expired: %d %s", status, raw)
	}
	v20ExecSQL(t, env, `UPDATE dismiss_feedback SET expires_at = ? WHERE id = ?`, now+store.FeedbackExpirySeconds, fb1.ID)
	status, raw, _ = env.request(http.MethodPatch, "/v1/dismiss-feedback/"+fb1.ID, map[string]any{"reason": "原因2", "revision": 2})
	if status != http.StatusConflict {
		t.Fatalf("patch stale revision: %d %s", status, raw)
	}
	status, raw, patched := env.request(http.MethodPatch, "/v1/dismiss-feedback/"+fb1.ID, map[string]any{
		"reason": "  更新后的原因 13800138000  ", "revision": 1,
	})
	item := patched["item"].(map[string]any)
	if status != http.StatusOK || item["revision"] != float64(2) || strings.Contains(item["reason"].(string), "13800138000") ||
		item["expires_at"] != float64(now+store.FeedbackExpirySeconds) {
		t.Fatalf("patch success: %d %s", status, raw)
	}
	ev, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "feedback.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "updated" && m["id"] == fb1.ID && m["revision"] == float64(2)
	})
	if !ok || ev.data == "" {
		t.Fatalf("missing feedback updated SSE: %+v", sse.snapshot())
	}

	// DELETE revision conflict then success + SSE.
	status, raw, _ = env.request(http.MethodDelete, "/v1/dismiss-feedback/"+fb1.ID+"?revision=1", nil)
	if status != http.StatusConflict {
		t.Fatalf("delete stale: %d %s", status, raw)
	}
	status, raw, deleted := env.request(http.MethodDelete, "/v1/dismiss-feedback/"+fb1.ID, map[string]any{"revision": 2})
	if status != http.StatusOK || deleted["deleted"] != true || deleted["id"] != fb1.ID {
		t.Fatalf("delete success: %d %s", status, raw)
	}
	_, ok = sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "feedback.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "deleted" && m["id"] == fb1.ID && m["revision"] == float64(2)
	})
	if !ok {
		t.Fatalf("missing feedback deleted SSE: %+v", sse.snapshot())
	}
	status, raw, _ = env.request(http.MethodGet, "/v1/dismiss-feedback/"+fb1.ID, nil)
	if status != http.StatusNotFound {
		t.Fatalf("get deleted: %d %s", status, raw)
	}

	// Zero anchor: preview and recapture both refuse with ANCHOR_UNAVAILABLE.
	status, raw, body := env.request(http.MethodGet, "/v1/dismiss-feedback/"+fb3.ID+"/recapture-preview", nil)
	if status != http.StatusBadRequest || body["code"] != "ANCHOR_UNAVAILABLE" {
		t.Fatalf("zero anchor preview: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-feedback/"+fb3.ID+"/recapture", map[string]any{
		"revision": 1, "expected_context_digest": "anything",
	})
	if status != http.StatusBadRequest || body["code"] != "ANCHOR_UNAVAILABLE" {
		t.Fatalf("zero anchor recapture: %d %s", status, raw)
	}

	// Valid anchor recapture: preview, required digest, digest mismatch, revision
	// conflict, success + SSE, stale revision.
	status, raw, prev := env.request(http.MethodGet, "/v1/dismiss-feedback/"+fb2.ID+"/recapture-preview", nil)
	if status != http.StatusOK || prev["context_status"] != "captured" || prev["revision"] != float64(1) ||
		prev["context_digest"] == "" || prev["messages"] == nil {
		t.Fatalf("recapture preview: %d %s", status, raw)
	}
	digest := prev["context_digest"].(string)
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-feedback/"+fb2.ID+"/recapture", map[string]any{
		"revision": 1, "expected_context_digest": "",
	})
	if status != http.StatusBadRequest || body["code"] != "EXPECTED_CONTEXT_DIGEST_REQUIRED" {
		t.Fatalf("recapture missing digest: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-feedback/"+fb2.ID+"/recapture", map[string]any{
		"revision": 1, "expected_context_digest": "wrong-digest",
	})
	if status != http.StatusConflict || body["code"] != "CONTEXT_CHANGED" || body["context_digest"] != digest || body["messages"] == nil {
		t.Fatalf("recapture digest mismatch: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-feedback/"+fb2.ID+"/recapture", map[string]any{
		"revision": 2, "expected_context_digest": digest,
	})
	if status != http.StatusConflict || body["code"] != "FEEDBACK_CHANGED" {
		t.Fatalf("recapture stale revision: %d %s", status, raw)
	}
	status, raw, recaptured := env.request(http.MethodPost, "/v1/dismiss-feedback/"+fb2.ID+"/recapture", map[string]any{
		"revision": 1, "expected_context_digest": digest,
	})
	if status != http.StatusOK || recaptured["revision"] != float64(2) || recaptured["context_status"] != "captured" ||
		recaptured["context_digest"] != digest || recaptured["messages"] == nil {
		t.Fatalf("recapture success: %d %s", status, raw)
	}
	recItem := recaptured["item"].(map[string]any)
	if recItem["revision"] != float64(2) || recItem["context_digest"] != digest {
		t.Fatalf("recapture item: %s", raw)
	}
	_, ok = sse.waitFor(time.Second, func(ev sseEvent) bool {
		if ev.name != "feedback.changed" {
			return false
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		return m["action"] == "updated" && m["id"] == fb2.ID && m["revision"] == float64(2)
	})
	if !ok {
		t.Fatalf("missing recapture SSE: %+v", sse.snapshot())
	}

	// Legacy feedback requires explicit include_legacy_context on recapture.
	legacyFB := v20InsertFeedback(t, env, store.DismissFeedback{
		ID: "fb-legacy", TaskTitle: "旧反馈", Reason: "历史原因", SourceTalker: testGroupA,
		SourceTalkerName: "项目群", SourceSeq: 1, SourceTime: anchor,
		ContextStatus: store.FeedbackContextLegacyUnverified,
	})
	status, raw, legPrev := env.request(http.MethodGet, "/v1/dismiss-feedback/"+legacyFB.ID+"/recapture-preview", nil)
	if status != http.StatusOK || legPrev["context_status"] != "legacy_unverified" || legPrev["context_digest"] == "" {
		t.Fatalf("legacy recapture preview: %d %s", status, raw)
	}
	legDigest := legPrev["context_digest"].(string)
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-feedback/"+legacyFB.ID+"/recapture", map[string]any{
		"revision": 1, "expected_context_digest": legDigest,
	})
	if status != http.StatusBadRequest || body["code"] != "LEGACY_CONFIRM_REQUIRED" {
		t.Fatalf("legacy recapture confirm: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-feedback/"+legacyFB.ID+"/recapture", map[string]any{
		"revision": 1, "expected_context_digest": legDigest, "include_legacy_context": true,
	})
	if status != http.StatusOK || body["context_status"] != "legacy_unverified" || body["revision"] != float64(2) {
		t.Fatalf("legacy recapture success: %d %s", status, raw)
	}
}

func TestV20DismissContextTaskShapeAndAccountChecks(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)

	// Private chat task -> UNSUPPORTED_TASK; wrong account -> 404.
	private := createTaskDirect(t, env, store.Task{
		Title: "私聊", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testFriendA, SourceSeq: 1, SourceTime: env.now.Unix() - 600,
	})
	status, raw, body := env.request(http.MethodGet, "/v1/tasks/"+private.ID+"/dismiss-context", nil)
	if status != http.StatusOK || body["context_status"] != "unsupported" || len(body["messages"].([]any)) != 0 {
		t.Fatalf("private dismiss-context: %d %s", status, raw)
	}
	other := createTaskDirect(t, env, store.Task{
		Title: "其他账号任务", SourceType: "wechat", SourceAccount: "other_account",
		SourceTalker: testGroupA, SourceTalkerName: "项目群", SourceSeq: 1, SourceTime: v20GroupAnchorTime(env),
	})
	status, raw, _ = env.request(http.MethodGet, "/v1/tasks/"+other.ID+"/dismiss-context", nil)
	if status != http.StatusNotFound {
		t.Fatalf("cross-account dismiss-context: %d %s", status, raw)
	}
	group := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+group.ID+"/dismiss-context", nil)
	if status != http.StatusOK || body["task_revision"] != v20TaskRevFromAPI(t, env, group.ID) ||
		body["context_status"] != "captured" || body["context_digest"] == "" || len(body["messages"].([]any)) != 2 {
		t.Fatalf("group dismiss-context: %d %s", status, raw)
	}

	// Server without account (no config account and no WeChat service) => 400 ACCOUNT_UNAVAILABLE.
	emptyHome, err := config.ResolveHome(filepath.Join(t.TempDir(), "empty"))
	if err != nil {
		t.Fatal(err)
	}
	if err := emptyHome.Ensure(); err != nil {
		t.Fatal(err)
	}
	emptyCfg, err := config.NewManager(emptyHome.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	srvNoAcct, err := NewServer(Options{
		SocketPath: filepath.Join(t.TempDir(), "noacct.sock"),
		Store:      env.st, Config: emptyCfg, Secrets: env.mem, Events: NewHub(),
		Now: func() time.Time { return env.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srvNoAcct.Handler())
	defer ts.Close()
	httpDo := func(method, path string, body any) (int, string) {
		var rdr *strings.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = strings.NewReader(string(b))
		} else {
			rdr = strings.NewReader("")
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		buf := new(strings.Builder)
		_, _ = fmt.Fprint(buf, "")
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		b, _ := json.Marshal(out)
		return resp.StatusCode, string(b)
	}
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/v1/dismiss-feedback", nil},
		{http.MethodGet, "/v1/dismiss-feedback/some-id", nil},
		{http.MethodPatch, "/v1/dismiss-feedback/some-id", map[string]any{"reason": "x", "revision": 1}},
		{http.MethodDelete, "/v1/dismiss-feedback/some-id", map[string]any{"revision": 1}},
		{http.MethodGet, "/v1/dismiss-feedback/some-id/recapture-preview", nil},
		{http.MethodPost, "/v1/dismiss-feedback/some-id/recapture", map[string]any{"revision": 1, "expected_context_digest": "x"}},
		{http.MethodGet, "/v1/tasks/some-id/dismiss-context", nil},
		{http.MethodPost, "/v1/tasks/some-id/dismiss-with-feedback", map[string]any{"request_id": "r", "expected_task_revision": "rev", "reason": "x", "context_mode": "fresh"}},
		{http.MethodPost, "/v1/dismiss-operations/some-id/undo", map[string]any{}},
	} {
		code, raw := httpDo(tc.method, tc.path, tc.body)
		if code != http.StatusBadRequest || !strings.Contains(raw, "ACCOUNT_UNAVAILABLE") {
			t.Fatalf("no-account %s %s: %d %s", tc.method, tc.path, code, raw)
		}
	}
}

func TestV20ConfigJournalBusyPartialFailureAndReplay(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)

	// Fill the journal with 64 live incomplete entries; the next config-writing
	// dismiss must return 503 CONFIG_OPS_BUSY without touching the task.
	now := env.now.Unix()
	if _, err := env.cfgMgr.Update(func(c *config.Config) error {
		for i := 0; i < config.MaxAppliedDismissConfigOps; i++ {
			if err := c.RecordAppliedDismissConfigOp(config.AppliedDismissConfigOp{
				RequestID: fmt.Sprintf("busy-req-%02d", i), SourceAccount: env.acc.Wxid,
				RequestFingerprint: fmt.Sprintf("fingerprint-%02d", i), AddedKeyword: fmt.Sprintf("kw-%02d", i),
				AppliedAt: now,
			}, now, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed journal: %v", err)
	}
	busyTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	busyRev := v20TaskRevFromAPI(t, env, busyTask.ID)
	busyReq := map[string]any{
		"request_id": "req-busy", "expected_task_revision": busyRev,
		"reason": "日志满", "context_mode": "fresh", "noise_keyword": "新词",
	}
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+busyTask.ID+"/dismiss-with-feedback", busyReq)
	if status != http.StatusServiceUnavailable || body["code"] != "CONFIG_OPS_BUSY" {
		t.Fatalf("journal busy: %d %s", status, raw)
	}
	if _, err := env.st.GetTask(context.Background(), busyTask.ID); err != nil {
		t.Fatalf("busy request deleted task: %v", err)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback WHERE source_task_id = ?`, busyTask.ID); n != 0 {
		t.Fatalf("busy request inserted feedback: %d", n)
	}

	// A completed operation receipt lets RecordAppliedDismissConfigOp prune one
	// old entry, after which the same task can be dismissed.
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO dismiss_operations
			(id, request_id, task_id, source_account, request_fingerprint, task_snapshot_json, feedback_id, feedback_revision, state, result_json, created_at, undo_expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 1, 'committed', '{}', ?, ?)`,
			"old-op-busy", "busy-req-00", "old-task", env.acc.Wxid, "fingerprint-00", "", "old-fb", now-10, now-10)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, raw, resp := env.request(http.MethodPost, "/v1/tasks/"+busyTask.ID+"/dismiss-with-feedback", busyReq)
	if status != http.StatusOK || resp["operation_state"] != "committed" {
		t.Fatalf("dismiss after prune: %d %s", status, raw)
	}
	if len(env.cfgMgr.Current().AppliedDismissConfigOps) != config.MaxAppliedDismissConfigOps {
		t.Fatalf("journal len = %d", len(env.cfgMgr.Current().AppliedDismissConfigOps))
	}

	// Partial failure: config write succeeds, SQLite transaction fails -> 500
	// CONFIG_APPLIED_DISMISS_FAILED, task remains, journal holds request_id;
	// retry with the same request_id succeeds without duplicating config.
	partialTask := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	partialReq := map[string]any{
		"request_id": "req-partial", "expected_task_revision": v20TaskRevFromAPI(t, env, partialTask.ID),
		"reason": "部分失败重试", "context_mode": "fresh", "mute_chat": true, "noise_keyword": "部分失败关键词",
	}
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER fail_feedback_insert BEFORE INSERT ON dismiss_feedback
			BEGIN SELECT RAISE(ABORT, 'forced feedback failure'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+partialTask.ID+"/dismiss-with-feedback", partialReq)
	if status != http.StatusInternalServerError || body["code"] != "CONFIG_APPLIED_DISMISS_FAILED" ||
		body["muted_chat"] != testGroupA || body["added_keyword"] != "部分失败关键词" || body["config_changed"] != true {
		t.Fatalf("partial failure: %d %s", status, raw)
	}
	if _, err := env.st.GetTask(context.Background(), partialTask.ID); err != nil {
		t.Fatalf("partial failure deleted task: %v", err)
	}
	if n := v20QuerySQLInt(t, env, `SELECT COUNT(*) FROM dismiss_feedback WHERE source_task_id = ?`, partialTask.ID); n != 0 {
		t.Fatalf("partial failure wrote feedback: %d", n)
	}
	cfgAfterFail := env.cfgMgr.Current()
	if _, ok := cfgAfterFail.FindAppliedDismissConfigOp("req-partial", now); !ok {
		t.Fatalf("partial failure journal missing: %+v", cfgAfterFail.AppliedDismissConfigOps)
	}
	countIn := func(list []string, want string) int {
		n := 0
		for _, v := range list {
			if v == want {
				n++
			}
		}
		return n
	}
	if countIn(cfgAfterFail.IgnoreSessions, testGroupA) != 1 || countIn(cfgAfterFail.NoiseKeywords, "部分失败关键词") != 1 {
		t.Fatalf("partial failure config writes = %+v", cfgAfterFail)
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" }); !ok {
		t.Fatalf("missing config.changed on partial failure: %+v", sse.snapshot())
	}
	if err := env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DROP TRIGGER fail_feedback_insert`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, raw, resp = env.request(http.MethodPost, "/v1/tasks/"+partialTask.ID+"/dismiss-with-feedback", partialReq)
	if status != http.StatusOK || resp["operation_state"] != "committed" || resp["muted_chat"] != testGroupA ||
		resp["added_keyword"] != "部分失败关键词" || resp["config_changed"] != true {
		t.Fatalf("retry after partial failure: %d %s", status, raw)
	}
	cfgAfterRetry := env.cfgMgr.Current()
	if countIn(cfgAfterRetry.IgnoreSessions, testGroupA) != 1 || countIn(cfgAfterRetry.NoiseKeywords, "部分失败关键词") != 1 {
		t.Fatalf("retry duplicated config: %+v", cfgAfterRetry)
	}
}

func TestV20RestoreRequestIDIdempotencyAndOriginPreservation(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := createTaskDirect(t, env, store.Task{
		Title: "恢复任务", Detail: "原始详情", Status: "done", Priority: "high", Platform: "macos",
		SourceType: "wechat", SourceAccount: env.acc.Wxid, SourceTalker: testGroupA, SourceTalkerName: "项目群",
		SourceSeq: 9, SourceTime: 777, OriginSourceSeq: 3, OriginSourceTime: 333,
		CompletedAt: env.now.Unix() - 30,
	})
	// Delete it so restore actually creates a row.
	if err := env.st.DeleteTask(context.Background(), task.ID); err != nil {
		t.Fatal(err)
	}
	blocker := createTaskDirect(t, env, store.Task{
		Title: "占用固定ID", SourceType: "manual", ID: task.ID,
	})
	_ = blocker
	body := map[string]any{
		"request_id": "restore-req-1", "id": task.ID,
		"title": "恢复任务", "detail": "原始详情", "status": "done", "priority": "high",
		"platform": "macos", "source_type": "wechat", "source_account": env.acc.Wxid,
		"source_talker": testGroupA, "source_talker_name": "项目群",
		"source_seq": 9, "source_time": 777,
		"origin_source_seq": 3, "origin_source_time": 333,
		"completed_at": env.now.Unix() - 30,
	}
	status, raw, resp := env.request(http.MethodPost, "/v1/tasks/restore", body)
	if status != http.StatusCreated {
		t.Fatalf("restore: %d %s", status, raw)
	}
	createdTask := resp["task"].(map[string]any)
	createdID, _ := createdTask["id"].(string)
	if createdID == "" || createdID == task.ID {
		t.Fatalf("restore did not allocate a new ID after collision: %s", raw)
	}
	if createdTask["origin_source_seq"] != float64(3) || createdTask["origin_source_time"] != float64(333) ||
		createdTask["source_seq"] != float64(9) || createdTask["source_time"] != float64(777) ||
		createdTask["source_account"] != env.acc.Wxid || createdTask["completed_at"] == nil ||
		resp["task_revision"] == "" {
		t.Fatalf("restored task fields = %s", raw)
	}
	// Retry same request_id after original ID was re-assigned a brand new ULID:
	// must return the same task, never create another.
	status, raw, retry := env.request(http.MethodPost, "/v1/tasks/restore", body)
	if status != http.StatusCreated {
		t.Fatalf("restore retry: %d %s", status, raw)
	}
	retryID := retry["task"].(map[string]any)["id"].(string)
	if retryID != createdID {
		t.Fatalf("restore retry id = %q want %q", retryID, createdID)
	}
	// Count active tasks with this title: one restored + one blocker occupying old ID.
	var count int
	_ = env.st.WithWriteTx(context.Background(), func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT COUNT(*) FROM tasks WHERE title = '恢复任务'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&count)
		}
		return nil
	})
	if count != 1 {
		t.Fatalf("restore retry duplicated task rows: %d", count)
	}
	stored, err := env.st.GetTask(context.Background(), createdID)
	if err != nil || stored.OriginSourceSeq != 3 || stored.OriginSourceTime != 333 || stored.SourceSeq != 9 || stored.SourceTime != 777 ||
		stored.CompletedAt != env.now.Unix()-30 {
		t.Fatalf("stored restored task = %+v err=%v", stored, err)
	}
}

func TestV20ApprovePreconditionValidationAndKeywordCaps(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	v20Decrypt(t, env)
	anchor := v20GroupAnchorTime(env)

	// Static body validation before task lookup.
	task := v20CreateGroupTask(t, env, 1, anchor)
	rev := v20TaskRevFromAPI(t, env, task.ID)
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"missing request_id", map[string]any{"request_id": "", "expected_task_revision": rev, "reason": "x", "context_mode": "fresh"}},
		{"missing revision", map[string]any{"request_id": "r1", "expected_task_revision": "", "reason": "x", "context_mode": "fresh"}},
		{"empty reason", map[string]any{"request_id": "r2", "expected_task_revision": rev, "reason": "   ", "context_mode": "fresh"}},
		{"reason too long", map[string]any{"request_id": "r3", "expected_task_revision": rev, "reason": strings.Repeat("字", 161), "context_mode": "fresh"}},
		{"keyword too long", map[string]any{"request_id": "r4", "expected_task_revision": rev, "reason": "x", "context_mode": "fresh", "noise_keyword": strings.Repeat("词", 65)}},
	} {
		status, raw, _ := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", tc.body)
		if status != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", tc.name, status, raw)
		}
	}
	if _, err := env.st.GetTask(context.Background(), task.ID); err != nil {
		t.Fatalf("validation failure deleted task: %v", err)
	}
	// Keyword capacity cap (default 100) -> BAD_REQUEST without task deletion.
	if _, err := env.cfgMgr.Update(func(c *config.Config) error {
		c.NoiseKeywords = make([]string, 0, 100)
		for i := 0; i < 100; i++ {
			c.NoiseKeywords = append(c.NoiseKeywords, fmt.Sprintf("已有词%03d", i))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status, raw, _ := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "r-kwcap", "expected_task_revision": rev, "reason": "x", "context_mode": "fresh", "noise_keyword": "第101词",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("keyword cap: %d %s", status, raw)
	}
	if _, err := env.st.GetTask(context.Background(), task.ID); err != nil {
		t.Fatalf("keyword cap deleted task: %v", err)
	}
	// Existing keyword should not be duplicated and should fit capacity.
	if _, err := env.cfgMgr.Update(func(c *config.Config) error { c.NoiseKeywords = []string{"已有词"}; return nil }); err != nil {
		t.Fatal(err)
	}
	status, raw, resp := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "r-kwdup", "expected_task_revision": rev, "reason": "x", "context_mode": "fresh", "noise_keyword": "已有词",
	})
	if status != http.StatusOK || resp["config_changed"] != false || resp["added_keyword"] != "" {
		t.Fatalf("duplicate keyword: %d %s", status, raw)
	}
	if len(env.cfgMgr.Current().NoiseKeywords) != 1 {
		t.Fatalf("duplicate keyword stored: %+v", env.cfgMgr.Current().NoiseKeywords)
	}
}
