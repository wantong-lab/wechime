package wechat

import (
	"context"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestParseAppMsgQuoteReply(t *testing.T) {
	// Plain quote reply with XML <type>.
	raw := `<msg><appmsg><title>好的，收到</title><type>57</type>` +
		`<refermsg><type>1</type><displayname>王工</displayname><content>明天下午三点前提交项目报告</content></refermsg>` +
		`</appmsg></msg>`
	got := ParseAppMsg(raw, 0)
	if got.Subtype != 57 || got.IsNoise {
		t.Fatalf("subtype/noise = %d/%v", got.Subtype, got.IsNoise)
	}
	wantDisplay := "回复 王工「明天下午三点前提交项目报告」：好的，收到"
	if got.DisplayText != wantDisplay {
		t.Fatalf("DisplayText = %q, want %q", got.DisplayText, wantDisplay)
	}
	if got.Quote == nil || got.Quote.ReferSender != "王工" || got.Quote.ReferContent != "明天下午三点前提交项目报告" {
		t.Fatalf("Quote = %+v", got.Quote)
	}

	// highSubtype fallback when <type> is absent.
	rawNoType := `<msg><appmsg><title>我来看一下</title>` +
		`<refermsg><displayname>李四</displayname><content>数据对不上</content></refermsg>` +
		`</appmsg></msg>`
	got = ParseAppMsg(rawNoType, 57)
	if got.Subtype != 57 || got.Quote == nil || got.Quote.ReferContent != "数据对不上" {
		t.Fatalf("highSubtype fallback = %+v", got)
	}
	if got.DisplayText != "回复 李四「数据对不上」：我来看一下" {
		t.Fatalf("fallback DisplayText = %q", got.DisplayText)
	}

	// Nested XML quote inside refermsg.content is unescaped and its <title> used.
	nested := `<msg><appmsg><title>好的</title><type>57</type><refermsg><displayname>张三</displayname>` +
		`<content>&lt;msg&gt;&lt;appmsg&gt;&lt;title&gt;周五下午组会&lt;/title&gt;&lt;type&gt;1&lt;/type&gt;&lt;/appmsg&gt;&lt;/msg&gt;</content>` +
		`</refermsg></appmsg></msg>`
	got = ParseAppMsg(nested, 57)
	if got.Quote == nil || got.Quote.ReferContent != "周五下午组会" {
		t.Fatalf("nested quote content = %+v", got.Quote)
	}
	if got.DisplayText != "回复 张三「周五下午组会」：好的" {
		t.Fatalf("nested quote display = %q", got.DisplayText)
	}

	// Nested XML without an inner title falls back to [引用消息].
	nestedNoTitle := `<msg><appmsg><title>嗯</title><type>57</type><refermsg><displayname>张三</displayname>` +
		`<content>&lt;msg&gt;&lt;appmsg&gt;&lt;type&gt;3&lt;/type&gt;&lt;/appmsg&gt;&lt;/msg&gt;</content>` +
		`</refermsg></appmsg></msg>`
	got = ParseAppMsg(nestedNoTitle, 57)
	if got.Quote == nil || got.Quote.ReferContent != "[引用消息]" {
		t.Fatalf("nested no-title quote = %+v", got.Quote)
	}

	// Missing displayname defaults to 对方; missing refer content leaves title alone.
	noSender := `<msg><appmsg><title>收到</title><type>57</type><refermsg><content>请确认时间</content></refermsg></appmsg></msg>`
	got = ParseAppMsg(noSender, 0)
	if got.DisplayText != "回复 对方「请确认时间」：收到" {
		t.Fatalf("no sender display = %q", got.DisplayText)
	}
	noRefer := `<msg><appmsg><title>只剩回复</title><type>57</type></appmsg></msg>`
	got = ParseAppMsg(noRefer, 0)
	if got.DisplayText != "只剩回复" {
		t.Fatalf("no refer display = %q", got.DisplayText)
	}

	// Refer content is clamped to 240 runes.
	longRef := strings.Repeat("字", 300)
	longXML := `<msg><appmsg><title>好</title></appmsg><appmsg><type>57</type><title>好</title>` +
		`<refermsg><displayname>甲</displayname><content>` + longRef + `</content></refermsg></appmsg></msg>`
	// Use proper single appmsg root.
	longXML = `<msg><appmsg><title>好</title><type>57</type><refermsg><displayname>甲</displayname><content>` + longRef + `</content></refermsg></appmsg></msg>`
	got = ParseAppMsg(longXML, 57)
	if got.Quote == nil || len([]rune(got.Quote.ReferContent)) != 240 {
		t.Fatalf("refer content clamp = %d runes", len([]rune(got.Quote.ReferContent)))
	}

	// Chatroom prefix before <msg> is stripped.
	prefixed := "wxid_abc123:\n" + raw
	got = ParseAppMsg(prefixed, 0)
	if got.Subtype != 57 || got.Quote == nil || got.Quote.ReferSender != "王工" {
		t.Fatalf("chatroom prefix parse = %+v", got)
	}

	// Malformed XML falls back to highSubtype + tag title extraction.
	malformed := `<msg><appmsg><title>明天交材料</title><refermsg><content>broken`
	got = ParseAppMsg(malformed, 57)
	if got.Subtype != 57 {
		t.Fatalf("malformed subtype = %d", got.Subtype)
	}
	if got.DisplayText != "明天交材料" {
		t.Fatalf("malformed display = %q", got.DisplayText)
	}
}

func TestParseAppMsgFileAndCards(t *testing.T) {
	fileXML := `<msg><appmsg><title>项目方案.pdf</title><type>6</type>` +
		`<appattach><fileext>pdf</fileext><totallen>204800</totallen></appattach></appmsg></msg>`
	got := ParseAppMsg(fileXML, 0)
	if got.Subtype != 6 || got.DisplayText != "[文件] 项目方案.pdf" || got.IsNoise {
		t.Fatalf("file parse = %+v", got)
	}
	if got.Attachment == nil || got.Attachment.FileName != "项目方案.pdf" ||
		got.Attachment.FileExt != "pdf" || got.Attachment.FileSize != 204800 {
		t.Fatalf("attachment = %+v", got.Attachment)
	}

	// Malformed file XML with highSubtype 6 still produces structured attachment.
	got = ParseAppMsg(`<msg><appmsg><title>notes.docx</title>`, 6)
	if got.Subtype != 6 || got.DisplayText != "[文件] notes.docx" ||
		got.Attachment == nil || got.Attachment.FileName != "notes.docx" {
		t.Fatalf("malformed file fallback = %+v", got)
	}

	linkXML := `<msg><appmsg><title>技术文章</title><des>深入理解 Go 调度器</des><appname>技术公众号</appname><type>5</type></appmsg></msg>`
	got = ParseAppMsg(linkXML, 0)
	if got.Subtype != 5 || got.DisplayText != "[链接] 技术文章 — 深入理解 Go 调度器" || got.IsNoise {
		t.Fatalf("link parse = %+v", got)
	}
	if got.Card == nil || got.Card.Kind != "link" || got.Card.Title != "技术文章" ||
		got.Card.Description != "深入理解 Go 调度器" || got.Card.AppName != "技术公众号" {
		t.Fatalf("link card = %+v", got.Card)
	}

	// Description clamps to 200 runes; empty description omits em-dash suffix.
	longDes := strings.Repeat("长", 250)
	got = ParseAppMsg(`<msg><appmsg><title>标题</title><des>`+longDes+`</des><type>5</type></appmsg></msg>`, 0)
	if got.Card == nil || len([]rune(got.Card.Description)) != 200 {
		t.Fatalf("description clamp = %d", len([]rune(got.Card.Description)))
	}
	got = ParseAppMsg(`<msg><appmsg><title>只有标题</title><type>5</type></appmsg></msg>`, 0)
	if got.DisplayText != "[链接] 只有标题" {
		t.Fatalf("empty description display = %q", got.DisplayText)
	}

	miniXML := `<msg><appmsg><title>示例小程序</title><des>点餐入口</des><appname>示例应用</appname><type>33</type></appmsg></msg>`
	got = ParseAppMsg(miniXML, 0)
	if got.Subtype != 33 || got.DisplayText != "[小程序] 示例小程序 — 点餐入口" || got.IsNoise {
		t.Fatalf("miniprogram parse = %+v", got)
	}
	if got.Card == nil || got.Card.Kind != "miniprogram" || got.Card.AppName != "示例应用" {
		t.Fatalf("miniprogram card = %+v", got.Card)
	}
	mini36 := `<msg><appmsg><title>文档小程序</title><sourcedisplayname>来源显示名</sourcedisplayname><type>36</type></appmsg></msg>`
	got = ParseAppMsg(mini36, 36)
	if got.Subtype != 36 || got.Card == nil || got.Card.Kind != "miniprogram" || got.Card.AppName != "来源显示名" {
		t.Fatalf("subtype 36 sourcedisplayname = %+v", got)
	}

	forwardXML := `<msg><appmsg><title>项目群聊天记录</title><des>` + longDes + `</des><type>19</type></appmsg></msg>`
	got = ParseAppMsg(forwardXML, 0)
	if got.Subtype != 19 || got.Card == nil || got.Card.Kind != "forward" || got.Card.Title != "项目群聊天记录" {
		t.Fatalf("forward parse = %+v", got)
	}
	if len([]rune(got.Card.Description)) != 200 {
		t.Fatalf("forward card description clamp = %d", len([]rune(got.Card.Description)))
	}
	wantPrefix := "[合并转发] 项目群聊天记录: "
	if !strings.HasPrefix(got.DisplayText, wantPrefix) {
		t.Fatalf("forward display prefix = %q", got.DisplayText)
	}
	displayDes := strings.TrimPrefix(got.DisplayText, wantPrefix)
	if len([]rune(displayDes)) != 160 {
		t.Fatalf("forward display description = %d runes, want 160", len([]rune(displayDes)))
	}
}

func TestParseAppMsgNoiseSubtypesAndUnknown(t *testing.T) {
	cases := []struct {
		subtype int
		label   string
	}{
		{2000, "[转账]"},
		{2001, "[红包]"},
		{51, "[视频号]"},
		{62, "[动态卡片]"},
		{63, "[动态卡片]"},
		{87, "[动态卡片]"},
	}
	for _, tc := range cases {
		// XML type carries the noise subtype.
		got := ParseAppMsg(`<msg><appmsg><type>`+itoa(tc.subtype)+`</type><title>ignored</title></appmsg></msg>`, 0)
		if !got.IsNoise || got.DisplayText != tc.label || got.Subtype != tc.subtype {
			t.Fatalf("subtype %d via XML = %+v", tc.subtype, got)
		}
		// highSubtype fallback.
		got = ParseAppMsg(`not xml at all`, tc.subtype)
		if !got.IsNoise || got.DisplayText != tc.label || got.Subtype != tc.subtype {
			t.Fatalf("subtype %d via highSubtype = %+v", tc.subtype, got)
		}
	}

	// Unknown subtype with title uses the title; without title is noise.
	got := ParseAppMsg(`<msg><appmsg><type>999</type><title>自定义通知</title></appmsg></msg>`, 0)
	if got.Subtype != 999 || got.IsNoise || got.DisplayText != "自定义通知" {
		t.Fatalf("unknown with title = %+v", got)
	}
	got = ParseAppMsg(`<msg><appmsg><type>999</type></appmsg></msg>`, 0)
	if got.Subtype != 999 || !got.IsNoise || got.DisplayText != "[应用消息]" {
		t.Fatalf("unknown without title = %+v", got)
	}
	got = ParseAppMsg("", 0)
	if !got.IsNoise || got.DisplayText != "[应用消息]" {
		t.Fatalf("empty payload = %+v", got)
	}
}

func TestParseAppMsgOversizeAndControls(t *testing.T) {
	hugeTitle := strings.Repeat("超", 400*1024/len("超")+10)
	raw := `<msg><appmsg><type>5</type><title>` + hugeTitle + `</title><des>说明</des></appmsg></msg>`
	got := ParseAppMsg(raw, 0)
	if len(got.DisplayText) > 4096 {
		t.Fatalf("oversized display not clamped: %d bytes", len(got.DisplayText))
	}
	if len([]rune(got.DisplayText)) == 0 {
		t.Fatal("oversized XML produced empty display")
	}
	// The title is clamped to 240 runes.
	if got.Card == nil || len([]rune(got.Card.Title)) != 240 {
		t.Fatalf("oversized card title runes = %d", len([]rune(got.Card.Title)))
	}

	// Malformed oversized input is still bounded and never panics.
	got = ParseAppMsg(strings.Repeat("<", 300*1024), 0)
	if got.DisplayText == "" {
		t.Fatal("malformed oversized display empty")
	}

	// Control characters and newlines are collapsed out of all text fields.
	ctrl := `<msg><appmsg><title>项目` + "\x00\n\t" + `报告</title><des>第一行` + "\r\n" + `第二行</des><type>5</type></appmsg></msg>`
	got = ParseAppMsg(ctrl, 0)
	if strings.ContainsAny(got.DisplayText, "\x00\n\r\t") {
		t.Fatalf("control chars leaked into display: %q", got.DisplayText)
	}
	if got.Card == nil || got.Card.Title != "项目 报告" || got.Card.Description != "第一行 第二行" {
		t.Fatalf("control sanitized card = %+v", got.Card)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func appMsgLocalType(subtype int) int {
	return 49 | (subtype << 32)
}

func TestReaderAndContextStructuredAppMsg(t *testing.T) {
	base := int64(1798020000)
	secret := strings.Repeat("ab", 32)
	quoteXML := `<msg><appmsg><title>好的收到</title><type>57</type>` +
		`<refermsg><displayname>王工</displayname><content>明天提交报告 key=` + secret + `</content></refermsg>` +
		`</appmsg></msg>`
	opts := testutil.SyntheticAccountOptions{
		Wxid:            "wxid_appmsg_reader",
		IncludeNoiseDBs: true,
		Contacts:        []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions:        []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 50}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base, Type: appMsgLocalType(57), Content: quoteXML},
			{Talker: testFriend, Seq: 2, Time: base + 10, Type: appMsgLocalType(6), Content: `<msg><appmsg><title>方案.pdf</title><type>6</type><appattach><fileext>pdf</fileext><totallen>1234</totallen></appattach></appmsg></msg>`},
			{Talker: testFriend, Seq: 3, Time: base + 20, Type: appMsgLocalType(5), Content: `<msg><appmsg><title>文章标题</title><des>文章摘要</des><appname>来源号</appname><type>5</type></appmsg></msg>`},
			{Talker: testFriend, Seq: 4, Time: base + 30, Type: appMsgLocalType(2000), Content: `<msg><appmsg><type>2000</type><title>转账</title></appmsg></msg>`},
			{Talker: testFriend, Seq: 5, Time: base + 40, Type: 1, Content: "普通文本消息"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil || report == nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	msgs, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 5 {
		t.Fatalf("messages = %d", len(msgs))
	}
	bySeq := map[int64]Message{}
	for _, m := range msgs {
		bySeq[m.Seq] = m
	}
	m1 := bySeq[1]
	if m1.Type != 49 || m1.AppMsgType != 57 || m1.Quote == nil || m1.Quote.ReferSender != "王工" {
		t.Fatalf("seq1 = %+v", m1)
	}
	if !strings.Contains(m1.Quote.ReferContent, secret) {
		t.Fatalf("seq1 raw Quote missing content: %+v", m1.Quote)
	}
	if m1.Content != "回复 王工「明天提交报告 key="+secret+"」：好的收到" {
		t.Fatalf("seq1 display = %q", m1.Content)
	}
	m2 := bySeq[2]
	if m2.AppMsgType != 6 || m2.Attachment == nil || m2.Attachment.FileName != "方案.pdf" ||
		m2.Attachment.FileExt != "pdf" || m2.Attachment.FileSize != 1234 || m2.Content != "[文件] 方案.pdf" {
		t.Fatalf("seq2 = %+v attachment=%+v", m2, m2.Attachment)
	}
	m3 := bySeq[3]
	if m3.AppMsgType != 5 || m3.Card == nil || m3.Card.Kind != "link" ||
		m3.Card.Title != "文章标题" || m3.Card.Description != "文章摘要" ||
		m3.Card.AppName != "来源号" || m3.Content != "[链接] 文章标题 — 文章摘要" {
		t.Fatalf("seq3 = %+v card=%+v", m3, m3.Card)
	}
	m4 := bySeq[4]
	if m4.AppMsgType != 2000 || !m4.AppMsgNoise || m4.Content != "[转账]" {
		t.Fatalf("seq4 noise = %+v", m4)
	}
	if bySeq[5].Type != 1 || bySeq[5].AppMsgType != 0 || bySeq[5].Quote != nil {
		t.Fatalf("seq5 plain = %+v", bySeq[5])
	}

	// Context exposes structured fields with secret scrubbed in both content
	// and quote refer_content.
	res, err := svc.GetContextAround(ctx, acc.Wxid, testFriend, 1, 0, 0, 4)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	if len(res.Messages) != 5 {
		t.Fatalf("context messages = %d", len(res.Messages))
	}
	ctxBySeq := map[int64]ContextMessage{}
	for _, m := range res.Messages {
		ctxBySeq[m.Seq] = m
	}
	c1 := ctxBySeq[1]
	if c1.AppMsgType != 57 || c1.Quote == nil || c1.Quote.ReferSender != "王工" {
		t.Fatalf("context seq1 = %+v quote=%+v", c1, c1.Quote)
	}
	if strings.Contains(c1.Quote.ReferContent, secret) || strings.Contains(c1.Content, secret) {
		t.Fatalf("context seq1 leaked secret: quote=%q content=%q", c1.Quote.ReferContent, c1.Content)
	}
	if !strings.Contains(c1.Quote.ReferContent, "[REDACTED]") || !strings.Contains(c1.Content, "[REDACTED]") {
		t.Fatalf("context seq1 missing redaction: quote=%q content=%q", c1.Quote.ReferContent, c1.Content)
	}
	c2 := ctxBySeq[2]
	if c2.Attachment == nil || c2.Attachment.FileName != "方案.pdf" || c2.AppMsgType != 6 {
		t.Fatalf("context seq2 = %+v attachment=%+v", c2, c2.Attachment)
	}
	c3 := ctxBySeq[3]
	if c3.Card == nil || c3.Card.Kind != "link" || c3.Card.Title != "文章标题" || c3.AppMsgType != 5 {
		t.Fatalf("context seq3 = %+v card=%+v", c3, c3.Card)
	}
	c4 := ctxBySeq[4]
	if !c4.AppMsgNoise || c4.Content != "[转账]" {
		t.Fatalf("context seq4 = %+v", c4)
	}
}
