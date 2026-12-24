package mcp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestTodoContextForwardsStructuredAppMsgFieldsAndRedactsSecrets(t *testing.T) {
	const (
		hexSecret = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
		apiSecret = "sk-mcp-context-secret-12345"
	)
	messages := []any{
		map[string]any{
			"seq": 1, "time": 1798020000, "time_iso": "2026-12-23T18:00:00+08:00",
			"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
			"content":   "回复 王工「明天提交报告 key=" + hexSecret + "」：好的收到",
			"is_anchor": true, "msg_type": 49, "app_msg_type": 57,
			"quote": map[string]any{
				"refer_sender":  "王工",
				"refer_content": "明天提交报告 key=" + hexSecret,
			},
		},
		map[string]any{
			"seq": 2, "time": 1798020010, "time_iso": "2026-12-23T18:00:10+08:00",
			"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
			"content": "[文件] 方案.pdf", "is_anchor": false, "msg_type": 49, "app_msg_type": 6,
			"attachment": map[string]any{
				"file_name": "方案.pdf", "file_ext": "pdf", "file_size": 2048,
			},
		},
		map[string]any{
			"seq": 3, "time": 1798020020, "time_iso": "2026-12-23T18:00:20+08:00",
			"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
			"content": "[链接] 文章标题 — 文章摘要", "is_anchor": false, "msg_type": 49, "app_msg_type": 5,
			"card": map[string]any{
				"kind": "link", "title": "文章标题", "description": "文章摘要 " + apiSecret, "app_name": "来源号",
			},
		},
		map[string]any{
			"seq": 4, "time": 1798020030, "time_iso": "2026-12-23T18:00:30+08:00",
			"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
			"content": "[转账]", "is_anchor": false, "msg_type": 49, "app_msg_type": 2000, "app_msg_noise": true,
		},
	}
	payload := map[string]any{
		"ok":        true,
		"available": true,
		"task_id":   "01APPCTX",
		"talker":    "wxid_friend",
		"messages":  messages,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		if rec.Method == http.MethodGet && rec.Path == "/v1/tasks/01APPCTX/context" {
			return http.StatusOK, string(encoded)
		}
		return http.StatusNotFound, `{"error":"task not found"}`
	})
	responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "app-ctx", "todo_context", map[string]any{"id": "01APPCTX"}))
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
	if strings.Contains(rawResponse, hexSecret) {
		t.Fatalf("todo_context leaked hex secret:\n%s", rawResponse)
	}
	if strings.Contains(rawResponse, apiSecret) {
		t.Fatalf("todo_context leaked api secret:\n%s", rawResponse)
	}
	if !strings.Contains(rawResponse, "[REDACTED]") || !strings.Contains(rawResponse, "sk-[REDACTED]") {
		t.Fatalf("todo_context missing redaction markers:\n%s", rawResponse)
	}

	msgs, ok := view.Structured["messages"].([]any)
	if !ok || len(msgs) != 4 {
		t.Fatalf("messages = %v, want 4", view.Structured["messages"])
	}
	bySeq := map[float64]map[string]any{}
	for _, rawMsg := range msgs {
		m, ok := rawMsg.(map[string]any)
		if !ok {
			t.Fatalf("message type = %T", rawMsg)
		}
		seq, _ := m["seq"].(float64)
		bySeq[seq] = m
	}

	m1 := bySeq[1]
	if m1["app_msg_type"] != float64(57) {
		t.Fatalf("seq1 app_msg_type = %v", m1["app_msg_type"])
	}
	quote, ok := m1["quote"].(map[string]any)
	if !ok || quote["refer_sender"] != "王工" {
		t.Fatalf("seq1 quote = %v", m1["quote"])
	}
	if rc, _ := quote["refer_content"].(string); !strings.Contains(rc, "[REDACTED]") || strings.Contains(rc, hexSecret) {
		t.Fatalf("seq1 quote refer_content = %q", rc)
	}
	if content, _ := m1["content"].(string); !strings.Contains(content, "回复 王工") || strings.Contains(content, hexSecret) {
		t.Fatalf("seq1 content = %q", content)
	}

	m2 := bySeq[2]
	att, ok := m2["attachment"].(map[string]any)
	if !ok || m2["app_msg_type"] != float64(6) ||
		att["file_name"] != "方案.pdf" || att["file_ext"] != "pdf" || att["file_size"] != float64(2048) {
		t.Fatalf("seq2 attachment = %v type=%v", m2["attachment"], m2["app_msg_type"])
	}

	m3 := bySeq[3]
	card, ok := m3["card"].(map[string]any)
	if !ok || m3["app_msg_type"] != float64(5) || card["kind"] != "link" ||
		card["title"] != "文章标题" || card["app_name"] != "来源号" {
		t.Fatalf("seq3 card = %v type=%v", m3["card"], m3["app_msg_type"])
	}
	if desc, _ := card["description"].(string); !strings.Contains(desc, "文章摘要") || strings.Contains(desc, apiSecret) {
		t.Fatalf("seq3 card description = %q", desc)
	}

	m4 := bySeq[4]
	if m4["app_msg_type"] != float64(2000) || m4["app_msg_noise"] != true || m4["content"] != "[转账]" {
		t.Fatalf("seq4 noise = %v", m4)
	}
	if strings.Contains(rawResponse, "data_base64") {
		t.Fatalf("todo_context must not inline raw payloads:\n%s", rawResponse)
	}
}
