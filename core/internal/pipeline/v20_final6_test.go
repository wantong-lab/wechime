package pipeline

import (
	"testing"

	"wx-todo-studio/core/internal/wechat"
)

func TestV20Final6MeetingBeforeAnchorKeepsClock(t *testing.T) {
	now, base := v20Now()
	loc := now.Location()
	for _, content := range []string{
		"明天9点开会前提交报告",
		"明天09:00开会前提交报告",
	} {
		t.Run(content, func(t *testing.T) {
			msg := wechat.Message{
				Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: content,
			}
			excerpt, ref := visibleDeadlineFromOriginal(msg, nil, loc, 80)
			if excerpt != "明天 09:00" {
				t.Fatalf("restored deadline phrase = %q, want 明天 09:00", excerpt)
			}
			lt := ParseLeadTime(excerpt, "", "", ref, now)
			if !lt.HasDeadline || lt.DeadlineTime != "09:00" {
				t.Fatalf("parsed lead time = %+v, want time 09:00", lt)
			}
		})
	}
}
