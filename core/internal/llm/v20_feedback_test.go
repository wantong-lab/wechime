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
	"unicode/utf8"
)

func v20SampleFeedback() []FeedbackExample {
	return []FeedbackExample{
		{
			TaskTitle: "提交项目周报",
			Reason:    "只是例行汇报不用建待办",
			Anchor:    "other_1: 请大家周五前提交项目周报给行政",
			Neighbors: []string{"other_2: 收到", "self: 好的"},
		},
		{
			TaskTitle: "填写活动报名表",
			Reason:    "纯宣传活动不建待办",
			Anchor:    "other_1: 自愿填写活动报名表",
		},
	}
}

func v20ProfileForTest() ContextProfile {
	p := WideContextProfile("openai_compatible")
	p.MaxContextTokens = 200000
	return p
}

func TestV20ProfilesBudgetBoundsAndOllamaDisable(t *testing.T) {
	cons := ConservativeContextProfile()
	if cons.MaxContextTokens != OllamaNumCtx || cons.SafetyMarginTokens != 256 ||
		cons.MaxFeedbackExamples != 0 || cons.MaxFeedbackRunes != 0 ||
		cons.MaxFeedbackTitleRunes != 0 || cons.MaxFeedbackReasonRunes != 0 || cons.MaxFeedbackContextRunes != 0 {
		t.Fatalf("conservative profile feedback defaults = %+v", cons)
	}
	deep := WideContextProfile("deepseek")
	if deep.MaxContextTokens != 64000 || deep.SafetyMarginTokens != 512 ||
		deep.MaxFeedbackExamples != 2 || deep.MaxFeedbackRunes != 600 ||
		deep.MaxFeedbackTitleRunes != 48 || deep.MaxFeedbackReasonRunes != 160 || deep.MaxFeedbackContextRunes != 160 {
		t.Fatalf("deepseek wide profile = %+v", deep)
	}
	if p := WideContextProfile("openai_compatible"); p.MaxContextTokens != 0 || p.MaxFeedbackExamples != 2 {
		t.Fatalf("unknown cloud profile = %+v", p)
	}
	if p := ContextProfileForModel("openai_compatible", "deepseek-chat"); p.MaxContextTokens != 0 {
		t.Fatalf("openai_compatible deepseek-named model must keep unknown capacity 0: %+v", p)
	}
	if p := ContextProfileForModel("deepseek", "deepseek-chat"); p.MaxContextTokens != 64000 {
		t.Fatalf("official deepseek profile = %+v", p)
	}
	if p := ContextProfileForModel("openai_compatible", "unknown-model"); p.MaxContextTokens != 0 {
		t.Fatalf("unknown cloud model must have 0 context baseline: %+v", p)
	}
	if p := ContextProfileForModel("ollama", "deepseek-chat"); p.MaxFeedbackExamples != 0 || p.MaxFeedbackRunes != 0 {
		t.Fatalf("ollama profile must never inject: %+v", p)
	}
	eff := EffectiveContextProfile(WideContextProfile("deepseek"))
	if eff.MaxFeedbackExamples != 2 || eff.MaxContextTokens != 64000 || eff.MaxFeedbackRunes != 600 {
		t.Fatalf("effective wide profile lost feedback fields: %+v", eff)
	}
	if effZero := EffectiveContextProfile(ContextProfile{Backend: "openai_compatible"}); effZero.MaxFeedbackExamples != 0 || effZero.MaxContextTokens != 0 {
		t.Fatalf("effective unknown cloud profile must stay disabled: %+v", effZero)
	}

	if EstimatePromptTokensUpperBound("") != 0 {
		t.Fatal("empty bound must be 0")
	}
	for _, s := range []string{"abc", "中文测试", "🙂🙂", strings.Repeat("生僻", 30)} {
		got := EstimatePromptTokensUpperBound(s)
		if got != len([]byte(s)) || got < utf8.RuneCountInString(s) {
			t.Fatalf("EstimatePromptTokensUpperBound(%q) = %d, want bytes=%d", s, got, len([]byte(s)))
		}
	}
}

func TestV20ResolveProfilePreservesCloudExplicitAndForcesOllama(t *testing.T) {
	cloud := ContextProfileForModel("deepseek", "deepseek-chat")
	cloud.MaxFeedbackExamples = 0
	cloud.MaxContextTokens = 12345
	got := resolveExtractProfile("deepseek", "deepseek-chat", cloud)
	if got.MaxFeedbackExamples != 0 || got.MaxContextTokens != 12345 {
		t.Fatalf("explicit cloud zeros/values overwritten: %+v", got)
	}
	// Sparse caller: nonzero MaxContextTokens preserved, default 2 examples.
	sparse := resolveExtractProfile("openai_compatible", "deepseek-chat", ContextProfile{MaxContextTokens: 5000})
	if sparse.MaxContextTokens != 5000 || sparse.MaxFeedbackExamples != 2 {
		t.Fatalf("sparse explicit MaxContextTokens not preserved: %+v", sparse)
	}
	// Ollama hard-disables even when caller asks for examples.
	oll := resolveExtractProfile("ollama", "qwen", ContextProfile{
		Backend: "openai_compatible", MaxContextTokens: 5000, MaxFeedbackExamples: 2, MaxFeedbackRunes: 600,
		MaxFeedbackTitleRunes: 48, MaxFeedbackReasonRunes: 160, MaxFeedbackContextRunes: 160,
	})
	if oll.MaxFeedbackExamples != 0 || oll.MaxFeedbackRunes != 0 || oll.MaxFeedbackTitleRunes != 0 ||
		oll.MaxFeedbackReasonRunes != 0 || oll.MaxFeedbackContextRunes != 0 {
		t.Fatalf("ollama override must force zero feedback: %+v", oll)
	}
}

func TestV20PromptRenderingPlacementAndZeroByteIdentity(t *testing.T) {
	req := ExtractRequest{
		Digest:          "会话名称：测试群（群聊）\n最新消息：\n#1 [12-23 09:00] [对方: 甲]: 请大家周五前提交项目周报",
		Now:             time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local),
		SelfRoleProfile: "负责行政支持",
		ContextProfile:  v20ProfileForTest(),
	}
	base := BuildUserPrompt(req)
	if strings.Contains(base, FeedbackPromptHeader) || strings.Contains(base, FeedbackGuardPrompt) {
		t.Fatal("zero feedback prompt contains guard/header")
	}
	if BuildUserPrompt(req) != base {
		t.Fatal("zero feedback prompt is not deterministic")
	}
	emptySliceReq := req
	emptySliceReq.FeedbackExamples = []FeedbackExample{}
	if BuildUserPrompt(emptySliceReq) != base {
		t.Fatal("empty feedback slice changed prompt bytes")
	}
	withFB := req
	withFB.FeedbackExamples = v20SampleFeedback()
	prompt := BuildUserPrompt(withFB)
	headerIdx := strings.Index(prompt, FeedbackPromptHeader)
	profileIdx := strings.Index(prompt, "用户背景资料")
	openIdx := strings.Index(prompt, "已有未完成待办")
	if headerIdx < 0 || profileIdx < 0 || openIdx < 0 || !(profileIdx < headerIdx && headerIdx < openIdx) {
		t.Fatalf("feedback block not placed after background before open tasks: profile=%d header=%d open=%d", profileIdx, headerIdx, openIdx)
	}
	blockStart := headerIdx + len(FeedbackPromptHeader)
	blockEnd := strings.Index(prompt[blockStart:], "\n\n已有未完成待办")
	if blockEnd < 0 {
		t.Fatal("feedback block boundary missing")
	}
	blockJSON := prompt[blockStart : blockStart+blockEnd]
	if strings.Contains(blockJSON, "\n#") {
		t.Fatalf("feedback block must not allocate #N numbering: %q", blockJSON)
	}
	var parsed []FeedbackExample
	if err := json.Unmarshal([]byte(blockJSON), &parsed); err != nil || len(parsed) != 2 || parsed[0].TaskTitle != "提交项目周报" {
		t.Fatalf("feedback JSON parse = %+v err=%v raw=%q", parsed, err, blockJSON)
	}
	// Digest #1 line remains intact and unchanged.
	if !strings.Contains(prompt, "#1 [12-23 09:00] [对方: 甲]: 请大家周五前提交项目周报") {
		t.Fatalf("digest #N line altered:\n%s", prompt)
	}
}

type v20CapturedPayload struct {
	System string
	User   string
	Raw    map[string]any
	Path   string
}

func v20StartCaptureServer(t *testing.T) (*httptest.Server, *[]v20CapturedPayload) {
	t.Helper()
	var captures []v20CapturedPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		cap := v20CapturedPayload{Raw: payload, Path: r.URL.Path}
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				m, _ := raw.(map[string]any)
				role, _ := m["role"].(string)
				content, _ := m["content"].(string)
				if content == "" {
					if parts, ok := m["content"].([]any); ok {
						var texts []string
						for _, p := range parts {
							pm, _ := p.(map[string]any)
							if pm["type"] == "text" {
								texts = append(texts, pm["text"].(string))
							}
						}
						content = strings.Join(texts, "\n")
					}
				}
				if role == "system" {
					cap.System = content
				} else if role == "user" {
					cap.User = content
				}
			}
		}
		captures = append(captures, cap)
		if r.URL.Path == "/api/chat" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message":     map[string]any{"content": `{"tasks":[]}`},
				"done_reason": "stop",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": `{"tasks":[]}`}}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &captures
}

func TestV20ClientInjectGuardBudgetAndZeroExampleByteIdentity(t *testing.T) {
	srv, captures := v20StartCaptureServer(t)
	client, err := NewClient(Settings{Backend: "openai_compatible", BaseURL: srv.URL, Model: "fixture-model", APIKey: "sk-test", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	req := ExtractRequest{
		Digest:           "会话名称：测试群（群聊）\n最新消息：\n#1 [12-23 09:00] [对方: 甲]: 请大家周五前提交项目周报",
		Now:              now,
		Strictness:       "strict",
		SelfRoleProfile:  "负责行政支持",
		ContextProfile:   v20ProfileForTest(),
		FeedbackExamples: v20SampleFeedback(),
	}
	resp, err := client.ExtractTasksWithUpdates(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(*captures) != 1 {
		t.Fatalf("captures = %d", len(*captures))
	}
	cap1 := (*captures)[0]
	wantSystem := SystemPromptFor("strict") + "\n\n" + FeedbackGuardPrompt
	if cap1.System != wantSystem {
		t.Fatalf("system prompt with feedback mismatch:\n got=%q\nwant=%q", cap1.System, wantSystem)
	}
	if !strings.Contains(cap1.User, FeedbackPromptHeader+"[") {
		t.Fatalf("user prompt missing feedback JSON array:\n%s", cap1.User)
	}
	if len(resp.RenderedFeedback) != 2 || resp.RenderedFeedback[0].TaskTitle != "提交项目周报" {
		t.Fatalf("RenderedFeedback = %+v", resp.RenderedFeedback)
	}
	// Guard/block are not numbered digest lines.
	if strings.Contains(cap1.User, "\n#") && strings.Contains(cap1.User[strings.Index(cap1.User, FeedbackPromptHeader):strings.Index(cap1.User, "已有未完成待办")], "\n#") {
		t.Fatalf("feedback block appears to use #N numbering:\n%s", cap1.User)
	}

	// Zero examples: system and user are byte-identical to baseline, and the
	// real client reports a non-nil empty rendered slice.
	baseReq := req
	baseReq.FeedbackExamples = nil
	before := len(*captures)
	if _, err := client.ExtractTasksWithUpdates(context.Background(), baseReq); err != nil {
		t.Fatal(err)
	}
	cap0 := (*captures)[before]
	if cap0.System != SystemPromptFor("strict") || cap0.User != BuildUserPrompt(baseReq) {
		t.Fatalf("zero feedback prompt not byte-identical:\n sys got=%q want=%q", cap0.System, SystemPromptFor("strict"))
	}
	if strings.Contains(cap0.System, FeedbackGuardPrompt) || strings.Contains(cap0.User, FeedbackPromptHeader) {
		t.Fatal("zero feedback leaked guard/header")
	}

	// Budget too small: skip injection and keep prompts byte-identical.
	tight := v20ProfileForTest()
	baseSystem := SystemPromptFor(req.Strictness)
	baseUser := BuildUserPrompt(baseReq)
	tight.MaxContextTokens = EstimatePromptTokensUpperBound(baseSystem) + EstimatePromptTokensUpperBound(baseUser) + tight.MaxOutputTokens + tight.SafetyMarginTokens
	tightReq := req
	tightReq.ContextProfile = tight
	before = len(*captures)
	resp2, err := client.ExtractTasksWithUpdates(context.Background(), tightReq)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.RenderedFeedback == nil || len(resp2.RenderedFeedback) != 0 {
		t.Fatalf("tight budget RenderedFeedback = %#v", resp2.RenderedFeedback)
	}
	capTight := (*captures)[before]
	if capTight.System != baseSystem || capTight.User != baseUser {
		t.Fatal("tight budget did not preserve baseline prompts byte-identically")
	}
}

func TestV20OllamaAlwaysSkipsInjection(t *testing.T) {
	srv, captures := v20StartCaptureServer(t)
	client, err := NewClient(Settings{Backend: "ollama", BaseURL: srv.URL, Model: "qwen2.5:7b", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	p := v20ProfileForTest()
	req := ExtractRequest{
		Digest:           "会话名称：测试群（群聊）\n#1 [12-23 09:00] [对方: 甲]: 请大家周五前提交项目周报",
		Now:              time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local),
		ContextProfile:   p,
		FeedbackExamples: v20SampleFeedback(),
	}
	resp, err := client.ExtractTasksWithUpdates(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.RenderedFeedback) != 0 {
		t.Fatalf("ollama rendered feedback: %+v", resp.RenderedFeedback)
	}
	if len(*captures) != 1 {
		t.Fatalf("captures = %d", len(*captures))
	}
	cap := (*captures)[0]
	if cap.System != SystemPromptFor("") || strings.Contains(cap.System, FeedbackGuardPrompt) || strings.Contains(cap.User, FeedbackPromptHeader) {
		t.Fatalf("ollama prompts injected feedback:\n%s", cap.System)
	}
	opts, _ := cap.Raw["options"].(map[string]any)
	if opts["num_ctx"] != float64(4096) {
		t.Fatalf("ollama num_ctx changed: %v", opts["num_ctx"])
	}
}

func TestV20FeedbackBudgetDegradationOrderAndReasonIntegrity(t *testing.T) {
	profile := v20ProfileForTest()
	profile.MaxContextTokens = 200000

	// Two examples fit by default.
	fit, block := selectFeedbackExamples(v20SampleFeedback(), profile, "sys", "user")
	if len(fit) != 2 || block == "" || !strings.Contains(block, FeedbackPromptHeader) {
		t.Fatalf("default fit = %+v block=%q", fit, block)
	}

	// Force exceed at full fidelity: drop the lower-ranked example first while
	// preserving the top example's neighbors (capital "…" / filler makes 2
	// examples exceed 600 runes, while one fits).
	longReason := strings.Repeat("说", 80)
	exA := FeedbackExample{
		TaskTitle: strings.Repeat("甲", 100),
		Reason:    longReason,
		Anchor:    "other_1: " + strings.Repeat("乙", 100),
		Neighbors: []string{"other_2: " + strings.Repeat("丙", 60)},
	}
	exB := FeedbackExample{
		TaskTitle: strings.Repeat("丁", 100),
		Reason:    longReason,
		Anchor:    "other_1: " + strings.Repeat("戊", 100),
	}
	if n := utf8.RuneCountInString(BuildFeedbackPromptBlock([]FeedbackExample{exA, exB})); n <= profile.MaxFeedbackRunes {
		t.Fatalf("fixture two-example block = %d runes, want > %d", n, profile.MaxFeedbackRunes)
	}
	fit, _ = selectFeedbackExamples([]FeedbackExample{exA, exB}, profile, "sys", "user")
	if len(fit) != 1 || utf8.RuneCountInString(fit[0].TaskTitle) != profile.MaxFeedbackTitleRunes || len(fit[0].Neighbors) != 1 {
		t.Fatalf("step 1 drop lower rank = %+v", fit)
	}

	// Step 2: single example full with neighbors exceeds, no-neighbors fits.
	exNeighborHeavy := FeedbackExample{
		TaskTitle: strings.Repeat("甲", 48),
		Reason:    strings.Repeat("因", 100),
		Anchor:    "other_1: " + strings.Repeat("乙", 100),
		Neighbors: []string{
			"other_2: " + strings.Repeat("丙", 150),
			"other_2: " + strings.Repeat("丁", 150),
		},
	}
	if n := utf8.RuneCountInString(BuildFeedbackPromptBlock([]FeedbackExample{exNeighborHeavy})); n <= profile.MaxFeedbackRunes {
		t.Fatalf("neighbor-heavy full block = %d runes, want > %d", n, profile.MaxFeedbackRunes)
	}
	fit, _ = selectFeedbackExamples([]FeedbackExample{exNeighborHeavy}, profile, "sys", "user")
	if len(fit) != 1 || len(fit[0].Neighbors) != 0 || fit[0].Anchor != exNeighborHeavy.Anchor || fit[0].TaskTitle != exNeighborHeavy.TaskTitle {
		t.Fatalf("step 2 keep anchor only = %+v", fit)
	}

	// Step 3: no-neighbors still exceeds; shortened title/anchor fits.
	profileSmallRunes := profile
	profileSmallRunes.MaxFeedbackRunes = 420
	exLongTitleAnchor := FeedbackExample{
		TaskTitle: strings.Repeat("标", 110),
		Reason:    strings.Repeat("因", 40),
		Anchor:    "other_1: " + strings.Repeat("锚", 220),
	}
	if n := utf8.RuneCountInString(BuildFeedbackPromptBlock([]FeedbackExample{exLongTitleAnchor})); n <= profileSmallRunes.MaxFeedbackRunes {
		t.Fatalf("long title/anchor block = %d, want > %d", n, profileSmallRunes.MaxFeedbackRunes)
	}
	fit, block = selectFeedbackExamples([]FeedbackExample{exLongTitleAnchor}, profileSmallRunes, "sys", "user")
	if len(fit) != 1 || utf8.RuneCountInString(fit[0].TaskTitle) != profileSmallRunes.MaxFeedbackTitleRunes ||
		!strings.HasPrefix(fit[0].Anchor, "other_1: ") || utf8.RuneCountInString(fit[0].Anchor) > len("other_1: ")+profileSmallRunes.MaxFeedbackContextRunes ||
		utf8.RuneCountInString(block) > profileSmallRunes.MaxFeedbackRunes {
		t.Fatalf("step 3 shortened = %+v blockrunes=%d", fit, utf8.RuneCountInString(block))
	}
	if !strings.HasSuffix(fit[0].Reason, "因") || fit[0].Reason != exLongTitleAnchor.Reason {
		t.Fatalf("reason mutated: %q", fit[0].Reason)
	}

	// Step 4: over-limit reason is skipped, never truncated; next example wins.
	profileSmallReason := profile
	profileSmallReason.MaxFeedbackReasonRunes = 12
	tooLongReason := FeedbackExample{TaskTitle: "保留完整原因", Reason: strings.Repeat("理", 13), Anchor: "other_1: 内容"}
	valid := FeedbackExample{TaskTitle: "第二个例子", Reason: "短原因", Anchor: "other_1: 内容"}
	fit, _ = selectFeedbackExamples([]FeedbackExample{tooLongReason, valid}, profileSmallReason, "sys", "user")
	if len(fit) != 1 || fit[0].Reason != "短原因" || fit[0].TaskTitle != "第二个例子" {
		t.Fatalf("reason over-limit skip = %+v", fit)
	}
	if fit, block := selectFeedbackExamples([]FeedbackExample{tooLongReason}, profileSmallReason, "sys", "user"); len(fit) != 0 || block != "" {
		t.Fatalf("all reasons over-limit rendered: %+v %q", fit, block)
	}

	// Token-budget skip: availableTokens<=0 and too-small bounds skip injection.
	baseSystem := "system-base"
	baseUser := "user-base"
	baseBytes := EstimatePromptTokensUpperBound(baseSystem) + EstimatePromptTokensUpperBound(baseUser)
	tokProfile := profile
	tokProfile.MaxOutputTokens = 100
	tokProfile.SafetyMarginTokens = 50
	tokProfile.MaxFeedbackRunes = 10000
	tokProfile.MaxContextTokens = baseBytes + 100 + 50 - 1
	if fit, block := selectFeedbackExamples(v20SampleFeedback(), tokProfile, baseSystem, baseUser); len(fit) != 0 || block != "" {
		t.Fatalf("negative available tokens rendered: %+v", fit)
	}
	tokProfile.MaxContextTokens = baseBytes + 100 + 50 + len(FeedbackGuardPrompt) + 5
	if fit, block := selectFeedbackExamples(v20SampleFeedback(), tokProfile, baseSystem, baseUser); len(fit) != 0 || block != "" {
		t.Fatalf("insufficient token margin rendered: %+v", fit)
	}
	// Available capacity fits the top example plus guard, but not both.
	oneBlockBytes := EstimatePromptTokensUpperBound(BuildFeedbackPromptBlock(v20SampleFeedback()[:1]))
	tokProfile.MaxContextTokens = baseBytes + 100 + 50 + EstimatePromptTokensUpperBound(FeedbackGuardPrompt) + oneBlockBytes + 4
	if fit, _ := selectFeedbackExamples(v20SampleFeedback(), tokProfile, baseSystem, baseUser); len(fit) != 1 {
		t.Fatalf("token-limited single example = %+v", fit)
	}
}

func TestV20FeedbackFirstRenderAppliesCapsAndFourNewlineBudget(t *testing.T) {
	profile := v20ProfileForTest()
	profile.MaxFeedbackTitleRunes = 8
	profile.MaxFeedbackContextRunes = 5
	ex := FeedbackExample{
		TaskTitle: strings.Repeat("标", 30),
		Reason:    "完整原因",
		Anchor:    "other_1: " + strings.Repeat("锚", 40),
		Neighbors: []string{"other_2: 邻近"},
	}
	fit, block := selectFeedbackExamples([]FeedbackExample{ex}, profile, "sys", "user")
	if len(fit) != 1 {
		t.Fatalf("first render fit = %+v", fit)
	}
	if utf8.RuneCountInString(fit[0].TaskTitle) != 8 {
		t.Fatalf("first render title not capped: %q", fit[0].TaskTitle)
	}
	if fit[0].Anchor != "other_1: "+strings.Repeat("锚", 5) || len(fit[0].Neighbors) != 1 {
		t.Fatalf("first render anchor cap/neighbors wrong: %+v", fit[0])
	}
	if !strings.Contains(block, fit[0].TaskTitle) || !strings.Contains(block, fit[0].Anchor) {
		t.Fatalf("rendered block does not match capped example: %q", block)
	}

	baseSystem, baseUser := "system-base", "user-base"
	sample := v20SampleFeedback()[:1]
	sample[0].Neighbors = nil
	capProfile := v20ProfileForTest()
	_, sampleBlock := selectFeedbackExamples(sample, capProfile, baseSystem, baseUser)
	if sampleBlock == "" {
		t.Fatal("sample block empty")
	}
	baseBytes := EstimatePromptTokensUpperBound(baseSystem) + EstimatePromptTokensUpperBound(baseUser)
	extra := EstimatePromptTokensUpperBound(FeedbackGuardPrompt) + EstimatePromptTokensUpperBound(sampleBlock)
	capProfile.MaxOutputTokens = 100
	capProfile.SafetyMarginTokens = 50
	capProfile.MaxContextTokens = baseBytes + 100 + 50 + extra + 3
	if fit, block := selectFeedbackExamples(sample, capProfile, baseSystem, baseUser); len(fit) != 0 || block != "" {
		t.Fatalf("missing 4 newline bytes was not accounted: %+v", fit)
	}
	capProfile.MaxContextTokens = baseBytes + 100 + 50 + extra + 4
	if fit, _ := selectFeedbackExamples(sample, capProfile, baseSystem, baseUser); len(fit) != 1 {
		t.Fatalf("exact 4-newline budget rejected: %+v", fit)
	}
}
