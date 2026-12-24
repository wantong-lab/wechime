package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStripThinkingAndParseTasks(t *testing.T) {
	if got := StripThinking("  <think>step 1\nstep 2</think> {\"tasks\":[]} "); got != `{"tasks":[]}` {
		t.Fatalf("strip thinking = %q", got)
	}
	if got := StripThinking("<think>unclosed reasoning"); got != "" {
		t.Fatalf("unclosed think = %q", got)
	}
	if got := StripThinking("a</think>{\"tasks\":[]}"); got != `{"tasks":[]}` {
		t.Fatalf("stray close strip = %q", got)
	}

	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"object", `{"tasks":[{"title":"A","detail":"d","deadline":"","priority":"high"}]}`, 1},
		{"bare array", `[{"title":"B","detail":"d","deadline":"2026-01-01","priority":"low"}]`, 1},
		{"empty", `{"tasks":[]}`, 0},
		{"null tasks", `{"tasks":null}`, 0},
		{"think wrapped", "<think>reason</think>\n{\"tasks\":[{\"title\":\"C\",\"detail\":\"\",\"deadline\":\"\",\"priority\":\"normal\"}]}", 1},
		{"fenced", "```json\n{\"tasks\":[{\"title\":\"D\",\"detail\":\"\",\"deadline\":\"\",\"priority\":\"normal\"}]}\n```", 1},
		{"prose + fenced", "好的，结果如下：\n```json\n{\"tasks\":[{\"title\":\"E\",\"detail\":\"\",\"deadline\":\"\",\"priority\":\"high\"}]}\n```\n完成", 1},
		{"trailing commas", `{"tasks":[{"title":"F","detail":"d","deadline":"","priority":"high",},],}`, 1},
		{"comment and url preserved", "{\"tasks\":[{\"title\":\"H\",\"detail\":\"https://example.com/a//b\",\"deadline\":\"\",\"priority\":\"normal\",}],}", 1},
		{"prose surrounded", "结果: {\"tasks\":[{\"title\":\"G\",\"detail\":\"\",\"deadline\":\"\",\"priority\":\"normal\"}]} 结束", 1},
		{"single object", `{"title":"H","detail":"d","deadline":"","priority":"urgent"}`, 1},
		{"tasks single obj", `{"tasks":{"title":"I","detail":"","deadline":"","priority":"low"}}`, 1},
		{"drops empty title", `{"tasks":[{"title":"  ","detail":"x"},{"title":"J","detail":"","deadline":"","priority":"normal"}]}`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTasks(tc.raw)
			if err != nil {
				t.Fatalf("ParseTasks error: %v", err)
			}
			if len(got) != tc.want {
				t.Fatalf("tasks = %d, want %d: %+v", len(got), tc.want, got)
			}
			for _, task := range got {
				if task.Priority != "high" && task.Priority != "normal" && task.Priority != "low" {
					t.Fatalf("priority not normalized: %+v", task)
				}
			}
		})
	}
	if tasks, err := ParseTasks(`{"tasks":[{"title":"URL","detail":"https://example.com/a//b","deadline":"","priority":"normal",}],}`); err != nil || len(tasks) != 1 || tasks[0].Detail != "https://example.com/a//b" {
		t.Fatalf("repairJSON corrupted URL detail: %+v %v", tasks, err)
	}
	for _, bad := range []string{"", "not json", `{"foo":"bar"}`, `{"tasks":"bad"}`, `{"tasks":[`} {
		if _, err := ParseTasks(bad); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("ParseTasks(%q) expected ErrInvalidResponse, got %v", bad, err)
		}
	}
	// Priority normalization and truncation bounds.
	long := strings.Repeat("长", 200)
	got, err := ParseTasks(fmt.Sprintf(`{"tasks":[{"title":%q,"detail":" d ","deadline":" 2026-01-01 ","priority":"URGENT"}]}`, long))
	if err != nil || len(got) != 1 {
		t.Fatalf("long parse: %v %v", got, err)
	}
	if len([]rune(got[0].Title)) != 120 || got[0].Priority != "high" || got[0].Deadline != "2026-01-01" {
		t.Fatalf("normalization mismatch: %+v", got[0])
	}
}

func TestOllamaExtract(t *testing.T) {
	var gotBody map[string]any
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"message":{"content":"<think>local</think>{\"tasks\":[{\"title\":\"提交报告\",\"detail\":\"周五前\",\"deadline\":\"2026-12-25 18:00\",\"priority\":\"high\"}]}"}}`)
	}))
	defer srv.Close()
	client, err := NewClient(Settings{Backend: "ollama", BaseURL: srv.URL, Model: "qwen-test", APIKey: "sk-must-not-reach-ollama", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if client.MaxConcurrency() != 1 {
		t.Fatalf("ollama concurrency = %d", client.MaxConcurrency())
	}
	tasks, err := client.ExtractTasks(context.Background(), ExtractRequest{
		Digest:             "会话：小明\n[对方: 小明]: 周五前交报告",
		ExistingOpenTitles: []string{"已有任务A"},
		DoneTitles:         []string{"已完成B"},
		Now:                time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local),
	})
	if err != nil {
		t.Fatalf("ExtractTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "提交报告" || tasks[0].Priority != "high" {
		t.Fatalf("tasks: %+v", tasks)
	}
	if gotAuth != "" {
		t.Fatalf("Ollama request leaked Authorization header: %q", gotAuth)
	}
	if gotBody["model"] != "qwen-test" || gotBody["stream"] != false || gotBody["keep_alive"] != "30s" {
		t.Fatalf("ollama payload: %#v", gotBody)
	}
	if _, ok := gotBody["format"].(map[string]any); !ok {
		t.Fatalf("ollama format schema missing: %#v", gotBody["format"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %#v", gotBody["messages"])
	}
	userMsg := msgs[1].(map[string]any)["content"].(string)
	if !strings.Contains(userMsg, "已有任务A") || !strings.Contains(userMsg, "已完成B") || !strings.Contains(userMsg, "周五前交报告") {
		t.Fatalf("user prompt missing context: %s", userMsg)
	}
}

func TestCloudBackendsAndSecretSafety(t *testing.T) {
	var authHeader, path string
	var payload map[string]any
	fail := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		path = r.URL.Path
		if fail.Load() {
			http.Error(w, "upstream failure echoing sk-secret-should-not-leak", http.StatusInternalServerError)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &payload)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"tasks\":[{\"title\":\"提交论文\",\"detail\":\"\",\"deadline\":\"2026-12-30\",\"priority\":\"normal\"}]}"}}]}`)
	}))
	defer srv.Close()

	// DeepSeek requires API key.
	dsNoKey, err := NewClient(Settings{Backend: "deepseek", BaseURL: srv.URL, Model: "deepseek-chat", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dsNoKey.ExtractTasks(context.Background(), ExtractRequest{Digest: "x"}); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("expected ErrMissingAPIKey, got %v", err)
	}

	secret := "sk-secret-super-key-1234"
	ds, err := NewClient(Settings{Backend: "deepseek", BaseURL: srv.URL, Model: "deepseek-chat", APIKey: secret, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if ds.MaxConcurrency() != 4 {
		t.Fatalf("cloud default concurrency = %d", ds.MaxConcurrency())
	}
	tasks, err := ds.ExtractTasks(context.Background(), ExtractRequest{Digest: "d"})
	if err != nil || len(tasks) != 1 || tasks[0].Title != "提交论文" {
		t.Fatalf("deepseek extract: %+v %v", tasks, err)
	}
	if path != "/v1/chat/completions" || authHeader != "Bearer "+secret {
		t.Fatalf("path=%q auth=%q", path, authHeader)
	}
	if payload["response_format"] == nil || payload["model"] != "deepseek-chat" {
		t.Fatalf("payload: %#v", payload)
	}

	// Error must never include API key or upstream body.
	fail.Store(true)
	_, err = ds.ExtractTasks(context.Background(), ExtractRequest{Digest: "d"})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "sk-secret-should-not-leak") {
		t.Fatalf("error leaked secret/body: %v", err)
	}
	var se *HTTPStatusError
	if !errors.As(err, &se) || se.StatusCode != 500 {
		t.Fatalf("expected HTTPStatusError 500, got %v", err)
	}

	// OpenAI-compatible base URL normalization: /v1/chat/completions and custom endpoint.
	if got := NormalizeChatURL("http://127.0.0.1:8080"); got != "http://127.0.0.1:8080/v1/chat/completions" {
		t.Fatalf("normalize base: %s", got)
	}
	if got := NormalizeChatURL("http://127.0.0.1:8080/v1"); got != "http://127.0.0.1:8080/v1/chat/completions" {
		t.Fatalf("normalize /v1: %s", got)
	}
	if got := NormalizeChatURL("http://127.0.0.1:8080/v1/chat/completions"); got != "http://127.0.0.1:8080/v1/chat/completions" {
		t.Fatalf("normalize full: %s", got)
	}
	if _, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: ""}); err == nil {
		t.Fatal("expected base_url required error")
	}
}

func TestTestConnectionEndpointsAndFallback(t *testing.T) {
	// Ollama tags endpoint succeeds.
	tagsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_, _ = io.WriteString(w, `{"models":[]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer tagsSrv.Close()
	c1, _ := NewClient(Settings{Backend: "ollama", BaseURL: tagsSrv.URL, MaxAttempts: 1})
	if err := c1.TestConnection(context.Background()); err != nil {
		t.Fatalf("tags test connection: %v", err)
	}

	// Ollama mock that only implements /api/chat -> fallback.
	ollamaFallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/chat" {
			_, _ = io.WriteString(w, `{"message":{"content":"ok"}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer ollamaFallback.Close()
	c2, _ := NewClient(Settings{Backend: "ollama", BaseURL: ollamaFallback.URL, MaxAttempts: 1})
	if err := c2.TestConnection(context.Background()); err != nil {
		t.Fatalf("ollama chat fallback: %v", err)
	}

	// OpenAI-compatible mock only implementing /v1/chat/completions.
	chatOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions" {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"pong"}}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer chatOnly.Close()
	c3, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: chatOnly.URL, Model: "local-model", MaxAttempts: 1})
	if err := c3.TestConnection(context.Background()); err != nil {
		t.Fatalf("openai fallback: %v", err)
	}

	// Models endpoint success.
	modelsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" && r.Header.Get("Authorization") == "Bearer sk-test" {
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer modelsSrv.Close()
	c4, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: modelsSrv.URL, Model: "m", APIKey: "sk-test", MaxAttempts: 1})
	if err := c4.TestConnection(context.Background()); err != nil {
		t.Fatalf("models test connection: %v", err)
	}
	cBad, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: modelsSrv.URL, Model: "m", APIKey: "wrong-key-xyz", MaxAttempts: 1})
	err := cBad.TestConnection(context.Background())
	if err == nil || strings.Contains(err.Error(), "wrong-key-xyz") {
		t.Fatalf("expected sanitized auth error, got %v", err)
	}
}

func TestRetriesTimeoutAndConcurrencyBound(t *testing.T) {
	// Retry on 500 then succeed.
	var attempts int32
	retrySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		if n < 3 {
			http.Error(w, "temporary", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"tasks\":[]}"}}]}`)
	}))
	defer retrySrv.Close()
	c, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: retrySrv.URL, Model: "m", MaxAttempts: 3, Timeout: 2 * time.Second})
	start := time.Now()
	if _, err := c.ExtractTasks(context.Background(), ExtractRequest{Digest: "d"}); err != nil {
		t.Fatalf("retry extract: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("expected backoff delay between retries")
	}

	// Non-retryable 400 stops after one attempt.
	var badAttempts int32
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&badAttempts, 1)
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer badSrv.Close()
	cBad, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: badSrv.URL, Model: "m", MaxAttempts: 3})
	if _, err := cBad.ExtractTasks(context.Background(), ExtractRequest{Digest: "d"}); err == nil {
		t.Fatal("expected error")
	}
	if badAttempts != 1 {
		t.Fatalf("400 retried %d times", badAttempts)
	}

	// Per-attempt timeout.
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()
	cSlow, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: slowSrv.URL, Model: "m", MaxAttempts: 1, Timeout: 40 * time.Millisecond})
	if _, err := cSlow.ExtractTasks(context.Background(), ExtractRequest{Digest: "d"}); err == nil {
		t.Fatal("expected timeout error")
	}

	// Bounded concurrency.
	var cur, maxCur int32
	concSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&cur, 1)
		for {
			m := atomic.LoadInt32(&maxCur)
			if n <= m || atomic.CompareAndSwapInt32(&maxCur, m, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		atomic.AddInt32(&cur, -1)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"tasks\":[]}"}}]}`)
	}))
	defer concSrv.Close()
	cc, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: concSrv.URL, Model: "m", MaxConcurrency: 3, MaxAttempts: 1})
	var wg sync.WaitGroup
	var errCount int32
	for i := 0; i < 9; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := cc.ExtractTasks(context.Background(), ExtractRequest{Digest: "d"}); err != nil {
				atomic.AddInt32(&errCount, 1)
			}
		}()
	}
	wg.Wait()
	if errCount != 0 {
		t.Fatalf("concurrent calls failed: %d", errCount)
	}
	if atomic.LoadInt32(&maxCur) > 3 || atomic.LoadInt32(&maxCur) < 2 {
		t.Fatalf("max concurrency = %d, want bounded 2..3", maxCur)
	}
}

func TestExtractionStrictnessPrompt(t *testing.T) {
	if got := NormalizeExtractStrictness(" STRICT "); got != "strict" {
		t.Fatalf("normalize strict = %q", got)
	}
	if got := NormalizeExtractStrictness("unknown"); got != "balanced" {
		t.Fatalf("normalize unknown = %q", got)
	}
	if got := SystemPromptFor(""); got != SystemPrompt {
		t.Fatalf("balanced prompt should equal baseline SystemPrompt")
	}
	if got := SystemPromptFor("balanced"); got != SystemPrompt {
		t.Fatalf("balanced prompt should equal baseline SystemPrompt")
	}
	strict := SystemPromptFor("strict")
	if strict == SystemPrompt || !strings.Contains(strict, "strict") || !strings.Contains(strict, "明确") {
		t.Fatalf("strict prompt missing guidance: %q", strict)
	}
	relaxed := SystemPromptFor("relaxed")
	if relaxed == SystemPrompt || !strings.Contains(relaxed, "relaxed") || !strings.Contains(relaxed, "跟进") {
		t.Fatalf("relaxed prompt missing guidance: %q", relaxed)
	}
	if strings.Contains(relaxed, "明确涉及「我」或团队协作的隐含任务") || strings.Contains(relaxed, "隐含任务") {
		t.Fatalf("relaxed prompt kept confirmation-biased implicit-task wording: %q", relaxed)
	}

	// Client sends the strictness-specific system prompt to the backend.
	var systemPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &payload)
		for _, m := range payload.Messages {
			if m.Role == "system" {
				systemPrompt = m.Content
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"tasks\":[]}"}}]}`)
	}))
	defer srv.Close()
	client, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "mock", APIKey: "sk-test", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.ExtractTasks(context.Background(), ExtractRequest{Digest: "会话", Strictness: "strict"}); err != nil {
		t.Fatalf("ExtractTasks: %v", err)
	}
	if systemPrompt != SystemPromptFor("strict") {
		t.Fatalf("system prompt not strict guidance: %q", systemPrompt)
	}
}
