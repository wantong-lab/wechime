package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestV18ContextProfileForBackends(t *testing.T) {
	wide := []string{"openai_compatible", " OpenAI_Compatible ", "deepseek", "DEEPSEEK"}
	for _, backend := range wide {
		p := ContextProfileFor(backend)
		if p.Backend != "openai_compatible" && p.Backend != "deepseek" {
			t.Fatalf("profile backend %q -> %q", backend, p.Backend)
		}
		if p.MaxLines != 80 || p.MaxRunes != 16000 || p.MaxLineRunes != 600 || p.PreWatermarkLines != 12 ||
			p.MaxSessionOpenTasks != 20 || p.DetailPreviewRunes != 300 || p.MaxPromptDigestRunes != 24000 ||
			p.MaxOutputTokens != 4096 {
			t.Fatalf("wide profile(%q) = %+v", backend, p)
		}
	}
	for _, backend := range []string{"ollama", " OLLAMA ", "", "unknown"} {
		p := ContextProfileFor(backend)
		if p.MaxLines != 24 || p.MaxRunes != 3200 || p.MaxLineRunes != 240 || p.PreWatermarkLines != 4 ||
			p.MaxSessionOpenTasks != 8 || p.DetailPreviewRunes != 120 || p.MaxPromptDigestRunes != 6000 ||
			p.MaxOutputTokens != 512 {
			t.Fatalf("conservative profile(%q) = %+v", backend, p)
		}
	}
	if OllamaNumPredict != 512 || OllamaNumCtx != 4096 {
		t.Fatalf("ollama frozen options changed: %d/%d", OllamaNumPredict, OllamaNumCtx)
	}
	// Zero profile falls back to conservative limits.
	eff := EffectiveContextProfile(ContextProfile{})
	if eff.MaxLines != 24 || eff.DetailPreviewRunes != 120 || eff.MaxPromptDigestRunes != 6000 {
		t.Fatalf("zero profile fallback = %+v", eff)
	}
}

func TestV18PromptCleanupReasonAndProfileLimits(t *testing.T) {
	for _, banned := range []string{"作业", "考试", "调课", "可选校园活动", "讲座"} {
		if strings.Contains(SystemPrompt, banned) {
			t.Fatalf("SystemPrompt still contains legacy campus example %q", banned)
		}
	}
	for _, want := range []string{"可选通知/活动", `"low"`, "[前文]", "reason", "120", "deadline/priority", "明天", "上午"} {
		if !strings.Contains(SystemPrompt, want) {
			t.Errorf("SystemPrompt missing %q", want)
		}
	}

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	openTasks := make([]OpenTaskRef, 25)
	for i := range openTasks {
		openTasks[i] = OpenTaskRef{
			ID:            "T" + string(rune('A'+i%26)) + strings.Repeat("x", 2),
			Title:         "任务标题",
			DetailPreview: "起点" + strings.Repeat("中", 420) + "终点",
		}
	}
	wide := BuildUserPrompt(ExtractRequest{
		Digest:           "会话名称：示例会话（私聊）\n#1 [12-23 09:00] [对方: 联系人甲]: 提交报告",
		Now:              now,
		SessionOpenTasks: openTasks,
		ContextProfile:   ContextProfileFor("openai_compatible"),
	})
	if strings.Count(wide, "[task_id: ") != 20 {
		t.Fatalf("wide rendered open tasks = %d, want 20", strings.Count(wide, "[task_id: "))
	}
	// Wide preview keeps 300 runes (plus ellipsis), not the conservative 120.
	cut := "起点" + strings.Repeat("中", 298)
	if !strings.Contains(wide, cut) || strings.Contains(wide, cut+"中") {
		t.Fatalf("wide detail preview not truncated at 300 runes")
	}
	if strings.Contains(wide, "终点") {
		t.Fatalf("wide detail preview should be clipped at 300 runes")
	}
	conservative := BuildUserPrompt(ExtractRequest{
		Digest:           "会话名称：示例会话（私聊）\n#1 [12-23 09:00] [对方: 联系人甲]: 提交报告",
		Now:              now,
		SessionOpenTasks: openTasks,
		ContextProfile:   ContextProfileFor("ollama"),
	})
	if strings.Count(conservative, "[task_id: ") != 8 {
		t.Fatalf("conservative rendered open tasks = %d, want 8", strings.Count(conservative, "[task_id: "))
	}
	if !strings.Contains(conservative, "起点"+strings.Repeat("中", 118)) || strings.Contains(conservative, "起点"+strings.Repeat("中", 120)) {
		t.Fatalf("conservative detail preview not capped at 120 runes")
	}

	// Whole-line trimming never cuts a line/UTF-8 sequence mid-way.
	var b strings.Builder
	b.WriteString("会话名称：长会话（私聊）\n最新消息（已按真实发件人标明 [我] 与 [对方: 名称]）：\n")
	for i := 0; i < 60; i++ {
		b.WriteString("#")
		b.WriteString(strings.Repeat("汉", 380))
		b.WriteString("行尾标记\n")
	}
	trimmed := trimDigestWholeLines(b.String(), 24000)
	if utf8.RuneCountInString(trimmed) > 24000 {
		t.Fatalf("trimmed digest exceeds budget: %d", utf8.RuneCountInString(trimmed))
	}
	if strings.ContainsRune(trimmed, utf8.RuneError) || strings.Contains(trimmed, "…") {
		t.Fatalf("trimmed digest appears cut mid-line: %q", trimmed[:40])
	}
	for _, line := range strings.Split(trimmed, "\n")[2:] {
		if line != "" && !strings.HasSuffix(line, "行尾标记") {
			t.Fatalf("partial digest line leaked: %q", line)
		}
	}
	if !strings.Contains(trimmed, "会话名称：长会话") {
		t.Fatal("digest header dropped")
	}
}

func TestV18AnchorPresenceAndReasonNormalization(t *testing.T) {
	cases := []struct {
		raw          string
		anchor       int
		set, invalid bool
	}{
		{`{"tasks":[{"title":"省略"}]}`, 0, false, false},
		{`{"tasks":[{"title":"零","anchor":0}]}`, 0, true, true},
		{`{"tasks":[{"title":"空","anchor":null}]}`, 0, true, true},
		{`{"tasks":[{"title":"负","anchor":-3}]}`, -3, true, true},
		{`{"tasks":[{"title":"非整数","anchor":"2"}]}`, 0, true, true},
		{`{"tasks":[{"title":"正常","anchor":2}]}`, 2, true, false},
	}
	for _, tc := range cases {
		resp, err := ParseExtractResponse(tc.raw)
		if err != nil || len(resp.Tasks) != 1 {
			t.Fatalf("parse %s: %+v %v", tc.raw, resp, err)
		}
		got := resp.Tasks[0]
		if got.Anchor != tc.anchor || got.AnchorSet != tc.set || got.AnchorInvalid != tc.invalid {
			t.Fatalf("anchor presence %s = %+v", tc.raw, got)
		}
	}
	for _, raw := range []string{`{"updates":[{"task_id":"X","append_detail":"进展","anchor":0}]}`, `{"updates":[{"task_id":"X","append_detail":"进展","anchor":null}]}`, `{"updates":[{"task_id":"X","append_detail":"进展","anchor":-2}]}`} {
		resp, err := ParseExtractResponse(raw)
		if err != nil || len(resp.Updates) != 1 || !resp.Updates[0].AnchorSet || !resp.Updates[0].AnchorInvalid {
			t.Fatalf("update anchor %s = %+v %v", raw, resp, err)
		}
	}
	// Reason is whitespace-collapsed and capped at 120 runes.
	longReason := "  依据   说明 " + strings.Repeat("长", 200)
	resp, err := ParseExtractResponse(`{"tasks":[{"title":"提交报告","reason":"` + strings.ReplaceAll(longReason, "\n", " ") + `"}]}`)
	if err != nil || len(resp.Tasks) != 1 {
		t.Fatalf("reason parse: %+v %v", resp, err)
	}
	r := resp.Tasks[0].Reason
	if strings.Contains(r, "  ") || utf8.RuneCountInString(r) > 120 || !strings.HasPrefix(r, "依据 说明") {
		t.Fatalf("reason normalization = %q (%d runes)", r, utf8.RuneCountInString(r))
	}
}

func TestV18CloudPayloadMaxTokensFallbackAndTruncation(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var paths []string
	mode := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		bodies = append(bodies, m)
		paths = append(paths, r.URL.Path)
		modeNow := mode
		mu.Unlock()
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		switch modeNow {
		case "fallback":
			if _, has := m["max_completion_tokens"]; !has {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"max_tokens is not supported, use max_completion_tokens"}`)
				return
			}
		case "length":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"length","message":{"content":"{\"tasks\":[{\"title\":"}}]}`)
			return
		case "malformed_once":
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			first := len(bodies) == 1
			mu.Unlock()
			if first {
				_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"not json"}}]}`)
				return
			}
		case "think":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"<think>hidden reasoning</think>{\"tasks\":[{\"title\":\"提交报告\",\"anchor\":1,\"reason\":\"依据\"}]}"}}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"tasks\":[{\"title\":\"提交报告\",\"anchor\":1}]}"}}]}`)
	}))
	defer srv.Close()

	newClient := func(attempts int) *Client {
		c, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "mock", APIKey: "sk-test", MaxAttempts: attempts})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// Wide profile sends max_tokens=4096 and never max_completion_tokens.
	c := newClient(1)
	defer c.Close()
	if resp, err := c.ExtractTasksWithUpdates(context.Background(), ExtractRequest{Digest: "会话名称：示例（私聊）\n#1 提交报告"}); err != nil || len(resp.Tasks) != 1 {
		t.Fatalf("normal extract: %+v %v", resp, err)
	}
	mu.Lock()
	if len(bodies) != 1 || paths[0] != "/v1/chat/completions" {
		t.Fatalf("paths/bodies = %v %d", paths, len(bodies))
	}
	b0 := bodies[0]
	mu.Unlock()
	if b0["max_tokens"] != float64(4096) {
		t.Fatalf("wide max_tokens = %#v", b0["max_tokens"])
	}
	if _, has := b0["max_completion_tokens"]; has {
		t.Fatalf("request must not send both token fields: %#v", b0)
	}

	// Endpoint rejection falls back to max_completion_tokens without sending both.
	mu.Lock()
	bodies = nil
	mode = "fallback"
	mu.Unlock()
	if resp, err := c.ExtractTasksWithUpdates(context.Background(), ExtractRequest{Digest: "会话名称：示例（私聊）\n#1 提交报告"}); err != nil || len(resp.Tasks) != 1 {
		t.Fatalf("fallback extract: %+v %v", resp, err)
	}
	mu.Lock()
	if len(bodies) != 2 {
		t.Fatalf("fallback calls = %d", len(bodies))
	}
	first, second := bodies[0], bodies[1]
	mu.Unlock()
	if first["max_tokens"] != float64(4096) {
		t.Fatalf("first fallback request = %#v", first)
	}
	if second["max_completion_tokens"] != float64(4096) {
		t.Fatalf("second fallback request = %#v", second)
	}
	if _, has := second["max_tokens"]; has {
		t.Fatalf("fallback sent both token fields: %#v", second)
	}

	// finish_reason=length retries and returns ErrTruncatedResponse, never [].
	mu.Lock()
	bodies = nil
	mode = "length"
	mu.Unlock()
	c2 := newClient(2)
	defer c2.Close()
	resp, err := c2.ExtractTasksWithUpdates(context.Background(), ExtractRequest{Digest: "会话名称：示例（私聊）\n#1 提交报告"})
	if !errors.Is(err, ErrTruncatedResponse) || len(resp.Tasks) != 0 {
		t.Fatalf("truncated response = %+v err=%v", resp, err)
	}
	mu.Lock()
	if len(bodies) != 2 {
		t.Fatalf("truncation retries = %d, want 2", len(bodies))
	}
	mode = "malformed_once"
	bodies = nil
	mu.Unlock()
	if resp, err := c2.ExtractTasksWithUpdates(context.Background(), ExtractRequest{Digest: "会话名称：示例（私聊）\n#1 提交报告"}); err != nil || len(resp.Tasks) != 1 {
		t.Fatalf("malformed retry = %+v %v", resp, err)
	}
	mu.Lock()
	if len(bodies) != 2 {
		t.Fatalf("malformed retry calls = %d, want 2", len(bodies))
	}
	mode = "think"
	mu.Unlock()
	tr, err := c2.ExtractTasksWithUpdates(context.Background(), ExtractRequest{Digest: "会话名称：示例（私聊）\n#1 提交报告"})
	if err != nil || len(tr.Tasks) != 1 || tr.Tasks[0].Title != "提交报告" {
		t.Fatalf("think strip = %+v %v", tr, err)
	}
}

func TestV18OllamaPayloadOptionsUnchanged(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"message":{"content":"{\"tasks\":[]}"},"done_reason":"stop"}`)
	}))
	defer srv.Close()
	c, err := NewClient(Settings{Backend: "ollama", BaseURL: srv.URL, Model: "local-model", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExtractTasksWithUpdates(context.Background(), ExtractRequest{Digest: "会话名称：示例（私聊）\n#1 收到"}); err != nil {
		t.Fatal(err)
	}
	if got["stream"] != false {
		t.Fatalf("ollama stream = %#v", got["stream"])
	}
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		if _, has := got[key]; has {
			t.Fatalf("ollama must not send %s: %#v", key, got)
		}
	}
	opts, _ := got["options"].(map[string]any)
	if opts["num_predict"] != float64(512) || opts["num_ctx"] != float64(4096) {
		t.Fatalf("ollama options changed: %#v", got["options"])
	}
	format, _ := got["format"].(map[string]any)
	props, _ := format["properties"].(map[string]any)
	tasks, _ := props["tasks"].(map[string]any)
	items, _ := tasks["items"].(map[string]any)
	itemProps, _ := items["properties"].(map[string]any)
	if _, ok := itemProps["anchor"]; !ok {
		t.Fatalf("ollama schema lost anchor: %#v", itemProps)
	}
}

func TestV18DigestBodyMaxRunesClampsWithinPromptBudget(t *testing.T) {
	wide := ContextProfileFor("openai_compatible")
	if got := DigestBodyMaxRunes(wide); got != wide.MaxRunes || got > wide.MaxPromptDigestRunes-DigestHeaderReserveRunes {
		t.Fatalf("wide digest body budget = %d, profile=%+v", got, wide)
	}
	conservative := ContextProfileFor("ollama")
	if got := DigestBodyMaxRunes(conservative); got != conservative.MaxRunes || got > conservative.MaxPromptDigestRunes-DigestHeaderReserveRunes {
		t.Fatalf("conservative digest body budget = %d, profile=%+v", got, conservative)
	}
	custom := ContextProfile{MaxRunes: 5000, MaxPromptDigestRunes: 1000}
	if got := DigestBodyMaxRunes(custom); got > 1000-DigestHeaderReserveRunes {
		t.Fatalf("custom budget not clamped: %d", got)
	}
	tiny := ContextProfile{MaxRunes: 5000, MaxPromptDigestRunes: 400}
	if got := DigestBodyMaxRunes(tiny); got > 400 {
		t.Fatalf("tiny prompt budget exceeded: %d", got)
	}
	if got := DigestBodyMaxRunes(ContextProfile{}); got != ConservativeContextProfile().MaxRunes {
		t.Fatalf("zero profile budget = %d", got)
	}
}
