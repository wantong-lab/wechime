package wechat

import (
	"encoding/xml"
	"html"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// WeChat 4.x local_type=49 appmsg subtypes are encoded both in the XML
// <appmsg><type> element and in the high 32 bits of local_type. These bounds
// keep XML parsing and display text deterministic even for hostile payloads.
const (
	maxAppMsgXMLBytes     = 256 * 1024
	maxAppMsgTitleRunes   = 240
	maxAppMsgReferRunes   = 240
	maxAppMsgDescRunes    = 200
	maxAppMsgForwardRunes = 160
	maxAppMsgSenderRunes  = 120
	maxAppMsgAppNameRunes = 120
	maxAppMsgNestedDepth  = 3
)

// MessageQuote is structured quote-reply metadata (appmsg subtype 57).
type MessageQuote struct {
	ReferSender  string `json:"refer_sender,omitempty"`
	ReferContent string `json:"refer_content,omitempty"`
}

// MessageAttachment is structured file-attachment metadata (appmsg subtype 6).
type MessageAttachment struct {
	FileName string `json:"file_name,omitempty"`
	FileExt  string `json:"file_ext,omitempty"`
	FileSize int64  `json:"file_size,omitempty"`
}

// MessageCard is structured link/mini-program/forward card metadata.
type MessageCard struct {
	Kind        string `json:"kind,omitempty"` // link | miniprogram | forward
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	AppName     string `json:"app_name,omitempty"`
}

// ParsedAppMsg is the deterministic parse result for one local_type=49 message.
type ParsedAppMsg struct {
	Subtype     int                `json:"subtype,omitempty"`
	DisplayText string             `json:"display_text,omitempty"`
	IsNoise     bool               `json:"is_noise,omitempty"`
	Quote       *MessageQuote      `json:"quote,omitempty"`
	Attachment  *MessageAttachment `json:"attachment,omitempty"`
	Card        *MessageCard       `json:"card,omitempty"`
}

type appMsgEnvelope struct {
	AppMsg *appMsgBody `xml:"appmsg"`
}

type appMsgBody struct {
	Title             string        `xml:"title"`
	Des               string        `xml:"des"`
	Type              string        `xml:"type"`
	AppName           string        `xml:"appname"`
	SourceDisplayName string        `xml:"sourcedisplayname"`
	AppAttach         *appAttachXML `xml:"appattach"`
	ReferMsg          *referMsgXML  `xml:"refermsg"`
	WeAppInfo         *weAppInfoXML `xml:"weappinfo"`
}

type appAttachXML struct {
	FileExt  string `xml:"fileext"`
	TotalLen string `xml:"totallen"`
}

type referMsgXML struct {
	DisplayName string `xml:"displayname"`
	Content     string `xml:"content"`
	Type        string `xml:"type"`
}

type weAppInfoXML struct {
	AppName string `xml:"appname"`
}

// ParseAppMsg parses one WeChat 4.x local_type=49 appmsg payload into
// structured quote/attachment/card metadata plus a readable DisplayText.
// highSubtype is the signed/unsigned high 32 bits of local_type. XML <type>
// takes precedence when present. Malformed or oversized XML degrades to a
// bounded tag fallback without ever panicking.
func ParseAppMsg(rawXML string, highSubtype int) ParsedAppMsg {
	s := boundAndStripAppMsg(rawXML)
	if body, subtype, ok := decodeAppMsgXML(s, highSubtype); ok {
		return buildParsedAppMsg(subtype, body, 0)
	}
	// Malformed XML fallback: reuse highSubtype (or a recoverable <type> tag
	// when the high bits are absent) and best-effort tag extraction.
	body := &appMsgBody{
		Title: extractAppMsgTagFallback(s, "title"),
		Des:   extractAppMsgTagFallback(s, "des"),
	}
	subtype := highSubtype
	if subtype < 0 {
		subtype = 0
	}
	if subtype == 0 {
		if rawType := extractAppMsgTagFallback(s, "type"); rawType != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(rawType)); err == nil && n > 0 {
				subtype = n
			}
		}
	}
	return buildParsedAppMsg(subtype, body, 0)
}

func boundAndStripAppMsg(raw string) string {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "\ufeff")
	// Strip a chatroom sender prefix (for example "wxid_abc:\n") before the
	// first tag; only short prefixes that end with ':' or a newline are removed.
	if idx := strings.IndexByte(s, '<'); idx > 0 && idx <= 128 {
		prefix := s[:idx]
		if strings.HasSuffix(strings.TrimSpace(prefix), ":") ||
			strings.HasSuffix(prefix, "\n") || strings.HasSuffix(prefix, "\r") {
			s = strings.TrimSpace(s[idx:])
		}
	}
	if len(s) > maxAppMsgXMLBytes {
		s = s[:maxAppMsgXMLBytes]
	}
	return s
}

func decodeAppMsgXML(s string, highSubtype int) (*appMsgBody, int, bool) {
	if s == "" || !strings.Contains(s, "<") {
		return nil, highSubtype, false
	}
	var env appMsgEnvelope
	if err := xml.Unmarshal([]byte(s), &env); err != nil || env.AppMsg == nil {
		return nil, highSubtype, false
	}
	subtype := highSubtype
	if raw := strings.TrimSpace(env.AppMsg.Type); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			subtype = n
		}
	}
	return env.AppMsg, subtype, true
}

func buildParsedAppMsg(subtype int, body *appMsgBody, depth int) ParsedAppMsg {
	if body == nil {
		body = &appMsgBody{}
	}
	switch subtype {
	case 57:
		return parseQuoteAppMsg(subtype, body, depth)
	case 6:
		return parseFileAppMsg(subtype, body)
	case 5, 33, 36:
		return parseCardAppMsg(subtype, body)
	case 19:
		return parseForwardAppMsg(subtype, body)
	}
	if label, ok := noiseAppMsgLabel(subtype); ok {
		return ParsedAppMsg{Subtype: subtype, DisplayText: label, IsNoise: true}
	}
	title := clampAppMsgRunes(cleanAppMsgText(body.Title), maxAppMsgTitleRunes)
	if title != "" {
		return ParsedAppMsg{Subtype: subtype, DisplayText: title}
	}
	return ParsedAppMsg{Subtype: subtype, DisplayText: "[应用消息]", IsNoise: true}
}

func parseQuoteAppMsg(subtype int, body *appMsgBody, depth int) ParsedAppMsg {
	title := clampAppMsgRunes(cleanAppMsgText(body.Title), maxAppMsgTitleRunes)
	referSender := ""
	referContent := ""
	if body.ReferMsg != nil {
		referSender = clampAppMsgRunes(cleanAppMsgText(body.ReferMsg.DisplayName), maxAppMsgSenderRunes)
		referContent = cleanReferContent(body.ReferMsg.Content, depth)
	}
	quote := &MessageQuote{ReferSender: referSender, ReferContent: referContent}
	display := title
	if referContent != "" {
		sender := referSender
		if sender == "" {
			sender = "对方"
		}
		if title != "" {
			display = "回复 " + sender + "「" + referContent + "」：" + title
		} else {
			display = "回复 " + sender + "「" + referContent + "」"
		}
	} else if display == "" {
		display = "[引用消息]"
	}
	return ParsedAppMsg{Subtype: subtype, DisplayText: display, Quote: quote}
}

func cleanReferContent(raw string, depth int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "<msg") || strings.HasPrefix(s, "<appmsg") || strings.HasPrefix(s, "<?xml") {
		if title, ok := extractNestedReferTitle(s, depth); ok {
			return clampAppMsgRunes(cleanAppMsgText(title), maxAppMsgReferRunes)
		}
		return "[引用消息]"
	}
	return clampAppMsgRunes(cleanAppMsgText(s), maxAppMsgReferRunes)
}

func extractNestedReferTitle(raw string, depth int) (string, bool) {
	if depth >= maxAppMsgNestedDepth {
		return "", false
	}
	s := boundAndStripAppMsg(raw)
	if s == "" {
		return "", false
	}
	var env struct {
		Title  string      `xml:"title"`
		AppMsg *appMsgBody `xml:"appmsg"`
	}
	if err := xml.Unmarshal([]byte(s), &env); err == nil {
		if env.AppMsg != nil {
			if title := cleanAppMsgText(env.AppMsg.Title); title != "" {
				return title, true
			}
			if env.AppMsg.ReferMsg != nil {
				if content := cleanReferContent(env.AppMsg.ReferMsg.Content, depth+1); content != "" && content != "[引用消息]" {
					return content, true
				}
			}
		}
		if title := cleanAppMsgText(env.Title); title != "" {
			return title, true
		}
	}
	if title := extractAppMsgTagFallback(s, "title"); title != "" {
		return title, true
	}
	return "", false
}

func parseFileAppMsg(subtype int, body *appMsgBody) ParsedAppMsg {
	fileName := clampAppMsgRunes(cleanAppMsgText(body.Title), maxAppMsgTitleRunes)
	fileExt := ""
	var fileSize int64
	if body.AppAttach != nil {
		fileExt = cleanAppMsgText(body.AppAttach.FileExt)
		fileSize = parseAppMsgInt64(body.AppAttach.TotalLen)
	}
	display := "[文件]"
	if fileName != "" {
		display += " " + fileName
	}
	return ParsedAppMsg{
		Subtype:     subtype,
		DisplayText: display,
		Attachment: &MessageAttachment{
			FileName: fileName,
			FileExt:  fileExt,
			FileSize: fileSize,
		},
	}
}

func parseCardAppMsg(subtype int, body *appMsgBody) ParsedAppMsg {
	kind, prefix := "link", "[链接]"
	if subtype == 33 || subtype == 36 {
		kind, prefix = "miniprogram", "[小程序]"
	}
	title := clampAppMsgRunes(cleanAppMsgText(body.Title), maxAppMsgTitleRunes)
	des := clampAppMsgRunes(cleanAppMsgText(body.Des), maxAppMsgDescRunes)
	appName := cleanAppMsgText(body.AppName)
	if appName == "" {
		appName = cleanAppMsgText(body.SourceDisplayName)
	}
	if appName == "" && body.WeAppInfo != nil {
		appName = cleanAppMsgText(body.WeAppInfo.AppName)
	}
	appName = clampAppMsgRunes(appName, maxAppMsgAppNameRunes)

	display := prefix
	switch {
	case title != "" && des != "":
		display = prefix + " " + title + " — " + des
	case title != "":
		display = prefix + " " + title
	case des != "":
		display = prefix + " " + des
	}
	return ParsedAppMsg{
		Subtype:     subtype,
		DisplayText: display,
		Card: &MessageCard{
			Kind:        kind,
			Title:       title,
			Description: des,
			AppName:     appName,
		},
	}
}

func parseForwardAppMsg(subtype int, body *appMsgBody) ParsedAppMsg {
	title := clampAppMsgRunes(cleanAppMsgText(body.Title), maxAppMsgTitleRunes)
	des := cleanAppMsgText(body.Des)
	display := "[合并转发]"
	if title != "" {
		display += " " + title
	}
	if des != "" {
		if title != "" {
			display += ": " + clampAppMsgRunes(des, maxAppMsgForwardRunes)
		} else {
			display += " " + clampAppMsgRunes(des, maxAppMsgForwardRunes)
		}
	}
	return ParsedAppMsg{
		Subtype:     subtype,
		DisplayText: display,
		Card: &MessageCard{
			Kind:        "forward",
			Title:       title,
			Description: clampAppMsgRunes(des, maxAppMsgDescRunes),
		},
	}
}

func noiseAppMsgLabel(subtype int) (string, bool) {
	switch subtype {
	case 2000:
		return "[转账]", true
	case 2001:
		return "[红包]", true
	case 51:
		return "[视频号]", true
	case 62, 63, 87:
		return "[动态卡片]", true
	default:
		return "", false
	}
}

func cleanAppMsgText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func clampAppMsgRunes(s string, max int) string {
	if max <= 0 || s == "" || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

func parseAppMsgInt64(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func extractAppMsgTagFallback(s, tag string) string {
	open := "<" + tag + ">"
	idx := strings.Index(s, open)
	if idx < 0 {
		// Tolerate attributes on the opening tag: <tag ...>
		openPrefix := "<" + tag
		start := 0
		for {
			i := strings.Index(s[start:], openPrefix)
			if i < 0 {
				return ""
			}
			pos := start + i
			after := pos + len(openPrefix)
			if after < len(s) && (s[after] == '>' || s[after] == ' ' || s[after] == '\t' || s[after] == '\n' || s[after] == '\r') {
				gt := strings.IndexByte(s[after:], '>')
				if gt >= 0 {
					idx = pos
					open = s[pos : after+gt+1]
					break
				}
			}
			start = pos + 1
		}
		if idx < 0 {
			return ""
		}
	}
	rest := s[idx+len(open):]
	end := strings.Index(rest, "</"+tag+">")
	if end < 0 {
		end = len(rest)
		if next := strings.IndexByte(rest, '<'); next >= 0 {
			end = next
		}
	}
	value := html.UnescapeString(rest[:end])
	return cleanAppMsgText(value)
}
