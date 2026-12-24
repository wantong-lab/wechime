package wechat

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"wx-todo-studio/core/internal/testutil"
)

func TestResolveGroupMemberNamePriorityAndChatAPI(t *testing.T) {
	const (
		wxidRemark         = "wxid_remark"
		wxidNick           = "wxid_nick"
		wxidRoom           = "wxid_room"
		wxidNickOnly       = "wxid_nick_only"
		wxidStrangerRemark = "wxid_stranger_remark"
		wxidStrangerNick   = "wxid_stranger_nick"
		wxidRaw            = "wxid_raw_no_meta"
	)
	base := int64(1798020000)
	roomData := protoRoomData(
		[2]string{wxidRemark, "群名片A"},
		[2]string{wxidNick, "群名片B"},
		[2]string{wxidRoom, "群名片C"},
		[2]string{wxidStrangerRemark, ""},
		[2]string{wxidRaw, ""},
	)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
			{Username: testGroup, Remark: "架构评审群", NickName: "群昵称"},
			{Username: wxidRemark, Remark: "备注名", NickName: "昵称A"},
			{Username: wxidNick, NickName: "昵称B"},
			{Username: wxidRoom},
			{Username: wxidNickOnly, NickName: "仅昵称"},
		},
		ChatRooms: []testutil.ChatRoomRow{
			{Username: testGroup, Owner: wxidRemark, ExtBuffer: roomData},
		},
		Strangers: []testutil.StrangerRow{
			{Username: wxidStrangerRemark, Remark: "陌生备注", NickName: "陌生昵称"},
			{Username: wxidStrangerNick, NickName: "陌生昵称2"},
		},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: wxidRemark + ":\n明天上午开会，会议讨论"},
			{Talker: testGroup, Seq: 2, Time: base + 10, Type: 1, Content: wxidNick + ":\n收到会议材料"},
			{Talker: testGroup, Seq: 3, Time: base + 20, Type: 1, Content: "张三:\n非联系人"},
			{Talker: testGroup, Seq: 4, Time: base + 30, Type: 1, Content: wxidStrangerRemark + ":\n陌生备注消息"},
			{Talker: testGroup, Seq: 5, Time: base + 40, Type: 1, Content: wxidStrangerNick + ":\n陌生昵称消息"},
			{Talker: testGroup, Seq: 6, Time: base + 50, Type: 1, Content: wxidRaw + ":\n原始 wxid 消息"},
			{Talker: testGroup, Seq: 7, Time: base + 60, Type: 1, Content: "我说一句", IsSelf: true},
			{Talker: testFriend, Seq: 1, Time: base + 20, Type: 1, Content: "私下消息"},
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

	cases := []struct {
		member string
		want   string
	}{
		{wxidRemark, "备注名"},          // 1. contact.remark wins over room card
		{wxidRoom, "群名片C"},           // 2. chat_room displayName over empty contact
		{wxidNick, "群名片B"},           // 2. chat_room displayName wins over contact.nick_name
		{wxidNickOnly, "仅昵称"},        // 3. contact.nick_name when no room card
		{wxidStrangerRemark, "陌生备注"}, // 4. stranger.remark
		{wxidStrangerNick, "陌生昵称2"},  // 4. stranger.nick_name
		{wxidRaw, wxidRaw},           // 5. raw wxid fallback
		{"", ""},
	}
	for _, tc := range cases {
		if got := r.ResolveGroupMemberName(ctx, testGroup, tc.member); got != tc.want {
			t.Errorf("ResolveGroupMemberName(%q) = %q, want %q", tc.member, got, tc.want)
		}
	}
	// Repeated calls are cached and deterministic.
	if got := r.ResolveGroupMemberName(ctx, testGroup, wxidRemark); got != "备注名" {
		t.Fatalf("cached resolution = %q", got)
	}

	msgs, err := r.GetMessages(ctx, testGroup, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages group: %v", err)
	}
	if len(msgs) != 7 {
		t.Fatalf("group messages = %d", len(msgs))
	}
	wantNames := []string{"备注名", "群名片B", "张三", "陌生备注", "陌生昵称2", wxidRaw, "我"}
	for i, want := range wantNames {
		if msgs[i].SenderName != want {
			t.Errorf("message seq %d sender_name = %q, want %q", msgs[i].Seq, msgs[i].SenderName, want)
		}
	}
	if msgs[0].Sender != wxidRemark || msgs[6].Sender != "我" || !msgs[6].IsSelf {
		t.Fatalf("raw sender identity changed: %+v %+v", msgs[0], msgs[6])
	}

	res, err := r.GetContextAround(ctx, testGroup, 1, 0, 0, 2)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	if res.Messages[0].SenderName != "备注名" || res.Messages[1].SenderName != "群名片B" || res.Messages[2].SenderName != "张三" {
		t.Fatalf("context sender names = %+v", res.Messages)
	}

	// Chat search resolves display-name talker filters and group nicknames, and
	// scrubs secrets from returned content.
	hits, err := r.SearchMessages(ctx, ChatSearchQuery{Q: "会议", Talkers: []string{"架构评审群"}, Limit: 10})
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if len(hits.Results) != 2 || hits.Results[0].Seq != 2 || hits.Results[1].Seq != 1 {
		t.Fatalf("search hits = %+v", hits)
	}
	if hits.Results[0].Talker != testGroup || hits.Results[0].TalkerName != "架构评审群" || !hits.Results[0].IsGroup {
		t.Fatalf("search talker metadata = %+v", hits.Results[0])
	}
	if hits.Results[0].SenderName != "群名片B" || hits.Results[1].SenderName != "备注名" {
		t.Fatalf("search sender names = %q %q", hits.Results[0].SenderName, hits.Results[1].SenderName)
	}
	if hits.TotalMatched != 2 || hits.Truncated {
		t.Fatalf("search totals = %+v", hits)
	}

	// Sender filter by resolved display name and by raw wxid.
	byName, err := r.SearchMessages(ctx, ChatSearchQuery{Q: "会议", Talkers: []string{testGroup}, Sender: "群名片B", Limit: 10})
	if err != nil || len(byName.Results) != 1 || byName.Results[0].Seq != 2 {
		t.Fatalf("sender display filter = %+v %v", byName, err)
	}
	byWxid, err := r.SearchMessages(ctx, ChatSearchQuery{Q: "开会", Talkers: []string{testGroup}, Sender: wxidRemark, Limit: 10})
	if err != nil || len(byWxid.Results) != 1 || byWxid.Results[0].Seq != 1 {
		t.Fatalf("sender wxid filter = %+v %v", byWxid, err)
	}

	// History anchor mode uses group nickname resolution and marks the anchor.
	hist, err := r.GetChatHistory(ctx, testGroup, ChatHistoryOptions{
		HasAnchor: true, AnchorSeq: 2, Before: 1, After: 1,
	})
	if err != nil {
		t.Fatalf("GetChatHistory anchor: %v", err)
	}
	if len(hist.Messages) != 3 || hist.Messages[0].Seq != 1 || !hist.Messages[1].IsAnchor || hist.Messages[1].Seq != 2 || hist.Messages[2].Seq != 3 {
		t.Fatalf("anchor history = %+v", hist.Messages)
	}
	if hist.Messages[0].SenderName != "备注名" || hist.TalkerName != "架构评审群" || !hist.IsGroup {
		t.Fatalf("anchor history metadata = %+v", hist)
	}

	// History range mode returns chronological messages.
	rangeHist, err := r.GetChatHistory(ctx, testGroup, ChatHistoryOptions{
		StartTime: base, EndTime: base + 20, Limit: 10, Latest: false,
	})
	if err != nil || len(rangeHist.Messages) != 3 || rangeHist.Messages[0].Seq != 1 || rangeHist.Messages[2].Seq != 3 {
		t.Fatalf("range history = %+v %v", rangeHist, err)
	}
	for _, m := range rangeHist.Messages {
		if m.IsAnchor {
			t.Fatalf("range history message unexpectedly marked anchor: %+v", m)
		}
	}

	// Contacts query exposes groups, member counts and resolved member names.
	contacts, err := r.ListContacts(ctx, ContactsQuery{Type: "group", IncludeMembers: true, Limit: 10})
	if err != nil {
		t.Fatalf("ListContacts: %v", err)
	}
	if len(contacts) != 1 {
		t.Fatalf("group contacts = %+v", contacts)
	}
	group := contacts[0]
	if group.Username != testGroup || group.DisplayName != "架构评审群" || !group.IsGroup {
		t.Fatalf("group contact = %+v", group)
	}
	if group.MemberCount != 5 || len(group.Members) != 5 {
		t.Fatalf("group member count = %d members=%+v", group.MemberCount, group.Members)
	}
	memberNames := map[string]string{}
	for _, m := range group.Members {
		memberNames[m.Username] = m.DisplayName
	}
	if memberNames[wxidRemark] != "备注名" || memberNames[wxidNick] != "群名片B" ||
		memberNames[wxidRoom] != "群名片C" || memberNames[wxidStrangerRemark] != "陌生备注" ||
		memberNames[wxidRaw] != wxidRaw {
		t.Fatalf("group member names = %v", memberNames)
	}
	// Without include_members, members is an empty array and count still present.
	noMembers, err := r.ListContacts(ctx, ContactsQuery{Type: "group", Limit: 10})
	if err != nil || len(noMembers) != 1 || len(noMembers[0].Members) != 0 || noMembers[0].MemberCount != 5 {
		t.Fatalf("group contacts without members = %+v %v", noMembers, err)
	}
	// type=contact excludes groups; q filters by display/remark/nickname.
	contactsOnly, err := r.ListContacts(ctx, ContactsQuery{Type: "contact", Q: "小明", Limit: 10})
	if err != nil || len(contactsOnly) != 1 || contactsOnly[0].Username != testFriend {
		t.Fatalf("contact filter = %+v %v", contactsOnly, err)
	}
}

func TestGetMessagesShardTimeRangePruning(t *testing.T) {
	base := int64(1798020000)
	_ = base
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: 100, Content: "旧消息"},
			{Talker: testFriend, Seq: 2, Time: 1200, Content: "窗口内"},
			{Talker: testFriend, Seq: 5, Time: 1550, Content: "水位后"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {{Talker: testFriend, Seq: 3, Time: 2200, Content: "后分片"}},
			6: {{Talker: testFriend, Seq: 4, Time: 3000, Content: "未知分片"}},
		},
		Shard:           4,
		ShardTimestamps: map[int]int64{4: 1000, 5: 2000}, // shard 6 has no TimeStamp table
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	// EndTime=500: shard 4 has a message at time 100, but its TimeStamp is 1000
	// so the shard is pruned; shard 5 starts at 2000 (pruned); shard 6 has an
	// unknown TimeStamp and is always scanned (its 3000 message is out of range).
	got, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{EndTime: 500})
	if err != nil {
		t.Fatalf("GetMessages end only: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("pruned query returned %+v", got)
	}

	// StartTime=1100 EndTime=1300: only shard 4's window overlaps; seq 2 returned.
	got, err = svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{StartTime: 1100, EndTime: 1300})
	if err != nil || len(got) != 1 || got[0].Seq != 2 {
		t.Fatalf("window query = %+v %v", got, err)
	}

	// StartTime=2500 EndTime=3100: shard 4 window ends at 2000 (skipped);
	// shard 6 unknown is always included -> seq 4.
	got, err = svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{StartTime: 2500, EndTime: 3100})
	if err != nil || len(got) != 1 || got[0].Seq != 4 {
		t.Fatalf("late window query = %+v %v", got, err)
	}

	// Watermark-aware pruning: same-second higher-seq message at 1550 returned.
	got, err = svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{WatermarkTS: 1500, WatermarkSeq: 1, EndTime: 1600})
	if err != nil || len(got) != 1 || got[0].Seq != 5 {
		t.Fatalf("watermark query = %+v %v", got, err)
	}

	// SearchMessages uses the same shard pruning path.
	res, err := svc.SearchMessages(ctx, acc.Wxid, ChatSearchQuery{Q: "旧消息", EndTime: 500})
	if err != nil || len(res.Results) != 0 {
		t.Fatalf("search pruned = %+v %v", res, err)
	}
}

func TestReaderResolveTalkerDisplayNames(t *testing.T) {
	now := time.Now().Add(-time.Hour).Unix()
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
			{Username: testGroup, Remark: "项目群"},
		},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: now, Content: "你好"},
			{Talker: testGroup, Seq: 1, Time: now + 1, Content: "张三:\n大家好"},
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
	if id, name, isGroup := r.ResolveTalker(ctx, "小明"); id != testFriend || name != "小明" || isGroup {
		t.Fatalf("resolve remark = %q %q %v", id, name, isGroup)
	}
	if id, name, isGroup := r.ResolveTalker(ctx, "项目群"); id != testGroup || name != "项目群" || !isGroup {
		t.Fatalf("resolve group = %q %q %v", id, name, isGroup)
	}
	if id, _, _ := r.ResolveTalker(ctx, testFriend); id != testFriend {
		t.Fatalf("resolve wxid = %q", id)
	}
	if id, name, _ := r.ResolveTalker(ctx, "不存在的会话"); id != "不存在的会话" || name != "不存在的会话" {
		t.Fatalf("resolve fallback = %q %q", id, name)
	}
	if _, err := svc.GetChatHistory(ctx, acc.Wxid, "小明", ChatHistoryOptions{HasAnchor: true, AnchorSeq: 1, Before: 0, After: 0}); err != nil {
		t.Fatalf("service history by display name: %v", err)
	}
	hist, err := svc.GetChatHistory(ctx, acc.Wxid, "项目群", ChatHistoryOptions{HasAnchor: true, AnchorSeq: 1, Before: 0, After: 0})
	if err != nil || hist.Talker != testGroup || hist.TalkerName != "项目群" || !hist.IsGroup {
		t.Fatalf("service history group = %+v %v", hist, err)
	}
}

func TestServiceContactCacheReuseAndInvalidation(t *testing.T) {
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
			{Username: testGroup, NickName: "项目群"},
		},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: 1798020000, Content: "你好"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	root := filepath.Join(decRoot, acc.Wxid)
	r1, _, err := svc.ReaderFor(acc.Wxid)
	if err != nil {
		t.Fatalf("ReaderFor: %v", err)
	}
	if !r1.cacheLoaded {
		t.Fatal("contact cache not attached on first reader")
	}
	if got := r1.ResolveSenderDisplayName(ctx, testFriend, testFriend); got != "小明" {
		t.Fatalf("friend display before update = %q", got)
	}
	if got := r1.ResolveGroupMemberName(ctx, "", testGroup); got != "项目群" {
		t.Fatalf("group nickname before update = %q", got)
	}

	svc.contactCacheMu.RLock()
	snap1 := svc.contactCache[root]
	svc.contactCacheMu.RUnlock()
	if snap1 == nil {
		t.Fatal("service contact cache entry missing")
	}
	if snap1.root != root || snap1.size <= 0 || snap1.mtimeNS <= 0 {
		t.Fatalf("unexpected snapshot metadata: %+v", snap1)
	}
	if snap1.contacts[testFriend].display != "小明" || snap1.contacts[testGroup].nickname != "项目群" {
		t.Fatalf("snapshot maps wrong: %+v", snap1.contacts)
	}

	// Same (size, mtime) signature must reuse the cached snapshot.
	r2, _, err := svc.ReaderFor(acc.Wxid)
	if err != nil {
		t.Fatalf("ReaderFor second: %v", err)
	}
	if !r2.cacheLoaded {
		t.Fatal("second reader did not attach cached snapshot")
	}
	svc.contactCacheMu.RLock()
	snap2 := svc.contactCache[root]
	svc.contactCacheMu.RUnlock()
	if snap2 != snap1 {
		t.Fatal("contact snapshot reloaded although (size, mtime) unchanged")
	}
	if got := r2.ResolveSenderDisplayName(ctx, testFriend, testFriend); got != "小明" {
		t.Fatalf("second reader display = %q", got)
	}

	// Update contact.db (new nickname + mtime): next reader must reload.
	plainContact := filepath.Join(root, "contact", "contact.db")
	db, err := sql.Open("sqlite", plainContact)
	if err != nil {
		t.Fatalf("open plaintext contact.db: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE contact SET nick_name = ? WHERE username = ?`, "项目群新版", testGroup); err != nil {
		_ = db.Close()
		t.Fatalf("update contact nickname: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close updated contact.db: %v", err)
	}
	fi, err := os.Stat(plainContact)
	if err != nil {
		t.Fatalf("stat updated contact.db: %v", err)
	}
	bumped := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(plainContact, bumped, bumped); err != nil {
		t.Fatalf("bump contact.db mtime: %v", err)
	}

	r3, _, err := svc.ReaderFor(acc.Wxid)
	if err != nil {
		t.Fatalf("ReaderFor after update: %v", err)
	}
	if !r3.cacheLoaded {
		t.Fatal("updated reader missing cache snapshot")
	}
	if got := r3.ResolveGroupMemberName(ctx, "", testGroup); got != "项目群新版" {
		t.Fatalf("group nickname after update = %q", got)
	}
	// Previously issued readers keep their immutable snapshot.
	if got := r1.ResolveGroupMemberName(ctx, "", testGroup); got != "项目群" {
		t.Fatalf("old reader snapshot mutated: %q", got)
	}
	svc.contactCacheMu.RLock()
	snap3 := svc.contactCache[root]
	svc.contactCacheMu.RUnlock()
	if snap3 == nil || snap3 == snap1 {
		t.Fatal("contact snapshot not invalidated after contact.db update")
	}
	if snap3.mtimeNS != bumped.UnixNano() {
		t.Fatalf("snapshot mtime = %d, want %d", snap3.mtimeNS, bumped.UnixNano())
	}

	// Missing contact.db must not serve stale cached data.
	if err := os.Remove(plainContact); err != nil {
		t.Fatalf("remove contact.db: %v", err)
	}
	r4, _, err := svc.ReaderFor(acc.Wxid)
	if err != nil {
		t.Fatalf("ReaderFor after removal: %v", err)
	}
	if r4.cacheLoaded {
		t.Fatal("missing contact.db unexpectedly attached a cached snapshot")
	}
	if got := r4.ResolveGroupMemberName(ctx, "", testGroup); got != testGroup {
		t.Fatalf("missing contact.db resolution = %q, want raw id", got)
	}
	svc.contactCacheMu.RLock()
	snap4 := svc.contactCache[root]
	svc.contactCacheMu.RUnlock()
	if snap4 != nil {
		t.Fatalf("stale snapshot cached after contact.db removal: %+v", snap4)
	}
}

func TestSearchMessagesSQLPushdownAndCancellation(t *testing.T) {
	base := int64(1798020000)
	attachmentXML := `<msg><appmsg><title>年度审计报告.pdf</title><type>6</type>` +
		`<appattach><fileext>pdf</fileext><totallen>2048</totallen></appattach></appmsg></msg>`
	quoteXML := `<msg><appmsg><title>收到，马上处理</title><type>57</type>` +
		`<refermsg><type>1</type><displayname>王工</displayname>` +
		`<content>合同条款需要重新审核</content></refermsg></appmsg></msg>`
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
		},
		Sessions: []testutil.SessionRow{
			{Username: testFriend, LastTimestamp: base + 90},
		},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base + 10, Type: 1, Content: "请检查 waf 规则"},
			{Talker: testFriend, Seq: 2, Time: base + 20, Type: 1, Content: "明天开会讨论方案"},
			{Talker: testFriend, Seq: 3, Time: base + 30, Type: 1, CompressContent: "压缩会议纪要"},
			{Talker: testFriend, Seq: 4, Time: base + 40, Type: 1, CompressContent: "无关压缩内容"},
			{Talker: testFriend, Seq: 5, Time: base + 50, Type: 49, Content: attachmentXML},
			{Talker: testFriend, Seq: 6, Time: base + 60, Type: 49, Content: quoteXML},
			{Talker: testFriend, Seq: 7, Time: base + 70, Type: 1, Content: "普通消息不含关键词"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {{Talker: testFriend, Seq: 8, Time: base + 80, Type: 1, Content: "第二个分片的 WAF 验证"}},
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

	search := func(q string) *ChatSearchResult {
		t.Helper()
		res, err := r.SearchMessages(ctx, ChatSearchQuery{Q: q, Limit: 10})
		if err != nil {
			t.Fatalf("SearchMessages(%q): %v", q, err)
		}
		return res
	}

	// ASCII case-insensitive + multi-shard plaintext.
	res := search("WAF")
	if res.TotalMatched != 2 || len(res.Results) != 2 {
		t.Fatalf("WAF search = %+v", res)
	}
	if res.Results[0].Seq != 8 || res.Results[1].Seq != 1 {
		t.Fatalf("WAF hit order = %+v", res.Results)
	}
	if !strings.Contains(res.Results[0].Content, "WAF") || !strings.Contains(res.Results[1].Content, "waf") {
		t.Fatalf("WAF contents = %q / %q", res.Results[0].Content, res.Results[1].Content)
	}

	// Chinese UTF-8 plaintext.
	res = search("开会")
	if res.TotalMatched != 1 || len(res.Results) != 1 || res.Results[0].Seq != 2 {
		t.Fatalf("Chinese search = %+v", res)
	}

	// zstd compress_content: matching row decoded losslessly, non-matching compressed row filtered in Go.
	res = search("会议")
	if res.TotalMatched != 1 || len(res.Results) != 1 || res.Results[0].Seq != 3 {
		t.Fatalf("compressed search = %+v", res)
	}
	if res.Results[0].Content != "压缩会议纪要" {
		t.Fatalf("compressed content = %q", res.Results[0].Content)
	}

	// local_type=49 attachment filename & quote text.
	res = search("审计报告")
	if res.TotalMatched != 1 || len(res.Results) != 1 || res.Results[0].Seq != 5 {
		t.Fatalf("attachment search = %+v", res)
	}
	att := res.Results[0].Attachment
	if res.Results[0].MsgType != 49 || att == nil || att.FileName != "年度审计报告.pdf" || att.FileExt != "pdf" {
		t.Fatalf("attachment hit = %+v att=%+v", res.Results[0], att)
	}
	res = search("合同条款")
	if res.TotalMatched != 1 || len(res.Results) != 1 || res.Results[0].Seq != 6 {
		t.Fatalf("quote search = %+v", res)
	}
	quote := res.Results[0].Quote
	if res.Results[0].MsgType != 49 || quote == nil || quote.ReferContent != "合同条款需要重新审核" {
		t.Fatalf("quote hit = %+v quote=%+v", res.Results[0], quote)
	}

	// Explicit talker filter still uses shard-reusing SQL pushdown.
	explicit, err := r.SearchMessages(ctx, ChatSearchQuery{Q: "waf", Talkers: []string{testFriend}, Limit: 10})
	if err != nil || explicit.TotalMatched != 2 {
		t.Fatalf("explicit talker search = %+v %v", explicit, err)
	}

	// Context cancellation returns context.Canceled promptly.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.SearchMessages(cctx, ChatSearchQuery{Q: "waf"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search error = %v", err)
	}
}

func TestSearchMessagesInlineZstdMessageContent(t *testing.T) {
	const inlineText = "直存压缩消息：inline zstd 内容"
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	payload := enc.EncodeAll([]byte(inlineText), nil)
	_ = enc.Close()
	if len(payload) < 4 || payload[0] != 0x28 || payload[1] != 0xb5 || payload[2] != 0x2f || payload[3] != 0xfd {
		t.Fatalf("zstd payload missing magic: %x", payload[:min(len(payload), 4)])
	}

	base := int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 20}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base, Type: 1, Content: "普通文本消息"},
			// zstd frame stored directly in message_content (compress_content NULL).
			{Talker: testFriend, Seq: 2, Time: base + 10, Type: 1, RawMessageContent: payload},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	res, err := svc.SearchMessages(ctx, acc.Wxid, ChatSearchQuery{Q: "直存压缩", Limit: 10})
	if err != nil {
		t.Fatalf("SearchMessages inline zstd: %v", err)
	}
	if res.TotalMatched != 1 || len(res.Results) != 1 || res.Results[0].Seq != 2 {
		t.Fatalf("inline zstd search = %+v", res)
	}
	if res.Results[0].Content != inlineText {
		t.Fatalf("inline zstd content = %q, want %q", res.Results[0].Content, inlineText)
	}
}

func TestQueryMessagesSQLRejectsInvalidTableName(t *testing.T) {
	r := &Reader{}
	_, err := r.queryMessagesSQLWithMeta(
		context.Background(), nil, `Msg_bad" OR 1=1`, testFriend, false,
		"message/message_4.db", "", nil, "ASC", 0,
		messageSQLMeta{skipTableCheck: true},
	)
	if err == nil || !strings.Contains(err.Error(), "invalid message table") {
		t.Fatalf("invalid table error = %v", err)
	}
}

func TestEpochMillisSortSeqSearchAndContext(t *testing.T) {
	base := int64(1798020000)
	mkSeq := func(sec, sub int64) int64 { return sec*1000 + sub }
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 1}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: mkSeq(base, 999), Time: base, Content: "边界测试前"},
			{Talker: testFriend, Seq: mkSeq(base+1, 0), Time: base + 1, Content: "边界测试起点"},
			{Talker: testFriend, Seq: mkSeq(base+1, 999), Time: base + 1, Content: "边界测试终点"},
			{Talker: testFriend, Seq: mkSeq(base+2, 0), Time: base + 2, Content: "边界测试后"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := svc.NewReader(acc.Wxid)

	table := "Msg_" + md5Hex(testFriend)
	db, err := openReadOnly(filepath.Join(decRoot, acc.Wxid, "message", "message_4.db"))
	if err != nil {
		t.Fatalf("open plaintext shard: %v", err)
	}
	epoch := usesEpochMillisSortSeq(ctx, db, table)
	_ = db.Close()
	if !epoch {
		t.Fatal("usesEpochMillisSortSeq = false for epoch-ms sort_seq table")
	}

	// Exact boundary seconds: start*1000 .. end*1000+999.
	res, err := r.SearchMessages(ctx, ChatSearchQuery{
		Q: "边界测试", Talkers: []string{testFriend}, StartTime: base + 1, EndTime: base + 1, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchMessages epoch boundary: %v", err)
	}
	if res.TotalMatched != 2 || len(res.Results) != 2 {
		t.Fatalf("epoch boundary search = %+v", res)
	}
	if res.Results[0].Seq != mkSeq(base+1, 999) || res.Results[1].Seq != mkSeq(base+1, 0) {
		t.Fatalf("epoch boundary seqs = %+v", res.Results)
	}

	// Broad (no explicit talkers) path uses the same epoch-ms boundary SQL.
	broad, err := r.SearchMessages(ctx, ChatSearchQuery{
		Q: "边界测试", StartTime: base + 1, EndTime: base + 1, Limit: 10,
	})
	if err != nil || broad.TotalMatched != 2 || len(broad.Results) != 2 {
		t.Fatalf("epoch broad search = %+v %v", broad, err)
	}

	// Anchored context uses sort_seq < / > when anchor.Seq is epoch-ms.
	anchorSeq := mkSeq(base+1, 0)
	around, err := r.GetContextAround(ctx, testFriend, anchorSeq, 0, 1, 1)
	if err != nil {
		t.Fatalf("epoch anchored context: %v", err)
	}
	if len(around.Messages) != 3 {
		t.Fatalf("epoch anchored messages = %+v", around.Messages)
	}
	if around.Messages[0].Seq != mkSeq(base, 999) ||
		around.Messages[1].Seq != anchorSeq || !around.Messages[1].IsAnchor ||
		around.Messages[2].Seq != mkSeq(base+1, 999) {
		t.Fatalf("epoch anchored context = %+v", around.Messages)
	}

	// Source-time fallback uses sort_seq <= sourceTime*1000+999.
	fallback, err := r.GetContextAround(ctx, testFriend, 0, base+1, 1, 1)
	if err != nil {
		t.Fatalf("epoch sourceTime context: %v", err)
	}
	if len(fallback.Messages) != 3 {
		t.Fatalf("epoch fallback messages = %+v", fallback.Messages)
	}
	if fallback.Messages[0].Seq != mkSeq(base+1, 0) ||
		fallback.Messages[1].Seq != mkSeq(base+1, 999) || !fallback.Messages[1].IsAnchor ||
		fallback.Messages[2].Seq != mkSeq(base+2, 0) {
		t.Fatalf("epoch sourceTime context = %+v", fallback.Messages)
	}
}

func TestSmallSortSeqCreateTimePathRegression(t *testing.T) {
	base := int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 20}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base, Content: "小序号一"},
			{Talker: testFriend, Seq: 2, Time: base + 10, Content: "小序号二"},
			{Talker: testFriend, Seq: 3, Time: base + 20, Content: "小序号三"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := svc.NewReader(acc.Wxid)

	table := "Msg_" + md5Hex(testFriend)
	db, err := openReadOnly(filepath.Join(decRoot, acc.Wxid, "message", "message_4.db"))
	if err != nil {
		t.Fatalf("open plaintext shard: %v", err)
	}
	epoch := usesEpochMillisSortSeq(ctx, db, table)
	_ = db.Close()
	if epoch {
		t.Fatal("usesEpochMillisSortSeq = true for small sort_seq table")
	}

	res, err := r.SearchMessages(ctx, ChatSearchQuery{
		Q: "小序号", Talkers: []string{testFriend}, StartTime: base + 10, EndTime: base + 10, Limit: 10,
	})
	if err != nil || res.TotalMatched != 1 || len(res.Results) != 1 || res.Results[0].Seq != 2 {
		t.Fatalf("small-seq search = %+v %v", res, err)
	}
	broad, err := r.SearchMessages(ctx, ChatSearchQuery{
		Q: "小序号", StartTime: base + 10, EndTime: base + 10, Limit: 10,
	})
	if err != nil || broad.TotalMatched != 1 || len(broad.Results) != 1 || broad.Results[0].Seq != 2 {
		t.Fatalf("small-seq broad search = %+v %v", broad, err)
	}

	around, err := r.GetContextAround(ctx, testFriend, 2, 0, 1, 1)
	if err != nil || len(around.Messages) != 3 {
		t.Fatalf("small-seq anchored context = %+v %v", around, err)
	}
	if around.Messages[0].Seq != 1 || around.Messages[1].Seq != 2 || !around.Messages[1].IsAnchor || around.Messages[2].Seq != 3 {
		t.Fatalf("small-seq anchored messages = %+v", around.Messages)
	}
	fallback, err := r.GetContextAround(ctx, testFriend, 0, base+10, 1, 1)
	if err != nil || len(fallback.Messages) != 3 {
		t.Fatalf("small-seq fallback context = %+v %v", fallback, err)
	}
	if fallback.Messages[0].Seq != 1 || fallback.Messages[1].Seq != 2 || !fallback.Messages[1].IsAnchor || fallback.Messages[2].Seq != 3 {
		t.Fatalf("small-seq fallback messages = %+v", fallback.Messages)
	}
}

func TestSearchMessagesBroadShardFirstEarlyStop(t *testing.T) {
	base := int64(1798020000)
	newer := make([]testutil.MessageRow, 0, 65)
	for i := 0; i < 65; i++ {
		newer = append(newer, testutil.MessageRow{
			Talker: testFriend, Seq: int64(i + 1), Time: base + int64(100+i), Type: 1,
			Content: "早停测试新分片",
		})
	}
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 200}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base, Type: 1, Content: "早停测试旧分片"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{5: newer},
		Shard:              4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := svc.NewReader(acc.Wxid)

	res, err := r.SearchMessages(ctx, ChatSearchQuery{Q: "早停测试", EndTime: base + 500, Limit: 1})
	if err != nil {
		t.Fatalf("broad early-stop search: %v", err)
	}
	if res.TotalMatched != 65 || !res.Truncated || len(res.Results) != 1 {
		t.Fatalf("broad early-stop result = %+v", res)
	}
	if res.Results[0].Seq != 65 || res.Results[0].Time != base+164 {
		t.Fatalf("broad early-stop newest hit = %+v", res.Results[0])
	}
}
