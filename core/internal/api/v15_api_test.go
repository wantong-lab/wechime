package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/testutil"
)

func TestChatAPIsUnavailableAndValidation(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})

	// Hermetic/no-decryption environment: all chat endpoints degrade cleanly
	// with HTTP 200 and available=false.
	for _, path := range []string{
		"/v1/chat/search?q=项目",
		"/v1/chat/history?talker=wxid_friend_a",
		"/v1/chat/contacts",
	} {
		status, raw, body := env.request(http.MethodGet, path, nil)
		if status != http.StatusOK || body["ok"] != true || body["available"] != false {
			t.Fatalf("unavailable %s: %d %s", path, status, raw)
		}
	}
	_, _, body := env.request(http.MethodGet, "/v1/chat/search?q=项目", nil)
	if body["reason"] != "wechat_not_decrypted" {
		t.Fatalf("search reason = %v", body["reason"])
	}
	if results, ok := body["results"].([]any); !ok || len(results) != 0 {
		t.Fatalf("unavailable search results = %v", body["results"])
	}
	_, _, body = env.request(http.MethodGet, "/v1/chat/history?talker=wxid_friend_a", nil)
	if msgs, ok := body["messages"].([]any); !ok || len(msgs) != 0 {
		t.Fatalf("unavailable history messages = %v", body["messages"])
	}
	_, _, body = env.request(http.MethodGet, "/v1/chat/contacts", nil)
	if contacts, ok := body["contacts"].([]any); !ok || len(contacts) != 0 {
		t.Fatalf("unavailable contacts = %v", body["contacts"])
	}

	// Validation failures return 400 even before decryption.
	badPaths := []string{
		"/v1/chat/search",
		"/v1/chat/search?q=" + url.QueryEscape(strings.Repeat("长", 129)),
		"/v1/chat/search?q=x&talker=a,b,c,d,e,f",
		"/v1/chat/search?q=x&start=not-a-time",
		"/v1/chat/search?q=x&end=2026-13-99",
		"/v1/chat/search?q=x&limit=0",
		"/v1/chat/search?q=x&limit=101",
		"/v1/chat/search?q=x&limit=abc",
		"/v1/chat/search?q=x&start=2026-12-24&end=2026-12-23",
		"/v1/chat/history",
		"/v1/chat/history?talker=a&anchor_seq=-1",
		"/v1/chat/history?talker=a&before=abc",
		"/v1/chat/history?talker=a&after=abc",
		"/v1/chat/history?talker=a&start=bad",
		"/v1/chat/history?talker=a&limit=0",
		"/v1/chat/history?talker=a&limit=101",
		"/v1/chat/contacts?type=bogus",
		"/v1/chat/contacts?limit=0",
		"/v1/chat/contacts?limit=101",
		"/v1/chat/contacts?include_members=maybe",
	}
	for _, path := range badPaths {
		status, raw, _ := env.request(http.MethodGet, path, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("invalid %s: status %d, want 400: %s", path, status, raw)
		}
	}
}

func TestChatSearchHistoryContactsAPI(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	msgTime := now.Unix() - 600
	env := newTestEnv(t, envOptions{noLLM: true, now: now})
	if status, raw, body := env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{"force": true}); status != http.StatusOK || body["ok"] != true {
		t.Fatalf("decrypt: %d %s", status, raw)
	}

	// ---- search ----
	status, raw, body := env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("项目报告")+"&limit=10", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != true || body["reason"] != "" {
		t.Fatalf("search: %d %s", status, raw)
	}
	if body["total_matched"] != float64(2) || body["truncated"] != false {
		t.Fatalf("search totals = %v", body)
	}
	results := body["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("search results = %v", results)
	}
	first := results[0].(map[string]any)
	for _, key := range []string{
		"talker", "talker_name", "is_group", "seq", "time", "time_iso", "sender",
		"sender_name", "is_self", "msg_type", "app_msg_type", "content", "image_id",
		"image_available", "quote", "attachment", "card",
	} {
		if _, ok := first[key]; !ok {
			t.Fatalf("search result missing key %q: %v", key, first)
		}
	}
	if first["talker"] != testGroupA || first["talker_name"] != "项目群" || first["is_group"] != true ||
		first["seq"] != float64(1) || first["sender"] != "张三" || first["sender_name"] != "张三" ||
		!strings.Contains(first["content"].(string), "项目报告") {
		t.Fatalf("first search result = %v", first)
	}
	second := results[1].(map[string]any)
	if second["talker"] != testFriendA || second["talker_name"] != "A联系人" || second["is_group"] != false ||
		second["sender"] != testFriendA || second["sender_name"] != "A联系人" || !strings.Contains(second["content"].(string), "项目报告") {
		t.Fatalf("second search result = %v", second)
	}

	// Display-name talker filter resolves to wxid.
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("项目报告")+"&talker="+url.QueryEscape("A联系人"), nil)
	if body["total_matched"] != float64(1) {
		t.Fatalf("talker display search = %s", raw)
	}
	hit := body["results"].([]any)[0].(map[string]any)
	if hit["talker"] != testFriendA || hit["talker_name"] != "A联系人" {
		t.Fatalf("display talker hit = %v", hit)
	}
	// Group display-name filter + compressed content + sender filter.
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("会议")+"&talker="+url.QueryEscape("项目群"), nil)
	if body["total_matched"] != float64(2) {
		t.Fatalf("group search = %s", raw)
	}
	groupHits := body["results"].([]any)
	foundCompressed := false
	for _, rawHit := range groupHits {
		h := rawHit.(map[string]any)
		if strings.Contains(h["content"].(string), "压缩的会议提醒") {
			foundCompressed = true
		}
	}
	if !foundCompressed {
		t.Fatalf("compressed message missing from group search: %v", groupHits)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("会议")+"&talker="+url.QueryEscape("项目群")+"&sender="+url.QueryEscape("张三"), nil)
	if body["total_matched"] != float64(1) {
		t.Fatalf("sender display search = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("收到")+"&talker="+url.QueryEscape("A联系人")+"&sender="+url.QueryEscape("我"), nil)
	if body["total_matched"] != float64(1) {
		t.Fatalf("self sender search = %s", raw)
	}
	selfHit := body["results"].([]any)[0].(map[string]any)
	if selfHit["is_self"] != true || selfHit["sender"] != "我" || selfHit["sender_name"] != "我" {
		t.Fatalf("self hit = %v", selfHit)
	}

	// Time range: date-only end includes 23:59:59 local; unix seconds exact.
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("项目报告")+"&start=2026-12-23&end=2026-12-23", nil)
	if body["total_matched"] != float64(2) {
		t.Fatalf("date-only range search = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("项目报告")+"&end=2026-12-22", nil)
	if body["total_matched"] != float64(0) {
		t.Fatalf("excluded date range search = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("项目报告")+"&start="+url.QueryEscape(time.Unix(msgTime, 0).Format(time.RFC3339))+"&end="+url.QueryEscape(time.Unix(msgTime, 0).Format(time.RFC3339)), nil)
	if body["total_matched"] != float64(1) {
		t.Fatalf("rfc3339 exact range search = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("项目报告")+"&limit=1", nil)
	if body["total_matched"] != float64(2) || body["truncated"] != true || len(body["results"].([]any)) != 1 {
		t.Fatalf("limit truncation search = %s", raw)
	}

	// ---- history ----
	status, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker="+url.QueryEscape("A联系人")+"&anchor_seq=1&before=1&after=1", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != true || body["reason"] != "" {
		t.Fatalf("history anchor: %d %s", status, raw)
	}
	if body["talker"] != testFriendA || body["talker_name"] != "A联系人" || body["is_group"] != false {
		t.Fatalf("history metadata = %v", body)
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("history anchor messages = %v", msgs)
	}
	m1 := msgs[0].(map[string]any)
	m2 := msgs[1].(map[string]any)
	for _, key := range []string{
		"seq", "time", "time_iso", "sender", "sender_name", "is_self", "content",
		"is_anchor", "msg_type", "app_msg_type", "image_id", "image_available",
		"quote", "attachment", "card",
	} {
		if _, ok := m1[key]; !ok {
			t.Fatalf("history message missing key %q: %v", key, m1)
		}
	}
	if m1["seq"] != float64(1) || m1["is_anchor"] != true || m1["sender_name"] != "A联系人" {
		t.Fatalf("anchor message = %v", m1)
	}
	if m2["seq"] != float64(2) || m2["is_anchor"] != false || m2["is_self"] != true || m2["sender_name"] != "我" {
		t.Fatalf("after message = %v", m2)
	}

	_, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker="+url.QueryEscape("项目群")+"&anchor_seq=1&before=0&after=1", nil)
	if body["talker"] != testGroupA || body["talker_name"] != "项目群" || body["is_group"] != true {
		t.Fatalf("group history metadata = %s", raw)
	}
	gmsgs := body["messages"].([]any)
	if len(gmsgs) != 2 {
		t.Fatalf("group history messages = %s", raw)
	}
	g0 := gmsgs[0].(map[string]any)
	if g0["sender"] != "张三" || g0["sender_name"] != "张三" || g0["is_anchor"] != true {
		t.Fatalf("group anchor = %v", g0)
	}
	if !strings.Contains(gmsgs[1].(map[string]any)["content"].(string), "压缩的会议提醒") {
		t.Fatalf("group compressed history = %v", gmsgs[1])
	}

	// Range mode + latest default.
	_, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker=wxid_friend_b&start=2026-12-23&end=2026-12-23&limit=10", nil)
	if len(body["messages"].([]any)) != 1 {
		t.Fatalf("range history = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker=wxid_friend_a&limit=1", nil)
	latestMsgs := body["messages"].([]any)
	if len(latestMsgs) != 1 || latestMsgs[0].(map[string]any)["seq"] != float64(2) {
		t.Fatalf("latest history = %s", raw)
	}
	// Unknown talker returns an empty window rather than an error.
	_, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker=wxid_unknown", nil)
	if body["available"] != true || body["talker"] != "wxid_unknown" || len(body["messages"].([]any)) != 0 {
		t.Fatalf("unknown talker history = %s", raw)
	}

	// ---- contacts ----
	status, raw, body = env.request(http.MethodGet, "/v1/chat/contacts", nil)
	if status != http.StatusOK || body["ok"] != true || body["available"] != true {
		t.Fatalf("contacts: %d %s", status, raw)
	}
	contacts := body["contacts"].([]any)
	if len(contacts) != 5 {
		t.Fatalf("contacts len = %d: %s", len(contacts), raw)
	}
	foundGroup := false
	for _, rc := range contacts {
		c := rc.(map[string]any)
		for _, key := range []string{"username", "display_name", "remark", "nickname", "is_group", "member_count", "members"} {
			if _, ok := c[key]; !ok {
				t.Fatalf("contact missing key %q: %v", key, c)
			}
		}
		if c["username"] == testGroupA {
			foundGroup = true
			if c["display_name"] != "项目群" || c["is_group"] != true || c["member_count"] != float64(0) {
				t.Fatalf("group contact = %v", c)
			}
		}
	}
	if !foundGroup {
		t.Fatalf("group missing from contacts: %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/contacts?type=group", nil)
	if len(body["contacts"].([]any)) != 1 {
		t.Fatalf("type=group contacts = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/contacts?type=contact", nil)
	if len(body["contacts"].([]any)) != 4 {
		t.Fatalf("type=contact contacts = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/contacts?q="+url.QueryEscape("A联系人"), nil)
	qContacts := body["contacts"].([]any)
	if len(qContacts) != 1 || qContacts[0].(map[string]any)["username"] != testFriendA {
		t.Fatalf("contacts q filter = %s", raw)
	}
	_, raw, body = env.request(http.MethodGet, "/v1/chat/contacts?limit=2", nil)
	if len(body["contacts"].([]any)) != 2 {
		t.Fatalf("contacts limit = %s", raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/chat/contacts?include_members=true", nil)
	if status != http.StatusOK || body["contacts"] == nil {
		t.Fatalf("contacts include_members: %d %s", status, raw)
	}
}

func TestChatSearchScrubsSecretsAndAnnotatesImages(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	msgTime := now.Unix() - 600
	secretHex := strings.Repeat("ab", 32)
	imgID := strings.Repeat("12", 16)
	imgXML := `<?xml version="1.0"?><msg><img aeskey="secret-aeskey" md5="` + imgID + `"/></msg>`
	env := newTestEnv(t, envOptions{
		noLLM: true,
		now:   now,
		extraMessages: []testutil.MessageRow{
			{Talker: testFriendB, Seq: 9, Time: msgTime + 5, Type: 1, Content: "token sk-live-secret12345678 key " + secretHex + " Bearer abcdef1234567890"},
			{Talker: testFriendA, Seq: 9, Time: msgTime + 6, Type: 3, RawMessageContent: []byte(imgXML)},
		},
	})
	// Place a plaintext JPEG at the expected attach path for testFriendA.
	imgDir := filepath.Join(env.acc.AccountDir, "msg", "attach", apiMD5Hex(testFriendA), time.Unix(msgTime+6, 0).Format("2006-01"), "Img")
	if err := os.MkdirAll(imgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, imgID+".dat"), apiTestJPEG(96), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, raw, body := env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{"force": true}); status != http.StatusOK || body["ok"] != true {
		t.Fatalf("decrypt: %d %s", status, raw)
	}

	_, raw, body := env.request(http.MethodGet, "/v1/chat/search?q=sk-live", nil)
	if body["total_matched"] != float64(1) {
		t.Fatalf("secret search = %s", raw)
	}
	if strings.Contains(string(raw), "sk-live-secret12345678") || strings.Contains(string(raw), secretHex) || strings.Contains(string(raw), "abcdef1234567890") {
		t.Fatalf("search leaked secret: %s", raw)
	}
	content := body["results"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(content, "sk-[REDACTED]") || !strings.Contains(content, "[REDACTED]") || !strings.Contains(content, "Bearer [REDACTED]") {
		t.Fatalf("scrubbed content = %q", content)
	}

	// Image message: XML payload suppressed, image_id extracted, local file detected.
	_, raw, body = env.request(http.MethodGet, "/v1/chat/search?talker="+url.QueryEscape("A联系人"), nil)
	var imageHit map[string]any
	for _, r := range body["results"].([]any) {
		h := r.(map[string]any)
		if h["msg_type"] == float64(3) {
			imageHit = h
		}
	}
	if imageHit == nil {
		t.Fatalf("image message missing from search: %s", raw)
	}
	if imageHit["content"] != "[图片]" || imageHit["image_id"] != imgID || imageHit["image_available"] != true {
		t.Fatalf("image hit = %v", imageHit)
	}
	if strings.Contains(string(raw), "aeskey") {
		t.Fatalf("search leaked image XML/aeskey: %s", raw)
	}

	// History annotates the same image availability.
	_, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker=wxid_friend_a&anchor_seq=9&before=0&after=0", nil)
	hmsgs := body["messages"].([]any)
	if len(hmsgs) != 1 {
		t.Fatalf("image history = %s", raw)
	}
	hm := hmsgs[0].(map[string]any)
	if hm["content"] != "[图片]" || hm["image_id"] != imgID || hm["image_available"] != true {
		t.Fatalf("image history message = %v", hm)
	}
}

func TestChatAPIsScrubContactDisplaySecrets(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	msgTime := now.Unix() - 600
	secretKey := "sk-live-contact-display-987654321"
	secretHex := strings.Repeat("ab", 32)
	const (
		secretMember     = "wxid_secret_member"
		secretRoomMember = "wxid_secret_room_member"
	)
	contacts := []testutil.Contact{
		{Username: testFriendA, Remark: "A联系人 " + secretKey, NickName: "A昵称 " + secretHex},
		{Username: testFriendB, Remark: "B联系人", NickName: "B昵称"},
		{Username: testFriendC, Remark: "C噪声", NickName: "C昵称"},
		{Username: testGroupA, Remark: "项目群 " + secretKey},
		{Username: testOfficial, Remark: "官方活动号"},
		{Username: secretMember, Remark: "成员 " + secretHex, NickName: "成员昵称"},
	}
	roomData := apiProtoRoomData(
		[2]string{secretMember, "群名片 " + secretKey},
		[2]string{secretRoomMember, "群名片 " + secretKey},
	)
	env := newTestEnv(t, envOptions{
		noLLM:    true,
		now:      now,
		contacts: contacts,
		chatRooms: []testutil.ChatRoomRow{
			{Username: testGroupA, Owner: secretMember, ExtBuffer: roomData},
		},
		extraMessages: []testutil.MessageRow{
			{Talker: testGroupA, Seq: 3, Time: msgTime + 6, Type: 1, Content: secretMember + ":\n秘密成员汇报项目报告"},
		},
	})
	if status, raw, body := env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{"force": true}); status != http.StatusOK || body["ok"] != true {
		t.Fatalf("decrypt: %d %s", status, raw)
	}
	assertNoSecrets := func(endpoint string, raw []byte) {
		t.Helper()
		if strings.Contains(string(raw), secretKey) || strings.Contains(string(raw), secretHex) {
			t.Fatalf("%s leaked contact display secret: %s", endpoint, raw)
		}
	}

	// ---- search: talker_name and sender_name scrubbed; routing talker raw ----
	status, raw, body := env.request(http.MethodGet, "/v1/chat/search?q="+url.QueryEscape("项目报告")+"&limit=10", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("search: %d %s", status, raw)
	}
	assertNoSecrets("search", raw)
	searchResults := body["results"].([]any)
	if len(searchResults) != 3 {
		t.Fatalf("search results = %s", raw)
	}
	var friendHit, groupHit, memberHit map[string]any
	for _, rr := range searchResults {
		hit := rr.(map[string]any)
		switch hit["talker"] {
		case testFriendA:
			friendHit = hit
		case testGroupA:
			if hit["sender"] == secretMember {
				memberHit = hit
			} else {
				groupHit = hit
			}
		}
	}
	if friendHit == nil || groupHit == nil || memberHit == nil {
		t.Fatalf("missing search hits friend=%v group=%v member=%v raw=%s", friendHit, groupHit, memberHit, raw)
	}
	if friendHit["talker_name"] != "A联系人 sk-[REDACTED]" || friendHit["sender"] != testFriendA ||
		friendHit["sender_name"] != "A联系人 sk-[REDACTED]" {
		t.Fatalf("friend search display = %v", friendHit)
	}
	if groupHit["talker_name"] != "项目群 sk-[REDACTED]" || groupHit["sender_name"] != "张三" {
		t.Fatalf("group search display = %v", groupHit)
	}
	if memberHit["talker"] != testGroupA || memberHit["talker_name"] != "项目群 sk-[REDACTED]" ||
		memberHit["sender"] != secretMember || memberHit["sender_name"] != "成员 [REDACTED]" {
		t.Fatalf("member search display = %v", memberHit)
	}

	// ---- history: talker_name and message sender_name scrubbed ----
	status, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker="+url.QueryEscape("A联系人 sk-live-contact-display-987654321")+"&anchor_seq=1&before=0&after=0", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("friend history: %d %s", status, raw)
	}
	assertNoSecrets("friend history", raw)
	if body["talker"] != testFriendA || body["talker_name"] != "A联系人 sk-[REDACTED]" {
		t.Fatalf("friend history metadata = %s", raw)
	}
	fmsgs := body["messages"].([]any)
	if len(fmsgs) != 1 || fmsgs[0].(map[string]any)["sender_name"] != "A联系人 sk-[REDACTED]" {
		t.Fatalf("friend history messages = %s", raw)
	}

	status, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker="+testGroupA+"&anchor_seq=3&before=0&after=0", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("group history: %d %s", status, raw)
	}
	assertNoSecrets("group history", raw)
	if body["talker"] != testGroupA || body["talker_name"] != "项目群 sk-[REDACTED]" || body["is_group"] != true {
		t.Fatalf("group history metadata = %s", raw)
	}
	gmsgs := body["messages"].([]any)
	if len(gmsgs) != 1 {
		t.Fatalf("group history messages = %s", raw)
	}
	gm := gmsgs[0].(map[string]any)
	if gm["sender"] != secretMember || gm["sender_name"] != "成员 [REDACTED]" {
		t.Fatalf("group history sender display = %v", gm)
	}

	// ---- contacts: display_name, remark, nickname and member display_name ----
	status, raw, body = env.request(http.MethodGet, "/v1/chat/contacts?include_members=true&limit=100", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("contacts: %d %s", status, raw)
	}
	assertNoSecrets("contacts", raw)
	byUsername := map[string]map[string]any{}
	for _, rc := range body["contacts"].([]any) {
		c := rc.(map[string]any)
		byUsername[c["username"].(string)] = c
	}
	friendContact := byUsername[testFriendA]
	if friendContact == nil {
		t.Fatalf("friend contact missing: %s", raw)
	}
	if friendContact["display_name"] != "A联系人 sk-[REDACTED]" ||
		friendContact["remark"] != "A联系人 sk-[REDACTED]" ||
		friendContact["nickname"] != "A昵称 [REDACTED]" {
		t.Fatalf("friend contact display = %v", friendContact)
	}
	groupContact := byUsername[testGroupA]
	if groupContact == nil {
		t.Fatalf("group contact missing: %s", raw)
	}
	if groupContact["display_name"] != "项目群 sk-[REDACTED]" || groupContact["remark"] != "项目群 sk-[REDACTED]" {
		t.Fatalf("group contact display = %v", groupContact)
	}
	memberDisplay := map[string]any{}
	for _, rm := range groupContact["members"].([]any) {
		m := rm.(map[string]any)
		memberDisplay[m["username"].(string)] = m["display_name"]
	}
	if memberDisplay[secretMember] != "成员 [REDACTED]" || memberDisplay[secretRoomMember] != "群名片 sk-[REDACTED]" {
		t.Fatalf("group member display names = %v", memberDisplay)
	}
	if memberDisplay[secretMember] == "" || memberDisplay[secretRoomMember] == "" {
		t.Fatalf("routing member usernames missing: %v", memberDisplay)
	}
}

func apiProtoRoomData(users ...[2]string) []byte {
	var out []byte
	for _, user := range users {
		var inner []byte
		inner = append(inner, apiProtoBytesField(1, []byte(user[0]))...)
		inner = append(inner, apiProtoBytesField(2, []byte(user[1]))...)
		out = append(out, apiProtoBytesField(1, inner)...)
	}
	return out
}

func apiProtoBytesField(fieldNum int, data []byte) []byte {
	out := apiProtoVarint(uint64(fieldNum)<<3 | 2)
	out = append(out, apiProtoVarint(uint64(len(data)))...)
	return append(out, data...)
}

func apiProtoVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func TestConfigAttachmentExtractEnabledAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	status, raw, body := env.request(http.MethodGet, "/v1/config", nil)
	if status != http.StatusOK || body["attachment_extract_enabled"] != true {
		t.Fatalf("default attachment_extract_enabled: %d %s", status, raw)
	}
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{"attachment_extract_enabled": false})
	if status != http.StatusOK || body["attachment_extract_enabled"] != false {
		t.Fatalf("disable attachment extraction: %d %s", status, raw)
	}
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if body["attachment_extract_enabled"] != false {
		t.Fatalf("persisted attachment config = %v", body)
	}
	for _, bad := range []any{"yes", 1, []any{}} {
		status, raw, _ := env.request(http.MethodPut, "/v1/config", map[string]any{"attachment_extract_enabled": bad})
		if status != http.StatusBadRequest {
			t.Fatalf("invalid attachment config %v: %d %s", bad, status, raw)
		}
	}
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if body["attachment_extract_enabled"] != false {
		t.Fatalf("invalid update mutated config: %v", body)
	}
	// Config persisted to disk is valid JSON with the new field.
	data, err := os.ReadFile(env.home.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	var disk map[string]any
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatalf("config.json: %v", err)
	}
	if disk["attachment_extract_enabled"] != false {
		t.Fatalf("disk attachment_extract_enabled = %v", disk["attachment_extract_enabled"])
	}
}
