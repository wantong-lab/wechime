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
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestV181NativeVisionRouting(t *testing.T) {
	cases := []struct {
		backend, model, vision string
		want                   bool
	}{
		{"openai_compatible", "chat-model", "", true},
		{"openai_compatible", "chat-model", "  ", true},
		{"openai_compatible", "chat-model", "CHAT-MODEL", true},
		{"deepseek", "deepseek-chat", " deepseek-chat ", true},
		{"local_openai", "chat-model", "", true},
		{"ollama", "qwen2.5:7b", "", false},
		{"ollama", "qwen2.5:7b", "qwen2.5:7b", false},
		{"openai_compatible", "chat-model", "vision-model", false},
		{"deepseek", "deepseek-chat", "deepseek-vl", false},
		{"", "qwen2.5:7b", "", false},
		{"unknown", "m", "", false},
	}
	for _, tc := range cases {
		if got := NativeVisionEnabled(tc.backend, tc.model, tc.vision); got != tc.want {
			t.Errorf("NativeVisionEnabled(%q,%q,%q) = %v, want %v", tc.backend, tc.model, tc.vision, got, tc.want)
		}
	}
	if !NativeVisionBackend("openai_compatible") || !NativeVisionBackend("deepseek") || NativeVisionBackend("ollama") {
		t.Fatal("NativeVisionBackend classification wrong")
	}
	if ImageTagMarker("img_2") != "[附图 img_2]" || ImageTagMarker("") != "[附图]" {
		t.Fatal("ImageTagMarker shape wrong")
	}
	if ImageAnchorMarker("img_2", 3) != "[附图 img_2 — 对应消息 #3]" {
		t.Fatal("ImageAnchorMarker shape wrong")
	}
}

func TestV181ExtractTasksWithImagesWireFormatAndImageNotes(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"tasks\":[{\"title\":\"停水前储水\",\"detail\":\"\",\"deadline\":\"\",\"priority\":\"normal\",\"ownership\":\"self\",\"anchor\":1}],\"updates\":[],\"image_notes\":[{\"image_id\":\"IMG_1\",\"kind\":\"NOTICE\",\"fact\":\" 停水通知 \"},{\"image_id\":\"2\",\"kind\":\"blocker\",\"fact\":\"登录失败\"},{\"image_id\":\"img_3\",\"kind\":\"bogus\",\"fact\":\"x\"},{\"image_id\":\"img_4\",\"kind\":\"code-only\",\"fact\":\"远程协助码 123456\"}]}"}}]}`)
	}))
	defer srv.Close()

	client, err := NewClient(Settings{
		Backend:        "openai_compatible",
		BaseURL:        srv.URL,
		Model:          "chat-model",
		VisionModel:    "",
		APIKey:         "sk-test-key",
		MaxAttempts:    1,
		Temperature:    0.1,
		MaxConcurrency: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	img1 := []byte("PNG-IMAGE-ONE")
	img2 := []byte("JPEG-IMAGE-TWO")
	resp, err := client.ExtractTasksWithUpdates(context.Background(), ExtractRequest{
		Digest: "会话名称：联系人甲（私聊）\n最新消息（已按真实发件人标明 [我] 与 [对方: 名称]）：\n#1 [12-23 09:50] [对方: 联系人甲]: [附图 img_1]\n#2 [12-23 09:51] [对方: 联系人甲]: 好的\n#3 [12-23 09:52] [对方: 联系人甲]: [附图 img_2]",
		Now:    now,
		Images: []DigestImage{
			{ID: "img_1", LineNum: 1, MIMEType: "image/png", Data: img1},
			{ID: "img_2", LineNum: 3, MIMEType: "image/jpeg", Data: img2},
		},
	})
	if err != nil {
		t.Fatalf("ExtractTasksWithUpdates: %v", err)
	}
	if len(resp.Tasks) != 1 || resp.Tasks[0].Title != "停水前储水" {
		t.Fatalf("tasks = %+v", resp.Tasks)
	}
	if gotBody["model"] != "chat-model" {
		t.Fatalf("native model = %v, want chat-model", gotBody["model"])
	}
	msgs, ok := gotBody["messages"].([]any)
	if !ok || len(msgs) != 2 {
		t.Fatalf("messages = %#v", gotBody["messages"])
	}
	userMsg := msgs[1].(map[string]any)
	parts, ok := userMsg["content"].([]any)
	if !ok || len(parts) != 5 {
		t.Fatalf("user content parts = %#v, want 5", userMsg["content"])
	}
	text0, _ := parts[0].(map[string]any)["text"].(string)
	for _, want := range []string{"[附图 img_1]", "[附图 img_2]", "image_notes", "[图片摘要"} {
		if want == "[图片摘要" {
			if strings.Contains(text0, want) {
				t.Fatalf("native prompt unexpectedly contains side-table caption marker")
			}
			continue
		}
		if !strings.Contains(text0, want) {
			t.Fatalf("user text missing %q:\n%s", want, text0)
		}
	}
	checkPart := func(idx int, typ string) map[string]any {
		t.Helper()
		p, ok := parts[idx].(map[string]any)
		if !ok || p["type"] != typ {
			t.Fatalf("part[%d] = %#v, want type %s", idx, parts[idx], typ)
		}
		return p
	}
	if txt, _ := checkPart(1, "text")["text"].(string); txt != "[附图 img_1 — 对应消息 #1]" {
		t.Fatalf("marker1 = %q", txt)
	}
	imgPart1 := checkPart(2, "image_url")
	url1, _ := imgPart1["image_url"].(map[string]any)["url"].(string)
	if url1 != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(img1) {
		t.Fatalf("image1 url mismatch: %q", url1)
	}
	if txt, _ := checkPart(3, "text")["text"].(string); txt != "[附图 img_2 — 对应消息 #3]" {
		t.Fatalf("marker2 = %q", txt)
	}
	imgPart2 := checkPart(4, "image_url")
	url2, _ := imgPart2["image_url"].(map[string]any)["url"].(string)
	if url2 != "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(img2) {
		t.Fatalf("image2 url mismatch: %q", url2)
	}

	if len(resp.ImageNotes) != 3 {
		t.Fatalf("image notes = %+v, want 3 normalized notes", resp.ImageNotes)
	}
	if resp.ImageNotes[0].ImageID != "img_1" || resp.ImageNotes[0].Kind != ImageNoteNotice || resp.ImageNotes[0].Fact != "停水通知" {
		t.Fatalf("note0 = %+v", resp.ImageNotes[0])
	}
	if resp.ImageNotes[1].ImageID != "img_2" || resp.ImageNotes[1].Kind != ImageNoteBlocker {
		t.Fatalf("note1 = %+v", resp.ImageNotes[1])
	}
	if resp.ImageNotes[2].ImageID != "img_4" || resp.ImageNotes[2].Kind != ImageNoteCodeOnly {
		t.Fatalf("note2 = %+v", resp.ImageNotes[2])
	}
	if strings.Contains(resp.ImageNotes[2].Fact, "123456") || !strings.Contains(resp.ImageNotes[2].Fact, ImageSummaryCredentialPlaceholder) {
		t.Fatalf("credential fact not scrubbed: %q", resp.ImageNotes[2].Fact)
	}
	if strings.Contains(resp.ImageNotes[0].Fact, "  ") {
		t.Fatalf("fact whitespace not collapsed: %q", resp.ImageNotes[0].Fact)
	}
}

func TestV181VisionUnsupportedClassification(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantFlag bool
	}{
		{"openai_does_not_support_image", 400, `{"error":{"message":"This model does not support image input SECRET_BODY"}}`, true},
		{"deepseek_unknown_variant", 422, `{"error":{"message":"unknown variant ` + "`image_url`" + `, expected ` + "`text`" + `"}}`, true},
		{"content_must_be_string", 400, `{"error":{"message":"messages[1].content: invalid type: sequence, expected a string"}}`, true},
		{"unsupported_content_type", 400, `{"error":{"message":"unsupported content type"}}`, true},
		{"explicit_content_string", 400, `{"error":{"message":"content must be a string"}}`, true},
		{"vision_not_supported", 400, `{"error":{"message":"vision is not supported by this endpoint"}}`, true},
		{"openai_only_supported_by_certain_models", 400, `{"error":{"message":"Invalid content type. image_url is only supported by certain models."}}`, true},
		{"invalid_base64", 400, `{"error":{"message":"invalid base64 image data"}}`, false},
		{"corrupt_image", 400, `{"error":{"message":"could not decode image: corrupt stream"}}`, false},
		{"unsupported_image_format", 400, `{"error":{"message":"unsupported image format"}}`, false},
		{"invalid_image_plain", 400, `{"error":{"message":"invalid image"}}`, false},
		{"invalid_image_url_plain", 400, `{"error":{"message":"invalid image_url"}}`, false},
		{"unsupported_image_size", 400, `{"error":{"message":"unsupported image size"}}`, false},
		{"image_dimensions_not_supported", 400, `{"error":{"message":"image dimensions not supported"}}`, false},
		{"unsupported_image_resolution", 400, `{"error":{"message":"unsupported image resolution"}}`, false},
		{"image_larger_than_5mb", 400, `{"error":{"message":"cannot handle image larger than 5MB"}}`, false},
		{"image_width_height_pixel", 400, `{"error":{"message":"image width/height exceeds pixel limit"}}`, false},
		{"image_aspect_format", 400, `{"error":{"message":"unsupported image aspect ratio or format"}}`, false},
		{"invalid_image_url_with_model_capability_denial", 400, `{"error":{"message":"invalid image_url: model does not support image input"}}`, true},
		{"invalid_image_url_with_does_not_support_images", 400, `{"error":{"message":"invalid image_url: does not support images"}}`, true},
		{"invalid_image_url_with_image_input_not_supported", 400, `{"error":{"message":"invalid image_url: image input is not supported"}}`, true},
		{"information_does_not_hide_capability_denial", 400, `{"error":{"message":"For more information: this model does not support image input"}}`, true},
		{"payload_too_large_status", 413, `{"error":{"message":"payload too large; does not support image"}}`, false},
		{"payload_too_large_body", 400, `{"error":{"message":"payload too large"}}`, false},
		{"rate_limit", 400, `{"error":{"message":"rate limit exceeded"}}`, false},
		{"ambiguous_invalid", 400, `{"error":{"message":"invalid request"}}`, false},
		{"context_length", 400, `{"error":{"message":"maximum context length exceeded"}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			client, err := NewClient(Settings{
				Backend: "openai_compatible", BaseURL: srv.URL, Model: "mock",
				APIKey: "sk-secret-do-not-leak", MaxAttempts: 3,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			_, err = client.ExtractTasksWithUpdates(context.Background(), ExtractRequest{
				Digest: "会话名称：联系人甲（私聊）\n#1 [对方: 联系人甲]: [附图 img_1]",
				Images: []DigestImage{{ID: "img_1", LineNum: 1, MIMEType: "image/png", Data: []byte("img")}},
			})
			if err == nil {
				t.Fatal("expected error")
			}
			gotFlag := errors.Is(err, ErrVisionUnsupported)
			if gotFlag != tc.wantFlag {
				t.Fatalf("ErrVisionUnsupported=%v, want %v (err=%v)", gotFlag, tc.wantFlag, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls = %d, want 1 (non-retryable)", calls.Load())
			}
			if strings.Contains(err.Error(), "SECRET_BODY") || strings.Contains(err.Error(), "sk-secret-do-not-leak") {
				t.Fatalf("error leaked body or key: %v", err)
			}
			if tc.wantFlag {
				var ve *VisionUnsupportedError
				if !errors.As(err, &ve) || ve.StatusCode != tc.status {
					t.Fatalf("typed vision error = %#v", err)
				}
			} else {
				var se *HTTPStatusError
				if !errors.As(err, &se) {
					t.Fatalf("non-vision error should remain HTTPStatusError: %T %v", err, err)
				}
			}
		})
	}

	// Text-only requests are NEVER classified as vision_unsupported even when
	// the body says images are unsupported.
	t.Run("text_only_not_classified", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"does not support image input"}}`)
		}))
		defer srv.Close()
		client, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "mock", MaxAttempts: 1})
		defer client.Close()
		_, err := client.ExtractTasksWithUpdates(context.Background(), ExtractRequest{Digest: "#1 [对方: 甲]: 提交报告"})
		if err == nil || errors.Is(err, ErrVisionUnsupported) {
			t.Fatalf("text-only error misclassified: %v", err)
		}
		var se *HTTPStatusError
		if !errors.As(err, &se) || se.StatusCode != 400 {
			t.Fatalf("text-only error = %#v", err)
		}
	})

	// SummarizeImage and ExtractFromImage also classify vision unsupported.
	t.Run("summarize_and_extract_from_image", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"model does not support image input"}}`)
		}))
		defer srv.Close()
		client, _ := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "mock", MaxAttempts: 3})
		defer client.Close()
		if _, err := client.SummarizeImage(context.Background(), ImageSummaryRequest{ImageBase64: "aGVsbG8="}); !errors.Is(err, ErrVisionUnsupported) {
			t.Fatalf("SummarizeImage err = %v", err)
		}
		if _, err := client.ExtractFromImage(context.Background(), ImageExtractRequest{ImageBase64: "aGVsbG8="}); !errors.Is(err, ErrVisionUnsupported) {
			t.Fatalf("ExtractFromImage err = %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("image calls = %d, want 2 (no retries)", calls.Load())
		}
	})
}

func TestV181ScrubBeforeTruncateInLLMNormalization(t *testing.T) {
	// Prefix positions chosen so truncation-before-scrub would leave only
	// "验证码：123" (3 digits) at the cut, evading the credential regex.
	title := strings.Repeat("甲", 113) + "验证码：123456" + strings.Repeat("乙", 20)
	detail := strings.Repeat("丙", 593) + "验证码：123456" + strings.Repeat("丁", 20)
	deadline := strings.Repeat("戊", 73) + "验证码：123456"
	appendDetail := strings.Repeat("己", 493) + "验证码：123456" + strings.Repeat("庚", 20)
	raw := map[string]any{
		"tasks": []any{map[string]any{
			"title": title, "detail": detail, "deadline": deadline, "priority": "normal",
		}},
		"updates": []any{map[string]any{
			"task_id": "01SCRUB", "append_detail": appendDetail, "deadline": deadline, "priority": "",
		}},
		"image_notes": []any{map[string]any{
			"image_id": "img_1", "kind": "notice", "fact": "远程协助码：123456" + strings.Repeat("文", 250),
		}},
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ParseExtractResponse(string(data))
	if err != nil {
		t.Fatalf("ParseExtractResponse: %v", err)
	}
	if len(resp.Tasks) != 1 || len(resp.Updates) != 1 || len(resp.ImageNotes) != 1 {
		t.Fatalf("parsed = %+v", resp)
	}
	check := func(label, got string, maxRunes int) {
		t.Helper()
		if utf8.RuneCountInString(got) > maxRunes {
			t.Fatalf("%s exceeds cap %d: %d", label, maxRunes, utf8.RuneCountInString(got))
		}
		for _, leak := range []string{"123456", "验证码：123", "验证码：12", "123"} {
			if strings.Contains(got, leak) {
				t.Fatalf("%s leaked credential fragment %q: %q", label, leak, got)
			}
		}
		if !strings.Contains(got, "已提供远程") {
			t.Fatalf("%s missing credential placeholder: %q", label, got)
		}
	}
	check("title", resp.Tasks[0].Title, 120)
	check("detail", resp.Tasks[0].Detail, 600)
	check("deadline", resp.Tasks[0].Deadline, 80)
	check("append_detail", resp.Updates[0].AppendDetail, 500)
	check("update_deadline", resp.Updates[0].Deadline, 80)
	if strings.Contains(resp.ImageNotes[0].Fact, "123456") || !strings.Contains(resp.ImageNotes[0].Fact, ImageSummaryCredentialPlaceholder) {
		t.Fatalf("image note fact leaked credential: %q", resp.ImageNotes[0].Fact)
	}
	if len([]rune(resp.ImageNotes[0].Fact)) > 240 {
		t.Fatalf("image note fact exceeds cap: %d", len([]rune(resp.ImageNotes[0].Fact)))
	}
}

func TestV181BuildUserPromptImageNotesSchemaSuffix(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
	req := ExtractRequest{
		Digest: "会话名称：联系人甲（私聊）\n#1 [对方: 联系人甲]: [附图 img_1]",
		Now:    now,
	}
	plain := BuildUserPrompt(req)
	if strings.Contains(plain, `"image_notes":[]`) {
		t.Fatalf("non-image prompt unexpectedly includes image_notes schema suffix:\n%s", plain)
	}
	req.Images = []DigestImage{{ID: "img_1", LineNum: 1, MIMEType: "image/png", Data: []byte("img")}}
	withImages := BuildUserPrompt(req)
	if !strings.Contains(withImages, `],"image_notes":[]}`) {
		t.Fatalf("image prompt trailing JSON schema missing image_notes:[]\n%s", withImages)
	}
	if !strings.Contains(withImages, `{"tasks":[],"updates":[],"image_notes":[]}`) {
		t.Fatalf("image prompt empty-result schema missing image_notes:[]\n%s", withImages)
	}
}
