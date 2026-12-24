package pipeline

import (
	"strings"
	"testing"

	"wx-todo-studio/core/internal/wechat"
)

func TestNoiseFilterAppMsgStructuredSubtypes(t *testing.T) {
	f := NewNoiseFilter()
	quote := wechat.Message{
		Type: 49, AppMsgType: 57,
		Content: "回复 王工「明天下午三点前提交项目报告」：好的，收到",
		Quote:   &wechat.MessageQuote{ReferSender: "王工", ReferContent: "明天下午三点前提交项目报告"},
	}
	file := wechat.Message{
		Type: 49, AppMsgType: 6,
		Content:    "[文件] 项目方案.pdf",
		Attachment: &wechat.MessageAttachment{FileName: "项目方案.pdf", FileExt: "pdf", FileSize: 204800},
	}
	link := wechat.Message{
		Type: 49, AppMsgType: 5,
		Content: "[链接] 技术文章 — 深入理解 Go",
		Card:    &wechat.MessageCard{Kind: "link", Title: "技术文章", Description: "深入理解 Go"},
	}
	mini := wechat.Message{
		Type: 49, AppMsgType: 33,
		Content: "[小程序] 示例 — 点餐",
		Card:    &wechat.MessageCard{Kind: "miniprogram", Title: "示例", Description: "点餐"},
	}
	forward := wechat.Message{
		Type: 49, AppMsgType: 19,
		Content: "[合并转发] 群聊记录: 明天开会",
		Card:    &wechat.MessageCard{Kind: "forward", Title: "群聊记录", Description: "明天开会"},
	}
	plain := wechat.Message{Type: 1, Content: "明天下午考试报名截止"}

	noise := []wechat.Message{
		{Type: 49, AppMsgType: 2000, AppMsgNoise: true, Content: "[转账]"},
		{Type: 49, AppMsgType: 2001, AppMsgNoise: true, Content: "[红包]"},
		{Type: 49, AppMsgType: 51, AppMsgNoise: true, Content: "[视频号]"},
		{Type: 49, AppMsgType: 62, AppMsgNoise: true, Content: "[动态卡片]"},
		// Even if display text looks actionable, AppMsgNoise is authoritative.
		{Type: 49, AppMsgType: 87, AppMsgNoise: true, Content: "重要通知明天开会"},
	}
	for i, m := range noise {
		if !f.IsNoiseMessage(m) {
			t.Errorf("appmsg noise %d should be dropped: %+v", i, m)
		}
	}
	for _, m := range []wechat.Message{quote, file, link, mini, forward, plain} {
		if f.IsNoiseMessage(m) {
			t.Errorf("actionable message should pass: %+v", m)
		}
	}

	all := append(append([]wechat.Message{}, noise...), quote, file, link, mini, forward, plain)
	res := f.Filter(all)
	if res.Total != len(all) || res.NoiseDropped != len(noise) || len(res.Actionable) != 6 {
		t.Fatalf("filter counts = %+v", res)
	}
	if res.Actionable[0].AppMsgType != 57 || res.Actionable[0].Quote == nil || res.Actionable[0].Quote.ReferSender != "王工" {
		t.Fatalf("quote lost structured metadata: %+v", res.Actionable[0])
	}
	if res.Actionable[1].Attachment == nil || res.Actionable[1].Attachment.FileName != "项目方案.pdf" {
		t.Fatalf("attachment lost metadata: %+v", res.Actionable[1])
	}
	if res.Actionable[2].Card == nil || res.Actionable[2].Card.Kind != "link" {
		t.Fatalf("card lost metadata: %+v", res.Actionable[2])
	}
	// Rich readable text reaches digest generation.
	digest := BuildDigest("测试会话", false, res.Actionable)
	if digest == "" {
		t.Fatal("digest empty for actionable appmsg messages")
	}
	for _, want := range []string{
		"回复 王工「明天下午三点前提交项目报告」：好的，收到",
		"[文件] 项目方案.pdf",
		"[链接] 技术文章 — 深入理解 Go",
		"[小程序] 示例 — 点餐",
		"[合并转发] 群聊记录: 明天开会",
	} {
		if !strings.Contains(digest, want) {
			t.Errorf("digest missing %q:\n%s", want, digest)
		}
	}
}
