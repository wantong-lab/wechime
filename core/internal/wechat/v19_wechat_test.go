package wechat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/testutil"
)

const (
	v19Self       = "wxid_v19_self"
	v19Room       = "900001@chatroom"
	v19NamedRoom  = "900002@chatroom"
	v19SingleRoom = "900003@chatroom"
	v19SelfRoom   = "900004@chatroom"
	v19MemberA    = "wxid_v19_member_a"
	v19MemberB    = "wxid_v19_member_b"
	v19MemberC    = "wxid_v19_member_c"
	v19MemberD    = "wxid_v19_member_d"
	v19Friend     = "wxid_v19_friend"

	// Protobuf wire order self, D, C, B, A yields these first three names.
	v19RoomWire = "成员丁、成员丙、成员乙等"
)

func v19Ce(display, remark, nickname string) contactEntry {
	return contactEntry{display: display, remark: remark, nickname: nickname}
}

func TestV19SynthesizeUnnamedRoomNameRules(t *testing.T) {
	t.Run("eligibility", func(t *testing.T) {
		members := map[string]map[string]string{
			v19Room: {v19MemberA: "成员甲"},
		}
		order := map[string][]string{v19Room: {v19MemberA}}
		contacts := map[string]contactEntry{v19MemberA: v19Ce(v19MemberA, "成员甲", "")}

		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Friend); got != "" {
			t.Fatalf("non-chatroom synthesis = %q, want empty", got)
		}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, ""); got != "" {
			t.Fatalf("empty chatroom synthesis = %q, want empty", got)
		}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, nil, nil, v19Self, v19Room); got != "" {
			t.Fatalf("room without members = %q, want empty", got)
		}

		// Named room: remark, nickname or custom display keeps raw routing name.
		for _, roomEntry := range []contactEntry{
			v19Ce(v19Room, "已命名群", ""),
			v19Ce(v19Room, "", "已命名群昵称"),
			v19Ce("自定义群显示名", "", ""),
		} {
			named := map[string]contactEntry{v19Room: roomEntry, v19MemberA: v19Ce(v19MemberA, "成员甲", "")}
			if got := synthesizeUnnamedRoomNameFromSnapshot(named, nil, members, order, v19Self, v19Room); got != "" {
				t.Fatalf("named room %+v synthesis = %q, want empty", roomEntry, got)
			}
		}
		// Unnamed contact row has display equal to raw chatroom ID.
		unnamed := map[string]contactEntry{v19Room: v19Ce(v19Room, "", ""), v19MemberA: v19Ce(v19MemberA, "成员甲", "")}
		if got := synthesizeUnnamedRoomNameFromSnapshot(unnamed, nil, members, order, v19Self, v19Room); got != "成员甲" {
			t.Fatalf("unnamed contact row synthesis = %q, want 成员甲", got)
		}
	})

	t.Run("wire_order_and_sorted_fallback", func(t *testing.T) {
		members := map[string]map[string]string{
			v19Room: {
				v19MemberA: "成员甲",
				v19MemberB: "成员乙",
				v19MemberC: "成员丙",
			},
		}
		order := map[string][]string{v19Room: {v19MemberC, v19MemberA, v19MemberB}}
		contacts := map[string]contactEntry{
			v19MemberA: v19Ce(v19MemberA, "成员甲", ""),
			v19MemberB: v19Ce(v19MemberB, "成员乙", ""),
			v19MemberC: v19Ce(v19MemberC, "成员丙", ""),
		}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Room); got != "成员丙、成员甲、成员乙" {
			t.Fatalf("wire order synthesis = %q", got)
		}
		// Missing order falls back to sorted member IDs.
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, nil, v19Self, v19Room); got != "成员甲、成员乙、成员丙" {
			t.Fatalf("sorted fallback synthesis = %q", got)
		}
	})

	t.Run("priority_levels", func(t *testing.T) {
		contacts := map[string]contactEntry{
			"m1": v19Ce("m1", "备注一", "昵称一"),
			// m2 has no remark; room card beats contact nickname.
			"m2": v19Ce("m2", "", "昵称二"),
			// m3 has no remark or room card; contact nickname beats stranger.
			"m3": v19Ce("m3", "", "昵称三"),
		}
		strangers := map[string]contactEntry{
			"m3": v19Ce("m3", "陌生人备注三", "陌生人昵称三"),
			"m4": v19Ce("m4", "陌生人备注四", "陌生人昵称四"),
			"m5": v19Ce("m5", "", "陌生人昵称五"),
		}
		members := map[string]map[string]string{
			v19Room: {"m1": "群名片一", "m2": "群名片二"},
		}
		order := map[string][]string{v19Room: {"m1", "m2", "m3"}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, strangers, members, order, v19Self, v19Room); got != "备注一、群名片二、昵称三" {
			t.Fatalf("priority synthesis = %q", got)
		}
		order = map[string][]string{v19Room: {"m4", "m5"}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, strangers, members, order, v19Self, v19Room); got != "陌生人备注四、陌生人昵称五" {
			t.Fatalf("stranger priority synthesis = %q", got)
		}
	})

	t.Run("unreadable_ids_filtered_at_every_level", func(t *testing.T) {
		contacts := map[string]contactEntry{
			// remark unreadable -> room card used
			"m1": v19Ce("m1", "wxid_secret_leak", "昵称一"),
			// room card unreadable -> contact nickname used
			"m2": v19Ce("m2", "", "昵称二"),
			// remark & nickname unreadable; stranger remark readable
			"m3": v19Ce("m3", "gh_official", "wxid_nick"),
		}
		strangers := map[string]contactEntry{
			"m3": v19Ce("m3", "陌生人好名", ""),
			// every level unreadable -> skipped entirely
			"bad1": v19Ce("bad1", "wxid_bad", "gh_bad"),
			"bad2": v19Ce("bad2", "someone@chatroom", "x@openim"),
			"bad3": v19Ce("bad3", "y@stranger", "filehelper"),
			"bad4": v19Ce("bad4", "weixin", "medianote"),
			"bad5": v19Ce("bad5", "floatbottle", "newsapp"),
			"bad6": v19Ce("bad6", "qmessage", "tmessage"),
			"bad7": v19Ce("bad7", "weibo", "qqmail"),
		}
		members := map[string]map[string]string{
			v19Room: {
				"m1":       "群名片一",
				"m2":       "wxid_room_leak",
				"bad1":     "bad1",
				"bad2":     "bad2",
				"bad3":     "bad3",
				"bad4":     "bad4",
				"bad5":     "bad5",
				"bad6":     "bad6",
				"bad7":     "bad7",
				"notthere": "wxid_missing_display",
			},
		}
		order := map[string][]string{v19Room: {
			"bad1", "bad2", "bad3", "bad4", "bad5", "bad6", "bad7", "notthere",
			"m1", "m2", "m3",
		}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, strangers, members, order, v19Self, v19Room); got != "群名片一、昵称二、陌生人好名" {
			t.Fatalf("unreadable filtering synthesis = %q", got)
		}
	})

	t.Run("scrub_whitespace_dedup_and_etal", func(t *testing.T) {
		contacts := map[string]contactEntry{
			"a": v19Ce("a", "  Alice \n\t Smith  ", ""),
			"b": v19Ce("b", "alice   smith", ""),
			"c": v19Ce("c", "Bob", ""),
			"d": v19Ce("d", "Carol", ""),
			"e": v19Ce("e", "Dave", ""),
			"k": v19Ce("k", "key sk-live-secret123456 end", ""),
		}
		members := map[string]map[string]string{v19Room: {}}
		order := map[string][]string{v19Room: {"a", "b", "c", "d", "e", "k"}}
		got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Room)
		if got != "Alice Smith、Bob、Carol等" {
			t.Fatalf("dedup/etal synthesis = %q", got)
		}
		order = map[string][]string{v19Room: {"a", "b", "c"}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Room); got != "Alice Smith、Bob" {
			t.Fatalf("case dedup synthesis = %q", got)
		}
		// Exactly 3 distinct readable names must not append 等.
		order = map[string][]string{v19Room: {"a", "c", "d"}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Room); got != "Alice Smith、Bob、Carol" {
			t.Fatalf("3-name synthesis = %q", got)
		}
		// Scrub runs at every level and on the final output.
		order = map[string][]string{v19Room: {"k"}}
		got = synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Room)
		if got != "key sk-[REDACTED] end" || strings.Contains(got, "secret123456") {
			t.Fatalf("scrub synthesis = %q", got)
		}
	})

	t.Run("self_exclusion_and_fallback", func(t *testing.T) {
		contacts := map[string]contactEntry{
			v19Self:    v19Ce(v19Self, "", "本人昵称"),
			v19MemberA: v19Ce(v19MemberA, "成员甲", ""),
		}
		members := map[string]map[string]string{
			v19Room: {v19Self: "本人名片", v19MemberA: "成员甲"},
		}
		order := map[string][]string{v19Room: {v19Self, v19MemberA}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Room); got != "成员甲" {
			t.Fatalf("self exclusion synthesis = %q", got)
		}
		// Self is used only when no readable non-self member exists.
		order = map[string][]string{v19Room: {v19Self}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, members, order, v19Self, v19Room); got != "本人名片" {
			t.Fatalf("self fallback synthesis = %q", got)
		}
		// Unreadable non-self members still allow self fallback.
		badMembers := map[string]map[string]string{
			v19Room: {v19Self: "本人名片", v19MemberB: "wxid_unreadable"},
		}
		badOrder := map[string][]string{v19Room: {v19MemberB, v19Self}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, badMembers, badOrder, v19Self, v19Room); got != "本人名片" {
			t.Fatalf("self fallback after unreadable members = %q", got)
		}
		// Unreadable self yields empty.
		badSelf := map[string]contactEntry{v19Self: v19Ce(v19Self, "wxid_self_raw", "gh_self")}
		selfOnlyMembers := map[string]map[string]string{v19Room: {v19Self: v19Self}}
		selfOnlyOrder := map[string][]string{v19Room: {v19Self}}
		if got := synthesizeUnnamedRoomNameFromSnapshot(badSelf, nil, selfOnlyMembers, selfOnlyOrder, v19Self, v19Room); got != "" {
			t.Fatalf("unreadable self synthesis = %q", got)
		}
	})

	t.Run("length_cap_including_suffix", func(t *testing.T) {
		contacts := map[string]contactEntry{
			"a": v19Ce("a", strings.Repeat("甲", 20), ""),
			"b": v19Ce("b", strings.Repeat("乙", 20), ""),
			"c": v19Ce("c", strings.Repeat("丙", 20), ""),
			"d": v19Ce("d", "丁", ""),
		}
		order := map[string][]string{v19Room: {"a", "b", "c", "d"}}
		got := synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, nil, order, v19Self, v19Room)
		if utf8.RuneCountInString(got) != 36 || !strings.HasSuffix(got, "等") || strings.Contains(got, "、等") {
			t.Fatalf("length cap with 等 = %q (runes=%d)", got, utf8.RuneCountInString(got))
		}
		want := strings.Repeat("甲", 20) + "、" + strings.Repeat("乙", 14) + "等"
		if got != want {
			t.Fatalf("length cap with 等 = %q, want %q", got, want)
		}

		// No 4th name: ellipsis suffix, trailing separator trimmed.
		two := []string{"a", "b"}
		got = synthesizeUnnamedRoomNameFromSnapshot(contacts, nil, nil, map[string][]string{v19Room: two}, v19Self, v19Room)
		if utf8.RuneCountInString(got) != 36 || !strings.HasSuffix(got, "…") || strings.Contains(got, "、…") {
			t.Fatalf("length cap with … = %q (runes=%d)", got, utf8.RuneCountInString(got))
		}
		want = strings.Repeat("甲", 20) + "、" + strings.Repeat("乙", 14) + "…"
		if got != want {
			t.Fatalf("length cap with … = %q, want %q", got, want)
		}

		// Name boundary exactly 36 runes incl. 等 must remain intact.
		boundaryContacts := map[string]contactEntry{
			"a": v19Ce("a", strings.Repeat("甲", 11), ""),
			"b": v19Ce("b", strings.Repeat("乙", 11), ""),
			"c": v19Ce("c", strings.Repeat("丙", 11), ""),
			"d": v19Ce("d", "丁", ""),
		}
		got = synthesizeUnnamedRoomNameFromSnapshot(boundaryContacts, nil, nil, order, v19Self, v19Room)
		wantBoundary := strings.Repeat("甲", 11) + "、" + strings.Repeat("乙", 11) + "、" + strings.Repeat("丙", 11) + "等"
		if got != wantBoundary || utf8.RuneCountInString(got) != 36 {
			t.Fatalf("36-rune boundary = %q (runes=%d), want %q", got, utf8.RuneCountInString(got), wantBoundary)
		}

		// Single 50-rune name truncates to 35 runes + ellipsis.
		long := map[string]contactEntry{"a": v19Ce("a", strings.Repeat("长", 50), "")}
		got = synthesizeUnnamedRoomNameFromSnapshot(long, nil, nil, map[string][]string{v19Room: {"a"}}, v19Self, v19Room)
		if utf8.RuneCountInString(got) != 36 || !strings.HasSuffix(got, "…") || got != strings.Repeat("长", 35)+"…" {
			t.Fatalf("single long name = %q (runes=%d)", got, utf8.RuneCountInString(got))
		}

		// Trailing separator at the 35-rune cut is trimmed before suffix.
		trimContacts := map[string]contactEntry{
			"a": v19Ce("a", strings.Repeat("甲", 34), ""),
			"b": v19Ce("b", strings.Repeat("乙", 10), ""),
		}
		got = synthesizeUnnamedRoomNameFromSnapshot(trimContacts, nil, nil, map[string][]string{v19Room: {"a", "b"}}, v19Self, v19Room)
		if got != strings.Repeat("甲", 34)+"…" || utf8.RuneCountInString(got) != 35 {
			t.Fatalf("trailing separator trim = %q (runes=%d)", got, utf8.RuneCountInString(got))
		}
	})
}

func v19SetupDecryptedAccount(t *testing.T) (*testutil.SyntheticAccount, *Service, int64) {
	t.Helper()
	base := int64(1798060000)
	opts := testutil.SyntheticAccountOptions{
		Wxid: v19Self,
		Contacts: []testutil.Contact{
			{Username: v19Self, NickName: "本人昵称"},
			{Username: v19MemberA, Remark: "成员甲"},
			{Username: v19MemberB, NickName: "成员乙"},
			{Username: v19MemberD, Remark: "成员丁"},
			{Username: v19NamedRoom, Remark: "已命名群"},
			{Username: v19Room}, // unnamed contact row (raw chatroom display)
			{Username: v19Friend, Remark: "联系人甲"},
		},
		Strangers: []testutil.StrangerRow{
			{Username: v19MemberC, Remark: "成员丙"},
		},
		ChatRooms: []testutil.ChatRoomRow{
			{Username: v19Room, Owner: v19Self, ExtBuffer: protoRoomData(
				[2]string{v19Self, "本人名片"},
				[2]string{v19MemberD, "成员丁"},
				[2]string{v19MemberC, "成员丙"},
				[2]string{v19MemberB, "成员乙"},
				[2]string{v19MemberA, "成员甲"},
			)},
			{Username: v19NamedRoom, Owner: v19Self, ExtBuffer: protoRoomData(
				[2]string{v19MemberA, "成员甲"},
			)},
			{Username: v19SingleRoom, Owner: v19Self, ExtBuffer: protoRoomData(
				[2]string{v19MemberA, "成员甲"},
			)},
			{Username: v19SelfRoom, Owner: v19Self, ExtBuffer: protoRoomData(
				[2]string{v19Self, "本人名片"},
			)},
		},
		Sessions: []testutil.SessionRow{
			{Username: v19Room, LastTimestamp: base + 10},
			{Username: v19NamedRoom, LastTimestamp: base + 9},
			{Username: v19SingleRoom, LastTimestamp: base + 8},
			{Username: v19SelfRoom, LastTimestamp: base + 7},
			{Username: v19Friend, LastTimestamp: base + 6},
			{Username: v19MemberA, LastTimestamp: base + 5},
		},
		Messages: []testutil.MessageRow{
			{Talker: v19Room, Seq: 1, Time: base + 10, Type: 1, Content: v19MemberA + ":\n请提交季度报告"},
			{Talker: v19Room, Seq: 2, Time: base + 11, Type: 1, Content: v19MemberB + ":\n已收到"},
			{Talker: v19Friend, Seq: 1, Time: base + 6, Type: 1, Content: "联系人消息"},
			{Talker: v19MemberA, Seq: 1, Time: base + 5, Type: 1, Content: "私聊消息：请核对预算"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	if !svc.WarmContactCache(ctx, acc.Wxid) {
		t.Fatal("warm contact cache returned false after decrypt")
	}
	return acc, svc, base
}

func TestV19UnnamedRoomProjectionAndReaderIsolation(t *testing.T) {
	ctx := context.Background()
	acc, svc, base := v19SetupDecryptedAccount(t)

	sessions, err := svc.ListSessions(ctx, acc.Wxid)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	byUser := map[string]Session{}
	for _, s := range sessions {
		byUser[s.Username] = s
	}
	room := byUser[v19Room]
	if room.DisplayName != v19Room {
		t.Fatalf("raw room DisplayName mutated: %q, want %q", room.DisplayName, v19Room)
	}
	if room.SynthesizedDisplayName != v19RoomWire {
		t.Fatalf("room synthesized name = %q, want %q", room.SynthesizedDisplayName, v19RoomWire)
	}
	named := byUser[v19NamedRoom]
	if named.DisplayName != "已命名群" || named.SynthesizedDisplayName != "" {
		t.Fatalf("named room projection = %+v", named)
	}
	if single := byUser[v19SingleRoom]; single.DisplayName != v19SingleRoom || single.SynthesizedDisplayName != "成员甲" {
		t.Fatalf("single-member room projection = %+v", single)
	}
	if selfRoom := byUser[v19SelfRoom]; selfRoom.DisplayName != v19SelfRoom || selfRoom.SynthesizedDisplayName != "本人名片" {
		t.Fatalf("self-only room projection = %+v", selfRoom)
	}

	r := svc.NewReader(acc.Wxid)
	// Raw ID lookup resolves and decorates after resolution.
	if id, name, isGroup := r.ResolveTalker(ctx, v19Room); id != v19Room || name != v19RoomWire || !isGroup {
		t.Fatalf("ResolveTalker raw room = %q %q %v", id, name, isGroup)
	}
	// Synthesized names never participate in lookup/matching.
	if id, name, isGroup := r.ResolveTalker(ctx, v19RoomWire); id != v19RoomWire || name != v19RoomWire || isGroup {
		t.Fatalf("ResolveTalker synthesized token hijacked: %q %q %v", id, name, isGroup)
	}
	// Single-member room does not hijack the member contact.
	if id, name, isGroup := r.ResolveTalker(ctx, "成员甲"); id != v19MemberA || name != "成员甲" || isGroup {
		t.Fatalf("ResolveTalker member = %q %q %v", id, name, isGroup)
	}
	if id, name, isGroup := r.ResolveTalker(ctx, "已命名群"); id != v19NamedRoom || name != "已命名群" || !isGroup {
		t.Fatalf("ResolveTalker named room = %q %q %v", id, name, isGroup)
	}

	if syn, ok := r.DisplayNameForTalker(ctx, v19Room, v19Room); !ok || syn != v19RoomWire {
		t.Fatalf("DisplayNameForTalker unnamed = %q %v", syn, ok)
	}
	if got, ok := r.DisplayNameForTalker(ctx, v19NamedRoom, "已命名群"); ok || got != "已命名群" {
		t.Fatalf("DisplayNameForTalker named = %q %v", got, ok)
	}
	if got, ok := r.DisplayNameForTalker(ctx, v19Friend, "联系人甲"); ok || got != "联系人甲" {
		t.Fatalf("DisplayNameForTalker private = %q %v", got, ok)
	}

	// Directory helpers stay strictly raw.
	dir := r.talkerDirectory(ctx)
	for _, e := range dir {
		if e.username == v19SingleRoom && e.display != v19SingleRoom {
			t.Fatalf("talkerDirectory leaked synthesized name: %+v", e)
		}
	}
	if id, _, _, ok := resolveTalkerFromDir(dir, "成员甲"); !ok || id != v19MemberA {
		t.Fatalf("resolveTalkerFromDir member = %q ok=%v", id, ok)
	}
	if id, _, _, ok := resolveTalkerFromDir(dir, v19RoomWire); ok {
		t.Fatalf("resolveTalkerFromDir matched synthesized name to %q", id)
	}
	aliases := senderAliasesFromDir(dir, r.loadContacts(ctx), "成员甲")
	if _, hijack := aliases[strings.ToLower(v19SingleRoom)]; hijack {
		t.Fatalf("sender aliases hijacked by single-member room: %v", aliases)
	}

	// ListContacts projects synthesized display name, matches needle, keeps raw fields.
	matches, err := r.ListContacts(ctx, ContactsQuery{Q: "成员丁、成员丙"})
	if err != nil {
		t.Fatalf("ListContacts search: %v", err)
	}
	if len(matches) != 1 || matches[0].Username != v19Room {
		t.Fatalf("ListContacts synthesized search = %+v", matches)
	}
	if matches[0].DisplayName != v19RoomWire || matches[0].Remark != "" || matches[0].Nickname != "" {
		t.Fatalf("ListContacts projection = %+v", matches[0])
	}
	allGroups, err := r.ListContacts(ctx, ContactsQuery{Type: "group"})
	if err != nil {
		t.Fatalf("ListContacts groups: %v", err)
	}
	foundNamed, foundRoom := false, false
	for _, c := range allGroups {
		switch c.Username {
		case v19NamedRoom:
			foundNamed = true
			if c.DisplayName != "已命名群" {
				t.Fatalf("named group display mutated: %+v", c)
			}
		case v19Room:
			foundRoom = true
			if c.DisplayName != v19RoomWire {
				t.Fatalf("unnamed group display = %+v", c)
			}
		}
	}
	if !foundNamed || !foundRoom {
		t.Fatalf("ListContacts groups missing entries: named=%v room=%v", foundNamed, foundRoom)
	}

	ctxRes, err := r.GetContextAround(ctx, v19Room, 1, base+10, 1, 1)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	if ctxRes.Talker != v19Room || ctxRes.TalkerName != v19RoomWire {
		t.Fatalf("GetContextAround projection = %q %q", ctxRes.Talker, ctxRes.TalkerName)
	}
	if svcCtx, err := svc.GetContextAround(ctx, acc.Wxid, v19Room, 1, base+10, 1, 1); err != nil || svcCtx.TalkerName != v19RoomWire {
		t.Fatalf("Service.GetContextAround = %+v %v", svcCtx, err)
	}

	// SearchMessages: explicit and broad search project synthesized TalkerName.
	hits, err := r.SearchMessages(ctx, ChatSearchQuery{Talkers: []string{v19Room}, Q: "季度"})
	if err != nil || len(hits.Results) != 1 {
		t.Fatalf("SearchMessages explicit = %+v %v", hits, err)
	}
	if hits.Results[0].Talker != v19Room || hits.Results[0].TalkerName != v19RoomWire {
		t.Fatalf("SearchMessages explicit projection = %+v", hits.Results[0])
	}
	broad, err := r.SearchMessages(ctx, ChatSearchQuery{Q: "季度"})
	if err != nil || len(broad.Results) == 0 {
		t.Fatalf("SearchMessages broad = %+v %v", broad, err)
	}
	if broad.Results[0].Talker != v19Room || broad.Results[0].TalkerName != v19RoomWire {
		t.Fatalf("SearchMessages broad projection = %+v", broad.Results[0])
	}
	// Sender matching resolves raw aliases (not the single-member room name).
	senderHits, err := r.SearchMessages(ctx, ChatSearchQuery{Talkers: []string{v19Room}, Q: "提交", Sender: "成员甲"})
	if err != nil || len(senderHits.Results) != 1 {
		t.Fatalf("SearchMessages sender = %+v %v", senderHits, err)
	}
	sh := senderHits.Results[0]
	if sh.Sender != v19MemberA || sh.SenderName != "成员甲" || sh.TalkerName != v19RoomWire {
		t.Fatalf("SearchMessages sender hit = %+v", sh)
	}
	// Contact token matches the member's private chat, never the group.
	privateHits, err := r.SearchMessages(ctx, ChatSearchQuery{Talkers: []string{"成员甲"}, Q: "私聊"})
	if err != nil || len(privateHits.Results) != 1 {
		t.Fatalf("SearchMessages member token = %+v %v", privateHits, err)
	}
	if privateHits.Results[0].Talker != v19MemberA || privateHits.Results[0].TalkerName != "成员甲" {
		t.Fatalf("SearchMessages member token hit = %+v", privateHits.Results[0])
	}

	// GetChatHistory projects synthesized TalkerName in anchored and range modes.
	hist, err := r.GetChatHistory(ctx, v19Room, ChatHistoryOptions{HasAnchor: true, AnchorSeq: 1, Before: 0, After: 0})
	if err != nil || hist.Talker != v19Room || hist.TalkerName != v19RoomWire || !hist.IsGroup {
		t.Fatalf("Reader.GetChatHistory anchored = %+v %v", hist, err)
	}
	rangeHist, err := r.GetChatHistory(ctx, v19Room, ChatHistoryOptions{Limit: 5})
	if err != nil || rangeHist.TalkerName != v19RoomWire {
		t.Fatalf("Reader.GetChatHistory range = %+v %v", rangeHist, err)
	}
	svcHist, err := svc.GetChatHistory(ctx, acc.Wxid, v19Room, ChatHistoryOptions{HasAnchor: true, AnchorSeq: 1})
	if err != nil || svcHist.Talker != v19Room || svcHist.TalkerName != v19RoomWire || !svcHist.IsGroup {
		t.Fatalf("Service.GetChatHistory = %+v %v", svcHist, err)
	}
	// Named rooms remain exactly as before.
	namedHist, err := svc.GetChatHistory(ctx, acc.Wxid, "已命名群", ChatHistoryOptions{Limit: 5})
	if err != nil {
		// No message table for the named room is acceptable; the name must never be synthesized.
		if namedHist != nil {
			t.Fatalf("named history = %+v %v", namedHist, err)
		}
	} else if namedHist.TalkerName != "已命名群" || namedHist.Talker != v19NamedRoom {
		t.Fatalf("named history projection = %+v", namedHist)
	}
}

func TestV19SingleflightLeaderCancellationPreservesWaiters(t *testing.T) {
	baseDir := t.TempDir()
	decryptedRoot := filepath.Join(baseDir, "decrypted")
	account := "wxid_v19_sf"
	root := filepath.Join(decryptedRoot, account)
	contactPath := filepath.Join(root, "contact", "contact.db")
	if err := os.MkdirAll(filepath.Dir(contactPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contactPath, []byte("singleflight-contact-db"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(ServiceOptions{
		WeChatRoot:    filepath.Join(baseDir, "wechat"),
		DecryptedRoot: decryptedRoot,
		SnapshotRoot:  filepath.Join(baseDir, "snap"),
	})
	prepared := contactCache{
		contacts: map[string]contactEntry{
			v19MemberA: v19Ce(v19MemberA, "成员甲", ""),
			v19MemberB: v19Ce(v19MemberB, "成员乙", ""),
			v19MemberC: v19Ce(v19MemberC, "成员丙", ""),
		},
		strangers:   map[string]contactEntry{},
		roomMembers: map[string]map[string]string{},
		roomMemberOrder: map[string][]string{
			v19Room: {v19MemberA, v19MemberB, v19MemberC},
		},
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var calls atomic.Int32
	svc.contactLoader = func(loadCtx context.Context, loadRoot string) (contactCache, bool) {
		calls.Add(1)
		startOnce.Do(func() { close(started) })
		select {
		case <-release:
			return prepared, true
		case <-loadCtx.Done():
			return contactCache{}, false
		}
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan *contactCacheSnapshot, 1)
	go func() { leaderDone <- svc.cachedContactSnapshotContext(leaderCtx, root) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("singleflight load did not start")
	}

	waiterDone := make(chan *contactCacheSnapshot, 1)
	go func() { waiterDone <- svc.cachedContactSnapshotContext(context.Background(), root) }()
	time.Sleep(20 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("loader calls before release = %d, want 1", got)
	}
	if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room}); len(got) != 0 {
		t.Fatalf("resolve during blocked load = %v, want empty", got)
	}

	// Leader cancels mid-load; only the leader returns early.
	cancelLeader()
	select {
	case got := <-leaderDone:
		if got != nil {
			t.Fatalf("cancelled leader got snapshot %+v, want nil", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled leader did not return promptly")
	}
	select {
	case got := <-waiterDone:
		t.Fatalf("healthy waiter returned before load release: %+v", got)
	default:
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loader calls after leader cancel = %d, want 1", got)
	}

	close(release)
	var waiterSnap *contactCacheSnapshot
	select {
	case waiterSnap = <-waiterDone:
	case <-time.After(2 * time.Second):
		t.Fatal("healthy waiter did not receive loaded snapshot")
	}
	if waiterSnap == nil {
		t.Fatal("healthy waiter received nil snapshot")
	}
	if waiterSnap.contacts[v19MemberA].remark != "成员甲" || len(waiterSnap.roomMemberOrder[v19Room]) != 3 {
		t.Fatalf("healthy waiter snapshot = %+v", waiterSnap)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("loader calls after release = %d, want 1", got)
	}
	svc.contactCacheMu.RLock()
	cached := svc.contactCache[root]
	svc.contactCacheMu.RUnlock()
	if cached == nil || cached != waiterSnap {
		t.Fatalf("cache not populated by shared load: cached=%p waiter=%p", cached, waiterSnap)
	}
	if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room}); got[v19Room] != "成员甲、成员乙、成员丙" {
		t.Fatalf("post-load resolve = %v", got)
	}
}

func TestV19MissingOrNonRegularContactDBSkipsWarm(t *testing.T) {
	baseDir := t.TempDir()
	decryptedRoot := filepath.Join(baseDir, "decrypted")
	account := "wxid_v19_missing"
	root := filepath.Join(decryptedRoot, account)
	svc := NewService(ServiceOptions{
		WeChatRoot:    filepath.Join(baseDir, "wechat"),
		DecryptedRoot: decryptedRoot,
		SnapshotRoot:  filepath.Join(baseDir, "snap"),
	})
	var calls atomic.Int32
	svc.contactLoader = func(ctx context.Context, r string) (contactCache, bool) {
		calls.Add(1)
		return contactCache{}, false
	}

	assertNoLoadOrStale := func(label string) {
		t.Helper()
		svc.contactCacheMu.Lock()
		svc.contactCache[root] = &contactCacheSnapshot{
			root: root, size: 1, mtimeNS: 1, contacts: map[string]contactEntry{},
		}
		svc.contactCacheMu.Unlock()
		if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room}); got != nil {
			t.Fatalf("%s resolve = %v, want nil", label, got)
		}
		time.Sleep(30 * time.Millisecond)
		if got := calls.Load(); got != 0 {
			t.Fatalf("%s invoked loader %d times", label, got)
		}
		svc.contactCacheMu.RLock()
		stale := svc.contactCache[root]
		warming := len(svc.contactWarming)
		svc.contactCacheMu.RUnlock()
		if stale != nil {
			t.Fatalf("%s stale snapshot not deleted: %+v", label, stale)
		}
		if warming != 0 {
			t.Fatalf("%s started warm entries: %d", label, warming)
		}
	}

	// Missing contact.db (contact directory absent).
	assertNoLoadOrStale("missing file")

	// contact.db exists but is not a regular file.
	contactDir := filepath.Join(root, "contact", "contact.db")
	if err := os.MkdirAll(contactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	assertNoLoadOrStale("non-regular file")

	// WarmContactCache on a missing path never invokes the loader either.
	if err := os.RemoveAll(filepath.Join(root, "contact")); err != nil {
		t.Fatal(err)
	}
	if svc.WarmContactCache(context.Background(), account) {
		t.Fatal("warm on missing contact.db returned true")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("warm on missing contact.db invoked loader %d times", got)
	}
}

func TestV19ResolveRoomDisplayNamesPrefersRealContactNameOverSynthesis(t *testing.T) {
	const (
		namedRoomID    = "900010@chatroom"
		nicknameRoomID = "900011@chatroom"
		unnamedRoomID  = "900012@chatroom"
	)
	baseDir := t.TempDir()
	decryptedRoot := filepath.Join(baseDir, "decrypted")
	account := "wxid_v19_display"
	root := filepath.Join(decryptedRoot, account)
	contactPath := filepath.Join(root, "contact", "contact.db")
	if err := os.MkdirAll(filepath.Dir(contactPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contactPath, []byte("display-contact-db"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(ServiceOptions{
		WeChatRoot:    filepath.Join(baseDir, "wechat"),
		DecryptedRoot: decryptedRoot,
		SnapshotRoot:  filepath.Join(baseDir, "snap"),
	})
	prepared := contactCache{
		contacts: map[string]contactEntry{
			namedRoomID:    v19Ce("示例已命名群 二期", "  示例已命名群 \n 二期  ", "备注优先昵称"),
			nicknameRoomID: v19Ce("示例昵称群", "", "示例昵称群 sk-live-secret123456"),
			unnamedRoomID:  v19Ce(unnamedRoomID, "", ""),
			v19MemberA:     v19Ce(v19MemberA, "成员甲", ""),
			v19MemberB:     v19Ce(v19MemberB, "成员乙", ""),
			v19MemberC:     v19Ce(v19MemberC, "成员丙", ""),
		},
		strangers: map[string]contactEntry{},
		roomMembers: map[string]map[string]string{
			unnamedRoomID: {v19MemberA: "成员甲", v19MemberB: "成员乙", v19MemberC: "成员丙"},
		},
		roomMemberOrder: map[string][]string{
			unnamedRoomID: {v19MemberA, v19MemberB, v19MemberC},
		},
	}
	var calls atomic.Int32
	svc.contactLoader = func(ctx context.Context, loadRoot string) (contactCache, bool) {
		calls.Add(1)
		return prepared, true
	}
	if !svc.WarmContactCache(context.Background(), account) {
		t.Fatal("warm contact cache failed")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("warm loader calls = %d, want 1", got)
	}

	got := svc.ResolveRoomDisplayNamesNonBlocking(account, []string{
		namedRoomID, nicknameRoomID, unnamedRoomID, namedRoomID, "not-a-room",
	})
	if len(got) != 3 {
		t.Fatalf("ResolveRoomDisplayNamesNonBlocking = %v, want 3 entries", got)
	}
	if got[namedRoomID] != "示例已命名群 二期" {
		t.Fatalf("named remark projection = %q", got[namedRoomID])
	}
	if got[nicknameRoomID] != "示例昵称群 sk-[REDACTED]" {
		t.Fatalf("named nickname projection = %q", got[nicknameRoomID])
	}
	if got[unnamedRoomID] != "成员甲、成员乙、成员丙" {
		t.Fatalf("unnamed synthesis projection = %q", got[unnamedRoomID])
	}
	if _, exists := got["not-a-room"]; exists {
		t.Fatalf("non-chatroom key projected: %v", got)
	}

	// The unnamed-only resolver keeps its original behavior unchanged.
	unnamedOnly := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{namedRoomID, nicknameRoomID, unnamedRoomID})
	if len(unnamedOnly) != 1 || unnamedOnly[unnamedRoomID] != "成员甲、成员乙、成员丙" {
		t.Fatalf("ResolveUnnamedRoomNamesNonBlocking changed behavior: %v", unnamedOnly)
	}

	// Stale contact.db triggers a coalesced warm and degrades to empty map.
	bumped := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(contactPath, bumped, bumped); err != nil {
		t.Fatal(err)
	}
	if stale := svc.ResolveRoomDisplayNamesNonBlocking(account, []string{namedRoomID}); stale == nil || len(stale) != 0 {
		t.Fatalf("stale display resolve = %v, want non-nil empty", stale)
	}
	if !svc.WarmContactCache(context.Background(), account) {
		t.Fatal("warm after stale failed")
	}
	if refreshed := svc.ResolveRoomDisplayNamesNonBlocking(account, []string{namedRoomID}); refreshed[namedRoomID] != "示例已命名群 二期" {
		t.Fatalf("refreshed display resolve = %v", refreshed)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("loader calls after stale refresh = %d, want 2", got)
	}

	// Missing contact.db clears stale cache, returns nil and starts no warm.
	if err := os.Remove(contactPath); err != nil {
		t.Fatal(err)
	}
	beforeCalls := calls.Load()
	if missing := svc.ResolveRoomDisplayNamesNonBlocking(account, []string{namedRoomID}); missing != nil {
		t.Fatalf("missing contact.db display resolve = %v, want nil", missing)
	}
	time.Sleep(30 * time.Millisecond)
	if got := calls.Load(); got != beforeCalls {
		t.Fatalf("missing contact.db invoked loader: %d -> %d", beforeCalls, got)
	}
	svc.contactCacheMu.RLock()
	staleSnap := svc.contactCache[root]
	warming := len(svc.contactWarming)
	svc.contactCacheMu.RUnlock()
	if staleSnap != nil || warming != 0 {
		t.Fatalf("missing contact.db left stale/warm state: snap=%v warming=%d", staleSnap, warming)
	}
	if svc.WarmContactCache(context.Background(), account) {
		t.Fatal("warm missing contact.db returned true")
	}
	if got := calls.Load(); got != beforeCalls {
		t.Fatalf("warm missing contact.db invoked loader: %d -> %d", beforeCalls, got)
	}

	// Non-regular contact.db (directory) also returns nil without loading.
	if err := os.MkdirAll(contactPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := svc.ResolveRoomDisplayNamesNonBlocking(account, []string{namedRoomID}); got != nil {
		t.Fatalf("non-regular contact.db display resolve = %v, want nil", got)
	}
	if got := calls.Load(); got != beforeCalls {
		t.Fatalf("non-regular contact.db invoked loader: %d -> %d", beforeCalls, got)
	}

	// Empty decryptedRoot and traversal account IDs are rejected before I/O.
	svc.decryptedRoot = ""
	if _, ok := svc.accountContactRoot(account); ok {
		t.Fatal("empty decryptedRoot accepted")
	}
	if got := svc.ResolveRoomDisplayNamesNonBlocking(account, []string{namedRoomID}); len(got) != 0 {
		t.Fatalf("empty decryptedRoot display resolve = %v, want empty", got)
	}
	svc.decryptedRoot = decryptedRoot
	for _, bad := range []string{"", ".", "..", "../evil", "a/b", `a\b`, "x..y"} {
		if got := svc.ResolveRoomDisplayNamesNonBlocking(bad, []string{namedRoomID}); len(got) != 0 {
			t.Fatalf("invalid account %q display resolve = %v, want empty", bad, got)
		}
	}
	time.Sleep(30 * time.Millisecond)
	if got := calls.Load(); got != beforeCalls {
		t.Fatalf("empty/traversal guards invoked loader: %d -> %d", beforeCalls, got)
	}
}

func TestV19EmptyDecryptedRootGuard(t *testing.T) {
	svc := NewService(ServiceOptions{
		WeChatRoot:    t.TempDir(),
		DecryptedRoot: t.TempDir(),
		SnapshotRoot:  t.TempDir(),
	})
	svc.decryptedRoot = ""

	// Without the empty-root guard filepath.Join("", account) would resolve
	// relative to the process CWD and stat this decoy contact.db.
	tmp := t.TempDir()
	decoyRoot := filepath.Join(tmp, "wxid_v19_empty_root")
	if err := os.MkdirAll(filepath.Join(decoyRoot, "contact"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decoyRoot, "contact", "contact.db"), []byte("decoy"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	var calls atomic.Int32
	svc.contactLoader = func(ctx context.Context, root string) (contactCache, bool) {
		calls.Add(1)
		return contactCache{
			contacts:        map[string]contactEntry{},
			strangers:       map[string]contactEntry{},
			roomMembers:     map[string]map[string]string{},
			roomMemberOrder: map[string][]string{},
		}, true
	}
	if got := svc.ResolveUnnamedRoomNamesNonBlocking("wxid_v19_empty_root", []string{v19Room}); len(got) != 0 {
		t.Fatalf("empty DecryptedRoot resolve = %v, want empty", got)
	}
	if svc.WarmContactCache(context.Background(), "wxid_v19_empty_root") {
		t.Fatal("empty DecryptedRoot warm returned true")
	}
	svc.TriggerContactWarm("wxid_v19_empty_root")
	time.Sleep(30 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("empty DecryptedRoot invoked loader %d times", got)
	}
	// Whitespace-only DecryptedRoot is rejected the same way.
	svc.decryptedRoot = "   "
	if got := svc.ResolveUnnamedRoomNamesNonBlocking("wxid_v19_empty_root", []string{v19Room}); len(got) != 0 {
		t.Fatalf("whitespace DecryptedRoot resolve = %v, want empty", got)
	}
	if svc.WarmContactCache(context.Background(), "wxid_v19_empty_root") {
		t.Fatal("whitespace DecryptedRoot warm returned true")
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("whitespace DecryptedRoot invoked loader %d times", got)
	}
}

func TestV19UnnamedRoomNonBlockingCache(t *testing.T) {
	ctx := context.Background()
	baseDir := t.TempDir()
	decryptedRoot := filepath.Join(baseDir, "decrypted")
	account := "wxid_v19_cache"
	root := filepath.Join(decryptedRoot, account)
	contactPath := filepath.Join(root, "contact", "contact.db")
	if err := os.MkdirAll(filepath.Dir(contactPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(contactPath, []byte("not-a-real-db-but-regular-file"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(ServiceOptions{
		WeChatRoot:    filepath.Join(baseDir, "wechat"),
		DecryptedRoot: decryptedRoot,
		SnapshotRoot:  filepath.Join(baseDir, "snap"),
	})

	prepared := contactCache{
		contacts: map[string]contactEntry{
			v19MemberA: v19Ce(v19MemberA, "成员甲", ""),
			v19MemberB: v19Ce(v19MemberB, "成员乙", ""),
			v19MemberC: v19Ce(v19MemberC, "成员丙", ""),
			v19MemberD: v19Ce(v19MemberD, "成员丁", ""),
		},
		strangers:   map[string]contactEntry{},
		roomMembers: map[string]map[string]string{},
		roomMemberOrder: map[string][]string{
			v19Room: {v19MemberA, v19MemberB, v19MemberC, v19MemberD},
		},
	}

	var mu sync.Mutex
	calls := 0
	var loadedRoot string
	started := make(chan struct{})
	release := make(chan struct{})
	var lockHeldDuringLoad atomic.Bool
	svc.contactLoader = func(loadCtx context.Context, loadRoot string) (contactCache, bool) {
		mu.Lock()
		calls++
		loadedRoot = loadRoot
		callNum := calls
		mu.Unlock()
		if !svc.contactCacheMu.TryLock() {
			lockHeldDuringLoad.Store(true)
		} else {
			svc.contactCacheMu.Unlock()
		}
		if callNum == 1 {
			close(started)
		}
		<-release
		return prepared, true
	}

	// Cold lookup returns immediately without waiting for any load.
	begin := time.Now()
	if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room, v19Room}); len(got) != 0 {
		t.Fatalf("cold resolve = %v, want empty", got)
	}
	if elapsed := time.Since(begin); elapsed > 500*time.Millisecond {
		t.Fatalf("cold resolve blocked for %v", elapsed)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("cold resolve did not trigger background warm")
	}

	// While the load is held, repeated cold lookups stay instant and coalesced.
	repeatStart := time.Now()
	for i := 0; i < 10; i++ {
		if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room}); len(got) != 0 {
			t.Fatalf("resolve during held load = %v, want empty", got)
		}
		svc.TriggerContactWarm(account)
	}
	if elapsed := time.Since(repeatStart); elapsed > 500*time.Millisecond {
		t.Fatalf("resolve during held load blocked for %v", elapsed)
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("loader calls during held load = %d, want 1 (coalesced)", calls)
	}
	mu.Unlock()
	if lockHeldDuringLoad.Load() {
		t.Fatal("contactCacheMu was held while loadContactCache ran")
	}

	// A hot snapshot for another root must serve immediately even while this
	// root's cold load is blocked.
	otherAccount := "wxid_v19_other"
	otherRoot := filepath.Join(decryptedRoot, otherAccount)
	otherContact := filepath.Join(otherRoot, "contact", "contact.db")
	if err := os.MkdirAll(filepath.Dir(otherContact), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherContact, []byte("other-regular-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherFi, err := os.Stat(otherContact)
	if err != nil {
		t.Fatal(err)
	}
	svc.contactCacheMu.Lock()
	svc.contactCache[otherRoot] = &contactCacheSnapshot{
		root:            otherRoot,
		size:            otherFi.Size(),
		mtimeNS:         otherFi.ModTime().UnixNano(),
		contacts:        prepared.contacts,
		strangers:       prepared.strangers,
		roomMembers:     prepared.roomMembers,
		roomMemberOrder: prepared.roomMemberOrder,
	}
	svc.contactCacheMu.Unlock()
	otherStart := time.Now()
	otherGot := svc.ResolveUnnamedRoomNamesNonBlocking(otherAccount, []string{v19Room})
	if otherGot[v19Room] != "成员甲、成员乙、成员丙等" {
		t.Fatalf("hot other-root resolve = %v", otherGot)
	}
	if elapsed := time.Since(otherStart); elapsed > 500*time.Millisecond {
		t.Fatalf("hot other-root resolve blocked for %v", elapsed)
	}
	// Joining the same in-flight warmer synchronously must reuse the single load.
	warmDone := make(chan bool, 1)
	go func() { warmDone <- svc.WarmContactCache(context.Background(), account) }()
	time.Sleep(30 * time.Millisecond)
	select {
	case got := <-warmDone:
		t.Fatalf("WarmContactCache returned early during held load: %v", got)
	default:
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("loader calls after join = %d, want 1", calls)
	}
	mu.Unlock()

	close(release)
	select {
	case ok := <-warmDone:
		if !ok {
			t.Fatal("WarmContactCache returned false after load")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WarmContactCache did not complete after release")
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("loader calls after release = %d, want 1", calls)
	}
	if loadedRoot != root {
		t.Fatalf("loader root = %q, want %q", loadedRoot, root)
	}
	mu.Unlock()

	warm := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room, v19Room, "not-a-room", ""})
	if len(warm) != 1 || warm[v19Room] != "成员甲、成员乙、成员丙等" {
		t.Fatalf("warm resolve = %v", warm)
	}
	// A stale contact.db (changed size/mtime) degrades cleanly and triggers a
	// background refresh before the new snapshot becomes hot.
	bumped := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(contactPath, bumped, bumped); err != nil {
		t.Fatal(err)
	}
	if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room}); len(got) != 0 {
		t.Fatalf("stale resolve = %v, want empty", got)
	}
	if !svc.WarmContactCache(ctx, account) {
		t.Fatal("warm after stale returned false")
	}
	if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room}); got[v19Room] != "成员甲、成员乙、成员丙等" {
		t.Fatalf("refreshed resolve = %v", got)
	}
	// Deletion of the contact file clears the stale entry.
	if err := os.Remove(contactPath); err != nil {
		t.Fatal(err)
	}
	if got := svc.ResolveUnnamedRoomNamesNonBlocking(account, []string{v19Room}); len(got) != 0 {
		t.Fatalf("missing-file resolve = %v, want empty", got)
	}
	svc.contactCacheMu.RLock()
	stale := svc.contactCache[root]
	svc.contactCacheMu.RUnlock()
	if stale != nil {
		t.Fatalf("stale snapshot remained after contact.db removal: %+v", stale)
	}

	// Invalid account segments are rejected without invoking the loader or
	// touching the filesystem.
	mu.Lock()
	beforeBad := calls
	mu.Unlock()
	for _, bad := range []string{"", ".", "..", "../evil", "a/b", `a\b`, "a..b", "bad\x00id"} {
		if got := svc.ResolveUnnamedRoomNamesNonBlocking(bad, []string{v19Room}); len(got) != 0 {
			t.Fatalf("invalid account %q resolved %v", bad, got)
		}
		if svc.WarmContactCache(ctx, bad) {
			t.Fatalf("invalid account %q warmed cache", bad)
		}
		svc.TriggerContactWarm(bad)
	}
	mu.Lock()
	if calls != beforeBad {
		t.Fatalf("invalid account invoked loader: calls %d -> %d", beforeBad, calls)
	}
	mu.Unlock()
}
