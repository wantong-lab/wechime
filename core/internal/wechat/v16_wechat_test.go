package wechat

import (
	"context"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestV16MergeSelfAliasesPriorityAndCap(t *testing.T) {
	configured := []string{" 配置A ", "皖桐", "配置A", "wxid_raw_secret", "我", "gh_official", "配置B", "\x00控制\x07字符"}
	derived := []string{"皖桐-群名片", "皖桐", "我的备注", "昵称X", "备注Y", "Extra1", "Extra2", "Extra3", "Extra4"}
	got := MergeSelfAliases(configured, derived)
	if len(got) > MaxSelfAliases {
		t.Fatalf("merged aliases = %v, exceeds cap %d", got, MaxSelfAliases)
	}
	if len(got) != MaxSelfAliases {
		t.Fatalf("merged aliases len = %d, want %d: %v", len(got), MaxSelfAliases, got)
	}
	wantPrefix := []string{"配置A", "皖桐", "配置B", "控制字符", "皖桐-群名片", "我的备注", "昵称X", "备注Y"}
	for i, want := range wantPrefix {
		if got[i] != want {
			t.Fatalf("merged alias[%d] = %q, want %q (all=%v)", i, got[i], want, got)
		}
	}
	for _, a := range got {
		lower := strings.ToLower(a)
		if a == "我" || strings.HasPrefix(lower, "wxid_") || strings.HasPrefix(lower, "gh_") {
			t.Fatalf("raw/generic alias leaked: %v", got)
		}
	}
	// Dedup is case-insensitive preserving first occurrence.
	got = MergeSelfAliases([]string{"Alice", "alice", "ALICE"}, []string{"ALICE"})
	if len(got) != 1 || got[0] != "Alice" {
		t.Fatalf("case-insensitive dedupe failed: %v", got)
	}
}

func TestV16ReaderMentionFactsQuoteAtAllAndAliases(t *testing.T) {
	base := int64(1798060000)
	const selfWxid = "wxid_self_v16"
	quoteReferAll := `<msg><appmsg><title>通知取消</title><type>57</type>` +
		`<refermsg><displayname>王工</displayname><content>@所有人 明天下午三点前提交报告</content></refermsg>` +
		`</appmsg></msg>`
	quoteReplyAll := `<msg><appmsg><title>@所有人 明天开会</title><type>57</type>` +
		`<refermsg><displayname>王工</displayname><content>旧内容</content></refermsg>` +
		`</appmsg></msg>`
	forwardAll := `<msg><appmsg><title>@所有人 转发提醒</title><des>请查看</des><type>19</type></appmsg></msg>`
	fileAll := `<msg><appmsg><title>@所有人 通知.pdf</title><type>6</type></appmsg></msg>`
	contacts := []testutil.Contact{
		{Username: selfWxid, Remark: "我的备注", NickName: "皖桐"},
		{Username: testGroup, Remark: "项目群"},
		{Username: "wxid_zhang", Remark: "张三"},
	}
	for i := 0; i < 7; i++ {
		contacts = append(contacts, testutil.Contact{Username: "wxid_p" + string(rune('a'+i)), Remark: "成员" + string(rune('A'+i))})
	}
	opts := testutil.SyntheticAccountOptions{
		Wxid:     selfWxid,
		Contacts: contacts,
		ChatRooms: []testutil.ChatRoomRow{
			{Username: testGroup, Owner: selfWxid, ExtBuffer: protoRoomData(
				[2]string{selfWxid, "皖桐-群名片"},
			)},
		},
		Messages: []testutil.MessageRow{
			// 1: unresolved stranger wxid only -> HasOtherMention, empty AtOthers.
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "wxid_zhang:\n请处理这份材料",
				Source: `<msgsource><atuserlist>wxid_unknown_stranger_99</atuserlist></msgsource>`},
			// 2: 8th mention is self (past 6-name display cap) -> AtSelf + HasOtherMention.
			{Talker: testGroup, Seq: 2, Time: base + 1, Type: 1, Content: "wxid_zhang:\n请第八位确认",
				Source: `<msgsource><atuserlist>wxid_pa,wxid_pb,wxid_pc,wxid_pd,wxid_pe,wxid_pf,wxid_pg,` + selfWxid + `</atuserlist></msgsource>`},
			// 3: metadata @all.
			{Talker: testGroup, Seq: 3, Time: base + 2, Type: 1, Content: "wxid_zhang:\n全体注意",
				Source: `<msgsource><atuserlist>announcement@all</atuserlist></msgsource>`},
			// 4: authored text @所有人.
			{Talker: testGroup, Seq: 4, Time: base + 3, Type: 1, Content: "wxid_zhang:\n@所有人 下午开会"},
			// 5: quote reply whose ReferContent has @所有人, reply says 通知取消.
			{Talker: testGroup, Seq: 5, Time: base + 4, Type: appMsgLocalType(57), Content: "wxid_zhang:\n" + quoteReferAll},
			// 6: quote reply whose authored title has @所有人.
			{Talker: testGroup, Seq: 6, Time: base + 5, Type: appMsgLocalType(57), Content: "wxid_zhang:\n" + quoteReplyAll},
			// 7: forwarded card title has @所有人 (not authored text).
			{Talker: testGroup, Seq: 7, Time: base + 6, Type: appMsgLocalType(19), Content: "wxid_zhang:\n" + forwardAll},
			// 8: file name has @所有人 (attachment, not authored text).
			{Talker: testGroup, Seq: 8, Time: base + 7, Type: appMsgLocalType(6), Content: "wxid_zhang:\n" + fileAll},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := svc.NewReader(acc.Wxid)
	msgs, err := r.GetMessages(ctx, testGroup, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 8 {
		t.Fatalf("messages = %d, want 8", len(msgs))
	}
	bySeq := map[int64]Message{}
	for _, m := range msgs {
		bySeq[m.Seq] = m
	}
	m1 := bySeq[1]
	if !m1.HasOtherMention || m1.AtOthers != "" || m1.AtSelf || m1.AtAll || m1.AtAllMeta || m1.AtAllText {
		t.Errorf("seq1 facts = %+v", m1)
	}
	m2 := bySeq[2]
	if !m2.AtSelf || !m2.HasOtherMention || m2.AtAll || m2.AtAllMeta || m2.AtAllText {
		t.Errorf("seq2 facts = self:%v other:%v all:%v meta:%v text:%v", m2.AtSelf, m2.HasOtherMention, m2.AtAll, m2.AtAllMeta, m2.AtAllText)
	}
	if m2.AtOthers != "成员A、成员B、成员C、成员D、成员E、成员F" {
		t.Errorf("seq2 AtOthers = %q", m2.AtOthers)
	}
	m3 := bySeq[3]
	if !m3.AtAllMeta || !m3.AtAll || m3.AtAllText || m3.HasOtherMention || m3.AtSelf {
		t.Errorf("seq3 facts = %+v", m3)
	}
	m4 := bySeq[4]
	if !m4.AtAllText || !m4.AtAll || m4.AtAllMeta || m4.HasOtherMention {
		t.Errorf("seq4 facts = %+v", m4)
	}
	m5 := bySeq[5]
	if m5.Quote == nil || m5.AtAllMeta || m5.AtAllText || m5.AtAll {
		t.Errorf("seq5 quote refer @所有人 leaked: meta=%v text=%v all=%v content=%q", m5.AtAllMeta, m5.AtAllText, m5.AtAll, m5.Content)
	}
	m6 := bySeq[6]
	if !m6.AtAllText || !m6.AtAll || m6.AtAllMeta {
		t.Errorf("seq6 quote authored @所有人 not detected: %+v", m6)
	}
	m7 := bySeq[7]
	if m7.AtAllMeta || m7.AtAllText || m7.AtAll {
		t.Errorf("seq7 forwarded @所有人 leaked: %+v", m7)
	}
	m8 := bySeq[8]
	if m8.AtAllMeta || m8.AtAllText || m8.AtAll {
		t.Errorf("seq8 attachment @所有人 leaked: %+v", m8)
	}
	// Message must remain value-comparable with the new scalar fields.
	a := m1
	if a != m1 {
		t.Fatal("Message comparison failed")
	}
	a.HasOtherMention = false
	if a == m1 {
		t.Fatal("HasOtherMention must participate in value equality")
	}

	aliases := r.SelfAliases(ctx, testGroup)
	if len(aliases) != 3 || aliases[0] != "皖桐-群名片" || aliases[1] != "皖桐" || aliases[2] != "我的备注" {
		t.Fatalf("self aliases = %v", aliases)
	}
}

func TestV16ContextCrossShardTieBreaker(t *testing.T) {
	base := int64(1798070000)
	opts := testutil.SyntheticAccountOptions{
		Wxid:     "wxid_ctx_tie_v16",
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 1000}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 50, Time: base, Type: 1, Content: "分片四旧消息"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {{Talker: testFriend, Seq: 50, Time: base + 1000, Type: 1, Content: "分片五新消息"}},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	// sort_seq 50 exists in both shards; sourceTime selects the closest row.
	resNew, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 50, base+1000, 0, 0)
	if err != nil {
		t.Fatalf("GetContextAround new: %v", err)
	}
	if len(resNew.Messages) != 1 || resNew.Messages[0].Content != "分片五新消息" || !resNew.Messages[0].IsAnchor {
		t.Fatalf("closest-to-sourceTime row not chosen: %+v", resNew.Messages)
	}
	resOld, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 50, base, 0, 0)
	if err != nil {
		t.Fatalf("GetContextAround old: %v", err)
	}
	if len(resOld.Messages) != 1 || resOld.Messages[0].Content != "分片四旧消息" || !resOld.Messages[0].IsAnchor {
		t.Fatalf("closest-to-sourceTime old row not chosen: %+v", resOld.Messages)
	}
}
