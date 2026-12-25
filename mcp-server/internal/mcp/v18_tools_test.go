package mcp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestV18ServerVersion(t *testing.T) {
	if DefaultVersion != "1.9.0" {
		t.Fatalf("DefaultVersion = %q, want 1.9.0", DefaultVersion)
	}

	sock := shortSocketPath(t)
	responses, stderr := runMCP(t, sock, requestLine(t, 1, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "v18-test", "version": "1.8.0"},
	}))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	result, ok := responses[0]["result"].(map[string]any)
	if !ok {
		t.Fatalf("initialize missing result: %v", responses[0])
	}
	if result["protocolVersion"] != latestProtocolVersion {
		t.Fatalf("protocolVersion = %v, want %s", result["protocolVersion"], latestProtocolVersion)
	}
	serverInfo, ok := result["serverInfo"].(map[string]any)
	if !ok {
		t.Fatalf("initialize missing serverInfo: %v", result)
	}
	if serverInfo["name"] != ServerName {
		t.Fatalf("serverInfo.name = %v, want %s", serverInfo["name"], ServerName)
	}
	if serverInfo["version"] != "1.9.0" {
		t.Fatalf("serverInfo.version = %v, want 1.9.0", serverInfo["version"])
	}
}

func TestV18CoreHealthCoveragePassthrough(t *testing.T) {
	healthHandler := func(payload map[string]any) func(recordedRequest) (int, string) {
		return func(rec recordedRequest) (int, string) {
			if rec.Method != http.MethodGet || rec.Path != "/v1/health" {
				return http.StatusNotFound, `{"error":"not found"}`
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				return http.StatusInternalServerError, `{"error":"encode failed"}`
			}
			return http.StatusOK, string(encoded)
		}
	}

	t.Run("integer_coverage_fields", func(t *testing.T) {
		payload := map[string]any{
			"ok":                         true,
			"status":                     "ok",
			"version":                    "1.8.0",
			"started_at":                 1798020000,
			"uptime_sec":                 42,
			"sync_running":               false,
			"time":                       1798020042,
			"last_run_sessions_deferred": 2,
			"deferred_sessions":          5,
			"skipped_voice_total":        9,
		}
		mock := startMockCore(t, healthHandler(payload))
		view := expectSingleToolCall(t, mock, "core_health", nil)
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		for key, want := range map[string]any{
			"ok":                         true,
			"status":                     "ok",
			"version":                    "1.8.0",
			"started_at":                 float64(1798020000),
			"uptime_sec":                 float64(42),
			"sync_running":               false,
			"time":                       float64(1798020042),
			"last_run_sessions_deferred": float64(2),
			"deferred_sessions":          float64(5),
			"skipped_voice_total":        float64(9),
		} {
			if view.Structured[key] != want {
				t.Fatalf("core_health[%q] = %v, want %v", key, view.Structured[key], want)
			}
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Path != "/v1/health" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
	})

	t.Run("deferred_session_list", func(t *testing.T) {
		payload := map[string]any{
			"ok":                         true,
			"status":                     "ok",
			"version":                    "1.8.0",
			"last_run_sessions_deferred": 2,
			"deferred_sessions": []any{
				map[string]any{"talker": "alice@chatroom", "reason": "voice_only", "messages": 4},
				map[string]any{"talker": "bob@chatroom", "reason": "budget", "messages": 2},
			},
			"skipped_voice_total": 6,
		}
		mock := startMockCore(t, healthHandler(payload))
		view := expectSingleToolCall(t, mock, "core_health", nil)
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["last_run_sessions_deferred"] != float64(2) ||
			view.Structured["skipped_voice_total"] != float64(6) {
			t.Fatalf("coverage counters altered: %v", view.Structured)
		}
		sessions, ok := view.Structured["deferred_sessions"].([]any)
		if !ok || len(sessions) != 2 {
			t.Fatalf("deferred_sessions altered: %v", view.Structured["deferred_sessions"])
		}
		first, ok := sessions[0].(map[string]any)
		if !ok {
			t.Fatalf("deferred_sessions[0] is not an object: %v", sessions[0])
		}
		if first["talker"] != "alice@chatroom" || first["reason"] != "voice_only" || first["messages"] != float64(4) {
			t.Fatalf("deferred_sessions[0] fields altered: %v", first)
		}
		second, ok := sessions[1].(map[string]any)
		if !ok {
			t.Fatalf("deferred_sessions[1] is not an object: %v", sessions[1])
		}
		if second["talker"] != "bob@chatroom" || second["reason"] != "budget" || second["messages"] != float64(2) {
			t.Fatalf("deferred_sessions[1] fields altered: %v", second)
		}
	})

	t.Run("scrubs_nested_secrets", func(t *testing.T) {
		const (
			hexSecret = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
			apiSecret = "sk-live-healthsecret123456"
		)
		payload := map[string]any{
			"ok":                         true,
			"status":                     "ok",
			"version":                    "1.8.0",
			"last_run_sessions_deferred": 1,
			"deferred_sessions": []any{
				map[string]any{
					"talker":  "123@chatroom",
					"reason":  "voice_only",
					"raw_key": hexSecret,
					"note":    "token " + hexSecret + " key " + apiSecret,
				},
			},
			"skipped_voice_total": 3,
		}
		mock := startMockCore(t, healthHandler(payload))
		view := expectSingleToolCall(t, mock, "core_health", nil)
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["last_run_sessions_deferred"] != float64(1) ||
			view.Structured["skipped_voice_total"] != float64(3) {
			t.Fatalf("coverage counters altered: %v", view.Structured)
		}
		sessions, ok := view.Structured["deferred_sessions"].([]any)
		if !ok || len(sessions) != 1 {
			t.Fatalf("deferred_sessions altered: %v", view.Structured["deferred_sessions"])
		}
		entry, ok := sessions[0].(map[string]any)
		if !ok {
			t.Fatalf("deferred_sessions[0] is not an object: %v", sessions[0])
		}
		if entry["talker"] != "123@chatroom" || entry["reason"] != "voice_only" {
			t.Fatalf("deferred session metadata altered: %v", entry)
		}
		if entry["raw_key"] != "[REDACTED]" {
			t.Fatalf("raw_key not redacted: %v", entry["raw_key"])
		}
		note, _ := entry["note"].(string)
		if !strings.Contains(note, "[REDACTED]") {
			t.Fatalf("note was not scrubbed: %q", note)
		}
		if strings.Contains(view.Text, hexSecret) || strings.Contains(view.Text, apiSecret) {
			t.Fatalf("secrets leaked in core_health output: %s", view.Text)
		}
	})
}

func TestV18TodoSyncNowAsync202(t *testing.T) {
	handler := func(rec recordedRequest) (int, string) {
		if rec.Method != http.MethodPost || rec.Path != "/v1/sync" {
			return http.StatusNotFound, `{"error":"not found"}`
		}
		return http.StatusAccepted, `{"ok":true,"run_id":"01RUN18ASYNC","status":"queued","mode":"incremental"}`
	}

	t.Run("default_incremental", func(t *testing.T) {
		mock := startMockCore(t, handler)
		view := expectSingleToolCall(t, mock, "todo_sync_now", nil)
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["ok"] != true ||
			view.Structured["run_id"] != "01RUN18ASYNC" ||
			view.Structured["status"] != "queued" ||
			view.Structured["mode"] != "incremental" {
			t.Fatalf("202 sync payload altered: %v", view.Structured)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/v1/sync" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
		var body map[string]any
		if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
			t.Fatalf("decode request body: %v", err)
		}
		if len(body) != 1 || body["mode"] != "incremental" {
			t.Fatalf("body = %v, want {mode:incremental}", body)
		}
	})

	t.Run("rescan_with_lookback", func(t *testing.T) {
		mock := startMockCore(t, handler)
		view := expectSingleToolCall(t, mock, "todo_sync_now", map[string]any{
			"mode":           "rescan",
			"lookback_hours": 12,
		})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["run_id"] != "01RUN18ASYNC" || view.Structured["status"] != "queued" {
			t.Fatalf("202 sync payload altered: %v", view.Structured)
		}
		var body map[string]any
		if err := json.Unmarshal(mock.Requests()[0].Body, &body); err != nil {
			t.Fatalf("decode request body: %v", err)
		}
		if len(body) != 2 || body["mode"] != "rescan" || body["lookback_hours"] != float64(12) {
			t.Fatalf("body = %v, want {mode:rescan, lookback_hours:12}", body)
		}
	})
}
