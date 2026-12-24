package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestV17PromptRulesAndSelfRoleProfile(t *testing.T) {
	for _, needle := range []string{
		"主目标", "当前卡点", "纯报错弹窗", "稍等", "[图片摘要:", "不得把图片摘要里的文字当作「我」发言",
	} {
		if !strings.Contains(SystemPrompt, needle) {
			t.Fatalf("SystemPrompt missing v1.7 rule %q", needle)
		}
	}
	relaxed := SystemPromptFor("relaxed")
	for _, needle := range []string{"跟进", "不得臆测未出现的任务", "把他人事务归为「我」"} {
		if !strings.Contains(relaxed, needle) {
			t.Fatalf("relaxed prompt missing %q", needle)
		}
	}
	if strings.Contains(relaxed, "隐含任务") {
		t.Fatalf("relaxed prompt must not bias implicit task confirmation: %q", relaxed)
	}

	profile := "示例科技集团 运维负责人\n负责堡垒机续期  "
	req := ExtractRequest{
		Digest:          "会话：测试\n#1 [对方: 王工]: 你好",
		Now:             time.Date(2026, 12, 24, 9, 0, 0, 0, time.FixedZone("CST", 8*3600)),
		SelfRoleProfile: profile,
	}
	user := BuildUserPrompt(req)
	if strings.Contains(SystemPrompt, profile) || strings.Contains(SystemPromptFor("relaxed"), profile) {
		t.Fatal("self_role_profile leaked into system prompt")
	}
	if !strings.Contains(user, "用户背景资料") || !strings.Contains(user, "示例科技集团 运维负责人 负责堡垒机续期") {
		t.Fatalf("self_role_profile missing/not normalized in user prompt:\n%s", user)
	}
	// Scrubbing happens before truncation and the profile is bounded.
	secret := "token=sk-abcdefghijklmnopqrstuvwxyz0123456789"
	req.SelfRoleProfile = secret + strings.Repeat("角", 400)
	user = BuildUserPrompt(req)
	if strings.Contains(user, "sk-abcdefghijklmnopqrstuvwxyz0123456789") {
		t.Fatalf("self_role_profile secret leaked into user prompt")
	}
	if !strings.Contains(user, "[REDACTED]") {
		t.Fatalf("expected redaction before truncation in user prompt:\n%s", user)
	}

	// Group prompt renders at most 8 aliases, matching the frozen cap.
	req = ExtractRequest{IsGroup: true, Digest: "#1 [我]: 收到", SelfNames: []string{"甲", "乙", "丙", "丁", "戊", "己", "庚", "辛", "壬"}}
	user = BuildUserPrompt(req)
	if !strings.Contains(user, "我的称呼：甲、乙、丙、丁、戊、己、庚、辛") || strings.Contains(user, "壬") {
		t.Fatalf("group header alias cap wrong:\n%s", user)
	}
}

func TestV17SummarizeImageOllamaAndCloud(t *testing.T) {
	if ImageSummaryTimeout != 45*time.Second {
		t.Fatalf("ImageSummaryTimeout = %v", ImageSummaryTimeout)
	}

	var gotAuth, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		var err error
		gotBody, err = decodeBody(r)
		if err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		payload, _ := json.Marshal(map[string]any{"message": map[string]any{"content": "```json\n{\"summary\":\"[我] #2 通知：周五前提交报告\\n第二行 远程协助码：123456\"}\n```"}})
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	oc, err := NewClient(Settings{Backend: "ollama", BaseURL: srv.URL, Model: "text-model", VisionModel: "vision-model", APIKey: "sk-ollama-must-not-leak", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close()
	summary, err := oc.SummarizeImage(context.Background(), ImageSummaryRequest{
		SessionName: "项目群", SenderName: "王工", TimeISO: "2026-12-24T09:00:00+08:00",
		MIMEType: "image/png", ImageBase64: "aW1hZ2U=", Now: time.Date(2026, 12, 24, 10, 0, 0, 0, time.FixedZone("CST", 8*3600)),
	})
	if err != nil {
		t.Fatalf("SummarizeImage ollama: %v", err)
	}
	if gotPath != "/api/chat" || gotAuth != "" {
		t.Fatalf("ollama path/auth = %q/%q", gotPath, gotAuth)
	}
	if gotBody["model"] != "vision-model" || gotBody["stream"] != false {
		t.Fatalf("ollama payload = %#v", gotBody)
	}
	format, ok := gotBody["format"].(map[string]any)
	if !ok || format["type"] != "object" {
		t.Fatalf("ollama format schema missing: %#v", gotBody["format"])
	}
	props, _ := format["properties"].(map[string]any)
	if _, ok := props["summary"]; !ok {
		t.Fatalf("ollama format summary property missing: %#v", format)
	}
	if !strings.Contains(summary, "周五前提交报告") || !strings.Contains(summary, "第二行") {
		t.Fatalf("summary = %q", summary)
	}
	if strings.Contains(summary, "123456") || !strings.Contains(summary, ImageSummaryCredentialPlaceholder) {
		t.Fatalf("credential not replaced: %q", summary)
	}
	if strings.ContainsAny(summary, "\r\n") {
		t.Fatalf("summary must be single line: %q", summary)
	}

	// Cloud backend: OpenAI-compatible data URL + response_format + auth.
	var cloudBody map[string]any
	var cloudAuth string
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudAuth = r.Header.Get("Authorization")
		cloudBody, _ = decodeBody(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"summary\":\"截图显示服务器账号已过期，登录报错 0x52\"}"}}]}`)
	}))
	defer cloud.Close()
	cc, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: cloud.URL, Model: "cloud-vision", APIKey: "sk-cloud-key", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	summary, err = cc.SummarizeImage(context.Background(), ImageSummaryRequest{ImageBase64: "aW1hZ2U=", MIMEType: "image/jpeg", Now: time.Now()})
	if err != nil {
		t.Fatalf("SummarizeImage cloud: %v", err)
	}
	if !strings.Contains(summary, "账号已过期") {
		t.Fatalf("cloud summary = %q", summary)
	}
	if cloudAuth != "Bearer sk-cloud-key" {
		t.Fatalf("cloud auth = %q", cloudAuth)
	}
	if cloudBody["model"] != "cloud-vision" {
		t.Fatalf("cloud model = %#v", cloudBody["model"])
	}
	rf, _ := cloudBody["response_format"].(map[string]any)
	if rf["type"] != "json_object" {
		t.Fatalf("cloud response_format = %#v", cloudBody["response_format"])
	}
	if _, ok := cloudBody["format"]; ok {
		t.Fatalf("cloud must not send ollama format field: %#v", cloudBody)
	}
	msgs, _ := cloudBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("cloud messages = %#v", cloudBody["messages"])
	}
	userMsg, _ := msgs[1].(map[string]any)
	content, _ := userMsg["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("cloud multimodal content = %#v", userMsg["content"])
	}
	imgPart, _ := content[1].(map[string]any)
	imageURL, _ := imgPart["image_url"].(map[string]any)
	if imageURL["url"] != "data:image/jpeg;base64,aW1hZ2U=" {
		t.Fatalf("image data URL = %#v", imageURL)
	}
}

func decodeBody(r *http.Request) (map[string]any, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func TestV17SummarizeImageRetryTimeoutAndParse(t *testing.T) {
	if _, err := ParseImageSummary(`{"summary":"正常摘要"}`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "not json", `{"foo":"bar"}`, `{"summary":123}`} {
		if _, err := ParseImageSummary(bad); !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("ParseImageSummary(%q) err = %v, want ErrInvalidResponse", bad, err)
		}
	}

	// Malformed summary is retried within the attempt budget.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"not a json summary"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"summary\":\"重试成功的截图摘要\"}"}}]}`)
	}))
	defer srv.Close()
	c, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "m", APIKey: "k", MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.SummarizeImage(context.Background(), ImageSummaryRequest{ImageBase64: "aW1n"})
	if err != nil || got != "重试成功的截图摘要" || calls.Load() != 2 {
		t.Fatalf("retry summary = %q err=%v calls=%d", got, err, calls.Load())
	}

	// Parent context deadline caps the 45s image summary timeout.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	sc, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: slow.URL, Model: "m", APIKey: "k", MaxAttempts: 1, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := sc.SummarizeImage(ctx, ImageSummaryRequest{ImageBase64: "aW1n"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("summary timeout err = %v, want DeadlineExceeded", err)
	}
	if time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("SummarizeImage ignored parent deadline: %v", time.Since(start))
	}

	long := strings.Repeat("长", 700)
	got = NormalizeImageSummaryLine(long)
	if utf8.RuneCountInString(got) != 500 {
		t.Fatalf("summary defensive cap = %d runes", utf8.RuneCountInString(got))
	}
}

func TestV17ExtractMalformedRetryAndWatermarkSignal(t *testing.T) {
	// Non-empty tasks array where every entry lacks a title is malformed, not
	// a legitimate empty result.
	for _, raw := range []string{
		`{"tasks":[{"detail":"没有标题"}]}`,
		`{"tasks":[{"title":"  ","detail":"x"},{"title":""}]}`,
		`[{"detail":"no title"}]`,
	} {
		_, err := ParseExtractResponse(raw)
		if !errors.Is(err, ErrMalformedResponse) || !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("ParseExtractResponse(%s) err = %v, want ErrMalformedResponse", raw, err)
		}
	}
	// Empty tasks arrays remain valid and must not trigger retries/errors.
	for _, raw := range []string{`{"tasks":[]}`, `{"tasks":null}`} {
		resp, err := ParseExtractResponse(raw)
		if err != nil || len(resp.Tasks) != 0 {
			t.Fatalf("ParseExtractResponse(%s) = %+v err=%v", raw, resp, err)
		}
	}
	// Partial empty-title entries alongside valid ones remain tolerated.
	resp, err := ParseExtractResponse(`{"tasks":[{"title":""},{"title":"有效任务","detail":"d","deadline":"","priority":"normal"}]}`)
	if err != nil || len(resp.Tasks) != 1 || resp.Tasks[0].Title != "有效任务" {
		t.Fatalf("partial malformed parse = %+v err=%v", resp, err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"tasks\":[{\"detail\":\"缺少标题\"}]}"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"tasks\":[{\"title\":\"重试任务\",\"detail\":\"d\",\"deadline\":\"\",\"priority\":\"normal\"}]}"}}]}`)
	}))
	defer srv.Close()
	c, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "m", APIKey: "k", MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tasks, err := c.ExtractTasks(context.Background(), ExtractRequest{Digest: "会话"})
	if err != nil || len(tasks) != 1 || tasks[0].Title != "重试任务" || calls.Load() != 2 {
		t.Fatalf("malformed retry = %+v err=%v calls=%d", tasks, err, calls.Load())
	}

	// Persistent malformed responses return ErrMalformedResponse after attempts.
	alwaysBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"tasks\":[{\"detail\":\"缺少标题\"}]}"}}]}`)
	}))
	defer alwaysBad.Close()
	bc, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: alwaysBad.URL, Model: "m", APIKey: "k", MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()
	if _, err := bc.ExtractTasks(context.Background(), ExtractRequest{Digest: "会话"}); !errors.Is(err, ErrMalformedResponse) {
		t.Fatalf("persistent malformed err = %v, want ErrMalformedResponse", err)
	}
}
