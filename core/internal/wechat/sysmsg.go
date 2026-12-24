package wechat

import (
	"encoding/xml"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"wx-todo-studio/core/internal/redact"
)

// Bounds for WeChat non-text / <sysmsg> content rendering. XML payloads are
// capped before parsing so hostile or corrupt messages can never allocate or
// loop unboundedly.
const (
	maxSysMsgXMLBytes  = 256 * 1024
	maxSysMsgTextRunes = 240
	maxSysMsgNameRunes = 80
	maxSysMsgLocRunes  = 120
	maxSysMsgVoipRunes = 120
	defaultSysMsgSep   = "、"
	maxSysMsgLinkNames = 6
	maxSysMsgLinkRunes = 120
)

var (
	sysMsgPlaceholderRe = regexp.MustCompile(`\$[A-Za-z0-9_]+\$`)
	patPlaceholderRe    = regexp.MustCompile(`\{\{\s*\$[A-Za-z0-9_]+\$\s*\}\}|\$\{[A-Za-z0-9_]+\}|\$[A-Za-z0-9_]+\$`)
)

// sysMsgRaw captures an element's inner XML so text fields may carry CDATA,
// entities or inline markup that is cleaned after parsing.
type sysMsgRaw struct {
	Inner string `xml:",innerxml"`
}

type sysMsgXML struct {
	XMLName xml.Name

	Type          string    `xml:"type,attr"`
	FromUsername  string    `xml:"fromusername,attr"`
	ToUsername    string    `xml:"tousername,attr"`
	FromUsernameE sysMsgRaw `xml:"fromusername"`
	ToUsernameE   sysMsgRaw `xml:"tousername"`

	SysMsgTemplate    *sysMsgTemplateXML `xml:"sysmsgtemplate"`
	RevokeMsg         *sysMsgRevokeXML   `xml:"revokemsg"`
	DelChatroomMember *sysMsgTextBlock   `xml:"delchatroommember"`
	TopMsg            *sysMsgTopMsgXML   `xml:"mmchatroomtopmsg"`
	PayMsg            *sysMsgPayXML      `xml:"paymsg"`
	Pat               *sysMsgPatXML      `xml:"pat"`
}

type sysMsgTemplateXML struct {
	ContentTemplate *sysMsgContentTemplateXML `xml:"content_template"`
	Plain           sysMsgRaw                 `xml:"plain"`
	Template        sysMsgRaw                 `xml:"template"`
	LinkList        *sysMsgLinkListXML        `xml:"link_list"`
}

type sysMsgContentTemplateXML struct {
	Type     string             `xml:"type,attr"`
	Plain    sysMsgRaw          `xml:"plain"`
	Template sysMsgRaw          `xml:"template"`
	LinkList *sysMsgLinkListXML `xml:"link_list"`
}

type sysMsgLinkListXML struct {
	Links []sysMsgLinkXML `xml:"link"`
}

type sysMsgLinkXML struct {
	Name          string               `xml:"name,attr"`
	Type          string               `xml:"type,attr"`
	SeparatorAttr string               `xml:"separator,attr"`
	Title         sysMsgRaw            `xml:"title"`
	Plain         sysMsgRaw            `xml:"plain"`
	Separator     sysMsgRaw            `xml:"separator"`
	MemberList    *sysMsgMemberListXML `xml:"memberlist"`
}

type sysMsgMemberListXML struct {
	SeparatorAttr string            `xml:"separator,attr"`
	Separator     sysMsgRaw         `xml:"separator"`
	Members       []sysMsgMemberXML `xml:"member"`
}

type sysMsgMemberXML struct {
	UserRaw sysMsgRaw `xml:"username"`
	NickRaw sysMsgRaw `xml:"nickname"`
}

type sysMsgRevokeXML struct {
	ReplaceMsg sysMsgRaw `xml:"replacemsg"`
	Content    sysMsgRaw `xml:"content"`
}

type sysMsgTextBlock struct {
	Plain sysMsgRaw `xml:"plain"`
	Text  sysMsgRaw `xml:"text"`
}

type sysMsgTopMsgXML struct {
	Op           sysMsgRaw `xml:"op"`
	Nickname     sysMsgRaw `xml:"nickname"`
	OpAttr       string    `xml:"op,attr"`
	NicknameAttr string    `xml:"nickname,attr"`
}

type sysMsgPayXML struct {
	Content sysMsgRaw `xml:"content"`
}

type sysMsgPatXML struct {
	Template     sysMsgRaw          `xml:"template"`
	TemplateAttr string             `xml:"template,attr"`
	Plain        sysMsgRaw          `xml:"plain"`
	ReplaceMsg   sysMsgRaw          `xml:"replacemsg"`
	LinkList     *sysMsgLinkListXML `xml:"link_list"`
	FromUsername sysMsgRaw          `xml:"fromusername"`
	ToUsername   sysMsgRaw          `xml:"tousername"`
	Username     sysMsgRaw          `xml:"username"`
	Wxid         sysMsgRaw          `xml:"wxid"`

	FromUsernameAttr string `xml:"fromusername,attr"`
	ToUsernameAttr   string `xml:"tousername,attr"`
	UsernameAttr     string `xml:"username,attr"`
	WxidAttr         string `xml:"wxid,attr"`
}

// needsContentFormatting reports whether a decoded message type/content pair
// must pass through FormatWeChatMessageContent before display.
func needsContentFormatting(msgType int, content string) bool {
	switch msgType {
	case 10000, 10002, 34, 42, 43, 47, 48, 50:
		return true
	default:
		return looksLikeSysMsgXMLStart(content)
	}
}

// FormatWeChatMessageContent converts raw WeChat non-text / system payloads
// into bounded human-readable display text. It never returns raw XML, CDN
// aeskey/tpauthkey values or unresolved $placeholder$ tokens. The optional
// resolve callback maps a member wxid/username to a display name (names that
// still look like raw wxid identifiers are discarded). Malformed content never
// panics and degrades to a safe bracketed label.
func FormatWeChatMessageContent(msgType int, content string, resolve func(string) string) string {
	switch msgType {
	case 10000, 10002:
		return guardSysMsgOutput(formatSystemMessage(content, resolve), "[系统消息]")
	case 34:
		return guardSysMsgOutput(formatVoiceMessage(content), "[语音]")
	case 43:
		return guardSysMsgOutput(formatVideoMessage(content), "[视频]")
	case 47:
		return "[动画表情]"
	case 48:
		return guardSysMsgOutput(formatLocationMessage(content), "[位置]")
	case 42:
		return guardSysMsgOutput(formatNameCardMessage(content), "[名片]")
	case 50:
		return guardSysMsgOutput(formatVoIPMessage(content), "[语音/视频通话]")
	default:
		if looksLikeSysMsgXMLStart(content) {
			return guardSysMsgOutput(formatSystemMessage(content, resolve), "[系统消息]")
		}
		return content
	}
}

func guardSysMsgOutput(out, fallback string) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return fallback
	}
	lower := strings.ToLower(out)
	if strings.Contains(lower, "<sysmsg") || strings.Contains(lower, "<voipmsg") ||
		strings.Contains(lower, "<?xml") || strings.Contains(lower, "<msgsource") {
		return fallback
	}
	return clampSysMsgRunes(out, maxSysMsgTextRunes)
}

// boundSysMsgContent strips a UTF-8 BOM and a leading chatroom sender prefix
// such as "wxid_abc:\n" before the first '<', then bounds the XML payload.
func boundSysMsgContent(raw string) string {
	s := strings.TrimPrefix(raw, "\ufeff")
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '<'); idx > 0 && idx <= 128 {
		prefix := s[:idx]
		if strings.HasSuffix(strings.TrimSpace(prefix), ":") ||
			strings.HasSuffix(prefix, "\n") || strings.HasSuffix(prefix, "\r") {
			s = strings.TrimSpace(s[idx:])
		}
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, "\ufeff"))
	if len(s) > maxSysMsgXMLBytes {
		s = s[:maxSysMsgXMLBytes]
	}
	return s
}

// looksLikeSysMsgXMLStart reports whether content is a raw <sysmsg> payload
// (optionally preceded by an XML declaration).
func looksLikeSysMsgXMLStart(raw string) bool {
	s := boundSysMsgContent(raw)
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "<?xml") {
		end := strings.Index(lower, "?>")
		if end < 0 {
			return false
		}
		lower = strings.TrimSpace(lower[end+2:])
	}
	return hasTagPrefix(lower, "sysmsg")
}

func hasTagPrefix(lower, tag string) bool {
	prefix := "<" + tag
	if !strings.HasPrefix(lower, prefix) {
		return false
	}
	if len(lower) == len(prefix) {
		return true
	}
	switch lower[len(prefix)] {
	case '>', '/', ' ', '\t', '\n', '\r':
		return true
	}
	return false
}

// isRawWeChatIdentifier reports whether s looks like a raw internal WeChat id
// that must never be shown to the user or sent to an LLM prompt.
func isRawWeChatIdentifier(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, "wxid_") || strings.HasPrefix(t, "gh_") {
		return true
	}
	if strings.HasSuffix(t, "@chatroom") || strings.HasSuffix(t, "@openim") ||
		strings.HasSuffix(t, "@im.chatroom") {
		return true
	}
	switch t {
	case "announcement@all", "notify@all", "filehelper", "weixin", "floatbottle":
		return true
	}
	return false
}

func clampSysMsgRunes(s string, max int) string {
	if max <= 0 || s == "" || utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

func formatSystemMessage(content string, resolve func(string) string) string {
	s := boundSysMsgContent(content)
	if s == "" {
		return "[系统消息]"
	}
	if looksLikeSysMsgXMLStart(s) {
		return formatSysMsgXML(s, resolve)
	}
	out := cleanSysMsgTextDropWeixinLinks(s)
	if out == "" || isRawXMLish(out) {
		return "[系统消息]"
	}
	return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
}

func isRawXMLish(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	if lower == "" {
		return false
	}
	return strings.HasPrefix(lower, "<?xml") || looksLikeSysMsgXMLStart(lower) ||
		strings.Contains(lower, "<sysmsg") || strings.Contains(lower, "<voipmsg") ||
		hasTagPrefix(lower, "msg") || hasTagPrefix(lower, "voipmsg")
}

func formatSysMsgXML(s string, resolve func(string) string) string {
	var env sysMsgXML
	if err := xml.Unmarshal([]byte(s), &env); err == nil {
		if out := renderSysMsg(&env, resolve); strings.TrimSpace(out) != "" {
			return out
		}
	}
	return fallbackSysMsgXML(s, resolve)
}

func renderSysMsg(env *sysMsgXML, resolve func(string) string) string {
	if env == nil {
		return ""
	}
	typ := strings.ToLower(strings.TrimSpace(env.Type))
	if typ == "" {
		switch {
		case env.SysMsgTemplate != nil:
			typ = "sysmsgtemplate"
		case env.RevokeMsg != nil:
			typ = "revokemsg"
		case env.DelChatroomMember != nil:
			typ = "delchatroommember"
		case env.TopMsg != nil:
			typ = "mmchatroomtopmsg"
		case env.PayMsg != nil:
			typ = "paymsg"
		case env.Pat != nil:
			typ = "pat"
		default:
			return ""
		}
	}
	var out string
	switch typ {
	case "sysmsgtemplate":
		if env.SysMsgTemplate != nil {
			out = renderSysMsgTemplate(env.SysMsgTemplate, resolve)
		}
		if out == "" {
			out = "[系统消息]"
		}
	case "revokemsg":
		if env.RevokeMsg != nil {
			out = cleanSysMsgText(env.RevokeMsg.ReplaceMsg.Inner)
			if out == "" {
				out = cleanSysMsgText(env.RevokeMsg.Content.Inner)
			}
		}
		if out == "" {
			out = "[撤回了一条消息]"
		}
	case "delchatroommember":
		if env.DelChatroomMember != nil {
			out = cleanSysMsgText(env.DelChatroomMember.Plain.Inner)
			if out == "" {
				out = cleanSysMsgText(env.DelChatroomMember.Text.Inner)
			}
		}
		if out == "" {
			out = "[群成员变更]"
		}
	case "mmchatroomtopmsg":
		out = renderSysMsgTopMsg(env.TopMsg)
		if out == "" {
			out = "[群置顶消息]"
		}
	case "paymsg":
		if env.PayMsg != nil {
			out = cleanSysMsgText(env.PayMsg.Content.Inner)
		}
		if out == "" {
			out = "[支付通知]"
		}
	case "pat":
		if env.Pat != nil {
			out = renderSysMsgPat(env, env.Pat, resolve)
		}
		if out == "" {
			out = "[拍一拍]"
		}
	default:
		return "[系统消息]"
	}
	out = cleanSysMsgText(out)
	if out == "" {
		return "[系统消息]"
	}
	return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
}

func renderSysMsgTemplate(st *sysMsgTemplateXML, resolve func(string) string) string {
	if st == nil {
		return ""
	}
	tplRaw := st.Template.Inner
	plainRaw := st.Plain.Inner
	links := []sysMsgLinkXML(nil)
	if st.LinkList != nil {
		links = st.LinkList.Links
	}
	if ct := st.ContentTemplate; ct != nil {
		if strings.TrimSpace(ct.Template.Inner) != "" {
			tplRaw = ct.Template.Inner
		}
		if strings.TrimSpace(ct.Plain.Inner) != "" {
			plainRaw = ct.Plain.Inner
		}
		if ct.LinkList != nil && len(ct.LinkList.Links) > 0 {
			links = ct.LinkList.Links
		}
	}
	linkText := make(map[string]string, len(links))
	for _, link := range links {
		name := strings.TrimSpace(link.Name)
		if name == "" {
			continue
		}
		if text := renderSysMsgLink(link, resolve); text != "" {
			linkText[name] = text
		}
	}
	expand := func(raw string) string {
		base := cleanSysMsgText(raw)
		if base == "" {
			return ""
		}
		out := sysMsgPlaceholderRe.ReplaceAllStringFunc(base, func(tok string) string {
			key := strings.TrimSuffix(strings.TrimPrefix(tok, "$"), "$")
			return linkText[key]
		})
		return cleanSysMsgText(out)
	}
	if out := expand(tplRaw); sysMsgTextMeaningful(out) {
		return out
	}
	if out := expand(plainRaw); sysMsgTextMeaningful(out) {
		return out
	}
	// Last resort: the cleaned template/plain even if only punctuation/emoji.
	if out := expand(tplRaw); out != "" {
		return out
	}
	return expand(plainRaw)
}

func sysMsgTextMeaningful(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			continue
		}
		return true
	}
	return false
}

func renderSysMsgLink(link sysMsgLinkXML, resolve func(string) string) string {
	if link.MemberList != nil && len(link.MemberList.Members) > 0 {
		sep := cleanSysMsgText(link.Separator.Inner)
		if sep == "" {
			sep = cleanSysMsgText(link.MemberList.Separator.Inner)
		}
		if sep == "" {
			sep = cleanSysMsgText(link.SeparatorAttr)
		}
		if sep == "" {
			sep = cleanSysMsgText(link.MemberList.SeparatorAttr)
		}
		if sep == "" {
			sep = defaultSysMsgSep
		}
		names := make([]string, 0, min(len(link.MemberList.Members), maxSysMsgLinkNames))
		seen := make(map[string]struct{}, len(link.MemberList.Members))
		usedRunes := 0
		for _, member := range link.MemberList.Members {
			name := resolveSysMsgMember(member, resolve)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, dup := seen[key]; dup {
				continue
			}
			if len(names) >= maxSysMsgLinkNames {
				break
			}
			extra := utf8.RuneCountInString(name)
			if len(names) > 0 {
				extra += utf8.RuneCountInString(sep)
			}
			if usedRunes+extra > maxSysMsgLinkRunes {
				break
			}
			seen[key] = struct{}{}
			names = append(names, name)
			usedRunes += extra
		}
		if out := strings.Join(names, sep); out != "" {
			return out
		}
	}
	if title := cleanSysMsgText(link.Title.Inner); title != "" {
		return title
	}
	return cleanSysMsgText(link.Plain.Inner)
}

func resolveSysMsgMember(member sysMsgMemberXML, resolve func(string) string) string {
	nick := cleanSysMsgText(member.NickRaw.Inner)
	if nick != "" && !isRawWeChatIdentifier(nick) {
		return clampSysMsgRunes(redact.Scrub(nick), maxSysMsgNameRunes)
	}
	user := cleanSysMsgText(member.UserRaw.Inner)
	if user == "" {
		return ""
	}
	if resolve != nil {
		if name := cleanSysMsgText(resolve(user)); name != "" && !isRawWeChatIdentifier(name) {
			return clampSysMsgRunes(redact.Scrub(name), maxSysMsgNameRunes)
		}
	}
	if isRawWeChatIdentifier(user) {
		return ""
	}
	return clampSysMsgRunes(redact.Scrub(user), maxSysMsgNameRunes)
}

func renderSysMsgTopMsg(m *sysMsgTopMsgXML) string {
	if m == nil {
		return ""
	}
	op := strings.TrimSpace(cleanSysMsgText(m.Op.Inner))
	if op == "" {
		op = strings.TrimSpace(cleanSysMsgText(m.OpAttr))
	}
	nick := cleanSysMsgText(m.Nickname.Inner)
	if nick == "" {
		nick = cleanSysMsgText(m.NicknameAttr)
	}
	if nick == "" || isRawWeChatIdentifier(nick) {
		return ""
	}
	switch op {
	case "1":
		return nick + "置顶了一条群消息"
	case "2":
		return nick + "取消置顶了一条群消息"
	default:
		return ""
	}
}

func renderSysMsgPat(env *sysMsgXML, pat *sysMsgPatXML, resolve func(string) string) string {
	if pat == nil {
		return ""
	}
	tpl := cleanSysMsgText(pat.Template.Inner)
	if tpl == "" {
		tpl = cleanSysMsgText(pat.TemplateAttr)
	}
	if tpl == "" {
		return ""
	}
	linkText := map[string]string{}
	if pat.LinkList != nil {
		for _, link := range pat.LinkList.Links {
			name := strings.TrimSpace(link.Name)
			if name == "" {
				continue
			}
			if text := renderSysMsgLink(link, resolve); text != "" {
				linkText[name] = text
			}
		}
	}
	actor := resolvePatActor(env, pat, resolve)
	out := patPlaceholderRe.ReplaceAllStringFunc(tpl, func(tok string) string {
		key := strings.Trim(tok, "{} $")
		if key == "" {
			return ""
		}
		if v, ok := linkText[key]; ok && v != "" {
			return v
		}
		if v, ok := linkText[strings.ToLower(key)]; ok && v != "" {
			return v
		}
		switch strings.ToLower(key) {
		case "wxid", "username", "fromusername", "tousername", "actor":
			return actor
		}
		return ""
	})
	out = cleanSysMsgText(out)
	if !sysMsgTextMeaningful(out) {
		return ""
	}
	return clampSysMsgRunes(out, maxSysMsgTextRunes)
}

func resolvePatActor(env *sysMsgXML, pat *sysMsgPatXML, resolve func(string) string) string {
	candidates := []string{
		pat.FromUsernameAttr, pat.UsernameAttr, pat.WxidAttr, pat.ToUsernameAttr,
		cleanSysMsgText(pat.FromUsername.Inner), cleanSysMsgText(pat.Username.Inner),
		cleanSysMsgText(pat.Wxid.Inner), cleanSysMsgText(pat.ToUsername.Inner),
	}
	if env != nil {
		candidates = append(candidates,
			strings.TrimSpace(env.FromUsername),
			strings.TrimSpace(env.ToUsername),
			cleanSysMsgText(env.FromUsernameE.Inner),
			cleanSysMsgText(env.ToUsernameE.Inner),
		)
	}
	for _, cand := range candidates {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			continue
		}
		if resolve != nil {
			if name := cleanSysMsgText(resolve(cand)); name != "" && !isRawWeChatIdentifier(name) {
				return clampSysMsgRunes(redact.Scrub(name), maxSysMsgNameRunes)
			}
		}
		if !isRawWeChatIdentifier(cand) {
			return clampSysMsgRunes(redact.Scrub(cleanSysMsgText(cand)), maxSysMsgNameRunes)
		}
	}
	// No actor metadata in the XML: allow a resolver that knows the current
	// sender context (and handles empty input) to supply the display name.
	if resolve != nil {
		if name := cleanSysMsgText(resolve("")); name != "" && !isRawWeChatIdentifier(name) {
			return clampSysMsgRunes(redact.Scrub(name), maxSysMsgNameRunes)
		}
	}
	return ""
}

// fallbackSysMsgXML performs bounded tag extraction for malformed or
// truncated <sysmsg> payloads without ever returning raw XML.
func fallbackSysMsgXML(s string, resolve func(string) string) string {
	typ := strings.ToLower(strings.TrimSpace(extractXMLAttrValue(s, "type")))
	if typ == "" {
		switch {
		case strings.Contains(strings.ToLower(s), "<revokemsg"):
			typ = "revokemsg"
		case strings.Contains(strings.ToLower(s), "<sysmsgtemplate"):
			typ = "sysmsgtemplate"
		case strings.Contains(strings.ToLower(s), "<delchatroommember"):
			typ = "delchatroommember"
		case strings.Contains(strings.ToLower(s), "<mmchatroomtopmsg"):
			typ = "mmchatroomtopmsg"
		case strings.Contains(strings.ToLower(s), "<paymsg"):
			typ = "paymsg"
		case strings.Contains(strings.ToLower(s), "<pat"):
			typ = "pat"
		default:
			return "[系统消息]"
		}
	}
	switch typ {
	case "sysmsgtemplate":
		if out := cleanSysMsgText(extractElementOrRoot(s, "plain")); sysMsgTextMeaningful(out) {
			return clampSysMsgRunes(redact.Scrub(stripSysMsgPlaceholders(out)), maxSysMsgTextRunes)
		}
		if out := cleanSysMsgText(extractElementOrRoot(s, "template")); sysMsgTextMeaningful(out) {
			return clampSysMsgRunes(redact.Scrub(stripSysMsgPlaceholders(out)), maxSysMsgTextRunes)
		}
		return "[系统消息]"
	case "revokemsg":
		if out := cleanSysMsgText(extractElementOrRoot(s, "replacemsg")); out != "" {
			return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
		}
		if out := cleanSysMsgText(extractElementOrRoot(s, "content")); out != "" {
			return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
		}
		return "[撤回了一条消息]"
	case "delchatroommember":
		if out := cleanSysMsgText(extractElementOrRoot(s, "plain")); out != "" {
			return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
		}
		if out := cleanSysMsgText(extractElementOrRoot(s, "text")); out != "" {
			return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
		}
		return "[群成员变更]"
	case "mmchatroomtopmsg":
		op := strings.TrimSpace(cleanSysMsgText(extractElementOrRoot(s, "op")))
		nick := cleanSysMsgText(extractElementOrRoot(s, "nickname"))
		if nick != "" && !isRawWeChatIdentifier(nick) {
			switch op {
			case "1":
				return clampSysMsgRunes(redact.Scrub(nick)+"置顶了一条群消息", maxSysMsgTextRunes)
			case "2":
				return clampSysMsgRunes(redact.Scrub(nick)+"取消置顶了一条群消息", maxSysMsgTextRunes)
			}
		}
		return "[群置顶消息]"
	case "paymsg":
		if out := cleanSysMsgText(extractElementOrRoot(s, "content")); out != "" {
			return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
		}
		return "[支付通知]"
	case "pat":
		tpl := cleanSysMsgText(extractElementOrRoot(s, "template"))
		if tpl != "" {
			out := cleanSysMsgText(patPlaceholderRe.ReplaceAllString(stripSysMsgPlaceholders(tpl), ""))
			if sysMsgTextMeaningful(out) {
				return clampSysMsgRunes(redact.Scrub(out), maxSysMsgTextRunes)
			}
		}
		return "[拍一拍]"
	default:
		return "[系统消息]"
	}
}

func stripSysMsgPlaceholders(s string) string {
	return sysMsgPlaceholderRe.ReplaceAllString(s, "")
}

func formatVoiceMessage(content string) string {
	s := boundSysMsgContent(content)
	if s == "" {
		return "[语音]"
	}
	if !strings.Contains(s, "<") {
		if strings.HasPrefix(s, "[语音") {
			return clampSysMsgRunes(redact.Scrub(cleanSysMsgText(s)), maxSysMsgTextRunes)
		}
		return "[语音]"
	}
	raw := extractXMLAttrValue(s, "voicelength")
	if raw != "" {
		if ms, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil && ms > 0 {
			sec := int64((ms + 500) / 1000)
			if sec < 1 {
				sec = 1
			}
			return fmt.Sprintf("[语音 %d秒]", sec)
		}
	}
	return "[语音]"
}

func formatVideoMessage(content string) string {
	s := boundSysMsgContent(content)
	if s == "" {
		return "[视频]"
	}
	if !strings.Contains(s, "<") {
		if strings.HasPrefix(s, "[视频") {
			return clampSysMsgRunes(redact.Scrub(cleanSysMsgText(s)), maxSysMsgTextRunes)
		}
		return "[视频]"
	}
	raw := extractXMLAttrValue(s, "playlength")
	if raw != "" {
		if v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil && v > 0 {
			sec := int64(v)
			if sec < 1 {
				sec = 1
			}
			return fmt.Sprintf("[视频 %d秒]", sec)
		}
	}
	return "[视频]"
}

func formatLocationMessage(content string) string {
	s := boundSysMsgContent(content)
	if s == "" {
		return "[位置]"
	}
	if !strings.Contains(s, "<") {
		if strings.HasPrefix(s, "[位置]") {
			return clampSysMsgRunes(redact.Scrub(cleanSysMsgText(s)), maxSysMsgTextRunes)
		}
		return "[位置]"
	}
	loc := cleanSysMsgText(html.UnescapeString(extractXMLAttrValue(s, "poiname")))
	if loc == "" {
		loc = cleanSysMsgText(html.UnescapeString(extractXMLAttrValue(s, "label")))
	}
	if loc == "" || isRawXMLish(loc) {
		return "[位置]"
	}
	loc = clampSysMsgRunes(redact.Scrub(loc), maxSysMsgLocRunes)
	return "[位置] " + loc
}

func formatNameCardMessage(content string) string {
	s := boundSysMsgContent(content)
	if s == "" {
		return "[名片]"
	}
	if !strings.Contains(s, "<") {
		if strings.HasPrefix(s, "[名片]") {
			return clampSysMsgRunes(redact.Scrub(cleanSysMsgText(s)), maxSysMsgTextRunes)
		}
		return "[名片]"
	}
	nick := cleanSysMsgText(html.UnescapeString(extractXMLAttrValue(s, "nickname")))
	if nick == "" || isRawXMLish(nick) || isRawWeChatIdentifier(nick) {
		return "[名片]"
	}
	nick = clampSysMsgRunes(redact.Scrub(nick), maxSysMsgNameRunes)
	return "[名片] " + nick
}

func formatVoIPMessage(content string) string {
	s := boundSysMsgContent(content)
	if s == "" {
		return "[语音/视频通话]"
	}
	if !strings.Contains(s, "<") {
		if strings.HasPrefix(s, "[通话]") || s == "[语音/视频通话]" {
			return clampSysMsgRunes(redact.Scrub(cleanSysMsgText(s)), maxSysMsgTextRunes)
		}
		return "[语音/视频通话]"
	}
	raw := ""
	for _, bubbleTag := range []string{"VoIPBubbleMsg", "voipbubblemessage", "VoipBubbleMsg"} {
		if bubble := extractRawElement(s, bubbleTag); bubble != "" {
			raw = extractRawElement(bubble, "msg")
			if raw == "" {
				raw = bubble
			}
			break
		}
	}
	if raw == "" {
		raw = extractRawElement(s, "msg")
	}
	txt := cleanSysMsgText(raw)
	if txt == "" || isRawXMLish(txt) {
		return "[语音/视频通话]"
	}
	txt = clampSysMsgRunes(redact.Scrub(txt), maxSysMsgVoipRunes)
	return "[通话] " + txt
}

// cleanSysMsgText strips XML/HTML markup (keeping visible inner text and CDATA
// payloads), unescapes entities and collapses control characters/whitespace.
func cleanSysMsgText(raw string) string {
	return cleanSysMsgWhitespace(stripSysMsgMarkup(raw, false))
}

func cleanSysMsgTextDropWeixinLinks(raw string) string {
	return cleanSysMsgWhitespace(stripSysMsgMarkup(raw, true))
}

func cleanSysMsgWhitespace(stripped string) string {
	if stripped == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(stripped))
	for _, r := range stripped {
		if unicode.IsControl(r) || r == '\u200b' || r == '\ufeff' {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// stripSysMsgMarkup removes tags, comments, processing instructions and CDATA
// wrappers while keeping visible text. When dropWeixinLinks is true, inline
// <a href="weixin://..."> action labels are dropped entirely.
func stripSysMsgMarkup(raw string, dropWeixinLinks bool) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	i := 0
	for i < len(raw) {
		if raw[i] != '<' {
			b.WriteByte(raw[i])
			i++
			continue
		}
		if strings.HasPrefix(raw[i:], "<![CDATA[") {
			rest := raw[i+len("<![CDATA["):]
			if end := strings.Index(rest, "]]>"); end >= 0 {
				b.WriteString(rest[:end])
				i += len("<![CDATA[") + end + len("]]>")
			} else {
				b.WriteString(rest)
				break
			}
			continue
		}
		if strings.HasPrefix(raw[i:], "<!--") {
			if end := strings.Index(raw[i+4:], "-->"); end >= 0 {
				i += 4 + end + 3
			} else {
				break
			}
			continue
		}
		if strings.HasPrefix(raw[i:], "<?") {
			if end := strings.Index(raw[i+2:], "?>"); end >= 0 {
				i += 2 + end + 2
			} else {
				break
			}
			continue
		}
		if strings.HasPrefix(raw[i:], "<!") {
			if end := strings.IndexByte(raw[i+2:], '>'); end >= 0 {
				i += 2 + end + 1
			} else {
				break
			}
			continue
		}
		j := findTagEnd(raw, i)
		if j < 0 {
			rest := raw[i:]
			lr := strings.ToLower(strings.TrimSpace(rest))
			if strings.HasPrefix(lr, "<?") || strings.HasPrefix(lr, "<!") ||
				strings.HasPrefix(lr, "</") || hasTagPrefix(lr, "sysmsg") ||
				hasTagPrefix(lr, "msg") || hasTagPrefix(lr, "voipmsg") ||
				hasTagPrefix(lr, "a") || hasTagPrefix(lr, "img") {
				break
			}
			b.WriteString(rest)
			break
		}
		tag := raw[i : j+1]
		inner := strings.TrimSpace(tag[1 : len(tag)-1])
		closing := strings.HasPrefix(inner, "/")
		name := tagNameLower(inner)
		if dropWeixinLinks && !closing && name == "a" && strings.Contains(strings.ToLower(tag), "weixin://") {
			if closeIdx := indexClosingTag(strings.ToLower(raw), j+1, "a"); closeIdx >= 0 {
				i = closeIdx + len("</a>")
				continue
			}
			i = j + 1
			continue
		}
		switch name {
		case "br", "p", "div", "li", "tr":
			b.WriteByte(' ')
		}
		i = j + 1
	}
	return html.UnescapeString(b.String())
}

// findTagEnd returns the index of the '>' closing a tag starting at start,
// respecting single/double quotes inside attribute values.
func findTagEnd(s string, start int) int {
	var quote byte
	for j := start + 1; j < len(s); j++ {
		ch := s[j]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '>':
			return j
		}
	}
	return -1
}

func tagNameLower(inner string) string {
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return ""
	}
	if inner[0] == '/' {
		inner = strings.TrimSpace(inner[1:])
	}
	end := len(inner)
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '/' || c == '>' {
			end = i
			break
		}
	}
	return strings.ToLower(inner[:end])
}

// indexClosingTag finds the index of "</tag>" (case-insensitive) at or after
// from.
func indexClosingTag(lower string, from int, tagLower string) int {
	if from < 0 {
		from = 0
	}
	needle := "</" + strings.ToLower(tagLower)
	pos := from
	for pos < len(lower) {
		idx := strings.Index(lower[pos:], needle)
		if idx < 0 {
			return -1
		}
		at := pos + idx
		after := at + len(needle)
		if after < len(lower) {
			c := lower[after]
			if c != '>' && c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				pos = at + 2
				continue
			}
		}
		return at
	}
	return -1
}

// extractRawElement returns the inner XML/text of the first <tag ...> element
// in s (case-insensitive tag matching). Self-closing or missing tags return "".
func extractRawElement(s, tag string) string {
	if s == "" || tag == "" {
		return ""
	}
	lower := strings.ToLower(s)
	needle := "<" + strings.ToLower(tag)
	start := 0
	for start < len(s) {
		idx := strings.Index(lower[start:], needle)
		if idx < 0 {
			return ""
		}
		pos := start + idx
		after := pos + len(needle)
		if after < len(s) {
			c := s[after]
			if c == '>' || c == '/' || c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				gt := findTagEnd(s, pos)
				if gt < 0 {
					return ""
				}
				if gt > pos && s[gt-1] == '/' {
					return ""
				}
				innerStart := gt + 1
				closeIdx := indexClosingTag(lower, innerStart, tag)
				if closeIdx < 0 {
					return s[innerStart:]
				}
				return s[innerStart:closeIdx]
			}
		}
		start = pos + 1
	}
	return ""
}

// extractElementOrRoot returns the inner content of a child element, or of the
// document root when the root itself matches tag.
func extractElementOrRoot(s, tag string) string {
	if inner := extractRawElement(s, tag); inner != "" || strings.Contains(strings.ToLower(s), "</"+strings.ToLower(tag)) {
		return inner
	}
	t := strings.TrimSpace(s)
	for strings.HasPrefix(t, "<?") {
		end := strings.Index(t, "?>")
		if end < 0 {
			return ""
		}
		t = strings.TrimSpace(t[end+2:])
	}
	if !strings.HasPrefix(strings.ToLower(t), "<"+strings.ToLower(tag)) {
		return ""
	}
	after := len("<" + tag)
	if len(t) > after {
		switch t[after] {
		case '>', '/', ' ', '\t', '\n', '\r':
		default:
			return ""
		}
	}
	gt := findTagEnd(t, 0)
	if gt < 0 {
		return ""
	}
	if gt > 0 && t[gt-1] == '/' {
		return ""
	}
	closeIdx := indexClosingTag(strings.ToLower(t), gt+1, tag)
	if closeIdx < 0 {
		return t[gt+1:]
	}
	return t[gt+1 : closeIdx]
}

func attrValueRe(attr string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(attr) + `\s*=\s*(?:"([^"]*)"|'([^']*)')`)
}

var (
	attrReVoiceLength = attrValueRe("voicelength")
	attrRePlayLength  = attrValueRe("playlength")
	attrRePoiName     = attrValueRe("poiname")
	attrReLabel       = attrValueRe("label")
	attrReNickname    = attrValueRe("nickname")
	attrReType        = attrValueRe("type")
)

// extractXMLAttrValue returns the first decoded attribute value for attr in
// raw XML-like text. Matching is case-insensitive on the attribute name.
func extractXMLAttrValue(s, attr string) string {
	if s == "" || attr == "" {
		return ""
	}
	var re *regexp.Regexp
	switch strings.ToLower(attr) {
	case "voicelength":
		re = attrReVoiceLength
	case "playlength":
		re = attrRePlayLength
	case "poiname":
		re = attrRePoiName
	case "label":
		re = attrReLabel
	case "nickname":
		re = attrReNickname
	case "type":
		re = attrReType
	default:
		re = attrValueRe(attr)
	}
	m := re.FindStringSubmatch(s)
	if len(m) == 0 {
		return ""
	}
	for i := 1; i < len(m); i++ {
		if m[i] != "" {
			return html.UnescapeString(m[i])
		}
	}
	return ""
}
