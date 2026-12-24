package mcp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestTodoContextForwardsImageMetadataAndRedactsSecrets(t *testing.T) {
	const (
		imageID   = "0123456789abcdef0123456789abcdef"
		hexSecret = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)
	payload := map[string]any{
		"ok":          true,
		"available":   true,
		"task_id":     "01IMGCTX",
		"talker":      "123@chatroom",
		"talker_name": "项目群",
		"messages": []any{
			map[string]any{
				"seq": 7, "time": 1798020000, "time_iso": "2026-12-23T18:00:00+08:00",
				"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
				"content": "[图片]", "is_anchor": false,
				"msg_type": 3, "image_id": imageID, "image_available": true,
			},
			map[string]any{
				"seq": 8, "time": 1798020060, "time_iso": "2026-12-23T18:01:00+08:00",
				"sender": "wxid_abc", "sender_name": "王工", "is_self": false,
				"content": "secret=" + hexSecret, "is_anchor": true,
				"msg_type": 1,
			},
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	mock := startMockCore(t, func(rec recordedRequest) (int, string) {
		if rec.Method == http.MethodGet && rec.Path == "/v1/tasks/01IMGCTX/context" {
			return http.StatusOK, string(encoded)
		}
		return http.StatusNotFound, `{"error":"task not found"}`
	})

	responses, stderr := runMCP(t, mock.sock, toolCallLine(t, "img-ctx", "todo_context", map[string]any{"id": "01IMGCTX"}))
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
		t.Fatalf("todo_context leaked 64-hex secret:\n%s", rawResponse)
	}
	if !strings.Contains(rawResponse, "[REDACTED]") {
		t.Fatalf("todo_context response missing redaction marker:\n%s", rawResponse)
	}
	if strings.Contains(rawResponse, "data_base64") {
		t.Fatalf("todo_context must not inline raw image base64:\n%s", rawResponse)
	}

	msgs, ok := view.Structured["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %v, want 2", view.Structured["messages"])
	}
	imgMsg, ok := msgs[0].(map[string]any)
	if !ok {
		t.Fatalf("image message type = %T", msgs[0])
	}
	if imgMsg["image_id"] != imageID {
		t.Fatalf("image_id = %v, want %s", imgMsg["image_id"], imageID)
	}
	if imgMsg["msg_type"] != float64(3) || imgMsg["image_available"] != true {
		t.Fatalf("image metadata = %v", imgMsg)
	}
	if imgMsg["content"] != "[图片]" {
		t.Fatalf("image content = %v", imgMsg["content"])
	}
	if _, hasBase64 := imgMsg["data_base64"]; hasBase64 {
		t.Fatalf("image message must not include data_base64: %v", imgMsg)
	}
}
