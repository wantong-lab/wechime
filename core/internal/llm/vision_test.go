package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExtractFromImageOpenAICompatible(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"</think>{\"tasks\":[{\"title\":\"提交截图中的报告\",\"detail\":\"周五18:00前\",\"deadline\":\"2026-12-25 18:00\",\"priority\":\"high\"}]}"}}]}`)
	}))
	defer srv.Close()

	client, err := NewClient(Settings{
		Backend:     "openai_compatible",
		BaseURL:     srv.URL,
		Model:       "chat-model",
		VisionModel: "vision-model",
		APIKey:      "sk-secret-vision-key-1234",
		MaxAttempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if client.Model() != "chat-model" || client.EffectiveVisionModel() != "vision-model" {
		t.Fatalf("models: chat=%q vision=%q", client.Model(), client.EffectiveVisionModel())
	}

	imgB64 := base64.StdEncoding.EncodeToString([]byte("fake-png-bytes"))
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	tasks, err := client.ExtractFromImage(context.Background(), ImageExtractRequest{
		SessionName: "项目群",
		SenderName:  "王工",
		TimeISO:     "2026-12-23T18:00:00+08:00",
		MIMEType:    "image/png",
		ImageBase64: imgB64,
		Strictness:  "strict",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("ExtractFromImage: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "提交截图中的报告" || tasks[0].Priority != "high" {
		t.Fatalf("tasks = %+v", tasks)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer sk-secret-vision-key-1234" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if gotBody["model"] != "vision-model" {
		t.Fatalf("vision model = %v", gotBody["model"])
	}
	msgs, ok := gotBody["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %#v", gotBody["messages"])
	}
	SystemContent, _ := msgs[0].(map[string]any)["content"].(string)
	if !strings.Contains(SystemContent, "strict") {
		t.Fatalf("system prompt missing strictness guidance: %q", SystemContent)
	}
	content, ok := msgs[1].(map[string]any)["content"].([]any)
	if !ok || len(content) != 2 {
		t.Fatalf("multimodal user content = %#v", msgs[1].(map[string]any)["content"])
	}
	textPart, _ := content[0].(map[string]any)
	imagePart, _ := content[1].(map[string]any)
	if textPart["type"] != "text" {
		t.Fatalf("text part = %#v", textPart)
	}
	text, _ := textPart["text"].(string)
	for _, want := range []string{"项目群", "王工", "2026-12-23T18:00:00+08:00"} {
		if !strings.Contains(text, want) {
			t.Fatalf("user prompt %q missing %q", text, want)
		}
	}
	if imagePart["type"] != "image_url" {
		t.Fatalf("image part = %#v", imagePart)
	}
	imgObj, _ := imagePart["image_url"].(map[string]any)
	if imgObj["url"] != "data:image/png;base64,"+imgB64 {
		t.Fatalf("image url = %v", imgObj["url"])
	}

	// Empty vision model falls back to the configured chat model.
	client2, err := NewClient(Settings{Backend: "deepseek", BaseURL: srv.URL, Model: "deepseek-chat", APIKey: "sk-key", MaxAttempts: 1, VisionModel: "  "})
	if err != nil {
		t.Fatal(err)
	}
	defer client2.Close()
	if _, err := client2.ExtractFromImage(context.Background(), ImageExtractRequest{
		MIMEType: "image/jpeg", ImageBase64: imgB64, Now: now,
	}); err != nil {
		t.Fatalf("fallback vision model extract: %v", err)
	}
	if gotBody["model"] != "deepseek-chat" {
		t.Fatalf("fallback model = %v", gotBody["model"])
	}
}

func TestExtractFromImageOllama(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"message":{"content":"{\"tasks\":[{\"title\":\"查看白板事项\",\"detail\":\"明天\",\"deadline\":\"\",\"priority\":\"normal\"}]}"}}`)
	}))
	defer srv.Close()

	client, err := NewClient(Settings{
		Backend:     "ollama",
		BaseURL:     srv.URL,
		Model:       "qwen2.5:7b",
		VisionModel: "llava:7b",
		APIKey:      "sk-must-not-reach-ollama",
		MaxAttempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	imgB64 := base64.StdEncoding.EncodeToString([]byte("fake-jpeg-bytes"))
	tasks, err := client.ExtractFromImage(context.Background(), ImageExtractRequest{
		SessionName: "课程群",
		SenderName:  "老师",
		TimeISO:     "2026-12-23T09:00:00+08:00",
		MIMEType:    "image/jpeg",
		ImageBase64: imgB64,
	})
	if err != nil {
		t.Fatalf("ExtractFromImage: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "查看白板事项" {
		t.Fatalf("tasks = %+v", tasks)
	}
	if gotAuth != "" {
		t.Fatalf("Ollama request leaked Authorization header: %q", gotAuth)
	}
	if gotBody["model"] != "llava:7b" || gotBody["stream"] != false {
		t.Fatalf("ollama payload = %#v", gotBody)
	}
	if _, ok := gotBody["format"].(map[string]any); !ok {
		t.Fatalf("ollama format schema missing: %#v", gotBody["format"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %#v", gotBody["messages"])
	}
	userMsg := msgs[1].(map[string]any)
	images, ok := userMsg["images"].([]any)
	if !ok || len(images) != 1 || images[0] != imgB64 {
		t.Fatalf("ollama images = %#v", userMsg["images"])
	}
	if content, _ := userMsg["content"].(string); !strings.Contains(content, "课程群") {
		t.Fatalf("ollama prompt missing session: %q", content)
	}
}

func TestExtractFromImageErrors(t *testing.T) {
	client, err := NewClient(Settings{Backend: "deepseek", Model: "deepseek-chat", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.ExtractFromImage(context.Background(), ImageExtractRequest{ImageBase64: "abc"}); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("deepseek without key err = %v, want ErrMissingAPIKey", err)
	}
	if _, err := client.ExtractFromImage(context.Background(), ImageExtractRequest{}); err == nil {
		t.Fatal("expected empty image payload error")
	}
}
