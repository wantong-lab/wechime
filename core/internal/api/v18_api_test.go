package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/store"
)

func TestV18HealthAndSyncCoverageEndpoints(t *testing.T) {
	env := newTestEnv(t, envOptions{})
	ctx := context.Background()
	account := env.acc.Wxid
	now := env.now

	// Seed one healthy deferred session, one failed session and voice totals.
	if err := env.st.MarkSessionsDeferred(ctx, account, []store.SessionDeferral{{Talker: "deferred_a"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.st.FailSessionSync(ctx, account, "failed_a", "read_error", now, 0); err != nil {
		t.Fatal(err)
	}
	// Voice count on an existing committed state row.
	if _, err := env.st.CommitSessionSync(ctx, account, "committed_a", 0, 0, now, 3); err != nil {
		t.Fatal(err)
	}
	// Latest completed run for the active account; a newer running run ignored.
	if _, err := env.st.CreateSyncRun(ctx, store.SyncRun{
		Mode: "incremental", Trigger: "manual", Account: account, Status: "running",
		StartedAt: now.Add(-2 * time.Minute).Unix(), SessionsDeferred: 99, SkippedVoiceMessages: 99,
	}); err != nil {
		t.Fatal(err)
	}
	completed, err := env.st.CreateSyncRun(ctx, store.SyncRun{
		Mode: "incremental", Trigger: "manual", Account: account, Status: "completed",
		StartedAt: now.Add(-time.Minute).Unix(), SessionsDeferred: 4, SkippedVoiceMessages: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.st.FinishSyncRun(ctx, completed); err != nil {
		t.Fatal(err)
	}

	status, raw, cov := env.request(http.MethodGet, "/v1/sync/coverage", nil)
	if status != http.StatusOK || cov["ok"] != true || cov["account"] != account {
		t.Fatalf("coverage response = %d %s", status, raw)
	}
	want := map[string]float64{
		"deferred_sessions": 1, "failed_sessions": 1, "oldest_deferred_at": float64(now.Unix()),
		"skipped_voice_total": 3, "last_run_sessions_deferred": 4, "last_run_skipped_voice": 2,
	}
	for key, w := range want {
		if cov[key] != w {
			t.Fatalf("coverage[%s] = %v, want %v (%s)", key, cov[key], w, raw)
		}
	}
	for _, key := range []string{"ok", "account", "deferred_sessions", "failed_sessions", "oldest_deferred_at", "skipped_voice_total", "last_run_sessions_deferred", "last_run_skipped_voice"} {
		if _, ok := cov[key]; !ok {
			t.Fatalf("coverage missing key %q: %s", key, raw)
		}
	}

	status, raw, health := env.request(http.MethodGet, "/v1/health", nil)
	if status != http.StatusOK || health["ok"] != true || health["status"] != "ok" {
		t.Fatalf("health = %d %s", status, raw)
	}
	for _, key := range []string{"version", "started_at", "uptime_sec", "sync_running", "time", "deferred_sessions", "last_run_sessions_deferred"} {
		if _, ok := health[key]; !ok {
			t.Fatalf("health missing %q: %s", key, raw)
		}
	}
	if health["deferred_sessions"] != float64(1) || health["last_run_sessions_deferred"] != float64(4) {
		t.Fatalf("health coverage fields = %s", raw)
	}
}

func TestV18SyncRunsTerminalFieldsAndAsyncContract(t *testing.T) {
	env := newTestEnv(t, envOptions{})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	// Wide profile ensures the client path is exercised as well.
	if _, err := env.cfgMgr.Update(func(c *config.Config) error {
		c.LLMBackend = "openai_compatible"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status, raw, body := env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "incremental"})
	if status != http.StatusAccepted || body["ok"] != true {
		t.Fatalf("POST /v1/sync = %d %s", status, raw)
	}
	runID, _ := body["run_id"].(string)
	if runID == "" {
		t.Fatalf("missing run_id: %s", raw)
	}
	run := env.waitSyncRun(runID, 5*time.Second)
	for _, key := range []string{"sessions_deferred", "skipped_voice_messages"} {
		if _, ok := run[key]; !ok {
			t.Fatalf("run missing terminal field %q: %v", key, run)
		}
	}
	// GET /v1/sync/runs/{id} read-only endpoint returns the same terminal fields.
	status, raw, one := env.request(http.MethodGet, "/v1/sync/runs/"+runID, nil)
	if status != http.StatusOK || one["ok"] != true {
		t.Fatalf("GET sync run = %d %s", status, raw)
	}
	runObj, _ := one["run"].(map[string]any)
	if runObj == nil || runObj["id"] != runID {
		t.Fatalf("GET sync run payload = %s", raw)
	}
	for _, key := range []string{"sessions_deferred", "skipped_voice_messages"} {
		if _, ok := runObj[key]; !ok {
			t.Fatalf("GET sync run missing %q: %s", key, raw)
		}
	}
	if status, _, _ := env.request(http.MethodGet, "/v1/sync/runs/DOES_NOT_EXIST", nil); status != http.StatusNotFound {
		t.Fatalf("unknown sync run status = %d", status)
	}
	// SSE sync.completed also carries both new fields.
	if ev, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "sync.completed" }); !ok {
		t.Fatalf("sync.completed missing: %+v", sse.snapshot())
	} else {
		var m map[string]any
		if err := json.Unmarshal([]byte(ev.data), &m); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"sessions_deferred", "skipped_voice_messages"} {
			if _, ok := m[key]; !ok {
				t.Fatalf("sync.completed missing %q: %s", key, ev.data)
			}
		}
		if strings.Contains(ev.data, "reason") {
			t.Fatalf("sync.completed leaked model reason: %s", ev.data)
		}
	}
}
