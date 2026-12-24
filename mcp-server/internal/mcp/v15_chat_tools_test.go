package mcp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func chatToolsHandler(rec recordedRequest) (int, string) {
	secretHex := strings.Repeat("ab", 32)
	switch {
	case rec.Method == http.MethodGet && rec.Path == "/v1/chat/search":
		payload := map[string]any{
			"ok":            true,
			"available":     true,
			"reason":        "",
			"total_matched": 1,
			"truncated":     false,
			"results": []any{map[string]any{
				"talker": "123@chatroom", "talker_name": "架构评审群", "is_group": true,
				"seq": 7, "time": 1798020000, "time_iso": "2026-12-23T18:00:00+08:00",
				"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
				"msg_type": 1, "app_msg_type": 0,
				"content":  "token sk-live-secret12345678 key " + secretHex,
				"image_id": "", "image_available": false,
				"quote": nil, "attachment": nil, "card": nil,
			}},
			"seen": map[string]string{
				"q": rec.Query.Get("q"), "talker": rec.Query.Get("talker"),
				"sender": rec.Query.Get("sender"), "start": rec.Query.Get("start"),
				"end": rec.Query.Get("end"), "limit": rec.Query.Get("limit"),
			},
		}
		b, _ := json.Marshal(payload)
		return http.StatusOK, string(b)
	case rec.Method == http.MethodGet && rec.Path == "/v1/chat/history":
		payload := map[string]any{
			"ok": true, "available": true, "reason": "",
			"talker": "123@chatroom", "talker_name": "架构评审群", "is_group": true,
			"messages": []any{map[string]any{
				"seq": 7, "time": 1798020000, "time_iso": "2026-12-23T18:00:00+08:00",
				"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
				"content": "Bearer abcdef1234567890", "is_anchor": true,
				"msg_type": 1, "app_msg_type": 0, "image_id": "", "image_available": false,
				"quote": nil, "attachment": nil, "card": nil,
			}},
			"seen": map[string]string{
				"talker": rec.Query.Get("talker"), "anchor_seq": rec.Query.Get("anchor_seq"),
				"before": rec.Query.Get("before"), "after": rec.Query.Get("after"),
				"start": rec.Query.Get("start"), "end": rec.Query.Get("end"),
				"limit": rec.Query.Get("limit"),
			},
		}
		b, _ := json.Marshal(payload)
		return http.StatusOK, string(b)
	case rec.Method == http.MethodGet && rec.Path == "/v1/chat/contacts":
		payload := map[string]any{
			"ok": true, "available": true,
			"contacts": []any{map[string]any{
				"username": "123@chatroom", "display_name": "架构评审群 sk-live-secret12345678",
				"remark": "架构评审群", "nickname": "", "is_group": true,
				"member_count": 1,
				"members":      []any{map[string]any{"username": "wxid_abc", "display_name": "王工"}},
			}},
			"seen": map[string]string{
				"q": rec.Query.Get("q"), "type": rec.Query.Get("type"),
				"limit": rec.Query.Get("limit"), "include_members": rec.Query.Get("include_members"),
			},
		}
		b, _ := json.Marshal(payload)
		return http.StatusOK, string(b)
	default:
		return http.StatusNotFound, `{"error":"not found"}`
	}
}

func TestChatMCPToolsForwardParamsAndSanitizeOutput(t *testing.T) {
	secretHex := strings.Repeat("ab", 32)
	sock := shortSocketPath(t)
	mock := startMockCoreAt(t, sock, chatToolsHandler)
	responses, stderr := runMCP(t, sock, joinLines(
		requestLine(t, 1, "initialize", map[string]any{
			"protocolVersion": "2025-03-26", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "test", "version": "1"},
		}),
		notificationLine(t, "notifications/initialized", nil),
		toolCallLine(t, 2, "chat_search", map[string]any{
			"q": "项目报告", "talker": "A联系人,项目群", "sender": "张三",
			"start": "2026-12-01", "end": "2026-12-23", "limit": 15,
		}),
		toolCallLine(t, 3, "chat_history", map[string]any{
			"talker": "项目群", "anchor_seq": 7, "before": 3, "after": 4, "limit": 20,
		}),
		toolCallLine(t, 4, "contact_query", map[string]any{
			"q": "项目", "type": "group", "limit": 5, "include_members": true,
		}),
	))
	if stderr != "" {
		t.Fatalf("unexpected stderr: %s", stderr)
	}
	if len(responses) != 4 {
		t.Fatalf("responses = %d", len(responses))
	}

	search := expectToolResult(t, responses[1])
	if search.IsError {
		t.Fatalf("chat_search error: %s", search.Text)
	}
	for _, leaked := range []string{"sk-live-secret12345678", secretHex} {
		if strings.Contains(search.Text, leaked) {
			t.Fatalf("chat_search leaked secret %q: %s", leaked, search.Text)
		}
	}
	if !strings.Contains(search.Text, "sk-[REDACTED]") || !strings.Contains(search.Text, "[REDACTED]") {
		t.Fatalf("chat_search output missing scrub markers: %s", search.Text)
	}
	seen := search.Structured["seen"].(map[string]any)
	for k, want := range map[string]string{
		"q": "项目报告", "talker": "A联系人,项目群", "sender": "张三",
		"start": "2026-12-01", "end": "2026-12-23", "limit": "15",
	} {
		if seen[k] != want {
			t.Fatalf("chat_search query %s = %v, want %q", k, seen[k], want)
		}
	}

	history := expectToolResult(t, responses[2])
	if history.IsError {
		t.Fatalf("chat_history error: %s", history.Text)
	}
	if strings.Contains(history.Text, "abcdef1234567890") || !strings.Contains(history.Text, "Bearer [REDACTED]") {
		t.Fatalf("chat_history output not scrubbed: %s", history.Text)
	}
	seenH := history.Structured["seen"].(map[string]any)
	for k, want := range map[string]string{
		"talker": "项目群", "anchor_seq": "7", "before": "3", "after": "4", "limit": "20",
	} {
		if seenH[k] != want {
			t.Fatalf("chat_history query %s = %v, want %q", k, seenH[k], want)
		}
	}

	contacts := expectToolResult(t, responses[3])
	if contacts.IsError {
		t.Fatalf("contact_query error: %s", contacts.Text)
	}
	if strings.Contains(contacts.Text, "sk-live-secret12345678") {
		t.Fatalf("contact_query leaked secret: %s", contacts.Text)
	}
	seenC := contacts.Structured["seen"].(map[string]any)
	for k, want := range map[string]string{
		"q": "项目", "type": "group", "limit": "5", "include_members": "true",
	} {
		if seenC[k] != want {
			t.Fatalf("contact_query query %s = %v, want %q", k, seenC[k], want)
		}
	}
	if len(mock.Requests()) != 3 {
		t.Fatalf("core requests = %d", len(mock.Requests()))
	}
}

func TestChatMCPToolsArgumentValidation(t *testing.T) {
	sock := shortSocketPath(t)
	mock := startMockCoreAt(t, sock, chatToolsHandler)
	responses, _ := runMCP(t, sock, joinLines(
		toolCallLine(t, "h1", "chat_history", map[string]any{}),
		toolCallLine(t, "h2", "chat_history", map[string]any{"talker": "   "}),
		toolCallLine(t, "h3", "chat_history", map[string]any{"talker": "x", "before": 31}),
		toolCallLine(t, "s1", "chat_search", map[string]any{"q": strings.Repeat("长", 129)}),
		toolCallLine(t, "s2", "chat_search", map[string]any{"limit": 101}),
		toolCallLine(t, "c1", "contact_query", map[string]any{"type": "bogus"}),
		toolCallLine(t, "c2", "contact_query", map[string]any{"include_members": "yes"}),
		toolCallLine(t, "c3", "contact_query", map[string]any{"unknown": true}),
	))
	if len(responses) != 8 {
		t.Fatalf("responses = %d", len(responses))
	}
	for _, idx := range []int{0, 1, 2, 3, 4, 5, 6, 7} {
		code, _ := expectRPCError(t, responses[idx], responses[idx]["id"])
		if code != codeInvalidParams {
			t.Fatalf("response %d error code = %d, want %d", idx, code, codeInvalidParams)
		}
	}
	if len(mock.Requests()) != 0 {
		t.Fatalf("invalid arguments should not reach core: %+v", mock.Requests())
	}
}
