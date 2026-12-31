package pipeline

import (
	"testing"

	"wx-todo-studio/core/internal/wechat"
)

func TestV20Final5ChineseClockSkipsNonDeadlineAndContinues(t *testing.T) {
	now, base := v20Now()
	loc := now.Location()
	for _, tc := range []struct {
		name       string
		content    string
		wantPhrase string
		wantTime   string
	}{
		{
			name:       "skip_chinese_publish_clock_use_explicit_deadline_clock",
			content:    "明天 9点发布，18:00 前提交报告",
			wantPhrase: "明天 18:00",
			wantTime:   "18:00",
		},
		{
			name:       "skip_chinese_meeting_clock_use_later_chinese_clock",
			content:    "明天 9点开会，15点前提交报告",
			wantPhrase: "明天 15:00",
			wantTime:   "15:00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := wechat.Message{
				Seq: 1, Time: base, Type: 1, IsSelf: true, Sender: "wxid_self", SenderName: "我", Content: tc.content,
			}
			excerpt, ref := visibleDeadlineFromOriginal(msg, nil, loc, 80)
			if excerpt != tc.wantPhrase {
				t.Fatalf("restored deadline phrase = %q, want %q", excerpt, tc.wantPhrase)
			}
			lt := ParseLeadTime(excerpt, "", "", ref, now)
			if !lt.HasDeadline || lt.DeadlineTime != tc.wantTime {
				t.Fatalf("parsed lead time = %+v, want time %s", lt, tc.wantTime)
			}
		})
	}
}
