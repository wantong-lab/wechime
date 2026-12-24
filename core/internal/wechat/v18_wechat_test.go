package wechat

import (
	"context"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestV18GetMessagesBeforeWatermarkSmallSortSeqCompoundBound(t *testing.T) {
	base := int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "联系人甲"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 1}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base - 20, Content: "旧一"},
			{Talker: testFriend, Seq: 2, Time: base - 20, Content: "旧二"},
			{Talker: testFriend, Seq: 3, Time: base - 20, Content: "保留一"},
			{Talker: testFriend, Seq: 4, Time: base, Content: "同秒保留"},
			{Talker: testFriend, Seq: 5, Time: base, Content: "同秒过大"},
			{Talker: testFriend, Seq: 6, Time: base + 1, Content: "更新消息"},
			{Talker: testFriend, Seq: 7, Time: base - 1000, Content: "太旧"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	got, err := svc.GetMessagesBeforeWatermark(ctx, acc.Wxid, testFriend, base, 4, base-100, 2)
	if err != nil {
		t.Fatalf("GetMessagesBeforeWatermark: %v", err)
	}
	if len(got) != 2 || got[0].Seq != 3 || got[1].Seq != 4 || got[0].Content != "保留一" || got[1].Content != "同秒保留" {
		t.Fatalf("trailing bounded pre-watermark = %+v", got)
	}
	// Limit 10 returns all rows within [minTS, (base,4)] ascending.
	got, err = svc.GetMessagesBeforeWatermark(ctx, acc.Wxid, testFriend, base, 4, base-100, 10)
	if err != nil {
		t.Fatalf("GetMessagesBeforeWatermark full: %v", err)
	}
	if len(got) != 4 || got[0].Seq != 1 || got[1].Seq != 2 || got[2].Seq != 3 || got[3].Seq != 4 {
		t.Fatalf("exact compound bound result = %+v", got)
	}
	// Non-positive wmTS or limit yields empty without reading.
	if empty, err := svc.GetMessagesBeforeWatermark(ctx, acc.Wxid, testFriend, 0, 4, base-100, 10); err != nil || len(empty) != 0 {
		t.Fatalf("wmTS=0 result = %+v err=%v", empty, err)
	}
	if empty, err := svc.GetMessagesBeforeWatermark(ctx, acc.Wxid, testFriend, base, 4, base-100, 0); err != nil || len(empty) != 0 {
		t.Fatalf("limit=0 result = %+v err=%v", empty, err)
	}
}

func TestV18GetMessagesBeforeWatermarkEpochMillisCompoundBound(t *testing.T) {
	base := int64(1798020000)
	mk := func(sec, ms int64) int64 { return sec*1000 + ms }
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "联系人甲"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 1}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: mk(base-10, 500), Time: base - 10, Content: "太早"},
			{Talker: testFriend, Seq: mk(base-5, 100), Time: base - 5, Content: "下界内"},
			{Talker: testFriend, Seq: mk(base, 200), Time: base, Content: "同秒较早"},
			{Talker: testFriend, Seq: mk(base, 500), Time: base, Content: "水位命中"},
			{Talker: testFriend, Seq: mk(base, 900), Time: base, Content: "同秒较晚"},
			{Talker: testFriend, Seq: mk(base+1, 100), Time: base + 1, Content: "水位之后"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	wmSeq := mk(base, 500)
	got, err := svc.GetMessagesBeforeWatermark(ctx, acc.Wxid, testFriend, base, wmSeq, base-5, 10)
	if err != nil {
		t.Fatalf("epoch pre-watermark: %v", err)
	}
	if len(got) != 3 || got[0].Seq != mk(base-5, 100) || got[1].Seq != mk(base, 200) || got[2].Seq != mk(base, 500) {
		t.Fatalf("epoch compound result = %+v", got)
	}
	got, err = svc.GetMessagesBeforeWatermark(ctx, acc.Wxid, testFriend, base, wmSeq, base-5, 2)
	if err != nil {
		t.Fatalf("epoch pre-watermark limit: %v", err)
	}
	if len(got) != 2 || got[0].Seq != mk(base, 200) || got[1].Seq != mk(base, 500) {
		t.Fatalf("epoch trailing limit = %+v", got)
	}
}
