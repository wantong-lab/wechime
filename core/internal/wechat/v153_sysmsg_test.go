package wechat

import (
	"context"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/testutil"
)

func mapResolver(m map[string]string) func(string) string {
	return func(member string) string {
		return m[strings.TrimSpace(member)]
	}
}

func TestV153FormatSysMsgTemplate(t *testing.T) {
	xmlPayload := `<?xml version="1.0" encoding="UTF-8"?><sysmsg type="sysmsgtemplate"><sysmsgtemplate><content_template type="tmpl_type_profile"><plain><![CDATA["$username$"邀请"$names$"加入了群聊]]></plain><template><![CDATA["$username$"邀请"$names$"加入了群聊]]></template><link_list><link name="username" type="link_profile"><memberlist><member><username><![CDATA[wxid_inviter]]></username><nickname><![CDATA[牛文奇-青岛港科技公司]]></nickname></member></memberlist></link><link name="names" type="link_profile"><memberlist><member><username><![CDATA[wxid_a]]></username><nickname><![CDATA[张三]]></nickname></member><member><username><![CDATA[wxid_b]]></username></member></memberlist><separator><![CDATA[和]]></separator></link></link_list></content_template></sysmsgtemplate></sysmsg>`
	resolve := mapResolver(map[string]string{"wxid_b": "李四"})
	got := FormatWeChatMessageContent(10000, xmlPayload, resolve)
	want := `"牛文奇-青岛港科技公司"邀请"张三和李四"加入了群聊`
	if got != want {
		t.Fatalf("template render = %q, want %q", got, want)
	}
	if strings.Contains(got, "wxid_") || strings.Contains(got, "<sysmsg") || strings.Contains(got, "$") {
		t.Fatalf("template leaked raw value: %q", got)
	}

	// Default separator "、", unresolved members leave no raw wxid, and
	// unresolved template tokens are stripped cleanly.
	xmlNoResolver := `<sysmsg type="sysmsgtemplate"><sysmsgtemplate><content_template><plain><![CDATA[plain fallback]]></plain><template><![CDATA[$missing$ "$username$" 邀请 "$names$" 加入群聊]]></template><link_list><link name="username"><title><![CDATA[群主]]></title></link><link name="names"><memberlist><member><username>wxid_x</username></member><member><username>李四</username></member></memberlist></link></link_list></content_template></sysmsgtemplate></sysmsg>`
	got = FormatWeChatMessageContent(10000, xmlNoResolver, nil)
	if !strings.Contains(got, `群主`) || !strings.Contains(got, "李四") {
		t.Fatalf("template fallback render = %q", got)
	}
	if strings.Contains(got, "wxid_") || strings.Contains(got, "$") || strings.Contains(got, "missing") {
		t.Fatalf("template leaked unresolved tokens: %q", got)
	}
	if !strings.HasPrefix(got, `"群主" 邀请 "李四"`) {
		t.Fatalf("template quote/unresolved rendering = %q", got)
	}

	// Empty <template> falls back to <plain>.
	plainFallback := `<sysmsg type="sysmsgtemplate"><sysmsgtemplate><content_template><plain><![CDATA[你已加入群聊]]></plain><template></template></content_template></sysmsgtemplate></sysmsg>`
	if got := FormatWeChatMessageContent(10002, plainFallback, nil); got != "你已加入群聊" {
		t.Fatalf("empty template plain fallback = %q", got)
	}
}

func TestV153FormatSysMsgVariants(t *testing.T) {
	cases := []struct {
		name    string
		msgType int
		content string
		resolve func(string) string
		want    string
		notWant []string
	}{
		{
			name:    "revokemsg replacemsg preferred",
			msgType: 10000,
			content: `<sysmsg type="revokemsg"><revokemsg><replacemsg><![CDATA["张三"撤回了一条消息]]></replacemsg><content><![CDATA[旧文案]]></content></revokemsg></sysmsg>`,
			want:    `"张三"撤回了一条消息`,
		},
		{
			name:    "revokemsg content",
			msgType: 10002,
			content: `<sysmsg type="revokemsg"><revokemsg><content><![CDATA["张三"撤回了一条消息]]></content></revokemsg></sysmsg>`,
			want:    `"张三"撤回了一条消息`,
		},
		{
			name:    "revokemsg empty fallback",
			msgType: 10000,
			content: `<sysmsg type="revokemsg"><revokemsg></revokemsg></sysmsg>`,
			want:    `[撤回了一条消息]`,
		},
		{
			name:    "delchatroommember plain",
			msgType: 10000,
			content: `<sysmsg type="delchatroommember"><delchatroommember><plain><![CDATA["张三"退出了群聊]]></plain><text><![CDATA[fallback]]></text></delchatroommember></sysmsg>`,
			want:    `"张三"退出了群聊`,
		},
		{
			name:    "delchatroommember text fallback",
			msgType: 10000,
			content: `<sysmsg type="delchatroommember"><delchatroommember><text><![CDATA[<a href="x">李四</a>被移出群聊]]></text></delchatroommember></sysmsg>`,
			want:    `李四被移出群聊`,
			notWant: []string{"<a", "href"},
		},
		{
			name:    "delchatroommember empty",
			msgType: 10000,
			content: `<sysmsg type="delchatroommember"><delchatroommember></delchatroommember></sysmsg>`,
			want:    `[群成员变更]`,
		},
		{
			name:    "mmchatroomtopmsg pin",
			msgType: 10000,
			content: `<sysmsg type="mmchatroomtopmsg"><mmchatroomtopmsg><op>1</op><nickname><![CDATA[王工]]></nickname></mmchatroomtopmsg></sysmsg>`,
			want:    `王工置顶了一条群消息`,
		},
		{
			name:    "mmchatroomtopmsg unpin",
			msgType: 10000,
			content: `<sysmsg type="mmchatroomtopmsg"><mmchatroomtopmsg><op>2</op><nickname><![CDATA[王工]]></nickname></mmchatroomtopmsg></sysmsg>`,
			want:    `王工取消置顶了一条群消息`,
		},
		{
			name:    "mmchatroomtopmsg fallback",
			msgType: 10000,
			content: `<sysmsg type="mmchatroomtopmsg"><mmchatroomtopmsg><op>9</op><nickname>王工</nickname></mmchatroomtopmsg></sysmsg>`,
			want:    `[群置顶消息]`,
		},
		{
			name:    "paymsg content with tags",
			msgType: 10000,
			content: `<sysmsg type="paymsg"><paymsg><content><![CDATA[已支付 <a href="weixin://pay">查看详情</a>]]></content></paymsg></sysmsg>`,
			want:    `已支付 查看详情`,
			notWant: []string{"<a", "weixin://"},
		},
		{
			name:    "paymsg fallback",
			msgType: 10000,
			content: `<sysmsg type="paymsg"><paymsg></paymsg></sysmsg>`,
			want:    `[支付通知]`,
		},
		{
			name:    "pat resolves wxid token from root attr",
			msgType: 10000,
			content: `<sysmsg type="pat" fromusername="wxid_patter"><pat><template><![CDATA[{{$wxid$}} 拍了拍 "我"]]></template></pat></sysmsg>`,
			resolve: mapResolver(map[string]string{"wxid_patter": "张三"}),
			want:    `张三 拍了拍 "我"`,
			notWant: []string{"wxid_", "$"},
		},
		{
			name:    "pat resolves ${wxid} from pat child",
			msgType: 10000,
			content: `<sysmsg type="pat"><pat><fromusername><![CDATA[wxid_patter]]></fromusername><template><![CDATA[${wxid} 拍了拍 ${username}]]></template></pat></sysmsg>`,
			resolve: mapResolver(map[string]string{"wxid_patter": "李四"}),
			want:    `李四 拍了拍 李四`,
		},
		{
			name:    "pat unresolved fallback",
			msgType: 10000,
			content: `<sysmsg type="pat"><pat><template><![CDATA[$wxid$]]></template></pat></sysmsg>`,
			want:    `[拍一拍]`,
		},
		{
			name:    "pat resolves via context resolver",
			msgType: 10000,
			content: `<sysmsg type="pat"><pat><template><![CDATA[$wxid$ 拍了拍我的头]]></template></pat></sysmsg>`,
			resolve: func(string) string { return "张三" },
			want:    `张三 拍了拍我的头`,
			notWant: []string{"$", "wxid"},
		},
		{
			name:    "pat resolves via link list",
			msgType: 10000,
			content: `<sysmsg type="pat"><pat><template><![CDATA[$wxid$ 拍了拍 "$patted$"]]></template><link_list><link name="wxid"><memberlist><member><username>wxid_a</username><nickname>张三</nickname></member></memberlist></link><link name="patted"><title>李四</title></link></link_list></pat></sysmsg>`,
			want:    `张三 拍了拍 "李四"`,
			notWant: []string{"wxid_", "$"},
		},
		{
			name:    "unknown sysmsg type",
			msgType: 10000,
			content: `<sysmsg type="future_unknown"><secret aeskey="topsecret">should not leak</secret></sysmsg>`,
			want:    `[系统消息]`,
			notWant: []string{"<sysmsg", "topsecret", "aeskey", "should not leak"},
		},
		{
			name:    "malformed revokemsg",
			msgType: 10000,
			content: `<sysmsg type="revokemsg"><revokemsg><content>你撤回了一条消息`,
			want:    `你撤回了一条消息`,
			notWant: []string{"<sysmsg", "<content"},
		},
		{
			name:    "malformed sysmsgtemplate plain",
			msgType: 10000,
			content: `<sysmsg type="sysmsgtemplate"><sysmsgtemplate><content_template><plain>你已加入群聊`,
			want:    `你已加入群聊`,
			notWant: []string{"<sysmsg"},
		},
		{
			name:    "bom and chatroom prefix stripped",
			msgType: 10000,
			content: "\ufeffwxid_sender:\n" + `<sysmsg type="revokemsg"><revokemsg><replacemsg>你撤回了一条消息</replacemsg></revokemsg></sysmsg>`,
			want:    `你撤回了一条消息`,
		},
		{
			name:    "plaintext system notice",
			msgType: 10000,
			content: `你已添加了张三，现在可以开始聊天了。`,
			want:    `你已添加了张三，现在可以开始聊天了。`,
		},
		{
			name:    "plaintext inline weixin action link dropped",
			msgType: 10000,
			content: `你撤回了一条消息<a href="weixin://dl/revoke">重新编辑</a>`,
			want:    `你撤回了一条消息`,
			notWant: []string{"weixin://", "<a", "重新编辑"},
		},
		{
			name:    "plaintext custom link inner text kept",
			msgType: 10002,
			content: `通知：<_wc_custom_link_ href="weixin://x">查看详情</_wc_custom_link_>`,
			want:    `通知：查看详情`,
			notWant: []string{"<_wc_custom_link_", "weixin://"},
		},
		{
			name:    "voice ms rounded with minimum one second",
			msgType: 34,
			content: `<msg><voicemsg voicelength="2600" cdnurl="http://cdn" aeskey="secret"/></msg>`,
			want:    `[语音 3秒]`,
			notWant: []string{"secret", "cdnurl", "<msg"},
		},
		{
			name:    "voice short clips minimum one second",
			msgType: 34,
			content: `<msg><voicemsg voicelength="300"/></msg>`,
			want:    `[语音 1秒]`,
		},
		{
			name:    "voice missing length",
			msgType: 34,
			content: `<msg><voicemsg/></msg>`,
			want:    `[语音]`,
		},
		{
			name:    "video seconds",
			msgType: 43,
			content: `<msg><videomsg playlength="12" aeskey="secret"/></msg>`,
			want:    `[视频 12秒]`,
			notWant: []string{"secret", "<msg"},
		},
		{
			name:    "video missing length",
			msgType: 43,
			content: `<msg><videomsg/></msg>`,
			want:    `[视频]`,
		},
		{
			name:    "sticker never leaks aeskey",
			msgType: 47,
			content: `<msg><emoji aeskey="aeskeysecret" cdnurl="http://cdn.example/x" tpauthkey="tpauthsecret" md5="md5hash"/></msg>`,
			want:    `[动画表情]`,
			notWant: []string{"aeskey", "cdnurl", "tpauth", "md5", "secret"},
		},
		{
			name:    "sticker empty",
			msgType: 47,
			content: "",
			want:    `[动画表情]`,
		},
		{
			name:    "location poiname preferred",
			msgType: 48,
			content: `<msg><location poiname="青岛港大厦" label="市北区港华路"/></msg>`,
			want:    `[位置] 青岛港大厦`,
		},
		{
			name:    "location label fallback",
			msgType: 48,
			content: `<msg><location label="市北区港华路"/></msg>`,
			want:    `[位置] 市北区港华路`,
		},
		{
			name:    "location empty",
			msgType: 48,
			content: `<msg><location/></msg>`,
			want:    `[位置]`,
		},
		{
			name:    "namecard nickname",
			msgType: 42,
			content: `<?xml version="1.0"?><msg bigheadimgurl="http://x" username="wxid_zhang" nickname="张三" alias="zs" province="山东"/>`,
			want:    `[名片] 张三`,
			notWant: []string{"wxid_zhang", "bigheadimgurl", "<?xml"},
		},
		{
			name:    "namecard missing nickname",
			msgType: 42,
			content: `<msg username="wxid_zhang"/>`,
			want:    `[名片]`,
			notWant: []string{"wxid_zhang", "<msg"},
		},
		{
			name:    "voip bubble msg",
			msgType: 50,
			content: `<msg><voipmsg><VoIPBubbleMsg><msg><![CDATA[通话时长 01:23]]></msg></VoIPBubbleMsg></voipmsg></msg>`,
			want:    `[通话] 通话时长 01:23`,
		},
		{
			name:    "voip empty fallback",
			msgType: 50,
			content: `<msg><voipmsg><VoIPBubbleMsg><msg></msg></VoIPBubbleMsg></voipmsg></msg>`,
			want:    `[语音/视频通话]`,
		},
		{
			name:    "unknown non-text type starting with sysmsg",
			msgType: 9999,
			content: `<sysmsg type="revokemsg"><revokemsg><content>系统撤回</content></revokemsg></sysmsg>`,
			want:    `系统撤回`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatWeChatMessageContent(tc.msgType, tc.content, tc.resolve)
			if got != tc.want {
				t.Fatalf("FormatWeChatMessageContent(%d) = %q, want %q", tc.msgType, got, tc.want)
			}
			for _, bad := range append([]string{"<sysmsg", "<?xml", "<voipmsg"}, tc.notWant...) {
				if bad != "" && strings.Contains(strings.ToLower(got), strings.ToLower(bad)) {
					t.Fatalf("output leaked %q: %q", bad, got)
				}
			}
		})
	}
}

func TestV153FormatSysMsgBoundsAndMalformedSafety(t *testing.T) {
	// Oversized payload is bounded and never returns raw XML.
	huge := `<sysmsg type="revokemsg"><revokemsg><content>` + strings.Repeat("长", 200000) + `</content></revokemsg></sysmsg>`
	got := FormatWeChatMessageContent(10000, huge, nil)
	if strings.Contains(got, "<sysmsg") || strings.Contains(got, "<content") {
		t.Fatalf("oversized payload leaked XML: %q", got[:min(len(got), 80)])
	}
	if n := len([]rune(got)); n > maxSysMsgTextRunes {
		t.Fatalf("oversized output runes = %d, want <= %d", n, maxSysMsgTextRunes)
	}

	// Malformed and hostile payloads never panic.
	for _, raw := range []string{
		"<sysmsg", "<sysmsg type=", "<sysmsg type=\"revokemsg\"><![CDATA[unterminated",
		"<?xml version=\"1.0\"?><sysmsg", "<msg><img aeskey=\"secret\">", "<", ">>>>", "\x00\xff<sysmsg",
		`<sysmsg type="sysmsgtemplate"><sysmsgtemplate><content_template><link_list><link name="$"><memberlist><member></member></memberlist></link></link_list>`,
	} {
		_ = FormatWeChatMessageContent(10000, raw, func(s string) string { return s })
		_ = FormatWeChatMessageContent(34, raw, nil)
		_ = FormatWeChatMessageContent(48, raw, nil)
		_ = FormatWeChatMessageContent(42, raw, nil)
		_ = FormatWeChatMessageContent(50, raw, nil)
	}

	// Location and namecard are capped to 120 / 80 runes.
	longLoc := strings.Repeat("地", 300)
	loc := FormatWeChatMessageContent(48, `<msg><location poiname="`+longLoc+`"/></msg>`, nil)
	if !strings.HasPrefix(loc, "[位置] ") || len([]rune(loc)) != len([]rune("[位置] "))+maxSysMsgLocRunes {
		t.Fatalf("location cap = %q (runes %d)", loc, len([]rune(loc)))
	}
	longNick := strings.Repeat("名", 200)
	card := FormatWeChatMessageContent(42, `<msg nickname="`+longNick+`"/>`, nil)
	if !strings.HasPrefix(card, "[名片] ") || len([]rune(card)) != len([]rune("[名片] "))+maxSysMsgNameRunes {
		t.Fatalf("namecard cap = %q (runes %d)", card, len([]rune(card)))
	}
}

func TestV153ParseAtUserListDirect(t *testing.T) {
	atSelf, atAll, hasOther, others := parseAtUserList(`<msgsource><atuserlist><![CDATA[wxid_self,announcement@all]]></atuserlist></msgsource>`, "wxid_self", nil)
	if !atSelf || !atAll || hasOther || others != "" {
		t.Fatalf("flags/others = %v %v %v %q", atSelf, atAll, hasOther, others)
	}

	// Raw wxids never leak without a resolver, but still count as other mentions.
	if _, _, hasOther, others := parseAtUserList(`<msgsource><atuserlist>wxid_a,wxid_b</atuserlist></msgsource>`, "wxid_self", nil); others != "" || !hasOther {
		t.Fatalf("raw wxid handling: hasOther=%v others=%q", hasOther, others)
	}

	// Dedupe + display resolution + self excluded from AtOthers.
	names := map[string]string{"wxid_a": "张三", "wxid_b": "李四", "wxid_c": "王五"}
	atSelf, atAll, hasOther, others = parseAtUserList(
		`<msgsource><atuserlist>wxid_a,wxid_a,wxid_self,wxid_b,notify@all,wxid_c,wxid_unknown,wxid_a</atuserlist></msgsource>`,
		"wxid_self", mapResolver(names),
	)
	if !atSelf || !atAll || !hasOther {
		t.Fatalf("expected self+all+other flags, got %v %v %v", atSelf, atAll, hasOther)
	}
	if others != "张三、李四、王五" {
		t.Fatalf("others = %q", others)
	}

	// Caps display at 6 names and 120 runes while still scanning tokens past
	// the cap for self/@all/other facts.
	many := make(map[string]string, 12)
	ids := make([]string, 0, 12)
	for i := 0; i < 10; i++ {
		id := "wxid_p" + string(rune('a'+i))
		ids = append(ids, id)
		many[id] = strings.Repeat("名", 10) + string(rune('A'+i))
	}
	ids = append(ids, "wxid_self", "announcement@all")
	atSelf, atAll, hasOther, capped := parseAtUserList(`<msgsource><atuserlist>`+strings.Join(ids, ",")+`</atuserlist></msgsource>`, "wxid_self", mapResolver(many))
	if got := len(strings.Split(capped, "、")); got != 6 {
		t.Fatalf("capped name count = %d (%q)", got, capped)
	}
	if len([]rune(capped)) > maxAtOthersRunes {
		t.Fatalf("capped runes = %d", len([]rune(capped)))
	}
	if !atSelf || !atAll || !hasOther {
		t.Fatalf("flags lost after display cap: self=%v all=%v other=%v", atSelf, atAll, hasOther)
	}

	// A single overlong name is trimmed to the rune cap.
	_, _, _, single := parseAtUserList(`<msgsource><atuserlist>wxid_a</atuserlist></msgsource>`, "", mapResolver(map[string]string{"wxid_a": strings.Repeat("长", 200)}))
	if len([]rune(single)) != maxAtOthersRunes {
		t.Fatalf("single name cap runes = %d", len([]rune(single)))
	}
}

func TestV153ReaderFormatsSystemAndNonTextMessages(t *testing.T) {
	base := int64(1798030000)
	joinXML := `<?xml version="1.0" encoding="UTF-8"?><sysmsg type="sysmsgtemplate"><sysmsgtemplate><content_template type="tmpl_type_profile"><plain><![CDATA["$username$"邀请"$names$"加入了群聊]]></plain><template><![CDATA["$username$"邀请"$names$"加入了群聊]]></template><link_list><link name="username" type="link_profile"><memberlist><member><username><![CDATA[wxid_zhang]]></username><nickname><![CDATA[张三]]></nickname></member></memberlist></link><link name="names" type="link_profile"><memberlist><member><username><![CDATA[wxid_li]]></username></member><member><username><![CDATA[wxid_self]]></username></member></memberlist></link></link_list></content_template></sysmsgtemplate></sysmsg>`
	opts := testutil.SyntheticAccountOptions{
		Wxid: "wxid_self",
		Contacts: []testutil.Contact{
			{Username: "wxid_self", Remark: "我的备注", NickName: "皖桐"},
			{Username: testGroup, Remark: "项目群"},
			{Username: "wxid_zhang", Remark: "张三"},
			{Username: "wxid_li", NickName: "李四昵称"},
		},
		ChatRooms: []testutil.ChatRoomRow{
			{Username: testGroup, Owner: "wxid_self", ExtBuffer: protoRoomData(
				[2]string{"wxid_self", "皖桐-群名片"},
				[2]string{"wxid_li", "李四群名片"},
			)},
		},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 10000, Content: joinXML},
			{Talker: testGroup, Seq: 2, Time: base + 1, Type: 10002, Content: `<sysmsg type="revokemsg"><revokemsg><content><![CDATA["张三"撤回了一条消息]]></content></revokemsg></sysmsg>`},
			{Talker: testGroup, Seq: 3, Time: base + 2, Type: 34, Content: `<msg><voicemsg voicelength="2600"/></msg>`},
			{Talker: testGroup, Seq: 4, Time: base + 3, Type: 43, Content: `<msg><videomsg playlength="12"/></msg>`},
			{Talker: testGroup, Seq: 5, Time: base + 4, Type: 47, Content: `<msg><emoji aeskey="aeskeysecret" cdnurl="http://cdn" tpauthkey="tpauthsecret" md5="abc"/></msg>`},
			{Talker: testGroup, Seq: 6, Time: base + 5, Type: 48, Content: `<msg><location poiname="青岛港大厦" label="地址"/></msg>`},
			{Talker: testGroup, Seq: 7, Time: base + 6, Type: 42, Content: `<?xml version="1.0"?><msg username="wxid_zhang" nickname="王工名片"/>`},
			{Talker: testGroup, Seq: 8, Time: base + 7, Type: 50, Content: `<msg><voipmsg><VoIPBubbleMsg><msg><![CDATA[通话时长 01:23]]></msg></VoIPBubbleMsg></voipmsg></msg>`},
			{Talker: testGroup, Seq: 9, Time: base + 8, Type: 10000, Content: "wxid_zhang:\n你撤回了一条消息<a href=\"weixin://dl/revoke\">重新编辑</a>"},
			{Talker: testGroup, Seq: 10, Time: base + 9, Type: 1, Content: `<sysmsg type="revokemsg"><revokemsg><content>普通类型内系统撤回</content></revokemsg></sysmsg>`},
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
	if len(msgs) != 10 {
		t.Fatalf("messages = %d", len(msgs))
	}
	wantContent := []string{
		`"张三"邀请"李四群名片、我的备注"加入了群聊`,
		`"张三"撤回了一条消息`,
		`[语音 3秒]`,
		`[视频 12秒]`,
		`[动画表情]`,
		`[位置] 青岛港大厦`,
		`[名片] 王工名片`,
		`[通话] 通话时长 01:23`,
		`你撤回了一条消息`,
		`普通类型内系统撤回`,
	}
	for i, want := range wantContent {
		if msgs[i].Content != want {
			t.Errorf("seq %d content = %q, want %q", msgs[i].Seq, msgs[i].Content, want)
		}
		lower := strings.ToLower(msgs[i].Content)
		for _, bad := range []string{"<sysmsg", "<msg", "<?xml", "aeskey", "tpauthkey", "cdnurl", "wxid_"} {
			if strings.Contains(lower, bad) {
				t.Errorf("seq %d leaked %q: %q", msgs[i].Seq, bad, msgs[i].Content)
			}
		}
	}
	// System notice types never attribute the chatroom as sender.
	for _, i := range []int{0, 1, 8} {
		m := msgs[i]
		if m.IsSelf || m.Sender != "" || m.SenderName != "系统消息" {
			t.Errorf("system seq %d attribution = self:%v sender:%q name:%q", m.Seq, m.IsSelf, m.Sender, m.SenderName)
		}
	}

	// Context rendering scrubs secrets, formats legacy raw XML defensively and
	// keeps system notices unattributed.
	ctxRes, err := r.GetContextAround(ctx, testGroup, 1, 0, 0, 2)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	if len(ctxRes.Messages) != 3 {
		t.Fatalf("context messages = %d", len(ctxRes.Messages))
	}
	if ctxRes.Messages[0].Content != wantContent[0] || ctxRes.Messages[0].SenderName != "系统消息" || ctxRes.Messages[0].Sender != "" || ctxRes.Messages[0].IsSelf {
		t.Fatalf("context system message = %+v", ctxRes.Messages[0])
	}
	legacy := r.contextMessageFrom(ctx, testGroup, true, Message{
		Seq: 1, Time: base, Type: 10000, IsSelf: true, Sender: testGroup,
		Content: `<sysmsg type="revokemsg"><revokemsg><content><![CDATA["张三"撤回了一条消息 key sk-live-secret12345678]]></content></revokemsg></sysmsg>`,
	}, false)
	if legacy.Sender != "" || legacy.SenderName != "系统消息" || legacy.IsSelf {
		t.Fatalf("defensive context system attribution = %+v", legacy)
	}
	if strings.Contains(legacy.Content, "<sysmsg") || strings.Contains(legacy.Content, "sk-live-secret12345678") {
		t.Fatalf("defensive context leaked = %q", legacy.Content)
	}
	rawGuard := r.contextMessageFrom(ctx, testGroup, true, Message{Seq: 2, Time: base, Type: 1, Content: `<sysmsg type="revokemsg">raw`}, false)
	if strings.Contains(rawGuard.Content, "<sysmsg") {
		t.Fatalf("raw sysmsg guard failed: %q", rawGuard.Content)
	}
}

func TestV153ReaderAtUserListAndSelfAliases(t *testing.T) {
	base := int64(1798040000)
	opts := testutil.SyntheticAccountOptions{
		Wxid: "wxid_self",
		Contacts: []testutil.Contact{
			{Username: "wxid_self", Remark: "我的备注", NickName: "皖桐"},
			{Username: testGroup, Remark: "项目群"},
			{Username: "wxid_zhang", Remark: "张三"},
			{Username: "wxid_li", NickName: "李四昵称"},
		},
		ChatRooms: []testutil.ChatRoomRow{
			{Username: testGroup, Owner: "wxid_self", ExtBuffer: protoRoomData(
				[2]string{"wxid_self", "皖桐-群名片"},
				[2]string{"wxid_li", "李四群名片"},
			)},
		},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "wxid_zhang:\n明天你负责汇报", Source: `<msgsource><atuserlist><![CDATA[wxid_self]]></atuserlist></msgsource>`},
			{Talker: testGroup, Seq: 2, Time: base + 1, Type: 1, Content: "wxid_zhang:\n请准备材料", CompressSource: `<msgsource><atuserlist>wxid_self,wxid_li</atuserlist></msgsource>`},
			{Talker: testGroup, Seq: 3, Time: base + 2, Type: 1, Content: "wxid_zhang:\n全体注意", CompressSource: `<msgsource><atuserlist>announcement@all</atuserlist></msgsource>`},
			{Talker: testGroup, Seq: 4, Time: base + 3, Type: 1, Content: "wxid_zhang:\n@所有人 下午开会"},
			{Talker: testGroup, Seq: 5, Time: base + 4, Type: 1, Content: "wxid_zhang:\n请张三和四看一下", Source: `<msgsource><atuserlist>wxid_zhang,wxid_li,wxid_unknown,wxid_self</atuserlist></msgsource>`},
			{Talker: testGroup, Seq: 6, Time: base + 5, Type: 1, Content: "wxid_zhang:\n重复和未知", Source: `<msgsource><atuserlist>wxid_zhang,wxid_zhang,wxid_unknown</atuserlist></msgsource>`},
			{Talker: testFriend, Seq: 1, Time: base + 6, Type: 1, Content: "私聊里 @所有人 不应算群提醒"},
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
		t.Fatalf("GetMessages group: %v", err)
	}
	if len(msgs) != 6 {
		t.Fatalf("group messages = %d", len(msgs))
	}
	// Seq 1: plain source atuserlist self.
	if !msgs[0].AtSelf || msgs[0].AtAll || msgs[0].AtOthers != "" {
		t.Errorf("seq1 at flags = self:%v all:%v others:%q", msgs[0].AtSelf, msgs[0].AtAll, msgs[0].AtOthers)
	}
	// Seq 2: zstd-compressed source, self + other resolved via chat_room card.
	if !msgs[1].AtSelf || msgs[1].AtAll || msgs[1].AtOthers != "李四群名片" {
		t.Errorf("seq2 at flags = self:%v all:%v others:%q", msgs[1].AtSelf, msgs[1].AtAll, msgs[1].AtOthers)
	}
	if msgs[1].Source == "" {
		t.Errorf("seq2 Source should remain populated for compatibility")
	}
	// Seq 3: announcement@all from compressed source.
	if msgs[2].AtSelf || !msgs[2].AtAll || msgs[2].AtOthers != "" {
		t.Errorf("seq3 at flags = self:%v all:%v others:%q", msgs[2].AtSelf, msgs[2].AtAll, msgs[2].AtOthers)
	}
	// Seq 4: text fallback @所有人.
	if msgs[3].AtSelf || !msgs[3].AtAll {
		t.Errorf("seq4 at flags = self:%v all:%v", msgs[3].AtSelf, msgs[3].AtAll)
	}
	// Seq 5: AtSelf persists even with other mentions; others are needed names.
	if !msgs[4].AtSelf || msgs[4].AtAll || msgs[4].AtOthers != "张三、李四群名片" {
		t.Errorf("seq5 at flags = self:%v all:%v others:%q", msgs[4].AtSelf, msgs[4].AtAll, msgs[4].AtOthers)
	}
	// Seq 6: dedupe + unknown raw wxid suppressed.
	if msgs[5].AtSelf || msgs[5].AtAll || msgs[5].AtOthers != "张三" {
		t.Errorf("seq6 at flags = self:%v all:%v others:%q", msgs[5].AtSelf, msgs[5].AtAll, msgs[5].AtOthers)
	}

	// Private chat text @所有人 must not set AtAll.
	privateMsgs, err := r.GetMessages(ctx, testFriend, MessageQuery{})
	if err != nil || len(privateMsgs) != 1 {
		t.Fatalf("private messages = %+v %v", privateMsgs, err)
	}
	if privateMsgs[0].AtAll || privateMsgs[0].AtSelf {
		t.Errorf("private message loaned group flags: %+v", privateMsgs[0])
	}

	// SelfAliases: group card first, then contact nickname + remark, deduped, no raw wxid.
	aliases := r.SelfAliases(ctx, testGroup)
	wantAliases := []string{"皖桐-群名片", "皖桐", "我的备注"}
	if len(aliases) != len(wantAliases) {
		t.Fatalf("group self aliases = %v, want %v", aliases, wantAliases)
	}
	for i := range wantAliases {
		if aliases[i] != wantAliases[i] {
			t.Fatalf("group self aliases = %v, want %v", aliases, wantAliases)
		}
	}
	if svcAliases := svc.SelfAliases(ctx, acc.Wxid, testGroup); len(svcAliases) != len(wantAliases) || svcAliases[0] != wantAliases[0] {
		t.Fatalf("service self aliases = %v", svcAliases)
	}
	if svcAliases := svc.SelfAliases(ctx, "", testGroup); len(svcAliases) != len(wantAliases) || svcAliases[0] != wantAliases[0] {
		t.Fatalf("service self aliases (default account) = %v", svcAliases)
	}
	// Without a group card (private chat context), nickname + remark remain.
	privateAliases := r.SelfAliases(ctx, testFriend)
	if len(privateAliases) != 2 || privateAliases[0] != "皖桐" || privateAliases[1] != "我的备注" {
		t.Fatalf("private self aliases = %v", privateAliases)
	}
	// Accounts with only raw wxid metadata never emit raw identifiers.
	rawOnly := &Reader{
		Root:     t.TempDir(),
		SelfWxid: "wxid_raw_self",
		contacts: map[string]contactEntry{"wxid_raw_self": {display: "wxid_raw_self", nickname: "wxid_raw_self"}},
		roomMembers: map[string]map[string]string{
			testGroup: {"wxid_raw_self": "wxid_raw_self"},
		},
		cacheLoaded: true,
	}
	if got := rawOnly.SelfAliases(ctx, testGroup); len(got) != 0 {
		t.Fatalf("raw-only self aliases leaked: %v", got)
	}
	if got := (&Reader{Root: t.TempDir()}).SelfAliases(ctx, testGroup); len(got) != 0 {
		t.Fatalf("empty self aliases = %v", got)
	}
}

// Ensure Message stays comparable with == after adding mention fields.
func TestV153MessageRemainsComparable(t *testing.T) {
	a := Message{Talker: testGroup, Seq: 1, Content: "x", AtSelf: true, AtAll: false, AtOthers: "张三"}
	b := a
	if a != b {
		t.Fatal("identical messages must compare equal")
	}
	b.AtOthers = "李四"
	if a == b {
		t.Fatal("differing mention metadata must compare unequal")
	}
	_ = time.Now
}
