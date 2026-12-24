package wechat

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/testutil"
)

func contextTestAccountOptions() testutil.SyntheticAccountOptions {
	const base = int64(1798020000)
	const wxidABC = "wxid_abc"
	const wxidNick = "wxid_nick"
	secretHex := strings.Repeat("ab", 32)
	return testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
			{Username: testGroup, Remark: "架构评审群", NickName: "群昵称"},
			{Username: wxidABC, Remark: "王工", NickName: "王工昵称"},
			{Username: wxidNick, NickName: "昵称名"},
		},
		Messages: []testutil.MessageRow{
			// Private chat shard 4, interleaved chronologically with shard 5.
			{Talker: testFriend, Seq: 1, Time: base - 200, Type: 1, Content: "最早一条"},
			{Talker: testFriend, Seq: 2, Time: base - 100, Type: 1, Content: "前一条"},
			{Talker: testFriend, Seq: 3, Time: base, Type: 1, Content: "明天 18:00 前把接口联调文档发群里"},
			{Talker: testFriend, Seq: 4, Time: base + 60, Type: 1, Content: "我收到", IsSelf: true},
			{Talker: testFriend, Seq: 5, Time: base + 120, Type: 1, Content: "配 sk-live-secret12345678 key " + secretHex + " auth Bearer abcdef1234567890"},
			{Talker: testFriend, Seq: 6, Time: base + 180, Type: 1, Content: "再后一条"},
			// Group chat rows (sender split, source fallback, nickname fallback, self).
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: wxidABC + ":\n王工的回复"},
			{Talker: testGroup, Seq: 2, Time: base + 20, Type: 1, Content: "张三:\n不是联系人"},
			{Talker: testGroup, Seq: 3, Time: base + 40, Type: 1, Content: "来自来源", Source: wxidNick},
			{Talker: testGroup, Seq: 4, Time: base + 60, Type: 1, Content: "我说一句", IsSelf: true},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {
				{Talker: testFriend, Seq: 10, Time: base - 50, Type: 1, Content: "跨分片前一条"},
				{Talker: testFriend, Seq: 11, Time: base + 30, Type: 1, Content: "跨分片后一条"},
				{Talker: testFriend, Seq: 12, Time: base + 300, Type: 1, Content: "更后面"},
			},
		},
		Shard: 4,
	}
}

func contextMsgBySeq(msgs []ContextMessage) map[int64]ContextMessage {
	out := map[int64]ContextMessage{}
	for _, m := range msgs {
		out[m.Seq] = m
	}
	return out
}

func TestGetContextAroundMultiShardAnchorsAndScrubbing(t *testing.T) {
	const base = int64(1798020000)
	acc := buildAccount(t, contextTestAccountOptions())
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()

	// Before decryption, context is unavailable rather than an error crash.
	if _, err := svc.GetContextAround(ctx, "", testFriend, 3, 0, 5, 3); !errors.Is(err, ErrNotDecrypted) {
		t.Fatalf("expected ErrNotDecrypted before decrypt, got %v", err)
	}
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	// Anchor by exact seq across shards: seq 11 lives in message_5.db while
	// surrounding messages span message_4.db and message_5.db.
	res, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 11, 0, 2, 2)
	if err != nil {
		t.Fatalf("GetContextAround seq anchor: %v", err)
	}
	if res.Talker != testFriend || res.TalkerName != "小明" {
		t.Fatalf("talker metadata = %+v", res)
	}
	gotSeqs := make([]int64, 0, len(res.Messages))
	for _, m := range res.Messages {
		gotSeqs = append(gotSeqs, m.Seq)
	}
	wantSeqs := []int64{10, 3, 11, 4, 5}
	if len(gotSeqs) != len(wantSeqs) {
		t.Fatalf("seqs = %v, want %v", gotSeqs, wantSeqs)
	}
	for i := range wantSeqs {
		if gotSeqs[i] != wantSeqs[i] {
			t.Fatalf("seqs = %v, want %v", gotSeqs, wantSeqs)
		}
	}
	bySeq := contextMsgBySeq(res.Messages)
	anchor := bySeq[11]
	if !anchor.IsAnchor || anchor.Seq != 11 || anchor.Time != base+30 {
		t.Fatalf("anchor = %+v", anchor)
	}
	if anchor.Sender != testFriend || anchor.SenderName != "小明" || anchor.IsSelf {
		t.Fatalf("private sender resolution = %+v", anchor)
	}
	if anchor.TimeISO != time.Unix(base+30, 0).Format(time.RFC3339) {
		t.Fatalf("time_iso = %q", anchor.TimeISO)
	}
	if bySeq[3].IsAnchor || bySeq[10].IsAnchor || bySeq[4].IsAnchor || bySeq[5].IsAnchor {
		t.Fatalf("only anchor must be marked: %+v", res.Messages)
	}
	self := bySeq[4]
	if !self.IsSelf || self.Sender != "我" || self.SenderName != "我" {
		t.Fatalf("self message metadata = %+v", self)
	}

	// Secret tokens in message content are scrubbed before returning.
	secretMsg := bySeq[5]
	if strings.Contains(secretMsg.Content, "sk-live-secret12345678") ||
		strings.Contains(secretMsg.Content, strings.Repeat("ab", 32)) ||
		strings.Contains(secretMsg.Content, "abcdef1234567890") {
		t.Fatalf("secret leaked in context content: %q", secretMsg.Content)
	}
	for _, want := range []string{"sk-[REDACTED]", "[REDACTED]", "Bearer [REDACTED]"} {
		if !strings.Contains(secretMsg.Content, want) {
			t.Fatalf("scrubbed content %q missing %q", secretMsg.Content, want)
		}
	}

	// Fallback anchor by timestamp when SourceSeq is 0: nearest at or before.
	res2, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 0, base+100, 1, 1)
	if err != nil {
		t.Fatalf("GetContextAround time anchor: %v", err)
	}
	seqs2 := make([]int64, 0, len(res2.Messages))
	for _, m := range res2.Messages {
		seqs2 = append(seqs2, m.Seq)
	}
	// Nearest at/before base+100 is seq 4 (base+60); the preceding message is
	// seq 11 (base+30) from the other shard, followed by seq 5 (base+120).
	if len(seqs2) != 3 || seqs2[0] != 11 || seqs2[1] != 4 || seqs2[2] != 5 {
		t.Fatalf("time anchor seqs = %v, want [11 4 5]", seqs2)
	}
	if !res2.Messages[1].IsAnchor {
		t.Fatalf("time anchor not marked: %+v", res2.Messages)
	}

	// Unknown SourceSeq falls back to nearest at/before SourceTime.
	res3, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 999, base+180, 0, 0)
	if err != nil {
		t.Fatalf("GetContextAround seq fallback: %v", err)
	}
	if len(res3.Messages) != 1 || res3.Messages[0].Seq != 6 || !res3.Messages[0].IsAnchor {
		t.Fatalf("seq fallback result = %+v", res3.Messages)
	}

	// before/after are clamped to 0..20; negative values yield only anchor.
	resClamp, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 11, 0, -5, 100)
	if err != nil {
		t.Fatalf("clamped context: %v", err)
	}
	if len(resClamp.Messages) != 5 { // before 0, after clamped to 20 (4 available after seq 11 + anchor)
		t.Fatalf("clamped context len = %d: %+v", len(resClamp.Messages), resClamp.Messages)
	}
	if !resClamp.Messages[0].IsAnchor || resClamp.Messages[0].Seq != 11 {
		t.Fatalf("clamped first = %+v", resClamp.Messages[0])
	}
	resZero, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 11, 0, -1, -1)
	if err != nil || len(resZero.Messages) != 1 || !resZero.Messages[0].IsAnchor {
		t.Fatalf("negative window should return anchor only: %+v %v", resZero, err)
	}
}

func TestGetContextAroundGroupSenderNamesAndMissingData(t *testing.T) {
	acc := buildAccount(t, contextTestAccountOptions())
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	res, err := svc.GetContextAround(ctx, acc.Wxid, testGroup, 2, 0, 1, 2)
	if err != nil {
		t.Fatalf("group context: %v", err)
	}
	if res.TalkerName != "架构评审群" {
		t.Fatalf("group talker name = %q", res.TalkerName)
	}
	if len(res.Messages) != 4 {
		t.Fatalf("group context len = %d: %+v", len(res.Messages), res.Messages)
	}
	bySeq := contextMsgBySeq(res.Messages)
	if m := bySeq[1]; m.Sender != "wxid_abc" || m.SenderName != "王工" || m.IsAnchor {
		t.Fatalf("group sender split/contact remark = %+v", m)
	}
	if m := bySeq[2]; m.Sender != "张三" || m.SenderName != "张三" || !m.IsAnchor {
		t.Fatalf("group unknown sender = %+v", m)
	}
	if m := bySeq[3]; m.Sender != "wxid_nick" || m.SenderName != "昵称名" {
		t.Fatalf("group nickname fallback = %+v", m)
	}
	if m := bySeq[4]; !m.IsSelf || m.Sender != "我" || m.SenderName != "我" {
		t.Fatalf("group self = %+v", m)
	}

	// Empty talker is invalid; unknown talker with decrypted DBs returns empty
	// context (still available) instead of an error.
	if _, err := svc.GetContextAround(ctx, acc.Wxid, "   ", 0, 0, 5, 3); !errors.Is(err, ErrInvalidTalker) {
		t.Fatalf("empty talker err = %v", err)
	}
	empty, err := svc.GetContextAround(ctx, acc.Wxid, "wxid_no_messages", 0, 0, 5, 3)
	if err != nil {
		t.Fatalf("unknown talker context: %v", err)
	}
	if empty.Talker != "wxid_no_messages" || empty.TalkerName != "wxid_no_messages" || len(empty.Messages) != 0 {
		t.Fatalf("unknown talker result = %+v", empty)
	}
	if empty.Messages == nil {
		t.Fatal("messages should be an empty slice, not nil")
	}
}
