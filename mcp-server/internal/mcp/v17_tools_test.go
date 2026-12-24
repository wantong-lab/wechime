package mcp

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func findToolDefinition(t *testing.T, name string) (map[string]any, map[string]any) {
	t.Helper()
	sock := shortSocketPath(t)
	responses, stderr := runMCP(t, sock, requestLine(t, 1, "tools/list", nil))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	result, ok := responses[0]["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list missing result: %v", responses[0])
	}
	tools, ok := result["tools"].([]any)
	if !ok {
		t.Fatalf("tools/list result.tools is not an array: %v", result)
	}
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok || tool["name"] != name {
			continue
		}
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok {
			t.Fatalf("%s missing inputSchema", name)
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("%s missing properties", name)
		}
		return tool, props
	}
	t.Fatalf("tool %s not found in tools/list", name)
	return nil, nil
}

func stringSlice(t *testing.T, value any) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("value is not an array: %#v", value)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("array item is not a string: %#v", item)
		}
		out = append(out, s)
	}
	return out
}

func TestV17ToolSchemasAlignWithCore(t *testing.T) {
	t.Run("todo_list", func(t *testing.T) {
		_, props := findToolDefinition(t, "todo_list")
		for _, field := range []string{"status", "priority", "platform", "source_type", "q", "limit", "offset", "sort"} {
			if _, ok := props[field]; !ok {
				t.Fatalf("todo_list missing property %q", field)
			}
		}

		statusProp := props["status"].(map[string]any)
		if got, want := stringSlice(t, statusProp["enum"]), []string{"all", "todo", "done"}; strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("todo_list status enum = %v, want %v", got, want)
		}
		if statusProp["default"] != "all" {
			t.Fatalf("todo_list status default = %v, want all", statusProp["default"])
		}
		if desc, _ := statusProp["description"].(string); strings.Contains(strings.ToLower(desc), "pending") {
			t.Fatalf("todo_list status description still advertises pending: %q", desc)
		}

		platformDesc, _ := props["platform"].(map[string]any)["description"].(string)
		lowerPlatformDesc := strings.ToLower(platformDesc)
		if strings.Contains(lowerPlatformDesc, "for example wechat") || !strings.Contains(lowerPlatformDesc, "macos") {
			t.Fatalf("todo_list platform description should point to macos, not platform=wechat: %q", platformDesc)
		}

		sourceProp := props["source_type"].(map[string]any)
		if got, want := stringSlice(t, sourceProp["enum"]), []string{"wechat", "manual"}; strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("todo_list source_type enum = %v, want %v", got, want)
		}

		limitProp := props["limit"].(map[string]any)
		if limitProp["type"] != "integer" || limitProp["minimum"] != float64(1) || limitProp["maximum"] != float64(1000) || limitProp["default"] != float64(200) {
			t.Fatalf("todo_list limit schema = %v", limitProp)
		}

		offsetProp := props["offset"].(map[string]any)
		if offsetProp["type"] != "integer" || offsetProp["minimum"] != float64(0) {
			t.Fatalf("todo_list offset schema = %v", offsetProp)
		}

		sortProp := props["sort"].(map[string]any)
		sortEnum := stringSlice(t, sortProp["enum"])
		for _, want := range []string{"smart", "deadline", "priority", "created"} {
			found := false
			for _, got := range sortEnum {
				if got == want {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("todo_list sort enum %v missing %q", sortEnum, want)
			}
		}
		if sortProp["default"] != "smart" {
			t.Fatalf("todo_list sort default = %v, want smart", sortProp["default"])
		}
	})

	t.Run("todo_complete", func(t *testing.T) {
		_, props := findToolDefinition(t, "todo_complete")
		statusProp := props["status"].(map[string]any)
		if got, want := stringSlice(t, statusProp["enum"]), []string{"todo", "done"}; strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("todo_complete status enum = %v, want %v", got, want)
		}
		if statusProp["default"] != "done" {
			t.Fatalf("todo_complete status default = %v, want done", statusProp["default"])
		}
		if desc, _ := statusProp["description"].(string); strings.Contains(strings.ToLower(desc), "pending") {
			t.Fatalf("todo_complete status description still advertises pending: %q", desc)
		}
	})

	t.Run("todo_add", func(t *testing.T) {
		_, props := findToolDefinition(t, "todo_add")
		titleProp := props["title"].(map[string]any)
		if titleProp["maxLength"] != float64(120) || titleProp["minLength"] != float64(1) {
			t.Fatalf("todo_add title schema = %v", titleProp)
		}
		desc, _ := titleProp["description"].(string)
		if !strings.Contains(desc, "500") {
			t.Fatalf("todo_add title description missing 500-byte bound: %q", desc)
		}
	})

	t.Run("todo_sync_now", func(t *testing.T) {
		_, props := findToolDefinition(t, "todo_sync_now")
		lookbackProp := props["lookback_hours"].(map[string]any)
		if lookbackProp["minimum"] != float64(0) || lookbackProp["maximum"] != float64(720) {
			t.Fatalf("todo_sync_now lookback_hours schema = %v, want 0..720", lookbackProp)
		}
		if desc, _ := lookbackProp["description"].(string); strings.Contains(desc, "8760") {
			t.Fatalf("todo_sync_now lookback description still mentions 8760: %q", desc)
		}
	})
}

func listRequestQuery(t *testing.T, args map[string]any) url.Values {
	t.Helper()
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		if rec.Method == http.MethodGet && rec.Path == "/v1/tasks" {
			return http.StatusOK, `{"ok":true,"tasks":[],"total":0}`
		}
		return http.StatusNotFound, `{"error":"not found"}`
	})
	view := expectSingleToolCall(t, mock, "todo_list", args)
	if view.IsError {
		t.Fatalf("todo_list rejected valid args %v: %s", args, view.Text)
	}
	reqs := mock.Requests()
	if len(reqs) != 1 {
		t.Fatalf("got %d core requests, want 1", len(reqs))
	}
	if reqs[0].Method != http.MethodGet || reqs[0].Path != "/v1/tasks" {
		t.Fatalf("request = %s %s, want GET /v1/tasks", reqs[0].Method, reqs[0].Path)
	}
	return reqs[0].Query
}

func TestV17TodoListQueryForwarding(t *testing.T) {
	t.Run("all_filters_sort_and_pagination", func(t *testing.T) {
		got := listRequestQuery(t, map[string]any{
			"status":      "todo",
			"priority":    "high",
			"platform":    "macos",
			"source_type": "wechat",
			"q":           "报告 deadline & more",
			"limit":       50,
			"offset":      200,
			"sort":        "deadline",
		})
		want := url.Values{
			"status":      {"todo"},
			"priority":    {"high"},
			"platform":    {"macos"},
			"source_type": {"wechat"},
			"q":           {"报告 deadline & more"},
			"limit":       {"50"},
			"offset":      {"200"},
			"sort":        {"deadline"},
		}
		if got.Encode() != want.Encode() {
			t.Fatalf("query = %q, want %q", got.Encode(), want.Encode())
		}
	})

	t.Run("status_all_and_empty_values_omitted", func(t *testing.T) {
		got := listRequestQuery(t, map[string]any{
			"status":      "all",
			"source_type": "",
			"q":           "",
		})
		if got.Encode() != "" {
			t.Fatalf("query = %q, want empty for all/empty filters", got.Encode())
		}
	})

	t.Run("null_filters_omitted", func(t *testing.T) {
		got := listRequestQuery(t, map[string]any{
			"status":      nil,
			"source_type": nil,
			"limit":       nil,
			"offset":      nil,
			"sort":        nil,
		})
		if got.Encode() != "" {
			t.Fatalf("query = %q, want empty for null filters", got.Encode())
		}
	})

	t.Run("values_trimmed_and_lowercased", func(t *testing.T) {
		got := listRequestQuery(t, map[string]any{
			"status":      "  DONE ",
			"source_type": " WeChat ",
			"sort":        " Priority ",
		})
		if got.Get("status") != "done" || got.Get("source_type") != "wechat" || got.Get("sort") != "priority" {
			t.Fatalf("normalized query = %q", got.Encode())
		}
	})

	t.Run("paginate_bounds", func(t *testing.T) {
		for _, args := range []map[string]any{
			{"limit": 1, "offset": 0},
			{"limit": 1000, "offset": 1000},
			{"sort": "smart"},
			{"sort": "lead_time"},
			{"sort": "priority"},
			{"sort": "created"},
			{"sort": "updated"},
			{"sort": "title"},
			{"status": "todo"},
			{"status": "done"},
			{"source_type": "manual"},
		} {
			got := listRequestQuery(t, args)
			for key, value := range args {
				switch typed := value.(type) {
				case string:
					if got.Get(key) != typed {
						t.Fatalf("args %v: query[%q] = %q, want %q", args, key, got.Get(key), typed)
					}
				case int:
					if got.Get(key) != strconv.Itoa(typed) {
						t.Fatalf("args %v: query[%q] = %q, want %d", args, key, got.Get(key), typed)
					}
				}
			}
		}
	})
}

func TestV17TodoListInvalidArgs(t *testing.T) {
	mock := startMockCore(t, allToolsHandler)
	cases := []struct {
		name       string
		args       map[string]any
		wantSubstr string
	}{
		{"status pending", map[string]any{"status": "pending"}, "must be \"all\", \"todo\" or \"done\""},
		{"status doing", map[string]any{"status": "doing"}, "must be \"all\", \"todo\" or \"done\""},
		{"status open", map[string]any{"status": "open"}, "must be \"all\", \"todo\" or \"done\""},
		{"status wrong type", map[string]any{"status": 1}, "must be a string"},
		{"source_type invalid", map[string]any{"source_type": "platform"}, "must be \"wechat\" or \"manual\""},
		{"source_type wrong type", map[string]any{"source_type": true}, "must be a string"},
		{"limit zero", map[string]any{"limit": 0}, "between 1 and 1000"},
		{"limit too big", map[string]any{"limit": 1001}, "between 1 and 1000"},
		{"limit string", map[string]any{"limit": "10"}, "must be an integer"},
		{"offset negative", map[string]any{"offset": -1}, "between 0 and"},
		{"offset float", map[string]any{"offset": 1.5}, "must be an integer"},
		{"sort invalid", map[string]any{"sort": "bogus"}, "argument \"sort\" must be one of"},
		{"sort wrong type", map[string]any{"sort": []any{}}, "must be a string"},
		{"unknown arg", map[string]any{"platform_name": "macos"}, "unknown argument"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "v17-list", "todo_list", tc.args))
			if stderr != "" {
				t.Fatalf("unexpected stderr: %s", stderr)
			}
			if len(responses) != 1 {
				t.Fatalf("got %d responses, want 1", len(responses))
			}
			code, msg := expectRPCError(t, responses[0], "v17-list")
			if code != codeInvalidParams {
				t.Fatalf("code = %d, want %d (message: %s)", code, codeInvalidParams, msg)
			}
			if !strings.Contains(msg, tc.wantSubstr) {
				t.Fatalf("message %q missing %q", msg, tc.wantSubstr)
			}
		})
	}
	if got := len(mock.Requests()); got != 0 {
		t.Fatalf("invalid todo_list arguments must not reach core-daemon; got %d requests", got)
	}
}

func TestV17TodoCompleteStatusValidation(t *testing.T) {
	t.Run("valid_statuses", func(t *testing.T) {
		cases := []struct {
			name string
			args map[string]any
			want string
		}{
			{"defaults_done", map[string]any{"id": "01TASKV17"}, "done"},
			{"done", map[string]any{"id": "01TASKV17", "status": "done"}, "done"},
			{"todo", map[string]any{"id": "01TASKV17", "status": "todo"}, "todo"},
			{"trim_lower", map[string]any{"id": "01TASKV17", "status": "  TODO "}, "todo"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				mock := startMockCore(t, allToolsHandler)
				view := expectSingleToolCall(t, mock, "todo_complete", tc.args)
				if view.IsError {
					t.Fatalf("unexpected tool error: %s", view.Text)
				}
				reqs := mock.Requests()
				if len(reqs) != 1 || reqs[0].Method != http.MethodPatch || reqs[0].Path != "/v1/tasks/01TASKV17" {
					t.Fatalf("unexpected requests: %+v", reqs)
				}
				var body map[string]any
				if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if len(body) != 1 || body["status"] != tc.want {
					t.Fatalf("body = %v, want {status:%s}", body, tc.want)
				}
			})
		}
	})

	t.Run("invalid_statuses", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		for _, status := range []any{"pending", "doing", "open", "completed", "", "   ", "done;rm", 7} {
			responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "v17-done", "todo_complete", map[string]any{
				"id": "01TASKV17", "status": status,
			}))
			if stderr != "" {
				t.Fatalf("unexpected stderr for %v: %s", status, stderr)
			}
			if len(responses) != 1 {
				t.Fatalf("status %v: got %d responses, want 1", status, len(responses))
			}
			code, msg := expectRPCError(t, responses[0], "v17-done")
			if code != codeInvalidParams {
				t.Fatalf("status %v: code = %d, want %d (message: %s)", status, code, codeInvalidParams, msg)
			}
			if !strings.Contains(msg, "status") {
				t.Fatalf("status %v: message %q missing status", status, msg)
			}
		}
		if got := len(mock.Requests()); got != 0 {
			t.Fatalf("invalid todo_complete status must not reach core-daemon; got %d requests", got)
		}
	})
}

func TestV17TodoAddTitleBounds(t *testing.T) {
	t.Run("accepts_up_to_120_runes", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			title string
		}{
			{"ascii_120", strings.Repeat("a", 120)},
			{"cjk_120", strings.Repeat("中", 120)},
			{"emoji_120", strings.Repeat("😀", 120)},
			{"trimmed", "  写周报  "},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mock := startMockCore(t, allToolsHandler)
				view := expectSingleToolCall(t, mock, "todo_add", map[string]any{"title": tc.title})
				if view.IsError {
					t.Fatalf("title %q rejected: %s", tc.name, view.Text)
				}
				var body map[string]any
				if err := json.Unmarshal(mock.Requests()[0].Body, &body); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				want := strings.TrimSpace(tc.title)
				if len(body) != 1 || body["title"] != want {
					t.Fatalf("body = %v, want title %q", body, want)
				}
			})
		}
	})

	t.Run("rejects_over_limits_before_core", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		cases := []struct {
			name  string
			title string
		}{
			{"ascii_121", strings.Repeat("a", 121)},
			{"cjk_121", strings.Repeat("中", 121)},
			{"emoji_121", strings.Repeat("😀", 121)},
			{"whitespace_only", " \t\n "},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "v17-add", "todo_add", map[string]any{"title": tc.title}))
				if stderr != "" {
					t.Fatalf("unexpected stderr: %s", stderr)
				}
				if len(responses) != 1 {
					t.Fatalf("got %d responses, want 1", len(responses))
				}
				code, msg := expectRPCError(t, responses[0], "v17-add")
				if code != codeInvalidParams {
					t.Fatalf("code = %d, want %d (message: %s)", code, codeInvalidParams, msg)
				}
				if tc.name == "whitespace_only" {
					if !strings.Contains(msg, "must not be empty") {
						t.Fatalf("message %q missing empty-title error", msg)
					}
					return
				}
				if !strings.Contains(msg, "120") || !strings.Contains(msg, "maximum length") {
					t.Fatalf("message %q missing 120-rune bound", msg)
				}
			})
		}
		if got := len(mock.Requests()); got != 0 {
			t.Fatalf("invalid todo_add titles must not reach core-daemon; got %d requests", got)
		}
	})
}

func TestV17TodoSyncLookbackBounds(t *testing.T) {
	t.Run("accepts_0_to_720", func(t *testing.T) {
		for _, hours := range []int{0, 1, 720} {
			mock := startMockCore(t, allToolsHandler)
			view := expectSingleToolCall(t, mock, "todo_sync_now", map[string]any{
				"mode":           "rescan",
				"lookback_hours": hours,
			})
			if view.IsError {
				t.Fatalf("lookback_hours=%d rejected: %s", hours, view.Text)
			}
			var body map[string]any
			if err := json.Unmarshal(mock.Requests()[0].Body, &body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if len(body) != 2 || body["mode"] != "rescan" || body["lookback_hours"] != float64(hours) {
				t.Fatalf("lookback_hours=%d body = %v", hours, body)
			}
		}
	})

	t.Run("rejects_out_of_range", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		for _, hours := range []any{-1, 721, 1000, 8760, 1.5, "3", true} {
			responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "v17-sync", "todo_sync_now", map[string]any{
				"lookback_hours": hours,
			}))
			if stderr != "" {
				t.Fatalf("unexpected stderr for %v: %s", hours, stderr)
			}
			if len(responses) != 1 {
				t.Fatalf("lookback_hours=%v: got %d responses, want 1", hours, len(responses))
			}
			code, msg := expectRPCError(t, responses[0], "v17-sync")
			if code != codeInvalidParams {
				t.Fatalf("lookback_hours=%v: code = %d, want %d (message: %s)", hours, code, codeInvalidParams, msg)
			}
			if hours == -1 || hours == 721 || hours == 1000 || hours == 8760 {
				if !strings.Contains(msg, "between 0 and 720") {
					t.Fatalf("lookback_hours=%v: message %q missing 0..720 bound", hours, msg)
				}
			}
		}
		if got := len(mock.Requests()); got != 0 {
			t.Fatalf("invalid lookback_hours must not reach core-daemon; got %d requests", got)
		}
	})
}
