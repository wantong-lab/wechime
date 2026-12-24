package llm

import (
	"strings"
	"testing"
	"time"
)

func TestV153SystemPromptGroupOwnershipRule(t *testing.T) {
	rule := "群聊归属红线：在群聊中，标注 [仅@他人: ...] 的消息属于明确指派给其他成员的任务，严禁提炼为「我」的待办（即便包含明确时间或交付物）；若本段消息中 [我] 未发言、未被 @、正文也未点名「我的称呼」且非 [@所有人]/全体公告，默认视为群内他人之间的协作，严禁提炼为「我」的待办（仅当内容直接属于「本会话已有未完成待办」的进展补充时才可放入 updates）。私聊或带 [@了我]/[@所有人]/点名我/[我] 亲自承接的事项正常提炼。"
	if !strings.Contains(SystemPrompt, rule) {
		t.Fatalf("SystemPrompt missing group ownership rule:\n%s", SystemPrompt)
	}
	for _, strict := range []string{"strict", "relaxed", "balanced"} {
		if !strings.Contains(SystemPromptFor(strict), "群聊归属红线") {
			t.Errorf("SystemPromptFor(%q) missing group rule", strict)
		}
	}
	// Existing redlines remain intact.
	for _, keep := range []string{"严禁重复输出", "严禁重开", "同事件合并", "已有待办追加更新", "优先级克制准则"} {
		if !strings.Contains(SystemPrompt, keep) {
			t.Errorf("SystemPrompt lost existing rule %q", keep)
		}
	}
}

func TestV153BuildUserPromptGroupOwnershipHeader(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	digest := "会话名称：项目群（群聊）\n最新消息（已按真实发件人标明 [我] 与 [对方: 名称]）：\n[对方: 张三] [仅@他人: 李四]: 请跟进"
	prompt := BuildUserPrompt(ExtractRequest{
		Digest:       digest,
		Now:          now,
		IsGroup:      true,
		SelfNames:    []string{"皖桐", "皖桐", "我的备注", "wxid_should_skip", "第四个别名", "超出的别名", "第五个别名", "第六个别名", "第七个别名", "第八个别名", "第九个别名"},
		SelfMsgCount: 2,
		AtSelfCount:  1,
		AtAllCount:   3,
	})
	wantHeader := "会话归属信息：群聊 | 我的称呼：皖桐、我的备注、第四个别名、超出的别名、第五个别名、第六个别名、第七个别名、第八个别名 | 本段消息中 [我] 发言 2 条、被 @ 1 次、@所有人 3 次"
	if !strings.Contains(prompt, wantHeader) {
		t.Fatalf("group prompt missing ownership header %q:\n%s", wantHeader, prompt)
	}
	if strings.Contains(prompt, "wxid_should_skip") || strings.Contains(prompt, "第九个别名") {
		t.Fatalf("group prompt leaked raw wxid or exceeded 8 aliases:\n%s", prompt)
	}
	headerIdx := strings.Index(prompt, "会话归属信息：")
	digestIdx := strings.Index(prompt, digest)
	if headerIdx < 0 || digestIdx < 0 || headerIdx > digestIdx {
		t.Fatalf("ownership header must appear right above digest (header=%d digest=%d)", headerIdx, digestIdx)
	}
	if between := prompt[headerIdx:digestIdx]; between != wantHeader+"\n" {
		t.Fatalf("header should sit immediately above digest; between = %q", between)
	}

	// Empty aliases render the explicit unset label.
	unset := BuildUserPrompt(ExtractRequest{
		Digest:    digest,
		Now:       now,
		IsGroup:   true,
		SelfNames: []string{"", "我"},
	})
	if !strings.Contains(unset, "会话归属信息：群聊 | 我的称呼：未设置（仅以 [我] 标识） | 本段消息中 [我] 发言 0 条、被 @ 0 次、@所有人 0 次") {
		t.Fatalf("unset alias header missing:\n%s", unset)
	}

	// Non-group prompts stay unchanged (no ownership header).
	private := BuildUserPrompt(ExtractRequest{
		Digest:       "会话名称：小明（私聊）\n[对方: 小明]: 明天交材料",
		Now:          now,
		IsGroup:      false,
		SelfNames:    []string{"皖桐"},
		SelfMsgCount: 5,
		AtSelfCount:  2,
		AtAllCount:   1,
	})
	if strings.Contains(private, "会话归属信息") || strings.Contains(private, "我的称呼") {
		t.Fatalf("private prompt unexpectedly includes group ownership header:\n%s", private)
	}
	if !strings.Contains(private, "已有未完成待办（请勿重复输出）") || !strings.Contains(private, "本会话已有未完成待办") {
		t.Fatalf("private prompt structure regressed:\n%s", private)
	}
}
