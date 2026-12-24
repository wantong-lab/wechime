package llm

import (
	"strings"
	"testing"
	"time"
)

func TestV16SystemPromptEvidenceContractAndSchema(t *testing.T) {
	for _, want := range []string{
		"#N", "ownership", "anchor", "support", `[前文]`, `[仅@他人]`,
		"群聊归属红线", "严禁重复输出", "同事件合并", "优先级克制准则",
	} {
		if !strings.Contains(SystemPrompt, want) {
			t.Errorf("SystemPrompt missing %q", want)
		}
	}
	// Keep the frozen v1.5.3 group rule intact.
	if !strings.Contains(SystemPrompt, "群聊归属红线：在群聊中，标注 [仅@他人: ...] 的消息属于明确指派给其他成员的任务") {
		t.Fatal("SystemPrompt lost frozen group ownership rule")
	}
	for _, strict := range []string{"balanced", "strict", "relaxed"} {
		if !strings.Contains(SystemPromptFor(strict), "ownership") {
			t.Errorf("SystemPromptFor(%q) missing evidence contract", strict)
		}
	}

	format := ollamaTaskFormat()
	props := format["properties"].(map[string]any)
	tasks := props["tasks"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	for _, key := range []string{"ownership", "anchor", "support"} {
		if _, ok := tasks[key]; !ok {
			t.Errorf("ollama task schema missing %q: %#v", key, tasks)
		}
	}
	updates := props["updates"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	if _, ok := updates["anchor"]; !ok {
		t.Errorf("ollama update schema missing anchor: %#v", updates)
	}

	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	prompt := BuildUserPrompt(ExtractRequest{
		Digest:      "会话名称：项目群（群聊）\n#1 [12-24 09:00] [对方: 张三]: 请交报告",
		Now:         now,
		IsGroup:     true,
		UpdatesOnly: true,
	})
	for _, want := range []string{"ownership", "anchor", "support", "仅更新模式", "严禁新建 tasks"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("user prompt missing %q:\n%s", want, prompt)
		}
	}
	// Private prompt unchanged shape and no updates-only line unless requested.
	priv := BuildUserPrompt(ExtractRequest{Digest: "会话：小明\n#1 [对方: 小明]: 明天交材料", Now: now})
	if strings.Contains(priv, "仅更新模式") || strings.Contains(priv, "会话归属信息") {
		t.Fatalf("private prompt polluted:\n%s", priv)
	}
	if !strings.Contains(priv, "已有未完成待办（请勿重复输出）") {
		t.Fatalf("private prompt structure regressed:\n%s", priv)
	}
}

func TestV16ImagePromptGroupOwnershipContext(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	group := BuildImageUserPrompt(ImageExtractRequest{
		SessionName:     "示例项目群",
		SenderName:      "赵工",
		MIMEType:        "image/jpeg",
		Now:             now,
		IsGroup:         true,
		SelfNames:       []string{"皖桐", "我的备注", "wxid_skip"},
		AtSelf:          true,
		HasOtherMention: true,
	})
	for _, want := range []string{"群聊归属信息", "群聊归属红线", "示例项目群", "皖桐", "@了我", "仅@他人"} {
		if !strings.Contains(group, want) {
			t.Errorf("group image prompt missing %q:\n%s", want, group)
		}
	}
	if strings.Contains(group, "wxid_skip") {
		t.Fatalf("group image prompt leaked raw wxid:\n%s", group)
	}
	private := BuildImageUserPrompt(ImageExtractRequest{
		SessionName: "小明",
		SenderName:  "小明",
		MIMEType:    "image/jpeg",
		Now:         now,
		SelfNames:   []string{"皖桐"},
	})
	if strings.Contains(private, "群聊归属信息") || !strings.Contains(private, "小明") {
		t.Fatalf("private image prompt changed:\n%s", private)
	}
}

func TestV16ParseEvidenceFieldsAndNormalization(t *testing.T) {
	raw := `{"tasks":[{"title":"提交报告","detail":"周五前","deadline":"2026-12-25","priority":"high","ownership":" SELF ","anchor":3,"support":[3,4,4,5,-1]},{"title":"旧任务","detail":"","deadline":"","priority":"normal","ownership":"bogus","anchor":-2}],"updates":[{"task_id":"01TASKA","append_detail":"进展","deadline":"","priority":"","anchor":7},{"task_id":"01TASKB","append_detail":"旧锚点","anchor":-1}]}`
	resp, err := ParseExtractResponse(raw)
	if err != nil {
		t.Fatalf("ParseExtractResponse: %v", err)
	}
	if len(resp.Tasks) != 2 {
		t.Fatalf("tasks = %+v", resp.Tasks)
	}
	t0 := resp.Tasks[0]
	if t0.Ownership != "self" || t0.Anchor != 3 {
		t.Fatalf("task evidence = %+v", t0)
	}
	if len(t0.Support) != 2 || t0.Support[0] != 3 || t0.Support[1] != 4 {
		t.Fatalf("task support normalized = %v", t0.Support)
	}
	if resp.Tasks[1].Ownership != "" || resp.Tasks[1].Anchor != -2 || !resp.Tasks[1].AnchorSet || !resp.Tasks[1].AnchorInvalid {
		t.Fatalf("invalid negative anchor not preserved/marked: %+v", resp.Tasks[1])
	}
	if len(resp.Updates) != 2 || resp.Updates[0].Anchor != 7 || resp.Updates[1].Anchor != -1 ||
		!resp.Updates[1].AnchorSet || !resp.Updates[1].AnchorInvalid {
		t.Fatalf("updates = %+v", resp.Updates)
	}
	// Legacy payload without evidence fields stays compatible.
	legacy, err := ParseExtractResponse(`{"tasks":[{"title":"旧任务","detail":"","deadline":"","priority":"normal"}],"updates":[{"task_id":"01X","append_detail":"ok","deadline":"","priority":""}]}`)
	if err != nil || len(legacy.Tasks) != 1 || legacy.Tasks[0].Ownership != "" || legacy.Tasks[0].Anchor != 0 || len(legacy.Tasks[0].Support) != 0 {
		t.Fatalf("legacy parse = %+v %v", legacy, err)
	}
	if legacy.Tasks[0].AnchorSet || legacy.Tasks[0].AnchorInvalid {
		t.Fatalf("omitted legacy anchor must be truly omitted: %+v", legacy.Tasks[0])
	}
	if len(legacy.Updates) != 1 || legacy.Updates[0].Anchor != 0 {
		t.Fatalf("legacy update = %+v", legacy.Updates)
	}
	if legacy.Updates[0].AnchorSet || legacy.Updates[0].AnchorInvalid {
		t.Fatalf("omitted legacy update anchor must be truly omitted: %+v", legacy.Updates[0])
	}
	// Explicit 0 / null anchors are marked invalid instead of silently omitted.
	for _, raw := range []string{
		`{"tasks":[{"title":"零锚点","anchor":0}]}`,
		`{"tasks":[{"title":"空锚点","anchor":null}]}`,
	} {
		parsed, perr := ParseExtractResponse(raw)
		if perr != nil || len(parsed.Tasks) != 1 {
			t.Fatalf("parse explicit anchor %s: %+v %v", raw, parsed, perr)
		}
		if !parsed.Tasks[0].AnchorSet || !parsed.Tasks[0].AnchorInvalid {
			t.Fatalf("explicit anchor %s not marked invalid: %+v", raw, parsed.Tasks[0])
		}
	}
}

// Grok P3: prompts must render up to 8 merged self aliases (matching the
// merged alias cap), not 4.
func TestV16PromptRendersEightSelfAliases(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	aliases := []string{
		"皖桐", "我的备注", "群名片", "配置别名一", "配置别名二",
		"配置别名三", "配置别名四", "第八个别名", "第九个不应出现", "wxid_raw_hidden",
	}
	textPrompt := BuildUserPrompt(ExtractRequest{
		Digest:    "会话名称：项目群（群聊）\n#1 [对方: 张三]: 请交报告",
		Now:       now,
		IsGroup:   true,
		SelfNames: aliases,
	})
	for i := 0; i < 8; i++ {
		if !strings.Contains(textPrompt, aliases[i]) {
			t.Errorf("text prompt missing rendered alias[%d] %q:\n%s", i, aliases[i], textPrompt)
		}
	}
	if strings.Contains(textPrompt, "第九个不应出现") || strings.Contains(textPrompt, "wxid_raw_hidden") {
		t.Fatalf("text prompt exceeded alias cap or leaked raw wxid:\n%s", textPrompt)
	}
	imagePrompt := BuildImageUserPrompt(ImageExtractRequest{
		SessionName: "项目群",
		SenderName:  "张三",
		MIMEType:    "image/jpeg",
		Now:         now,
		IsGroup:     true,
		SelfNames:   aliases,
	})
	for i := 0; i < 8; i++ {
		if !strings.Contains(imagePrompt, aliases[i]) {
			t.Errorf("image prompt missing rendered alias[%d] %q:\n%s", i, aliases[i], imagePrompt)
		}
	}
	if strings.Contains(imagePrompt, "第九个不应出现") || strings.Contains(imagePrompt, "wxid_raw_hidden") {
		t.Fatalf("image prompt exceeded alias cap or leaked raw wxid:\n%s", imagePrompt)
	}
	// Compact helper defaults to the same 8-alias cap.
	compact := formatSelfNamesCompact(aliases, 0)
	for i := 0; i < 8; i++ {
		if !strings.Contains(compact, aliases[i]) {
			t.Errorf("compact aliases missing alias[%d] %q: %s", i, aliases[i], compact)
		}
	}
	if strings.Contains(compact, "第九个不应出现") {
		t.Fatalf("compact aliases exceeded 8 cap: %s", compact)
	}
}
