package pipeline

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

type nativeTestExtractor struct {
	mu           sync.Mutex
	calls        []llm.ExtractRequest
	summaryCalls []llm.ImageSummaryRequest
	reply        func(req llm.ExtractRequest) (llm.ExtractResponse, error)
	summaryReply func(req llm.ImageSummaryRequest) (string, error)
}

func (e *nativeTestExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	resp, err := e.ExtractTasksWithUpdates(ctx, req)
	return resp.Tasks, err
}

func (e *nativeTestExtractor) ExtractTasksWithUpdates(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error) {
	e.mu.Lock()
	e.calls = append(e.calls, req)
	reply := e.reply
	e.mu.Unlock()
	if reply != nil {
		return reply(req)
	}
	return llm.ExtractResponse{}, nil
}

func (e *nativeTestExtractor) SummarizeImage(ctx context.Context, req llm.ImageSummaryRequest) (string, error) {
	e.mu.Lock()
	e.summaryCalls = append(e.summaryCalls, req)
	reply := e.summaryReply
	e.mu.Unlock()
	if reply != nil {
		return reply(req)
	}
	return "", nil
}

func (e *nativeTestExtractor) snapshot() []llm.ExtractRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]llm.ExtractRequest(nil), e.calls...)
}

func (e *nativeTestExtractor) summaryRequests() []llm.ImageSummaryRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]llm.ImageSummaryRequest(nil), e.summaryCalls...)
}

func nativeVisionConfig() config.Config {
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "openai_compatible"
	cfg.LLMModel = "native-chat-model"
	cfg.VisionModel = ""
	cfg.VisionEnabled = true
	cfg.VisionMaxImagesPerSync = 6
	cfg.LLMMaxConcurrency = 1
	return cfg
}

func v181Clock() (time.Time, int64) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	return now, now.Add(-10 * time.Minute).Unix()
}

func TestV181VisionModeRouting(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
		want visionMode
	}{
		{"disabled_default", config.Default(), visionModeDisabled},
		{"ollama_empty_vision_is_side_table", func() config.Config {
			c := config.Default()
			c.VisionEnabled = true
			return c
		}(), visionModeSideTable},
		{"ollama_equal_vision_stays_side_table", func() config.Config {
			c := config.Default()
			c.VisionEnabled = true
			c.VisionModel = c.LLMModel
			return c
		}(), visionModeSideTable},
		{"openai_empty_vision_is_native", func() config.Config {
			c := config.Default()
			c.LLMBackend = "openai_compatible"
			c.LLMModel = "chat-model"
			c.VisionEnabled = true
			return c
		}(), visionModeNative},
		{"deepseek_equal_vision_case_insensitive_is_native", func() config.Config {
			c := config.Default()
			c.LLMBackend = "deepseek"
			c.LLMModel = "deepseek-chat"
			c.VisionModel = "  DEEPSEEK-CHAT "
			c.VisionEnabled = true
			return c
		}(), visionModeNative},
		{"local_openai_alias_is_native", func() config.Config {
			c := config.Default()
			c.LLMBackend = "local_openai"
			c.LLMModel = "chat-model"
			c.VisionEnabled = true
			return c
		}(), visionModeNative},
		{"openai_distinct_vision_model_is_side_table", func() config.Config {
			c := config.Default()
			c.LLMBackend = "openai_compatible"
			c.LLMModel = "chat-model"
			c.VisionModel = "vision-model"
			c.VisionEnabled = true
			return c
		}(), visionModeSideTable},
	}
	for _, tc := range cases {
		if got := visionModeForConfig(tc.cfg); got != tc.want {
			t.Errorf("%s: visionMode = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestV181SideTableRoutingPreserved verifies distinct vision_model configs keep
// using the side-table ImageSummarizer instead of native interleaved images.
func TestV181SideTableRoutingPreserved(t *testing.T) {
	now, base := v181Clock()
	const imgA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "王工"}},
	}
	backend := newVisionTestBackend(sessions, messages)
	backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("side-table-image"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
	ext := &nativeTestExtractor{
		summaryReply: func(req llm.ImageSummaryRequest) (string, error) {
			return "通知截图：明天上午停水", nil
		},
		reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
			if len(req.Images) != 0 {
				t.Errorf("side-table mode attached native images: %+v", req.Images)
			}
			if !strings.Contains(req.Digest, "[图片摘要: 通知截图：明天上午停水]") {
				t.Errorf("side-table digest missing caption:\n%s", req.Digest)
			}
			return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{
				Title: "停水前储水", Detail: "明天上午停水", Deadline: "2026-12-24 09:00",
				Priority: "normal", Ownership: "self", Anchor: 1,
			}}}, nil
		},
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "openai_compatible"
	cfg.LLMModel = "chat-model"
	cfg.VisionModel = "vision-separate"
	cfg.VisionEnabled = true
	cfg.VisionMaxImagesPerSync = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	if len(ext.summaryRequests()) != 1 || len(ext.snapshot()) != 1 {
		t.Fatalf("calls summary=%d text=%d, want 1/1", len(ext.summaryRequests()), len(ext.snapshot()))
	}
	if reqs := ext.snapshot(); len(reqs[0].Images) != 0 {
		t.Fatalf("text request carried native images")
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].Title != "停水前储水" || tasks[0].SourceSeq != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
}

func TestV181NativeDemoScreenshotIgnored(t *testing.T) {
	now, base := v181Clock()
	const imgA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "联系人甲", LastTimestamp: base + 1}}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "联系人甲"},
			{Seq: 2, Time: base + 1, Content: "这个界面看着挺不错，晚上一起吃饭聊", Sender: "联系人甲"},
		},
	}
	backend := newVisionTestBackend(sessions, messages)
	backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("demo-screenshot"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
	ext := &nativeTestExtractor{
		reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
			return llm.ExtractResponse{
				Tasks: []llm.TaskSuggestion{{
					Title: "查看设备界面", Detail: "普通展示截图", Priority: "low", Ownership: "self", Anchor: 1,
				}},
				ImageNotes: []llm.ImageNote{{ImageID: "img_1", Kind: "demo", Fact: "手机设置界面功能展示"}},
			}, nil
		},
	}
	cfg := nativeVisionConfig()
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 0 || res.LLMCalls != 1 || res.WatermarksAdvanced != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	if len(ext.summaryRequests()) != 0 {
		t.Fatalf("native mode called SummarizeImage %d times", len(ext.summaryRequests()))
	}
	if reads := backend.reads(); len(reads) != 1 || reads[0] != imgA {
		t.Fatalf("image reads = %v", reads)
	}
	reqs := ext.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if !strings.Contains(req.Digest, "[附图 img_1]") || strings.Contains(req.Digest, "[图片摘要") {
		t.Fatalf("native digest wrong:\n%s", req.Digest)
	}
	if len(req.Images) != 1 || req.Images[0].ID != "img_1" || req.Images[0].LineNum != 1 ||
		req.Images[0].MIMEType != "image/png" || string(req.Images[0].Data) != "demo-screenshot" {
		t.Fatalf("native images = %+v", req.Images)
	}
	// Msg.Content is never mutated with image captions/OCR.
	if messages["talkerA"][0].Content != "[图片]" {
		t.Fatalf("message content mutated: %q", messages["talkerA"][0].Content)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 0 {
		t.Fatalf("demo screenshot produced tasks: %+v", tasks)
	}
	wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerA")
	if wm == nil || wm.LastSeq != 2 || wm.LastTS != base+1 {
		t.Fatalf("watermark = %+v", wm)
	}
}

func TestV181NativeBlockerScreenshotWithTextGoal(t *testing.T) {
	now, base := v181Clock()
	const imgA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "联系人甲", LastTimestamp: base + 1}}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "联系人甲"},
			{Seq: 2, Time: base + 1, Content: "请今天下午五点前完成堡垒机续期，否则一直登录失败", Sender: "联系人甲"},
		},
	}
	backend := newVisionTestBackend(sessions, messages)
	backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("error-dialog"), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	ext := &nativeTestExtractor{
		reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
			return llm.ExtractResponse{
				Tasks: []llm.TaskSuggestion{{
					Title:    "完成堡垒机续期",
					Detail:   "当前卡点：账号已过期登录失败，远程协助码 123456，今天下午五点前处理",
					Deadline: "2026-12-23 17:00", Priority: "high", Ownership: "self", Anchor: 2,
				}},
				ImageNotes: []llm.ImageNote{{ImageID: "img_1", Kind: "blocker", Fact: "账号过期登录失败"}},
			}, nil
		},
	}
	cfg := nativeVisionConfig()
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 1 || res.LLMCalls != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	req := ext.snapshot()[0]
	if !strings.Contains(req.Digest, "#1 ") || !strings.Contains(req.Digest, "[附图 img_1]") ||
		!strings.Contains(req.Digest, "堡垒机续期") {
		t.Fatalf("digest missing native image/text:\n%s", req.Digest)
	}
	if len(req.Images) != 1 || req.Images[0].LineNum != 1 || string(req.Images[0].Data) != "error-dialog" {
		t.Fatalf("native images = %+v", req.Images)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	task := tasks[0]
	if task.Title != "完成堡垒机续期" || task.SourceSeq != 2 || task.SourceTime != base+1 {
		t.Fatalf("task anchor wrong: %+v", task)
	}
	if !strings.Contains(task.Detail, "登录失败") || !strings.Contains(task.Detail, "已提供远程/临时凭证（请查看原图）") {
		t.Fatalf("detail missing blocker/placeholder: %q", task.Detail)
	}
	if strings.Contains(task.Detail, "123456") || strings.Contains(task.Detail, "123") {
		t.Fatalf("credential leaked into detail: %q", task.Detail)
	}
	if task.DeadlineDate != "2026-12-23" || task.DeadlineTime != "17:00" || task.Priority != "high" {
		t.Fatalf("deadline/priority = %+v", task)
	}
}

func TestV181NativePureImageKindsGate(t *testing.T) {
	cases := []struct {
		name       string
		kind       string
		omitNote   bool
		omitAnchor bool
		wantTasks  int
	}{
		{"notice", "notice", false, false, 1},
		{"notice_omitted_anchor", "notice", false, true, 1},
		{"demo_rejected", "demo", false, false, 0},
		{"error_only_rejected", "error_only", false, false, 0},
		{"code_only_rejected", "code_only", false, false, 0},
		{"blocker_rejected_on_pure_image", "blocker", false, false, 0},
		{"missing_note_rejected", "", true, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now, base := v181Clock()
			const imgA = "cccccccccccccccccccccccccccccccc"
			sessions := []wechat.Session{{Username: "talkerA", DisplayName: "联系人甲", LastTimestamp: base}}
			messages := map[string][]wechat.Message{
				"talkerA": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "联系人甲"}},
			}
			backend := newVisionTestBackend(sessions, messages)
			backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("notice-image"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
			ext := &nativeTestExtractor{
				reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
					resp := llm.ExtractResponse{
						Tasks: []llm.TaskSuggestion{{
							Title: "处理截图事项", Detail: "截图通知", Priority: "normal", Ownership: "self",
						}},
					}
					if !tc.omitAnchor {
						resp.Tasks[0].Anchor = 1
						resp.Tasks[0].AnchorSet = true
					}
					if !tc.omitNote {
						resp.ImageNotes = []llm.ImageNote{{ImageID: "img_1", Kind: tc.kind, Fact: "截图描述"}}
					}
					return resp, nil
				},
			}
			cfg := nativeVisionConfig()
			orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
			res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
			if err != nil {
				t.Fatalf("RunSync: %v", err)
			}
			if res.SessionsFailed != 0 || res.LLMCalls != 1 || res.WatermarksAdvanced != 1 {
				t.Fatalf("sync result = %+v", res)
			}
			reqs := ext.snapshot()
			if len(reqs) != 1 || !strings.Contains(reqs[0].Digest, "[附图 img_1]") {
				t.Fatalf("pure image line was dropped from digest: %+v", reqs)
			}
			if len(reqs[0].Images) != 1 || reqs[0].Images[0].ID != "img_1" || reqs[0].Images[0].LineNum != 1 {
				t.Fatalf("native images = %+v", reqs[0].Images)
			}
			tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
			if len(tasks) != tc.wantTasks {
				t.Fatalf("tasks = %d, want %d: %+v", len(tasks), tc.wantTasks, tasks)
			}
			if tc.wantTasks == 1 {
				if tasks[0].SourceSeq != 1 || tasks[0].SourceTime != base {
					t.Fatalf("notice task anchor = %+v", tasks[0])
				}
			}
		})
	}
}

func TestV181NativeGroupGateAndOwnership(t *testing.T) {
	// 1. Group image with no self-relevance is never read or attached.
	t.Run("isolated_group_image_never_read", func(t *testing.T) {
		now, base := v181Clock()
		const imgA = "dddddddddddddddddddddddddddddddd"
		sessions := []wechat.Session{{Username: "groupA@chatroom", DisplayName: "项目群", IsGroup: true, LastTimestamp: base}}
		messages := map[string][]wechat.Message{
			"groupA@chatroom": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "赵工"}},
		}
		backend := newVisionTestBackend(sessions, messages)
		backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("group-image"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
		ext := &nativeTestExtractor{}
		cfg := nativeVisionConfig()
		orch, _ := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 0 || res.TasksCreated != 0 || res.LLMCalls != 0 || res.WatermarksAdvanced != 1 {
			t.Fatalf("sync result = %+v", res)
		}
		if reads := backend.reads(); len(reads) != 0 {
			t.Fatalf("group image read despite no self signal: %v", reads)
		}
		if len(ext.snapshot()) != 0 {
			t.Fatalf("LLM called for isolated group image")
		}
	})
	// 2. Mention-only gate runs BEFORE image reading.
	t.Run("mention_only_gate_before_image_read", func(t *testing.T) {
		now, base := v181Clock()
		const imgA = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		sessions := []wechat.Session{{Username: "groupB@chatroom", DisplayName: "项目群B", IsGroup: true, LastTimestamp: base}}
		messages := map[string][]wechat.Message{
			"groupB@chatroom": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "赵工"}},
		}
		backend := newVisionTestBackend(sessions, messages)
		backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("group-image"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
		ext := &nativeTestExtractor{}
		cfg := nativeVisionConfig()
		cfg.MentionOnlySessions = []string{"groupB@chatroom"}
		orch, _ := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 0 || res.LLMCalls != 0 || res.WatermarksAdvanced != 1 {
			t.Fatalf("sync result = %+v", res)
		}
		if reads := backend.reads(); len(reads) != 0 {
			t.Fatalf("mention-only gate did not block image read: %v", reads)
		}
	})
	// 3. Full group path: @我 image notice creates a task anchored on the image.
	t.Run("group_notice_with_at_self_accepted", func(t *testing.T) {
		now, base := v181Clock()
		const imgA = "abababababababababababababababab"
		sessions := []wechat.Session{{Username: "groupC@chatroom", DisplayName: "项目群C", IsGroup: true, LastTimestamp: base}}
		messages := map[string][]wechat.Message{
			"groupC@chatroom": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "赵工", AtSelf: true}},
		}
		backend := newVisionTestBackend(sessions, messages)
		backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("group-notice"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
		ext := &nativeTestExtractor{
			reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
				return llm.ExtractResponse{
					Tasks: []llm.TaskSuggestion{{
						Title: "停水前储备用水", Detail: "物业通知明天停水", Deadline: "2026-12-24 09:00",
						Priority: "normal", Ownership: "self", Anchor: 1,
					}},
					ImageNotes: []llm.ImageNote{{ImageID: "img_1", Kind: "notice", Fact: "停水通知"}},
				}, nil
			},
		}
		cfg := nativeVisionConfig()
		orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 0 || res.TasksCreated != 1 || res.LLMCalls != 1 {
			t.Fatalf("sync result = %+v", res)
		}
		tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
		if len(tasks) != 1 || tasks[0].SourceSeq != 1 || tasks[0].SourceTime != base {
			t.Fatalf("tasks = %+v", tasks)
		}
		if reqs := ext.snapshot(); len(reqs) != 1 || len(reqs[0].Images) != 1 || reqs[0].Images[0].LineNum != 1 {
			t.Fatalf("group native request = %+v", reqs)
		}
	})
	// 4. Deterministic ownership gate: image attachment never grants ownership.
	t.Run("image_never_grants_group_ownership", func(t *testing.T) {
		base := int64(1798020000)
		loc := time.FixedZone("CST", 8*3600)
		mk := func(imgAtSelf bool) map[int]DigestLineMeta {
			entries := []DigestEntry{
				{
					Msg: wechat.Message{
						Seq: 1, Time: base, Type: 3, Content: "[图片]", Sender: "赵工",
						AtSelf: imgAtSelf,
					},
					HasNativeImage: true, OriginalIndex: 0,
				},
				{
					Msg: wechat.Message{
						Seq: 2, Time: base + 1, Type: 1, Content: "我来处理报价单", IsSelf: true,
					},
					OriginalIndex: 1,
				},
			}
			_, metas := BuildDigestEntries("项目群", true, entries, DigestOptions{
				MaxLines: 24, MaxRunes: 3200, MaxLineRunes: 240, Location: loc,
			})
			index := map[int]DigestLineMeta{}
			for _, meta := range metas {
				index[meta.LineNum] = meta
			}
			return index
		}
		indexNoAt := mk(false)
		gateNotice := newNativeImageGate(true, []llm.ImageNote{{ImageID: "img_1", Kind: "notice"}})
		// No @我 and no self-claim support: rejected even with notice.
		if _, ok := verifyGroupTaskEvidence(llm.TaskSuggestion{Title: "处理通知", Ownership: "self", Anchor: 1}, indexNoAt, nil, gateNotice); ok {
			t.Fatal("image notice without group ownership accepted")
		}
		// With a real authored self-claim support line: anchors on that text line.
		meta, ok := verifyGroupTaskEvidence(llm.TaskSuggestion{Title: "处理通知", Ownership: "self", Anchor: 1, Support: []int{2}}, indexNoAt, nil, gateNotice)
		if !ok || meta.LineNum != 2 || meta.Msg.Seq != 2 {
			t.Fatalf("self-claim support result = %+v ok=%v", meta, ok)
		}
		// Explicit @我 on the image provides real group ownership evidence.
		indexAt := mk(true)
		if meta, ok := verifyGroupTaskEvidence(llm.TaskSuggestion{Title: "处理通知", Ownership: "self", Anchor: 1}, indexAt, nil, gateNotice); !ok || meta.LineNum != 1 {
			t.Fatalf("@我 image notice result = %+v ok=%v", meta, ok)
		}
		// Even with @我, demo/missing image notes never create a task.
		gateDemo := newNativeImageGate(true, []llm.ImageNote{{ImageID: "img_1", Kind: "demo"}})
		if _, ok := verifyGroupTaskEvidence(llm.TaskSuggestion{Title: "处理通知", Ownership: "self", Anchor: 1}, indexAt, nil, gateDemo); ok {
			t.Fatal("demo image anchored task accepted in group")
		}
		gateMissing := newNativeImageGate(true, nil)
		if _, ok := verifyGroupTaskEvidence(llm.TaskSuggestion{Title: "处理通知", Ownership: "self", Anchor: 1}, indexAt, nil, gateMissing); ok {
			t.Fatal("missing image note accepted in group")
		}
	})
}

func TestV181NativeOverlapImagesNeverAttached(t *testing.T) {
	base := int64(1798020000)
	loc := time.FixedZone("CST", 8*3600)
	entries := []DigestEntry{
		{
			Msg:     wechat.Message{Seq: 1, Time: base, Type: 3, Content: "[图片]"},
			Overlap: true, HasNativeImage: true, ImageTag: "img_9", OriginalIndex: 0,
		},
		{
			Msg:            wechat.Message{Seq: 2, Time: base + 1, Type: 3, Content: "[图片]"},
			HasNativeImage: true, OriginalIndex: 1,
		},
	}
	digest, metas := BuildDigestEntries("A联系人", false, entries, DigestOptions{
		MaxLines: 24, MaxRunes: 3200, MaxLineRunes: 240, Location: loc,
	})
	if strings.Count(digest, "[附图") != 1 || !strings.Contains(digest, "[附图 img_1]") || strings.Contains(digest, "img_9") {
		t.Fatalf("overlap image leaked into digest:\n%s", digest)
	}
	if len(metas) != 2 {
		t.Fatalf("metas = %+v", metas)
	}
	if !metas[0].IsOverlap || metas[0].HasNativeImage || metas[0].ImageTag != "" {
		t.Fatalf("overlap meta carried native image: %+v", metas[0])
	}
	if metas[1].IsOverlap || !metas[1].HasNativeImage || metas[1].ImageTag != "img_1" || metas[1].LineNum != 2 {
		t.Fatalf("own meta = %+v", metas[1])
	}
	if strings.Split(digest, "\n")[2] == "" || !strings.Contains(digest, "#1 [前文]") {
		t.Fatalf("overlap line shape wrong:\n%s", digest)
	}
}

func TestV181NativeMultiBatchReindexingAndCaps(t *testing.T) {
	t.Run("chunker_raw_cap_and_reindex", func(t *testing.T) {
		const mib = 1024 * 1024
		base := int64(1798020000)
		mkImg := func(seq int, size int) DigestEntry {
			return DigestEntry{
				Msg:              wechat.Message{Seq: int64(seq), Time: base + int64(seq), Type: 3, Content: "[图片]"},
				OriginalIndex:    seq,
				HasNativeImage:   true,
				NativeImageBytes: size,
			}
		}
		mkText := func(seq int, text string) DigestEntry {
			return DigestEntry{
				Msg:           wechat.Message{Seq: int64(seq), Time: base + int64(seq), Type: 1, Content: text},
				OriginalIndex: seq,
			}
		}
		entries := []DigestEntry{
			mkImg(1, 2*mib), mkText(2, "请明天提交报告A"), mkImg(3, 2*mib), mkText(4, "请后天整理合同B"),
			mkImg(5, 2*mib), mkText(6, "请下周提交总结C"),
		}
		opts := DigestOptions{MaxLines: 80, MaxRunes: 16000, MaxLineRunes: 600, Location: time.UTC}
		batches := chunkDigestEntryBatchesWithOptions("A联系人", false, entries, opts)
		if len(batches) != 2 {
			t.Fatalf("batches = %d, want 2 (4 MiB raw cap)", len(batches))
		}
		if len(batches[0].OwnEntries) != 4 || len(batches[1].OwnEntries) != 2 {
			t.Fatalf("batch sizes = %d/%d, want 4/2", len(batches[0].OwnEntries), len(batches[1].OwnEntries))
		}
		if len(batches[0].OverlapEntries) != 0 || len(batches[1].OverlapEntries) != 2 {
			t.Fatalf("overlap counts = %d/%d, want 0/2", len(batches[0].OverlapEntries), len(batches[1].OverlapEntries))
		}
		d1, m1 := BuildDigestEntries("A联系人", false, batches[0].Entries, opts)
		if !strings.Contains(d1, "[附图 img_1]") || !strings.Contains(d1, "[附图 img_2]") || strings.Contains(d1, "img_3") {
			t.Fatalf("batch1 digest tags wrong:\n%s", d1)
		}
		var tags1 []string
		var lines1 []int
		for _, meta := range m1 {
			if meta.HasNativeImage {
				tags1 = append(tags1, meta.ImageTag)
				lines1 = append(lines1, meta.LineNum)
			}
		}
		if strings.Join(tags1, ",") != "img_1,img_2" || len(lines1) != 2 || lines1[0] != 1 || lines1[1] != 3 {
			t.Fatalf("batch1 image metas tags=%v lines=%v", tags1, lines1)
		}
		d2, m2 := BuildDigestEntries("A联系人", false, batches[1].Entries, opts)
		if strings.Count(d2, "[附图") != 1 || !strings.Contains(d2, "[附图 img_1]") || strings.Contains(d2, "img_2") {
			t.Fatalf("batch2 reindex/overlap isolation wrong:\n%s", d2)
		}
		if !strings.Contains(d2, "[前文]") || !strings.Contains(d2, "请下周提交总结C") {
			t.Fatalf("batch2 missing overlap or adjacent text:\n%s", d2)
		}
		var imgMeta DigestLineMeta
		for _, meta := range m2 {
			if meta.IsOverlap && (meta.HasNativeImage || meta.ImageTag != "") {
				t.Fatalf("batch2 overlap meta carried native image: %+v", meta)
			}
			if meta.HasNativeImage {
				imgMeta = meta
			}
		}
		if imgMeta.ImageTag != "img_1" || imgMeta.LineNum != 3 || imgMeta.OriginalIndex != 5 {
			t.Fatalf("batch2 own image meta = %+v, want img_1 line3 orig5", imgMeta)
		}
		imgs := buildBatchImages(m2, map[int]nativeImageAttachment{
			5: {Data: []byte("imgC"), MIME: "image/png"},
		})
		if len(imgs) != 1 || imgs[0].ID != "img_1" || imgs[0].LineNum != 3 || string(imgs[0].Data) != "imgC" {
			t.Fatalf("batch2 built images = %+v", imgs)
		}
	})

	t.Run("chunker_json_payload_cap", func(t *testing.T) {
		base := int64(1798020000)
		entries := []DigestEntry{
			{
				Msg:           wechat.Message{Seq: 1, Time: base, Type: 1, Content: strings.Repeat("a", 2_000_000)},
				OriginalIndex: 0,
			},
			{
				Msg:              wechat.Message{Seq: 2, Time: base + 1, Type: 3, Content: "[图片]"},
				OriginalIndex:    1,
				HasNativeImage:   true,
				NativeImageBytes: 1 << 20,
			},
		}
		// Huge line/rune budgets isolate the 8 MiB JSON payload cap.
		opts := DigestOptions{MaxLines: 24, MaxRunes: 100_000_000, MaxLineRunes: 3_000_000, Location: time.UTC}
		batches := chunkDigestEntryBatchesWithOptions("A联系人", false, entries, opts)
		if len(batches) != 2 {
			t.Fatalf("batches = %d, want 2 (8 MiB JSON payload cap)", len(batches))
		}
		if batches[0].OwnEntries[0].HasNativeImage || len(batches[0].OwnEntries) != 1 {
			t.Fatalf("batch0 = %+v", batches[0].OwnEntries)
		}
		if !batches[1].OwnEntries[0].HasNativeImage || len(batches[1].OwnEntries) != 1 {
			t.Fatalf("batch1 = %+v", batches[1].OwnEntries)
		}
	})
	t.Run("chunker_single_oversize_entry_drops_native_attachment", func(t *testing.T) {
		base := int64(1798020000)
		entries := []DigestEntry{{
			Msg:              wechat.Message{Seq: 1, Time: base, Type: 3, Content: "[图片]"},
			OriginalIndex:    0,
			HasNativeImage:   true,
			NativeImageBytes: 7 << 20,
		}}
		opts := DigestOptions{MaxLines: 24, MaxRunes: 3200, MaxLineRunes: 240, Location: time.UTC}
		batches := chunkDigestEntryBatchesWithOptions("A联系人", false, entries, opts)
		if len(batches) != 1 || batches[0].OwnEntries[0].HasNativeImage {
			t.Fatalf("oversize single entry not safely downgraded: %+v", batches)
		}
		digest, _ := BuildDigestEntries("A联系人", false, batches[0].Entries, opts)
		if strings.Contains(digest, "[附图") {
			t.Fatalf("oversize attachment tagged despite cap: %s", digest)
		}
	})

	t.Run("orchestrator_multi_batch_images_aligned", func(t *testing.T) {
		now, base := v181Clock()
		const (
			imgA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
			imgB = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
			imgC = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		)
		dataA := bytes.Repeat([]byte{0x11}, maxVisionImageBytes)
		dataB := bytes.Repeat([]byte{0x22}, maxVisionImageBytes)
		dataC := bytes.Repeat([]byte{0x33}, maxVisionImageBytes)
		sessions := []wechat.Session{{Username: "talkerA", DisplayName: "联系人甲", LastTimestamp: base + 5}}
		messages := map[string][]wechat.Message{
			"talkerA": {
				{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "联系人甲"},
				{Seq: 2, Time: base + 1, Content: "请明天提交报告A", Sender: "联系人甲"},
				{Seq: 3, Time: base + 2, Type: 3, Content: "[图片]", ImageID: imgB, Sender: "联系人甲"},
				{Seq: 4, Time: base + 3, Content: "请后天整理合同B", Sender: "联系人甲"},
				{Seq: 5, Time: base + 4, Type: 3, Content: "[图片]", ImageID: imgC, Sender: "联系人甲"},
				{Seq: 6, Time: base + 5, Content: "请下周提交总结C", Sender: "联系人甲"},
			},
		}
		backend := newVisionTestBackend(sessions, messages)
		backend.putImage(imgA, &wechat.DecodedImage{Data: dataA, Format: "png", MIME: "image/png", Encryption: "plaintext"})
		backend.putImage(imgB, &wechat.DecodedImage{Data: dataB, Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
		backend.putImage(imgC, &wechat.DecodedImage{Data: dataC, Format: "png", MIME: "image/png", Encryption: "plaintext"})
		ext := &nativeTestExtractor{
			reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
				notes := make([]llm.ImageNote, 0, len(req.Images))
				for _, img := range req.Images {
					notes = append(notes, llm.ImageNote{ImageID: img.ID, Kind: "notice", Fact: "通知"})
				}
				return llm.ExtractResponse{ImageNotes: notes}, nil
			},
		}
		cfg := nativeVisionConfig()
		orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 0 || res.TasksCreated != 0 || res.LLMCalls != 2 || res.WatermarksAdvanced != 1 {
			t.Fatalf("sync result = %+v", res)
		}
		reqs := ext.snapshot()
		if len(reqs) != 2 {
			t.Fatalf("LLM batches = %d, want 2", len(reqs))
		}
		b1, b2 := reqs[0], reqs[1]
		if !strings.Contains(b1.Digest, "[附图 img_1]") || !strings.Contains(b1.Digest, "[附图 img_2]") {
			t.Fatalf("batch1 digest missing image tags:\n%s", b1.Digest)
		}
		if len(b1.Images) != 2 {
			t.Fatalf("batch1 images = %d, want 2", len(b1.Images))
		}
		for i, want := range []struct {
			id   string
			line int
			seq  int64
			data []byte
		}{
			{"img_1", 1, 1, dataA},
			{"img_2", 3, 3, dataB},
		} {
			got := b1.Images[i]
			if got.ID != want.id || got.LineNum != want.line || !bytes.Equal(got.Data, want.data) {
				t.Fatalf("batch1 image[%d] = id=%s line=%d bytes=%d want %+v", i, got.ID, got.LineNum, len(got.Data), want.id)
			}
		}
		if len(b2.Images) != 1 || b2.Images[0].ID != "img_1" || b2.Images[0].LineNum != 3 || !bytes.Equal(b2.Images[0].Data, dataC) {
			t.Fatalf("batch2 images misaligned: %+v", b2.Images)
		}
		if strings.Count(b2.Digest, "[附图") != 1 || !strings.Contains(b2.Digest, "[附图 img_1]") || strings.Contains(b2.Digest, "img_2") {
			t.Fatalf("batch2 digest reindex/overlap wrong:\n%s", b2.Digest)
		}
		if !strings.Contains(b2.Digest, "[前文]") || !strings.Contains(b2.Digest, "请下周提交总结C") {
			t.Fatalf("batch2 digest missing overlap/adjacent text:\n%s", b2.Digest)
		}
		wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerA")
		if wm == nil || wm.LastSeq != 6 || wm.LastTS != base+5 {
			t.Fatalf("watermark = %+v", wm)
		}
	})
}

func TestV181VisionUnsupportedFailsOnlyImageSession(t *testing.T) {
	t.Run("native_mode", func(t *testing.T) {
		now, base := v181Clock()
		const imgA = "ffffffffffffffffffffffffffffffff"
		sessions := []wechat.Session{
			{Username: "talkerImg", DisplayName: "图片联系人", LastTimestamp: base + 1},
			{Username: "talkerText", DisplayName: "文本联系人", LastTimestamp: base + 1},
		}
		messages := map[string][]wechat.Message{
			"talkerImg":  {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "图片联系人"}},
			"talkerText": {{Seq: 1, Time: base + 1, Content: "请明天提交项目报告", Sender: "文本联系人"}},
		}
		backend := newVisionTestBackend(sessions, messages)
		backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("image-bytes"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
		ext := &nativeTestExtractor{
			reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
				if len(req.Images) > 0 {
					return llm.ExtractResponse{}, &llm.VisionUnsupportedError{Backend: "openai_compatible", StatusCode: 400}
				}
				return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{
					Title: "提交项目报告", Detail: "明天前", Deadline: "2026-12-24", Priority: "normal", Ownership: "self", Anchor: 1,
				}}}, nil
			},
		}
		cfg := nativeVisionConfig()
		cfg.LLMMaxConcurrency = 2
		cfg.VisionMaxImagesPerSync = 4
		sink := &captureSink{}
		orch, st := newTestOrchestrator(t, backend, ext, cfg, now, sink)
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 1 || res.TasksCreated != 1 || !res.VisionUnsupported || res.ErrorCode != "vision_unsupported" {
			t.Fatalf("sync result = %+v", res)
		}
		if res.WatermarksAdvanced != 1 {
			t.Fatalf("watermarks advanced = %d, want only sibling text session", res.WatermarksAdvanced)
		}
		foundHint := false
		for _, msg := range res.Errors {
			if strings.Contains(msg, visionUnsupportedHint) {
				foundHint = true
			}
		}
		if !foundHint {
			t.Fatalf("res.Errors missing vision hint: %+v", res.Errors)
		}
		// Image session watermark untouched; sibling text session committed.
		if wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerImg"); wm != nil {
			t.Fatalf("image session watermark advanced: %+v", wm)
		}
		if wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerText"); wm == nil || wm.LastSeq != 1 || wm.LastTS != base+1 {
			t.Fatalf("sibling text watermark = %+v", wm)
		}
		imgState, _ := st.GetSessionSyncState(context.Background(), "acct1", "talkerImg")
		if imgState == nil || imgState.LastStatus != store.SessionStatusFailed ||
			imgState.LastErrorCode != store.SessionErrVisionUnsupported || imgState.ConsecutiveFailures != 1 {
			t.Fatalf("image session state = %+v", imgState)
		}
		textState, _ := st.GetSessionSyncState(context.Background(), "acct1", "talkerText")
		if textState == nil || textState.LastStatus != store.SessionStatusOK || textState.LastErrorCode != "" {
			t.Fatalf("text session state = %+v", textState)
		}
		pay := sink.lastCompleted()
		if pay == nil {
			t.Fatalf("sync.completed missing")
		}
		if pay["vision_unsupported"] != true || pay["error_code"] != "vision_unsupported" {
			t.Fatalf("sync.completed vision fields = %+v", pay)
		}
		if msg, _ := pay["error"].(string); !strings.Contains(msg, visionUnsupportedHint) || !strings.Contains(msg, "vision_unsupported") {
			t.Fatalf("sync.completed error = %q", msg)
		}
		run, err := st.GetSyncRun(context.Background(), res.RunID)
		if err != nil || run == nil {
			t.Fatalf("GetSyncRun: %v %+v", err, run)
		}
		if run.ErrorCode != "vision_unsupported" || !run.VisionUnsupported ||
			!strings.Contains(run.Error, visionUnsupportedHint) || !strings.Contains(run.Error, "vision_unsupported") {
			t.Fatalf("sync run = %+v", run)
		}
		reqs := ext.snapshot()
		if len(reqs) != 2 {
			t.Fatalf("LLM calls = %d, want exactly 2 (one per session, no text-only retry)", len(reqs))
		}
		imgCalls, textCalls := 0, 0
		for _, r := range reqs {
			if strings.Contains(r.Digest, "图片联系人") {
				imgCalls++
				if len(r.Images) != 1 {
					t.Fatalf("image session retried without images: %+v", r.Images)
				}
			}
			if strings.Contains(r.Digest, "文本联系人") {
				textCalls++
			}
		}
		if imgCalls != 1 || textCalls != 1 {
			t.Fatalf("calls image=%d text=%d, want 1/1", imgCalls, textCalls)
		}
		if len(ext.summaryRequests()) != 0 {
			t.Fatalf("native mode called SummarizeImage")
		}
	})

	t.Run("side_table_summarize_vision_unsupported", func(t *testing.T) {
		now, base := v181Clock()
		const imgA = "99999999999999999999999999999999"
		sessions := []wechat.Session{{Username: "talkerImg", DisplayName: "图片联系人", LastTimestamp: base}}
		messages := map[string][]wechat.Message{
			"talkerImg": {{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgA, Sender: "图片联系人"}},
		}
		backend := newVisionTestBackend(sessions, messages)
		backend.putImage(imgA, &wechat.DecodedImage{Data: []byte("image-bytes"), Format: "png", MIME: "image/png", Encryption: "plaintext"})
		ext := &nativeTestExtractor{
			summaryReply: func(req llm.ImageSummaryRequest) (string, error) {
				return "", &llm.VisionUnsupportedError{Backend: "openai_compatible", StatusCode: 400}
			},
		}
		cfg := config.Default()
		cfg.LookbackHours = 3
		cfg.LLMBackend = "openai_compatible"
		cfg.LLMModel = "chat-model"
		cfg.VisionModel = "vision-separate"
		cfg.VisionEnabled = true
		cfg.VisionMaxImagesPerSync = 3
		sink := &captureSink{}
		orch, st := newTestOrchestrator(t, backend, ext, cfg, now, sink)
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 1 || !res.VisionUnsupported || res.ErrorCode != "vision_unsupported" || res.WatermarksAdvanced != 0 {
			t.Fatalf("sync result = %+v", res)
		}
		if wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerImg"); wm != nil {
			t.Fatalf("watermark advanced: %+v", wm)
		}
		state, _ := st.GetSessionSyncState(context.Background(), "acct1", "talkerImg")
		if state == nil || state.LastErrorCode != store.SessionErrVisionUnsupported {
			t.Fatalf("state = %+v", state)
		}
		if len(ext.summaryRequests()) != 1 || len(ext.snapshot()) != 0 {
			t.Fatalf("calls summary=%d text=%d", len(ext.summaryRequests()), len(ext.snapshot()))
		}
		pay := sink.lastCompleted()
		if pay == nil || pay["vision_unsupported"] != true || pay["error_code"] != "vision_unsupported" {
			t.Fatalf("sync.completed = %+v", pay)
		}
	})

	t.Run("error_code_classification", func(t *testing.T) {
		if got := classifyLLMErrorCode(&llm.VisionUnsupportedError{Backend: "openai_compatible", StatusCode: 400}); got != errCodeVisionUnsupported {
			t.Fatalf("vision error code = %q", got)
		}
		if got := classifyLLMErrorCode(errors.New("wrapped: " + llm.ErrVisionUnsupported.Error())); got != errCodeLLM {
			t.Fatalf("message-only error must not classify vision: %q", got)
		}
		if got := classifyLLMErrorCode(&llm.HTTPStatusError{Backend: "openai_compatible", StatusCode: 413}); got != errCodeLLM {
			t.Fatalf("413 misclassified: %q", got)
		}
	})
}

func TestV181OrchestratorScrubBeforeTruncate(t *testing.T) {
	now, base := v181Clock()
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "联系人甲", LastTimestamp: base}}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Content: "请明天提交项目报告", Sender: "联系人甲"}},
	}
	title := strings.Repeat("甲", 113) + "验证码：123456" + strings.Repeat("乙", 20)
	detail := strings.Repeat("丙", 593) + "验证码：123456" + strings.Repeat("丁", 20)
	deadline := strings.Repeat("戊", 73) + "验证码：123456"
	appendDetail := strings.Repeat("己", 493) + "验证码：123456" + strings.Repeat("庚", 20)
	var seedID string
	ext := &nativeTestExtractor{
		reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
			return llm.ExtractResponse{
				Tasks: []llm.TaskSuggestion{{
					Title: title, Detail: detail, Deadline: deadline, Priority: "normal",
					Ownership: "self", Anchor: 1,
				}},
				Updates: []llm.TaskUpdate{{
					TaskID: seedID, AppendDetail: appendDetail, Anchor: 1,
				}},
			}, nil
		},
	}
	orch, st := newTestOrchestrator(t, newFakeBackend(sessions, messages), ext, config.Default(), now, &recordingSink{})
	ctx := context.Background()
	seed, err := st.CreateTask(ctx, store.Task{
		Title: "已有任务", Detail: "旧详情", Status: "todo", Priority: "normal",
		SourceType: "wechat", SourceAccount: "acct1", SourceTalker: "talkerA",
		CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	seedID = seed.ID

	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	tasks, _, err := st.ListTasks(ctx, store.TaskFilter{})
	if err != nil || len(tasks) != 2 {
		t.Fatalf("tasks = %+v err=%v", tasks, err)
	}
	var created, updated store.Task
	for _, task := range tasks {
		if task.ID == seed.ID {
			updated = task
		} else {
			created = task
		}
	}
	if utf8.RuneCountInString(created.Title) > 120 || utf8.RuneCountInString(created.Detail) > 600 ||
		utf8.RuneCountInString(created.Deadline) > 80 {
		t.Fatalf("created fields exceed caps: title=%d detail=%d deadline=%d",
			utf8.RuneCountInString(created.Title), utf8.RuneCountInString(created.Detail), utf8.RuneCountInString(created.Deadline))
	}
	for label, got := range map[string]string{
		"title": created.Title, "detail": created.Detail, "deadline": created.Deadline,
		"append_detail": updated.Detail,
	} {
		for _, leak := range []string{"123456", "验证码：123", "123"} {
			if strings.Contains(got, leak) {
				t.Fatalf("%s leaked credential fragment %q: %q", label, leak, got)
			}
		}
	}
	if !strings.Contains(created.Title, "已提供远程") || !strings.Contains(created.Detail, "已提供远程") ||
		!strings.Contains(created.Deadline, "已提供远程") || !strings.Contains(updated.Detail, "已提供远程") {
		t.Fatalf("credential placeholder missing: title=%q detail=%q deadline=%q updated=%q",
			created.Title, created.Detail, created.Deadline, updated.Detail)
	}
	suffix := strings.TrimPrefix(updated.Detail, "旧详情\n")
	if utf8.RuneCountInString(suffix) > 500 {
		t.Fatalf("append_detail exceeds 500 runes: %d", utf8.RuneCountInString(suffix))
	}
}
