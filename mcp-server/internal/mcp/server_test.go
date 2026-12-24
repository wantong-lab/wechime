package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testHexKey  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testHexKey2 = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	testHexKey3 = "aa11bb22cc33dd44ee55ff6600778899aa11bb22cc33dd44ee55ff6600778899"
	testHexKey4 = "99ff88ee77dd66cc55bb44aa3322110099ff88ee77dd66cc55bb44aa33221100"
	testHexKey5 = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
)

func allToolsHandler(rec recordedRequest) (int, string) {
	switch {
	case rec.Method == http.MethodGet && rec.Path == "/v1/health":
		return http.StatusOK, `{"status":"ok","version":"1.2.3","uptime_s":5}`
	case rec.Method == http.MethodGet && rec.Path == "/v1/tasks":
		payload := map[string]any{
			"tasks": []any{map[string]any{"id": "01TASKLIST", "title": "task"}},
			"seen": map[string]string{
				"status":   rec.Query.Get("status"),
				"priority": rec.Query.Get("priority"),
				"platform": rec.Query.Get("platform"),
				"q":        rec.Query.Get("q"),
			},
		}
		encoded, _ := json.Marshal(payload)
		return http.StatusOK, string(encoded)
	case rec.Method == http.MethodPost && rec.Path == "/v1/tasks":
		var received any
		_ = json.Unmarshal(rec.Body, &received)
		encoded, _ := json.Marshal(map[string]any{
			"task":     map[string]any{"id": "01NEWTASK", "title": "created"},
			"received": received,
		})
		return http.StatusOK, string(encoded)
	case rec.Method == http.MethodGet && rec.Path == "/v1/tasks/digest":
		encoded, _ := json.Marshal(map[string]any{
			"ok":           true,
			"generated_at": "2026-12-23T10:00:00+08:00",
			"counts": map[string]any{
				"overdue": 1, "today": 2, "upcoming": 3, "later": 4, "done_today": 5,
			},
			"markdown": "# 待办摘要（2026-12-23）\n\n## 已逾期（1）\n- 提交项目报告\n",
		})
		return http.StatusOK, string(encoded)
	case rec.Method == http.MethodGet && strings.HasPrefix(rec.Path, "/v1/tasks/") && strings.HasSuffix(rec.Path, "/context"):
		id := strings.TrimSuffix(strings.TrimPrefix(rec.Path, "/v1/tasks/"), "/context")
		encoded, _ := json.Marshal(map[string]any{
			"ok":          true,
			"available":   true,
			"task_id":     id,
			"talker":      "123@chatroom",
			"talker_name": "架构评审群",
			"messages": []any{map[string]any{
				"seq": 1, "time": 1798020000, "time_iso": "2026-12-23T18:00:00+08:00",
				"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
				"content": "明天 18:00 前把接口联调文档发群里", "is_anchor": true,
			}},
			"seen": map[string]string{
				"before": rec.Query.Get("before"),
				"after":  rec.Query.Get("after"),
			},
		})
		return http.StatusOK, string(encoded)
	case rec.Method == http.MethodPatch && strings.HasPrefix(rec.Path, "/v1/tasks/"):
		id := strings.TrimPrefix(rec.Path, "/v1/tasks/")
		var received map[string]any
		_ = json.Unmarshal(rec.Body, &received)
		encoded, _ := json.Marshal(map[string]any{
			"task":     map[string]any{"id": id, "status": received["status"]},
			"received": received,
		})
		return http.StatusOK, string(encoded)
	case rec.Method == http.MethodPost && rec.Path == "/v1/sync":
		var received map[string]any
		_ = json.Unmarshal(rec.Body, &received)
		encoded, _ := json.Marshal(map[string]any{
			"run_id":   "run-01",
			"status":   "started",
			"received": received,
		})
		return http.StatusOK, string(encoded)
	case rec.Method == http.MethodGet && rec.Path == "/v1/wechat/status":
		return http.StatusOK, `{"ready":true,"key_count":2,"account_id":"wxid_mock","key_masked":"a1b2****9f0e"}`
	default:
		return http.StatusNotFound, `{"error":"not found"}`
	}
}

func expectSingleToolCall(t *testing.T, mock *mockCore, name string, args any) toolCallView {
	t.Helper()
	responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "call-1", name, args))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1: %v", len(responses), responses)
	}
	view := expectToolResult(t, responses[0])
	if !view.IsError && view.Structured != nil {
		parsed, ok := decodeTextJSON(t, view.Text).(map[string]any)
		if !ok {
			t.Fatalf("content text is not a JSON object:\n%s", view.Text)
		}
		if !reflect.DeepEqual(parsed, view.Structured) {
			t.Fatalf("structuredContent does not match text JSON:\nstructured=%v\ntext=%v", view.Structured, parsed)
		}
	}
	return view
}

func TestInitializeLifecycleAndPing(t *testing.T) {
	sock := shortSocketPath(t) // no core needed for lifecycle
	input := joinLines(
		requestLine(t, 1, "initialize", map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test-client", "version": "0.1"},
		}),
		notificationLine(t, "notifications/initialized", nil),
		requestLine(t, "ping-1", "ping", nil),
		notificationLine(t, "notifications/unknown", map[string]any{"x": 1}),
		requestLine(t, 42, "ping", map[string]any{}),
		requestLine(t, 3, "initialize", map[string]any{"protocolVersion": "2099-01-01"}),
		requestLine(t, 4, "initialize", nil),
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`,
	)
	responses, stderr := runMCP(t, sock, input)
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 6 {
		t.Fatalf("got %d responses, want 6 (notifications must not respond): %v", len(responses), responses)
	}

	// Initialize response.
	initResult, ok := responses[0]["result"].(map[string]any)
	if !ok {
		t.Fatalf("initialize missing result: %v", responses[0])
	}
	if initResult["protocolVersion"] != "2025-03-26" {
		t.Fatalf("protocolVersion = %v, want echoed 2025-03-26", initResult["protocolVersion"])
	}
	capabilities, _ := initResult["capabilities"].(map[string]any)
	if _, ok := capabilities["tools"].(map[string]any); !ok {
		t.Fatalf("capabilities.tools missing: %v", initResult["capabilities"])
	}
	serverInfo, _ := initResult["serverInfo"].(map[string]any)
	if serverInfo["name"] != ServerName || serverInfo["version"] != DefaultVersion {
		t.Fatalf("unexpected serverInfo: %v", serverInfo)
	}
	if instructions, _ := initResult["instructions"].(string); instructions == "" {
		t.Fatalf("instructions empty")
	}

	// Ping responses.
	for _, idx := range []int{1, 2} {
		if _, hasErr := responses[idx]["error"]; hasErr {
			t.Fatalf("ping returned error: %v", responses[idx])
		}
		result, ok := responses[idx]["result"].(map[string]any)
		if !ok || len(result) != 0 {
			t.Fatalf("ping result = %v, want {}", responses[idx]["result"])
		}
	}
	if responses[1]["id"] != "ping-1" {
		t.Fatalf("string id not echoed: %v", responses[1]["id"])
	}
	if responses[2]["id"] != float64(42) {
		t.Fatalf("numeric id not echoed: %v", responses[2]["id"])
	}

	// Unsupported requested protocol falls back to latest supported version.
	init2 := responses[3]["result"].(map[string]any)
	if init2["protocolVersion"] != latestProtocolVersion {
		t.Fatalf("protocolVersion fallback = %v, want %s", init2["protocolVersion"], latestProtocolVersion)
	}
	// Missing params also works.
	if _, ok := responses[4]["result"].(map[string]any); !ok {
		t.Fatalf("initialize without params failed: %v", responses[4])
	}
	// id: null gets a response with id null.
	nullIDResp := responses[5]
	if _, hasResult := nullIDResp["result"]; !hasResult {
		t.Fatalf("null-id ping missing result: %v", nullIDResp)
	}
	if idValue, hasID := nullIDResp["id"]; !hasID || idValue != nil {
		t.Fatalf("null-id response id = %v (present=%v), want null", idValue, hasID)
	}
}

func TestToolsListSchemas(t *testing.T) {
	sock := shortSocketPath(t)
	responses, _ := runMCP(t, sock, joinLines(
		requestLine(t, 1, "tools/list", nil),
		requestLine(t, 2, "tools/list", map[string]any{}),
	))
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	for i, resp := range responses {
		result, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("response %d missing result: %v", i, resp)
		}
		tools, ok := result["tools"].([]any)
		if !ok {
			t.Fatalf("response %d tools is not an array: %v", i, result)
		}
		wantNames := []string{"todo_list", "todo_add", "todo_complete", "todo_sync_now", "wechat_status", "core_health", "todo_context", "todo_digest", "chat_search", "chat_history", "contact_query"}
		if len(tools) != len(wantNames) {
			t.Fatalf("got %d tools, want %d", len(tools), len(wantNames))
		}
		for j, wantName := range wantNames {
			tool := tools[j].(map[string]any)
			if tool["name"] != wantName {
				t.Fatalf("tool[%d].name = %v, want %s", j, tool["name"], wantName)
			}
			if desc, _ := tool["description"].(string); desc == "" {
				t.Fatalf("tool %s missing description", wantName)
			}
			schema, ok := tool["inputSchema"].(map[string]any)
			if !ok {
				t.Fatalf("tool %s missing inputSchema", wantName)
			}
			if schema["type"] != "object" {
				t.Fatalf("tool %s inputSchema.type = %v", wantName, schema["type"])
			}
			if schema["additionalProperties"] != false {
				t.Fatalf("tool %s additionalProperties = %v, want false", wantName, schema["additionalProperties"])
			}
			props, ok := schema["properties"].(map[string]any)
			if !ok {
				t.Fatalf("tool %s properties missing", wantName)
			}
			annotations, ok := tool["annotations"].(map[string]any)
			if !ok {
				t.Fatalf("tool %s annotations missing", wantName)
			}
			if _, ok := annotations["readOnlyHint"].(bool); !ok {
				t.Fatalf("tool %s readOnlyHint missing", wantName)
			}

			switch wantName {
			case "todo_list":
				for _, field := range []string{"status", "priority", "platform", "q"} {
					if _, ok := props[field]; !ok {
						t.Fatalf("todo_list missing property %s", field)
					}
				}
				if _, hasRequired := schema["required"]; hasRequired {
					t.Fatalf("todo_list should have no required properties: %v", schema["required"])
				}
			case "todo_add":
				required, _ := schema["required"].([]any)
				if len(required) != 1 || required[0] != "title" {
					t.Fatalf("todo_add required = %v, want [title]", schema["required"])
				}
				for _, field := range []string{"title", "detail", "priority", "deadline_raw"} {
					if _, ok := props[field]; !ok {
						t.Fatalf("todo_add missing property %s", field)
					}
				}
			case "todo_complete":
				required, _ := schema["required"].([]any)
				if len(required) != 1 || required[0] != "id" {
					t.Fatalf("todo_complete required = %v, want [id]", schema["required"])
				}
				statusProp := props["status"].(map[string]any)
				if statusProp["default"] != "done" {
					t.Fatalf("todo_complete status default = %v, want done", statusProp["default"])
				}
			case "todo_sync_now":
				modeProp := props["mode"].(map[string]any)
				enumValues, _ := modeProp["enum"].([]any)
				if len(enumValues) != 2 || enumValues[0] != "incremental" || enumValues[1] != "rescan" {
					t.Fatalf("todo_sync_now mode enum = %v", modeProp["enum"])
				}
				lookbackProp := props["lookback_hours"].(map[string]any)
				if lookbackProp["type"] != "integer" {
					t.Fatalf("lookback_hours type = %v", lookbackProp["type"])
				}
			case "wechat_status", "core_health":
				if len(props) != 0 {
					t.Fatalf("%s should have no properties: %v", wantName, props)
				}
			case "todo_context":
				required, _ := schema["required"].([]any)
				if len(required) != 1 || required[0] != "id" {
					t.Fatalf("todo_context required = %v, want [id]", schema["required"])
				}
				for _, field := range []string{"id", "before", "after"} {
					if _, ok := props[field]; !ok {
						t.Fatalf("todo_context missing property %s", field)
					}
				}
				beforeProp := props["before"].(map[string]any)
				if beforeProp["type"] != "integer" || beforeProp["default"] != float64(5) || beforeProp["minimum"] != float64(0) || beforeProp["maximum"] != float64(20) {
					t.Fatalf("todo_context before schema = %v", beforeProp)
				}
				afterProp := props["after"].(map[string]any)
				if afterProp["type"] != "integer" || afterProp["default"] != float64(3) || afterProp["minimum"] != float64(0) || afterProp["maximum"] != float64(20) {
					t.Fatalf("todo_context after schema = %v", afterProp)
				}
				if annotations["readOnlyHint"] != true {
					t.Fatalf("todo_context readOnlyHint = %v", annotations["readOnlyHint"])
				}
			case "todo_digest":
				if len(props) != 0 {
					t.Fatalf("todo_digest should have no properties: %v", props)
				}
				if _, hasRequired := schema["required"]; hasRequired {
					t.Fatalf("todo_digest should have no required properties: %v", schema["required"])
				}
				if annotations["readOnlyHint"] != true {
					t.Fatalf("todo_digest readOnlyHint = %v", annotations["readOnlyHint"])
				}
			case "chat_search":
				for _, field := range []string{"q", "talker", "sender", "start", "end", "limit"} {
					if _, ok := props[field]; !ok {
						t.Fatalf("chat_search missing property %s", field)
					}
				}
				if _, hasRequired := schema["required"]; hasRequired {
					t.Fatalf("chat_search should have no required properties: %v", schema["required"])
				}
				if annotations["readOnlyHint"] != true || annotations["destructiveHint"] != false {
					t.Fatalf("chat_search annotations = %v", annotations)
				}
				if desc, _ := tool["description"].(string); !strings.Contains(desc, "chat_history") || !strings.Contains(desc, "2-step") {
					t.Fatalf("chat_search description missing 2-step workflow guidance: %q", desc)
				}
			case "chat_history":
				required, _ := schema["required"].([]any)
				if len(required) != 1 || required[0] != "talker" {
					t.Fatalf("chat_history required = %v, want [talker]", schema["required"])
				}
				for _, field := range []string{"talker", "anchor_seq", "before", "after", "start", "end", "limit"} {
					if _, ok := props[field]; !ok {
						t.Fatalf("chat_history missing property %s", field)
					}
				}
				if annotations["readOnlyHint"] != true {
					t.Fatalf("chat_history readOnlyHint = %v", annotations["readOnlyHint"])
				}
			case "contact_query":
				for _, field := range []string{"q", "type", "limit", "include_members"} {
					if _, ok := props[field]; !ok {
						t.Fatalf("contact_query missing property %s", field)
					}
				}
				typeProp := props["type"].(map[string]any)
				enumValues, _ := typeProp["enum"].([]any)
				if len(enumValues) != 3 || enumValues[0] != "all" || enumValues[1] != "contact" || enumValues[2] != "group" {
					t.Fatalf("contact_query type enum = %v", typeProp["enum"])
				}
				if annotations["readOnlyHint"] != true {
					t.Fatalf("contact_query readOnlyHint = %v", annotations["readOnlyHint"])
				}
			}
		}
	}
}

func TestAllToolsAgainstMockCore(t *testing.T) {
	t.Run("todo_list_all", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_list", map[string]any{})
		if view.IsError {
			t.Fatalf("unexpected tool error: %s", view.Text)
		}
		seen := view.Structured["seen"].(map[string]any)
		for _, key := range []string{"status", "priority", "platform", "q"} {
			if seen[key] != "" {
				t.Fatalf("filter %s unexpectedly set: %v", key, seen[key])
			}
		}
		reqs := mock.Requests()
		if len(reqs) != 1 {
			t.Fatalf("got %d core requests, want 1", len(reqs))
		}
		if reqs[0].Method != http.MethodGet || reqs[0].Path != "/v1/tasks" {
			t.Fatalf("request = %s %s", reqs[0].Method, reqs[0].Path)
		}
		if reqs[0].RawQuery != "" {
			t.Fatalf("empty filters should produce no query, got %q", reqs[0].RawQuery)
		}
		if reqs[0].Header.Get("Accept") != "application/json" {
			t.Fatalf("Accept header = %q", reqs[0].Header.Get("Accept"))
		}
	})

	t.Run("todo_list_filters", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_list", map[string]any{
			"status":   "pending",
			"priority": "high",
			"platform": "wechat",
			"q":        "报告 deadline & more",
		})
		seen := view.Structured["seen"].(map[string]any)
		if seen["status"] != "pending" || seen["priority"] != "high" || seen["platform"] != "wechat" || seen["q"] != "报告 deadline & more" {
			t.Fatalf("filters not propagated: %v", seen)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 {
			t.Fatalf("got %d requests, want 1", len(reqs))
		}
		if reqs[0].Query.Get("q") != "报告 deadline & more" {
			t.Fatalf("q not encoded/decoded correctly: %q", reqs[0].Query.Get("q"))
		}
	})

	t.Run("todo_list_null_and_empty_optional_filters", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_list", map[string]any{
			"status": nil,
			"q":      "",
		})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if got := mock.Requests()[0].RawQuery; got != "" {
			t.Fatalf("null/empty filters should be omitted, got %q", got)
		}
	})

	t.Run("todo_list_null_arguments_field", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"todo_list","arguments":null}}`
		responses, _ := runMCP(t, mock.sock, line)
		view := expectToolResult(t, responses[0])
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
	})

	t.Run("todo_add_full", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		args := map[string]any{
			"title":        "写周报",
			"detail":       "包含细节",
			"priority":     "high",
			"deadline_raw": "明天 18:00",
		}
		view := expectSingleToolCall(t, mock, "todo_add", args)
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if !strings.Contains(view.Text, "写周报") {
			t.Fatalf("content text should contain unescaped UTF-8 title:\n%s", view.Text)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/v1/tasks" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
		if reqs[0].Header.Get("Content-Type") != "application/json" {
			t.Fatalf("Content-Type = %q", reqs[0].Header.Get("Content-Type"))
		}
		var body map[string]any
		if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if len(body) != 4 {
			t.Fatalf("body keys = %v, want exactly 4", body)
		}
		for key, want := range args {
			if body[key] != want {
				t.Fatalf("body[%q] = %v, want %v", key, body[key], want)
			}
		}
		received := view.Structured["received"].(map[string]any)
		if !reflect.DeepEqual(received, body) {
			t.Fatalf("core received %v, want %v", received, body)
		}
	})

	t.Run("todo_add_minimal", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_add", map[string]any{"title": "Minimal"})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		var body map[string]any
		if err := json.Unmarshal(mock.Requests()[0].Body, &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if len(body) != 1 || body["title"] != "Minimal" {
			t.Fatalf("body = %v, want only title", body)
		}
		for _, absent := range []string{"detail", "priority", "deadline_raw"} {
			if _, ok := body[absent]; ok {
				t.Fatalf("unexpected optional key %q in body: %v", absent, body)
			}
		}
	})

	t.Run("todo_complete_default", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_complete", map[string]any{"id": "01TASKDONE"})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodPatch || reqs[0].Path != "/v1/tasks/01TASKDONE" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
		var body map[string]any
		_ = json.Unmarshal(reqs[0].Body, &body)
		if len(body) != 1 || body["status"] != "done" {
			t.Fatalf("body = %v, want {status:done}", body)
		}
		task := view.Structured["task"].(map[string]any)
		if task["status"] != "done" || task["id"] != "01TASKDONE" {
			t.Fatalf("task = %v", task)
		}
	})

	t.Run("todo_complete_reopen_and_trim", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_complete", map[string]any{
			"id":     "01J9Z6Y8V3QK4M5N6P7R8S9T0V",
			"status": "  pending  ",
		})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		reqs := mock.Requests()
		if reqs[0].Path != "/v1/tasks/01J9Z6Y8V3QK4M5N6P7R8S9T0V" {
			t.Fatalf("path = %q", reqs[0].Path)
		}
		var body map[string]any
		_ = json.Unmarshal(reqs[0].Body, &body)
		if body["status"] != "pending" {
			t.Fatalf("status = %v, want pending", body["status"])
		}
	})

	t.Run("todo_sync_default", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_sync_now", map[string]any{})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/v1/sync" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
		var body map[string]any
		_ = json.Unmarshal(reqs[0].Body, &body)
		if len(body) != 1 || body["mode"] != "incremental" {
			t.Fatalf("body = %v, want {mode:incremental}", body)
		}
		if view.Structured["run_id"] != "run-01" {
			t.Fatalf("run_id = %v", view.Structured["run_id"])
		}
	})

	t.Run("todo_sync_rescan_lookback", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_sync_now", map[string]any{
			"mode":           "rescan",
			"lookback_hours": 3,
		})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		var body map[string]any
		_ = json.Unmarshal(mock.Requests()[0].Body, &body)
		if len(body) != 2 || body["mode"] != "rescan" || body["lookback_hours"] != float64(3) {
			t.Fatalf("body = %v", body)
		}
	})

	t.Run("todo_sync_null_mode_defaults", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_sync_now", map[string]any{"mode": nil})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		var body map[string]any
		_ = json.Unmarshal(mock.Requests()[0].Body, &body)
		if len(body) != 1 || body["mode"] != "incremental" {
			t.Fatalf("body = %v", body)
		}
	})

	t.Run("wechat_status", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "wechat_status", nil)
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["ready"] != true || view.Structured["key_count"] != float64(2) {
			t.Fatalf("structured = %v", view.Structured)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Path != "/v1/wechat/status" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
	})

	t.Run("core_health", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "core_health", nil)
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["status"] != "ok" || view.Structured["version"] != "1.2.3" {
			t.Fatalf("structured = %v", view.Structured)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Path != "/v1/health" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
	})

	t.Run("todo_context_defaults", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_context", map[string]any{"id": "01CONTEXT"})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["available"] != true || view.Structured["task_id"] != "01CONTEXT" {
			t.Fatalf("structured = %v", view.Structured)
		}
		seen := view.Structured["seen"].(map[string]any)
		if seen["before"] != "5" || seen["after"] != "3" {
			t.Fatalf("default window not sent: %v", seen)
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Path != "/v1/tasks/01CONTEXT/context" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
	})

	t.Run("todo_context_custom_window", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_context", map[string]any{
			"id": "01CONTEXT", "before": 0, "after": 20,
		})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		seen := view.Structured["seen"].(map[string]any)
		if seen["before"] != "0" || seen["after"] != "20" {
			t.Fatalf("custom window not sent: %v", seen)
		}
	})

	t.Run("todo_digest", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		view := expectSingleToolCall(t, mock, "todo_digest", map[string]any{})
		if view.IsError {
			t.Fatalf("unexpected error: %s", view.Text)
		}
		if view.Structured["ok"] != true || view.Structured["generated_at"] != "2026-12-23T10:00:00+08:00" {
			t.Fatalf("structured = %v", view.Structured)
		}
		markdown, _ := view.Structured["markdown"].(string)
		if !strings.Contains(markdown, "待办摘要") {
			t.Fatalf("markdown missing excerpt: %q", markdown)
		}
		counts, ok := view.Structured["counts"].(map[string]any)
		if !ok || counts["overdue"] == nil || counts["done_today"] == nil {
			t.Fatalf("counts = %v", view.Structured["counts"])
		}
		reqs := mock.Requests()
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Path != "/v1/tasks/digest" {
			t.Fatalf("unexpected requests: %+v", reqs)
		}
	})
}

func TestTodoContextRedaction(t *testing.T) {
	const (
		secretAPIKey = "sk-live-contextsecret123456"
		secretHex    = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
		secretBearer = "Bearer eyJhbGciOiJIUzI1NiJ9.secretpayload"
	)
	payload := map[string]any{
		"ok":          true,
		"available":   true,
		"task_id":     "01CTXSECRET",
		"talker":      "123@chatroom",
		"talker_name": "架构评审群",
		"messages": []any{
			map[string]any{
				"seq": 1001, "time": 1798020000, "time_iso": "2026-12-23T18:00:00+08:00",
				"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
				"content":   "token=" + secretAPIKey + " auth=" + secretBearer + " key=" + secretHex,
				"is_anchor": true,
			},
		},
	}
	encoded, _ := json.Marshal(payload)
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		if rec.Method == http.MethodGet && rec.Path == "/v1/tasks/01CTXSECRET/context" {
			return http.StatusOK, string(encoded)
		}
		return http.StatusNotFound, `{"error":"task not found"}`
	})

	responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "ctx-1", "todo_context", map[string]any{"id": "01CTXSECRET"}))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	view := expectToolResult(t, responses[0])
	if view.IsError {
		t.Fatalf("unexpected tool error: %s", view.Text)
	}
	rawResponse := mustJSON(t, responses[0])
	for _, secret := range []string{secretAPIKey, secretHex, "eyJhbGciOiJIUzI1NiJ9.secretpayload"} {
		if strings.Contains(rawResponse, secret) {
			t.Fatalf("todo_context response leaked secret %q:\n%s", secret, rawResponse)
		}
	}
	if !strings.Contains(rawResponse, "[REDACTED]") || !strings.Contains(rawResponse, "sk-[REDACTED]") {
		t.Fatalf("todo_context response missing redaction markers:\n%s", rawResponse)
	}
	msgs, _ := view.Structured["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages = %v", view.Structured["messages"])
	}
	content, _ := msgs[0].(map[string]any)["content"].(string)
	if strings.Contains(content, secretAPIKey) || strings.Contains(content, secretHex) {
		t.Fatalf("message content leaked secret: %q", content)
	}
	if msgs[0].(map[string]any)["sender_name"] != "王工" || msgs[0].(map[string]any)["is_anchor"] != true {
		t.Fatalf("message metadata altered: %v", msgs[0])
	}
}

func TestWechatStatusRedaction(t *testing.T) {
	payload := map[string]any{
		"ready":              true,
		"account_id":         "wxid_test123",
		"decrypted_db_count": 3,
		"key_count":          2,
		"key_set":            true,
		"key_masked":         "a1b2****9f0e",
		"key_preview":        "a1b2****9f0e",
		"api_key_set":        true,
		"api_key_masked":     "sk-****1234",
		"key_hex":            testHexKey,
		"raw_key":            testHexKey,
		"api_key":            "sk-live-supersecretvalue",
		"password":           "hunter2",
		"token":              "short-token",
		"apiKey":             "sk-live-camelcase",
		"apiKeyMasked":       "sk-****9999",
		"keys": map[string]any{
			"contact/contact.db": map[string]any{
				"key_hex":     testHexKey2,
				"key_masked":  "bbbb****bbbb",
				"key_present": true,
				"key_count":   1,
			},
			"message/message_4.db": map[string]any{
				"key": testHexKey3,
			},
		},
		"key_list": []any{testHexKey3, "opaque-short-secret"},
		"databases": []any{
			map[string]any{"path": "session/session.db", "key_hex": testHexKey4, "key_count": 1},
			"rawarrayvalue",
		},
		"last_sync": map[string]any{"run_id": "run-1", "status": "ok"},
		"note":      "leaked " + testHexKey5 + " and sk-live-insidetext123",
	}
	encodedPayload, _ := json.Marshal(payload)
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		if rec.Method == http.MethodGet && rec.Path == "/v1/wechat/status" {
			return http.StatusOK, string(encodedPayload)
		}
		return http.StatusNotFound, `{"error":"not found"}`
	})

	responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "redact-1", "wechat_status", nil))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	view := expectToolResult(t, responses[0])
	if view.IsError {
		t.Fatalf("unexpected tool error: %s", view.Text)
	}

	rawResponse := mustJSON(t, responses[0])
	for _, secret := range []string{
		testHexKey, testHexKey2, testHexKey3, testHexKey4, testHexKey5,
		"sk-live-supersecretvalue", "sk-live-camelcase", "sk-live-insidetext123",
		"hunter2", "short-token", "opaque-short-secret",
	} {
		if strings.Contains(rawResponse, secret) {
			t.Fatalf("MCP response leaked secret %q:\n%s", secret, rawResponse)
		}
	}
	if !strings.Contains(rawResponse, "[REDACTED]") {
		t.Fatalf("MCP response missing redaction markers:\n%s", rawResponse)
	}

	if view.Structured["key_hex"] != "[REDACTED]" || view.Structured["raw_key"] != "[REDACTED]" {
		t.Fatalf("key_hex/raw_key not redacted: %v", view.Structured)
	}
	if view.Structured["api_key"] != "[REDACTED]" || view.Structured["apiKey"] != "[REDACTED]" {
		t.Fatalf("api_key not redacted: %v", view.Structured)
	}
	if view.Structured["password"] != "[REDACTED]" || view.Structured["token"] != "[REDACTED]" {
		t.Fatalf("password/token not redacted: %v", view.Structured)
	}
	if view.Structured["key_count"] != float64(2) || view.Structured["key_set"] != true || view.Structured["api_key_set"] != true || view.Structured["decrypted_db_count"] != float64(3) {
		t.Fatalf("metadata altered: %v", view.Structured)
	}
	for key, want := range map[string]string{
		"key_masked":     "a1b2****9f0e",
		"key_preview":    "a1b2****9f0e",
		"api_key_masked": "sk-****1234",
		"apiKeyMasked":   "sk-****9999",
		"account_id":     "wxid_test123",
	} {
		if view.Structured[key] != want {
			t.Fatalf("%s = %v, want %q", key, view.Structured[key], want)
		}
	}

	keys := view.Structured["keys"].(map[string]any)
	contact := keys["contact/contact.db"].(map[string]any)
	if contact["key_hex"] != "[REDACTED]" || contact["key_masked"] != "bbbb****bbbb" || contact["key_present"] != true || contact["key_count"] != float64(1) {
		t.Fatalf("nested contact entry altered incorrectly: %v", contact)
	}
	msg := keys["message/message_4.db"].(map[string]any)
	if msg["key"] != "[REDACTED]" {
		t.Fatalf("nested key not redacted: %v", msg)
	}
	keyList := view.Structured["key_list"].([]any)
	if keyList[0] != "[REDACTED]" || keyList[1] != "[REDACTED]" {
		t.Fatalf("key_list not redacted: %v", keyList)
	}
	dbs := view.Structured["databases"].([]any)
	db0 := dbs[0].(map[string]any)
	if db0["key_hex"] != "[REDACTED]" || db0["path"] != "session/session.db" || db0["key_count"] != float64(1) {
		t.Fatalf("database entry altered incorrectly: %v", db0)
	}
	if dbs[1] != "rawarrayvalue" {
		t.Fatalf("innocuous array item altered: %v", dbs[1])
	}
	note := view.Structured["note"].(string)
	if strings.Contains(note, testHexKey5) || !strings.Contains(note, "[REDACTED]") {
		t.Fatalf("note not scrubbed: %q", note)
	}
}

func TestToolErrorsAndScrubbing(t *testing.T) {
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		switch {
		case rec.Method == http.MethodGet && rec.Path == "/v1/tasks":
			return http.StatusInternalServerError, `{"error":"backend exploded key=` + testHexKey + ` token=sk-live-abc123def456"}`
		case rec.Method == http.MethodPatch && strings.HasPrefix(rec.Path, "/v1/tasks/"):
			return http.StatusNotFound, `{"error":"task not found"}`
		default:
			return http.StatusNotFound, `{"error":"not found"}`
		}
	})

	responses, stderr := runMCP(t, mock.sock, joinLines(
		toolCallLine(t, "e1", "todo_list", map[string]any{}),
		toolCallLine(t, "e2", "todo_complete", map[string]any{"id": "01MISSING"}),
	))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}

	first := expectToolResult(t, responses[0])
	if !first.IsError {
		t.Fatalf("todo_list error should set isError=true: %v", first.RawResult)
	}
	if !strings.HasPrefix(first.Text, "Error: ") {
		t.Fatalf("error text = %q", first.Text)
	}
	for _, want := range []string{"HTTP 500", "[REDACTED]", "sk-[REDACTED]"} {
		if !strings.Contains(first.Text, want) {
			t.Fatalf("error text %q missing %q", first.Text, want)
		}
	}
	for _, bad := range []string{testHexKey, "sk-live-abc123def456"} {
		if strings.Contains(first.Text, bad) || strings.Contains(mustJSON(t, responses[0]), bad) {
			t.Fatalf("error response leaked %q: %s", bad, first.Text)
		}
	}
	if first.Structured["error"] != strings.TrimPrefix(first.Text, "Error: ") {
		t.Fatalf("structured error mismatch: %v vs %q", first.Structured, first.Text)
	}

	second := expectToolResult(t, responses[1])
	if !second.IsError {
		t.Fatalf("todo_complete 404 should set isError=true: %v", second.RawResult)
	}
	for _, want := range []string{"HTTP 404", "task not found"} {
		if !strings.Contains(second.Text, want) {
			t.Fatalf("second error %q missing %q", second.Text, want)
		}
	}
	if responses[1]["id"] != "e2" {
		t.Fatalf("id = %v, want e2", responses[1]["id"])
	}
}

func TestOfflineDaemonReturnsClearError(t *testing.T) {
	sock := shortSocketPath(t) // intentionally never created
	input := joinLines(
		requestLine(t, 1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}),
		requestLine(t, 2, "ping", nil),
		toolCallLine(t, "off-list", "todo_list", map[string]any{}),
		toolCallLine(t, "off-add", "todo_add", map[string]any{"title": "x"}),
		toolCallLine(t, "off-done", "todo_complete", map[string]any{"id": "01ABC"}),
		toolCallLine(t, "off-sync", "todo_sync_now", map[string]any{}),
		toolCallLine(t, "off-status", "wechat_status", nil),
		toolCallLine(t, "off-health", "core_health", nil),
		toolCallLine(t, "off-context", "todo_context", map[string]any{"id": "01ABC"}),
	)
	start := time.Now()
	responses, stderr := runMCPWithTimeout(t, sock, input, 2*time.Second)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("offline calls took too long: %s", elapsed)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 9 {
		t.Fatalf("got %d responses, want 9", len(responses))
	}
	if _, ok := responses[0]["result"].(map[string]any); !ok {
		t.Fatalf("initialize should still succeed while daemon offline: %v", responses[0])
	}
	if _, ok := responses[1]["result"].(map[string]any); !ok {
		t.Fatalf("ping should still succeed while daemon offline: %v", responses[1])
	}
	wantIDs := []string{"off-list", "off-add", "off-done", "off-sync", "off-status", "off-health", "off-context"}
	for i, wantID := range wantIDs {
		resp := responses[i+2]
		if resp["id"] != wantID {
			t.Fatalf("response %d id = %v, want %s", i, resp["id"], wantID)
		}
		if _, hasRPCError := resp["error"]; hasRPCError {
			t.Fatalf("offline tool call should be an MCP tool error result, got JSON-RPC error: %v", resp)
		}
		view := expectToolResult(t, resp)
		if !view.IsError {
			t.Fatalf("%s offline call should set isError=true: %v", wantID, view.RawResult)
		}
		for _, want := range []string{"offline", "not found", sock} {
			if !strings.Contains(view.Text, want) {
				t.Fatalf("%s offline text %q missing %q", wantID, view.Text, want)
			}
		}
		if view.Structured == nil || !strings.Contains(view.Structured["error"].(string), "offline") {
			t.Fatalf("%s structuredContent missing offline error: %v", wantID, view.Structured)
		}
	}
}

func TestInsecureSocketRefusedThroughMCP(t *testing.T) {
	mock := startMockCore(t, allToolsHandler)
	if err := os.Chmod(mock.sock, 0o644); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	responses, _ := runMCP(t, mock.sock, toolCallLine(t, "insecure-1", "todo_list", map[string]any{}))
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	view := expectToolResult(t, responses[0])
	if !view.IsError {
		t.Fatalf("expected isError=true")
	}
	for _, want := range []string{"insecure permissions", "0644"} {
		if !strings.Contains(view.Text, want) {
			t.Fatalf("error %q missing %q", view.Text, want)
		}
	}
	if len(mock.Requests()) != 0 {
		t.Fatalf("insecure socket must not receive requests: %v", mock.Requests())
	}
}

func TestProtocolErrors(t *testing.T) {
	sock := shortSocketPath(t)
	cases := []struct {
		name       string
		input      string
		wantCode   int
		wantID     any
		wantSubstr string
	}{
		{"truncated json", `{"jsonrpc":"2.0","id":1,"method":"ping"`, codeParseError, nil, "Parse error"},
		{"garbage", `not json at all`, codeParseError, nil, "Parse error"},
		{"batch array unsupported", `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, codeInvalidRequest, nil, "batch"},
		{"missing jsonrpc", `{"id":1,"method":"ping"}`, codeInvalidRequest, float64(1), "jsonrpc"},
		{"wrong jsonrpc", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, codeInvalidRequest, float64(1), "jsonrpc"},
		{"missing method", `{"jsonrpc":"2.0","id":1}`, codeInvalidRequest, float64(1), "method"},
		{"method wrong type", `{"jsonrpc":"2.0","id":1,"method":42}`, codeInvalidRequest, float64(1), "method"},
		{"id object", `{"jsonrpc":"2.0","id":{},"method":"ping"}`, codeInvalidRequest, nil, "id must be"},
		{"id array", `{"jsonrpc":"2.0","id":[],"method":"ping"}`, codeInvalidRequest, nil, "id must be"},
		{"id boolean", `{"jsonrpc":"2.0","id":true,"method":"ping"}`, codeInvalidRequest, nil, "id must be"},
		{"unknown method", `{"jsonrpc":"2.0","id":"abc","method":"does/not/exist"}`, codeMethodNotFound, "abc", "Method not found"},
		{"tools/call missing params", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`, codeInvalidParams, float64(1), ""},
		{"tools/call params array", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":[]}`, codeInvalidParams, float64(1), ""},
		{"tools/call missing name", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`, codeInvalidParams, float64(1), "name"},
		{"tools/call name empty", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"  "}}`, codeInvalidParams, float64(1), "name"},
		{"tools/call arguments array", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"todo_list","arguments":[]}}`, codeInvalidParams, float64(1), "arguments"},
		{"tools/call arguments string", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"todo_list","arguments":"x"}}`, codeInvalidParams, float64(1), "arguments"},
		{"unknown tool", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bogus_tool"}}`, codeInvalidParams, float64(1), "Unknown tool"},
		{"initialize params array", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":[]}`, codeInvalidParams, float64(1), ""},
		{"initialize params bad type", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":123}}`, codeInvalidParams, float64(1), ""},
		{"tools/list params array", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":[]}`, codeInvalidParams, float64(1), ""},
		{"ping params array", `{"jsonrpc":"2.0","id":1,"method":"ping","params":[]}`, codeInvalidParams, float64(1), ""},
		{"malformed notification envelope", `{"jsonrpc":"1.0","method":"ping"}`, codeInvalidRequest, nil, "jsonrpc"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses, stderr := runMCP(t, sock, tc.input+"\n")
			if stderr != "" {
				t.Fatalf("unexpected stderr: %s", stderr)
			}
			if len(responses) != 1 {
				t.Fatalf("got %d responses, want 1: %v", len(responses), responses)
			}
			code, msg := expectRPCError(t, responses[0], tc.wantID)
			if code != tc.wantCode {
				t.Fatalf("error code = %d, want %d (message: %s)", code, tc.wantCode, msg)
			}
			if tc.wantSubstr != "" && !strings.Contains(msg, tc.wantSubstr) {
				t.Fatalf("error message %q missing %q", msg, tc.wantSubstr)
			}
		})
	}
}

func TestNotificationsAndBlankLinesProduceNoOutput(t *testing.T) {
	sock := shortSocketPath(t)
	input := "\n" +
		"   \n\t\n" +
		notificationLine(t, "notifications/initialized", nil) + "\n" +
		notificationLine(t, "notifications/cancelled", map[string]any{"requestId": 1}) + "\n" +
		notificationLine(t, "notifications/whatever", nil) + "\n" +
		`{"jsonrpc":"2.0","method":"tools/list"}` + "\n" +
		`{"jsonrpc":"2.0","method":"ping"}` + "\n"
	responses, stderr := runMCP(t, sock, input)
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 0 {
		t.Fatalf("notifications/blank lines must not produce output, got: %v", responses)
	}
}

func TestArgumentValidationErrors(t *testing.T) {
	mock := startMockCore(t, allToolsHandler)
	tooLong := func(n int) string { return strings.Repeat("x", n) }

	cases := []struct {
		name       string
		tool       string
		args       any
		wantSubstr string
	}{
		{"todo_list unknown arg", "todo_list", map[string]any{"extra": 1}, "unknown argument"},
		{"todo_list status wrong type", "todo_list", map[string]any{"status": 123}, "must be a string"},
		{"todo_list priority wrong type", "todo_list", map[string]any{"priority": true}, "must be a string"},
		{"todo_list platform wrong type", "todo_list", map[string]any{"platform": []any{}}, "must be a string"},
		{"todo_list q too long", "todo_list", map[string]any{"q": tooLong(2001)}, "maximum length"},

		{"todo_add missing title", "todo_add", map[string]any{}, "missing required argument"},
		{"todo_add null title", "todo_add", map[string]any{"title": nil}, "required"},
		{"todo_add empty title", "todo_add", map[string]any{"title": ""}, "must not be empty"},
		{"todo_add whitespace title", "todo_add", map[string]any{"title": " \t\n "}, "must not be empty"},
		{"todo_add title wrong type", "todo_add", map[string]any{"title": 5}, "must be a string"},
		{"todo_add title too long", "todo_add", map[string]any{"title": tooLong(1001)}, "maximum length"},
		{"todo_add detail wrong type", "todo_add", map[string]any{"title": "ok", "detail": 5}, "must be a string"},
		{"todo_add detail too long", "todo_add", map[string]any{"title": "ok", "detail": tooLong(20001)}, "maximum length"},
		{"todo_add priority wrong type", "todo_add", map[string]any{"title": "ok", "priority": []any{}}, "must be a string"},
		{"todo_add deadline wrong type", "todo_add", map[string]any{"title": "ok", "deadline_raw": map[string]any{}}, "must be a string"},
		{"todo_add unknown arg", "todo_add", map[string]any{"title": "ok", "bogus": 1}, "unknown argument"},

		{"todo_complete missing id", "todo_complete", map[string]any{}, "missing required argument"},
		{"todo_complete null id", "todo_complete", map[string]any{"id": nil}, "required"},
		{"todo_complete id wrong type", "todo_complete", map[string]any{"id": 12}, "must be a string"},
		{"todo_complete empty id", "todo_complete", map[string]any{"id": ""}, "argument"},
		{"todo_complete traversal id", "todo_complete", map[string]any{"id": "../secret"}, "argument"},
		{"todo_complete slash id", "todo_complete", map[string]any{"id": "a/b"}, "argument"},
		{"todo_complete dotfile id", "todo_complete", map[string]any{"id": ".hidden"}, "argument"},
		{"todo_complete space id", "todo_complete", map[string]any{"id": "a b"}, "argument"},
		{"todo_complete query id", "todo_complete", map[string]any{"id": "abc?x=1"}, "argument"},
		{"todo_complete percent id", "todo_complete", map[string]any{"id": "abc%2F"}, "argument"},
		{"todo_complete too long id", "todo_complete", map[string]any{"id": tooLong(129)}, "argument"},
		{"todo_complete status wrong type", "todo_complete", map[string]any{"id": "ok", "status": true}, "must be a string"},
		{"todo_complete status empty", "todo_complete", map[string]any{"id": "ok", "status": ""}, "status"},
		{"todo_complete status whitespace", "todo_complete", map[string]any{"id": "ok", "status": "   "}, "status"},
		{"todo_complete status bad chars", "todo_complete", map[string]any{"id": "ok", "status": "done;rm"}, "status"},
		{"todo_complete status leading digit", "todo_complete", map[string]any{"id": "ok", "status": "1done"}, "status"},
		{"todo_complete status too long", "todo_complete", map[string]any{"id": "ok", "status": tooLong(33)}, "maximum length"},
		{"todo_complete unknown arg", "todo_complete", map[string]any{"id": "ok", "extra": true}, "unknown argument"},

		{"todo_sync invalid mode", "todo_sync_now", map[string]any{"mode": "full"}, "incremental"},
		{"todo_sync empty mode", "todo_sync_now", map[string]any{"mode": ""}, "incremental"},
		{"todo_sync mode wrong type", "todo_sync_now", map[string]any{"mode": 1}, "must be a string"},
		{"todo_sync lookback zero", "todo_sync_now", map[string]any{"lookback_hours": 0}, "between"},
		{"todo_sync lookback negative", "todo_sync_now", map[string]any{"lookback_hours": -1}, "between"},
		{"todo_sync lookback too big", "todo_sync_now", map[string]any{"lookback_hours": 8761}, "between"},
		{"todo_sync lookback float", "todo_sync_now", map[string]any{"lookback_hours": 1.5}, "must be an integer"},
		{"todo_sync lookback string", "todo_sync_now", map[string]any{"lookback_hours": "3"}, "must be an integer"},
		{"todo_sync lookback bool", "todo_sync_now", map[string]any{"lookback_hours": true}, "must be an integer"},
		{"todo_sync unknown arg", "todo_sync_now", map[string]any{"bogus": 1}, "unknown argument"},

		{"wechat_status unknown arg", "wechat_status", map[string]any{"foo": "bar"}, "unknown argument"},
		{"core_health unknown arg", "core_health", map[string]any{"x": 1}, "unknown argument"},

		{"todo_context missing id", "todo_context", map[string]any{}, "missing required argument"},
		{"todo_context null id", "todo_context", map[string]any{"id": nil}, "required"},
		{"todo_context id wrong type", "todo_context", map[string]any{"id": 42}, "must be a string"},
		{"todo_context empty id", "todo_context", map[string]any{"id": ""}, "argument"},
		{"todo_context traversal id", "todo_context", map[string]any{"id": "../secret"}, "argument"},
		{"todo_context slash id", "todo_context", map[string]any{"id": "a/b"}, "argument"},
		{"todo_context too long id", "todo_context", map[string]any{"id": tooLong(129)}, "argument"},
		{"todo_context before negative", "todo_context", map[string]any{"id": "01CTX", "before": -1}, "between"},
		{"todo_context before too big", "todo_context", map[string]any{"id": "01CTX", "before": 21}, "between"},
		{"todo_context before float", "todo_context", map[string]any{"id": "01CTX", "before": 1.5}, "must be an integer"},
		{"todo_context before string", "todo_context", map[string]any{"id": "01CTX", "before": "5"}, "must be an integer"},
		{"todo_context before bool", "todo_context", map[string]any{"id": "01CTX", "before": true}, "must be an integer"},
		{"todo_context after negative", "todo_context", map[string]any{"id": "01CTX", "after": -1}, "between"},
		{"todo_context after too big", "todo_context", map[string]any{"id": "01CTX", "after": 21}, "between"},
		{"todo_context after wrong type", "todo_context", map[string]any{"id": "01CTX", "after": []any{}}, "must be an integer"},
		{"todo_context unknown arg", "todo_context", map[string]any{"id": "01CTX", "bogus": 1}, "unknown argument"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "v1", tc.tool, tc.args))
			if stderr != "" {
				t.Fatalf("unexpected stderr: %s", stderr)
			}
			if len(responses) != 1 {
				t.Fatalf("got %d responses, want 1", len(responses))
			}
			code, msg := expectRPCError(t, responses[0], "v1")
			if code != codeInvalidParams {
				t.Fatalf("code = %d, want %d (message: %s)", code, codeInvalidParams, msg)
			}
			if !strings.Contains(msg, tc.wantSubstr) {
				t.Fatalf("message %q missing %q", msg, tc.wantSubstr)
			}
		})
	}
	if len(mock.Requests()) != 0 {
		t.Fatalf("invalid arguments must never reach core-daemon; got %d requests", len(mock.Requests()))
	}
}

func TestNonObjectCoreResponses(t *testing.T) {
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		switch rec.Path {
		case "/v1/tasks":
			return http.StatusOK, `[{"id":"a"},{"id":"b"}]`
		case "/v1/health":
			return http.StatusOK, `"pong"`
		default:
			return http.StatusOK, `42`
		}
	})

	responses, _ := runMCP(t, mock.sock, joinLines(
		toolCallLine(t, 1, "todo_list", map[string]any{}),
		toolCallLine(t, 2, "core_health", nil),
		toolCallLine(t, 3, "wechat_status", nil),
	))
	if len(responses) != 3 {
		t.Fatalf("got %d responses, want 3", len(responses))
	}

	listView := expectToolResult(t, responses[0])
	if listView.IsError {
		t.Fatalf("unexpected error: %s", listView.Text)
	}
	if _, hasStructured := listView.RawResult["structuredContent"]; hasStructured {
		t.Fatalf("array response must not include structuredContent: %v", listView.RawResult)
	}
	if _, ok := decodeTextJSON(t, listView.Text).([]any); !ok {
		t.Fatalf("array text not JSON array: %s", listView.Text)
	}

	healthView := expectToolResult(t, responses[1])
	if _, hasStructured := healthView.RawResult["structuredContent"]; hasStructured {
		t.Fatalf("string response must not include structuredContent: %v", healthView.RawResult)
	}
	if decodeTextJSON(t, healthView.Text) != "pong" {
		t.Fatalf("health text = %q", healthView.Text)
	}

	statusView := expectToolResult(t, responses[2])
	if decodeTextJSON(t, statusView.Text) != float64(42) {
		t.Fatalf("number status text = %q", statusView.Text)
	}
}

func TestLargeMessageAndSequentialOrdering(t *testing.T) {
	var seenDetailLen atomic.Int64
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		switch {
		case rec.Method == http.MethodPost && rec.Path == "/v1/tasks":
			var body map[string]any
			_ = json.Unmarshal(rec.Body, &body)
			if detail, ok := body["detail"].(string); ok {
				seenDetailLen.Store(int64(len(detail)))
			}
			return http.StatusOK, `{"ok":true}`
		default:
			return http.StatusOK, `{"ok":true}`
		}
	})

	// Large detail near the schema limit (19000 CJK runes > 57KiB UTF-8).
	detail := strings.Repeat("中", 19000)
	// Pad one request past the Scanner's initial 64KiB buffer to prove the
	// configured maxMessageBytes ceiling is actually in effect.
	paddedPing := strings.Repeat(" ", 80*1024) + requestLine(t, "big-2", "ping", nil) + strings.Repeat(" ", 1024)
	responses, stderr := runMCP(t, mock.sock, joinLines(
		toolCallLine(t, "big-1", "todo_add", map[string]any{"title": "big", "detail": detail}),
		paddedPing,
	))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	if responses[0]["id"] != "big-1" || responses[1]["id"] != "big-2" {
		t.Fatalf("response order/ids wrong: %v", responses)
	}
	view := expectToolResult(t, responses[0])
	if view.IsError {
		t.Fatalf("large request failed: %s", view.Text)
	}
	if got := int(seenDetailLen.Load()); got != len(detail) {
		t.Fatalf("core received detail length %d, want %d", got, len(detail))
	}
	if _, ok := responses[1]["result"].(map[string]any); !ok {
		t.Fatalf("padded ping did not succeed: %v", responses[1])
	}

	// Many sequential requests keep their order.
	var lines []string
	for i := 0; i < 25; i++ {
		lines = append(lines, requestLine(t, i, "ping", nil))
	}
	pingResponses, _ := runMCP(t, mock.sock, joinLines(lines...))
	if len(pingResponses) != 25 {
		t.Fatalf("got %d responses, want 25", len(pingResponses))
	}
	for i, resp := range pingResponses {
		if resp["id"] != float64(i) {
			t.Fatalf("response %d id = %v, want %d", i, resp["id"], i)
		}
	}
}

func TestOversizedMessageReturnsParseError(t *testing.T) {
	sock := shortSocketPath(t)
	huge := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"todo_add","arguments":{"title":"x","detail":"` +
		strings.Repeat("a", maxMessageBytes+16) + `"}}}`
	out, err := runMCPRaw(t, sock, huge+"\n")
	if err == nil {
		t.Fatalf("expected Serve to return an error for oversized message")
	}
	responses := parseResponseLines(t, out)
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1 parse error: %q", len(responses), out)
	}
	code, _ := expectRPCError(t, responses[0], nil)
	if code != codeParseError {
		t.Fatalf("code = %d, want %d", code, codeParseError)
	}
}

func TestTodoListResponseSanitization(t *testing.T) {
	secretHex := strings.Repeat("ab12cd34", 8)    // 64 hex chars
	secretHex96 := strings.Repeat("cd34ef56", 12) // 96 hex chars
	normalHex40 := strings.Repeat("9f", 20)       // 40 chars: ordinary hash, not a 64-96 key
	bearerToken := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJl"
	ulid := "01J9Z6Y8V3QK4M5N6P7R8S9T0V"

	payload := map[string]any{
		"tasks": []any{
			map[string]any{
				"id":       ulid,
				"title":    "给客户写中文周报",
				"detail":   "leaked sk-live-secret1234567890 key " + secretHex + " key96 " + secretHex96 + " Authorization: Bearer " + bearerToken,
				"status":   "pending",
				"priority": "high",
				"note":     "normal prose 保留 /tmp/some path " + normalHex40,
				"api_key":  "sk-live-nestedkey9999",
			},
		},
		"total": 1,
	}
	encodedPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		if rec.Method == http.MethodGet && rec.Path == "/v1/tasks" {
			return http.StatusOK, string(encodedPayload)
		}
		return http.StatusNotFound, `{"error":"not found"}`
	})

	responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "sanitize-1", "todo_list", map[string]any{}))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	view := expectToolResult(t, responses[0])
	if view.IsError {
		t.Fatalf("unexpected tool error: %s", view.Text)
	}

	rawResponse := mustJSON(t, responses[0])
	for _, secret := range []string{
		secretHex, secretHex96, "sk-live-secret1234567890", "sk-live-nestedkey9999", bearerToken,
	} {
		if strings.Contains(rawResponse, secret) {
			t.Fatalf("todo_list response leaked secret %q:\n%s", secret, rawResponse)
		}
	}
	for _, want := range []string{
		"[REDACTED]", "sk-[REDACTED]", "Bearer [REDACTED]",
		ulid, "给客户写中文周报", "normal prose 保留", normalHex40,
	} {
		if !strings.Contains(rawResponse, want) {
			t.Fatalf("todo_list response missing %q:\n%s", want, rawResponse)
		}
	}

	tasks, ok := view.Structured["tasks"].([]any)
	if !ok || len(tasks) != 1 {
		t.Fatalf("structured tasks malformed: %v", view.Structured)
	}
	task := tasks[0].(map[string]any)
	if task["id"] != ulid || task["title"] != "给客户写中文周报" || task["status"] != "pending" || task["priority"] != "high" {
		t.Fatalf("non-secret task fields altered: %v", task)
	}
	if task["api_key"] != "[REDACTED]" {
		t.Fatalf("sensitive field api_key = %v, want [REDACTED]", task["api_key"])
	}
	detail := task["detail"].(string)
	for _, want := range []string{"sk-[REDACTED]", "Bearer [REDACTED]", "[REDACTED]"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q missing %q", detail, want)
		}
	}
	note := task["note"].(string)
	if !strings.Contains(note, normalHex40) || !strings.Contains(note, "保留") {
		t.Fatalf("normal note content was altered: %q", note)
	}
	if parsed := decodeTextJSON(t, view.Text); !reflect.DeepEqual(parsed, view.Structured) {
		t.Fatalf("text JSON does not match structuredContent:\ntext=%s", view.Text)
	}
}

func TestPanicRecoveryPreservesRequestID(t *testing.T) {
	var out, errBuf bytes.Buffer
	logger := log.New(&errBuf, "", 0)
	// A nil core client deterministically panics inside tool execution after
	// the request id has been parsed.
	srv := NewServer(nil, strings.NewReader(joinLines(
		toolCallLine(t, "panic-str-id", "core_health", nil),
		toolCallLine(t, 77, "core_health", nil),
		requestLine(t, "still-alive", "ping", nil),
	)), &out, logger, DefaultVersion)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
	responses := parseResponseLines(t, out.String())
	if len(responses) != 3 {
		t.Fatalf("got %d responses, want 3: %v", len(responses), responses)
	}

	code, msg := expectRPCError(t, responses[0], "panic-str-id")
	if code != codeInternalError || msg != "Internal error" {
		t.Fatalf("panic error = code %d message %q, want %d/Internal error", code, msg, codeInternalError)
	}
	code, msg = expectRPCError(t, responses[1], 77)
	if code != codeInternalError || msg != "Internal error" {
		t.Fatalf("numeric-id panic error = code %d message %q, want %d/Internal error", code, msg, codeInternalError)
	}
	if responses[2]["id"] != "still-alive" {
		t.Fatalf("follow-up ping id = %v, want still-alive", responses[2]["id"])
	}
	if _, ok := responses[2]["result"].(map[string]any); !ok {
		t.Fatalf("server did not continue after panic: %v", responses[2])
	}
	if !strings.Contains(errBuf.String(), "recovered from panic") {
		t.Fatalf("logger missing panic recovery message: %q", errBuf.String())
	}
}

func TestTodoDigestRedaction(t *testing.T) {
	const (
		secretAPIKey = "sk-live-digestsecret123456"
		secretHex    = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)
	payload := map[string]any{
		"ok":           true,
		"generated_at": "2026-12-23T10:00:00+08:00",
		"counts":       map[string]any{"overdue": 1, "today": 0, "upcoming": 0, "later": 0, "done_today": 0},
		"markdown":     "# 待办摘要\n- 更新密钥 " + secretAPIKey + " / " + secretHex + "\n",
	}
	encoded, _ := json.Marshal(payload)
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		if rec.Method == http.MethodGet && rec.Path == "/v1/tasks/digest" {
			return http.StatusOK, string(encoded)
		}
		return http.StatusNotFound, `{"error":"not found"}`
	})
	responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "digest-1", "todo_digest", nil))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	view := expectToolResult(t, responses[0])
	if view.IsError {
		t.Fatalf("unexpected tool error: %s", view.Text)
	}
	rawResponse := mustJSON(t, responses[0])
	for _, secret := range []string{secretAPIKey, secretHex} {
		if strings.Contains(rawResponse, secret) {
			t.Fatalf("todo_digest response leaked secret %q:\n%s", secret, rawResponse)
		}
	}
	if !strings.Contains(rawResponse, "[REDACTED]") || !strings.Contains(rawResponse, "sk-[REDACTED]") {
		t.Fatalf("todo_digest response missing redaction markers:\n%s", rawResponse)
	}
	if md, _ := view.Structured["markdown"].(string); !strings.HasPrefix(md, "# 待办摘要") {
		t.Fatalf("markdown altered unexpectedly: %q", md)
	}
}
