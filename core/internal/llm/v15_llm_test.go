package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseExtractResponseTasksAndUpdates(t *testing.T) {
	raw := `{"tasks":[{"title":"提交报告","detail":"周五前","deadline":"2026-12-25","priority":"high"}],"updates":[{"task_id":"01TASKA","append_detail":"补充关键进展","deadline":"","priority":""},{"task_id":"01TASKB","append_detail":"","deadline":"2026-12-30 18:00","priority":"urgent"},{"task_id":"","append_detail":"skip empty"},{"task_id":"01TASKC","append_detail":"","deadline":"","priority":""}]}`
	resp, err := ParseExtractResponse(raw)
	if err != nil {
		t.Fatalf("ParseExtractResponse: %v", err)
	}
	if len(resp.Tasks) != 1 || resp.Tasks[0].Title != "提交报告" || resp.Tasks[0].Priority != "high" {
		t.Fatalf("tasks = %+v", resp.Tasks)
	}
	if len(resp.Updates) != 2 {
		t.Fatalf("updates = %+v", resp.Updates)
	}
	if resp.Updates[0].TaskID != "01TASKA" || resp.Updates[0].AppendDetail != "补充关键进展" {
		t.Fatalf("update 0 = %+v", resp.Updates[0])
	}
	if resp.Updates[1].TaskID != "01TASKB" || resp.Updates[1].Deadline != "2026-12-30 18:00" || resp.Updates[1].Priority != "high" {
		t.Fatalf("update 1 = %+v", resp.Updates[1])
	}

	// Backward compatibility: legacy {"tasks":[...]} and bare arrays.
	legacy, err := ParseTasks(`{"tasks":[{"title":"旧任务","detail":"","deadline":"","priority":"normal"}]}`)
	if err != nil || len(legacy) != 1 || legacy[0].Title != "旧任务" {
		t.Fatalf("legacy ParseTasks = %+v %v", legacy, err)
	}
	arr, err := ParseExtractResponse(`[{"title":"数组任务","priority":"low"}]`)
	if err != nil || len(arr.Tasks) != 1 || arr.Tasks[0].Title != "数组任务" || len(arr.Updates) != 0 {
		t.Fatalf("bare array = %+v %v", arr, err)
	}
	// Prose + fenced JSON + trailing comma repair works with updates too.
	repair := "```json\n{\"tasks\":[{\"title\":\"修复任务\",\"detail\":\"\",\"deadline\":\"\",\"priority\":\"normal\",},],\"updates\":[{\"task_id\":\"01X\",\"append_detail\":\"ok\",\"deadline\":\"\",\"priority\":\"\",},],}\n```"
	repaired, err := ParseExtractResponse(repair)
	if err != nil || len(repaired.Tasks) != 1 || repaired.Tasks[0].Title != "修复任务" || len(repaired.Updates) != 1 || repaired.Updates[0].TaskID != "01X" {
		t.Fatalf("repair parse = %+v %v", repaired, err)
	}
	// Updates-only and null updates.
	updatesOnly, err := ParseExtractResponse(`{"updates":[{"task_id":"01ONLY","append_detail":"仅更新","deadline":"","priority":""}]}`)
	if err != nil || len(updatesOnly.Tasks) != 0 || len(updatesOnly.Updates) != 1 {
		t.Fatalf("updates only = %+v %v", updatesOnly, err)
	}
	nullUpd, err := ParseExtractResponse(`{"tasks":[],"updates":null}`)
	if err != nil || len(nullUpd.Tasks) != 0 || len(nullUpd.Updates) != 0 {
		t.Fatalf("null updates = %+v %v", nullUpd, err)
	}
	// Truncation caps in normalization.
	longRaw := map[string]any{
		"tasks": []any{},
		"updates": []any{map[string]any{
			"task_id": "01LONG", "append_detail": strings.Repeat("长", 520),
			"deadline": strings.Repeat("日", 100), "priority": "bogus",
		}},
	}
	data, _ := json.Marshal(longRaw)
	capped, err := ParseExtractResponse(string(data))
	if err != nil || len(capped.Updates) != 1 {
		t.Fatalf("capped updates = %+v %v", capped, err)
	}
	if len([]rune(capped.Updates[0].AppendDetail)) != 500 || len([]rune(capped.Updates[0].Deadline)) != 80 || capped.Updates[0].Priority != "" {
		t.Fatalf("update normalization = %+v", capped.Updates[0])
	}
	if _, err := ParseExtractResponse("not json at all"); err == nil {
		t.Fatal("expected invalid response error")
	}
}

func TestSystemPromptPrecisionRulesAndSessionOpenTasks(t *testing.T) {
	for _, want := range []string{
		"同事件合并",
		"已有待办追加更新",
		"优先级克制准则",
		"updates",
		"append_detail",
		"task_id",
		"priority",
	} {
		if !strings.Contains(SystemPrompt, want) {
			t.Errorf("SystemPrompt missing %q", want)
		}
	}
	if !strings.Contains(SystemPrompt, "当天截止") || !strings.Contains(SystemPrompt, "紧急生产故障") ||
		!strings.Contains(SystemPrompt, "常规月底") || !strings.Contains(SystemPrompt, "可选活动") {
		t.Fatalf("priority restraint rule missing details")
	}

	refs := make([]OpenTaskRef, 0, 10)
	for i := 0; i < 10; i++ {
		id := "01TASK" + string(rune('A'+i))
		refs = append(refs, OpenTaskRef{
			ID:            id,
			Title:         "已有任务" + string(rune('A'+i)),
			DetailPreview: strings.Repeat("详", 200),
			Deadline:      "2026-12-30",
		})
	}
	prompt := BuildUserPrompt(ExtractRequest{
		Digest:           "会话：测试\n[对方: 王工]: 补充材料",
		SessionOpenTasks: refs,
		Now:              time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local),
	})
	if !strings.Contains(prompt, "01TASKA") || !strings.Contains(prompt, "已有任务A") || !strings.Contains(prompt, "2026-12-30") {
		t.Fatalf("prompt missing first session open task:\n%s", prompt)
	}
	if !strings.Contains(prompt, "01TASKH") {
		t.Fatalf("prompt missing 8th session open task:\n%s", prompt)
	}
	if strings.Contains(prompt, "01TASKI") || strings.Contains(prompt, "01TASKJ") {
		t.Fatalf("prompt should cap at 8 session open tasks:\n%s", prompt)
	}
	if strings.Contains(prompt, strings.Repeat("详", 121)) {
		t.Fatalf("detail preview should be capped at 120 runes")
	}
	empty := BuildUserPrompt(ExtractRequest{Digest: "d"})
	if !strings.Contains(empty, "本会话已有未完成待办") || !strings.Contains(empty, "（无）") {
		t.Fatalf("empty prompt missing block:\n%s", empty)
	}
}

func TestClientExtractTasksWithUpdatesPayloadAndParsing(t *testing.T) {
	var userPrompt string
	var payload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		msgs, _ := payload["messages"].([]any)
		for _, raw := range msgs {
			m, _ := raw.(map[string]any)
			if m["role"] == "user" {
				userPrompt, _ = m["content"].(string)
			}
		}
		content := `{"tasks":[{"title":"新任务","detail":"","deadline":"","priority":"normal"}],"updates":[{"task_id":"01EXIST","append_detail":"追加内容","deadline":"2026-12-26","priority":"high"}]}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
		})
	}))
	defer srv.Close()
	client, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "mock", APIKey: "sk-test", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	req := ExtractRequest{
		Digest: "会话：项目群",
		SessionOpenTasks: []OpenTaskRef{{
			ID: "01EXIST", Title: "已有任务", DetailPreview: "原详情", Deadline: "2026-12-24",
		}},
		Now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local),
	}
	resp, err := client.ExtractTasksWithUpdates(context.Background(), req)
	if err != nil {
		t.Fatalf("ExtractTasksWithUpdates: %v", err)
	}
	if len(resp.Tasks) != 1 || resp.Tasks[0].Title != "新任务" || len(resp.Updates) != 1 ||
		resp.Updates[0].TaskID != "01EXIST" || resp.Updates[0].AppendDetail != "追加内容" ||
		resp.Updates[0].Deadline != "2026-12-26" || resp.Updates[0].Priority != "high" {
		t.Fatalf("response = %+v", resp)
	}
	if !strings.Contains(userPrompt, "01EXIST") || !strings.Contains(userPrompt, "已有任务") || !strings.Contains(userPrompt, "原详情") {
		t.Fatalf("user prompt missing session open task:\n%s", userPrompt)
	}

	// Legacy ExtractTasks drops updates but still returns tasks.
	tasks, err := client.ExtractTasks(context.Background(), req)
	if err != nil || len(tasks) != 1 || tasks[0].Title != "新任务" {
		t.Fatalf("legacy ExtractTasks = %+v %v", tasks, err)
	}
}

func TestOllamaFormatIncludesUpdatesSchema(t *testing.T) {
	format := ollamaTaskFormat()
	props, ok := format["properties"].(map[string]any)
	if !ok {
		t.Fatalf("format properties missing: %#v", format)
	}
	if _, hasTasks := props["tasks"]; !hasTasks {
		t.Fatalf("format missing tasks: %#v", props)
	}
	updates, ok := props["updates"].(map[string]any)
	if !ok || updates["type"] != "array" {
		t.Fatalf("format missing updates array: %#v", props["updates"])
	}
}
