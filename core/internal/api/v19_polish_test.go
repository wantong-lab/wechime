package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/testutil"
)

const (
	v19APIMemberA      = "wxid_v19_api_member_a"
	v19APIMemberB      = "wxid_v19_api_member_b"
	v19APIMemberC      = "wxid_v19_api_member_c"
	v19APIMemberD      = "wxid_v19_api_member_d"
	v19APIRoomName     = "成员甲、成员乙、成员丙等"
	v19RenamedRoom     = "room_renamed@chatroom"
	v19RenamedRoomName = "示例已命名群"
)

func v19ProtoVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func v19ProtoBytesField(field uint64, data []byte) []byte {
	out := append([]byte{}, v19ProtoVarint(field<<3|2)...)
	out = append(out, v19ProtoVarint(uint64(len(data)))...)
	return append(out, data...)
}

func v19ProtoStringField(field uint64, s string) []byte {
	return v19ProtoBytesField(field, []byte(s))
}

func v19ProtoRoomData(users ...[2]string) []byte {
	var out []byte
	for _, u := range users {
		var user []byte
		user = append(user, v19ProtoStringField(1, u[0])...)
		user = append(user, v19ProtoStringField(2, u[1])...)
		out = append(out, v19ProtoBytesField(1, user)...)
	}
	return out
}

func v19APIEnv(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t, envOptions{
		noLLM: true,
		contacts: []testutil.Contact{
			{Username: testFriendA, Remark: "A联系人", NickName: "A昵称"},
			{Username: testFriendB, Remark: "B联系人", NickName: "B昵称"},
			{Username: testFriendC, Remark: "C噪声", NickName: "C昵称"},
			{Username: testOfficial, Remark: "官方活动号"},
			{Username: testGroupA}, // unnamed contact row
			{Username: v19APIMemberA, Remark: "成员甲"},
			{Username: v19APIMemberB, NickName: "成员乙"},
			{Username: v19APIMemberC, Remark: "成员丙"},
			{Username: v19APIMemberD, Remark: "成员丁"},
			{Username: v19RenamedRoom, Remark: v19RenamedRoomName},
		},
		chatRooms: []testutil.ChatRoomRow{
			{Username: testGroupA, Owner: "wxid_e2e_acct", ExtBuffer: v19ProtoRoomData(
				[2]string{"wxid_e2e_acct", "本人名片"},
				[2]string{v19APIMemberA, "成员甲"},
				[2]string{v19APIMemberB, "成员乙"},
				[2]string{v19APIMemberC, "成员丙"},
				[2]string{v19APIMemberD, "成员丁"},
			)},
		},
	})
	status, raw, body := env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("decrypt: %d %s", status, raw)
	}
	if !env.svc.WarmContactCache(context.Background(), env.acc.Wxid) {
		t.Fatal("warm contact cache failed")
	}
	return env
}

func v19TasksByID(t *testing.T, body map[string]any) map[string]map[string]any {
	t.Helper()
	list, ok := body["tasks"].([]any)
	if !ok {
		t.Fatalf("response missing tasks: %v", body)
	}
	out := make(map[string]map[string]any, len(list))
	for _, raw := range list {
		task, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("task entry = %#v", raw)
		}
		if id, _ := task["id"].(string); id != "" {
			out[id] = task
		}
	}
	return out
}

func TestV19TaskProjectionListPatchRestoreDigestPersistence(t *testing.T) {
	env := v19APIEnv(t)
	ctx := context.Background()
	sse := env.startSSE()

	groupTask := createTaskDirect(t, env, store.Task{
		Title: "群任务原始", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testGroupA, SourceTalkerName: testGroupA,
		Deadline: "2026-12-23 18:00", Priority: "high",
	})
	// Empty account + empty raw name must fall back to config account and still
	// project the synthesized name.
	fallbackTask := createTaskDirect(t, env, store.Task{
		Title: "群任务回退", SourceType: "wechat",
		SourceTalker: testGroupA, SourceTalkerName: "",
		Deadline: "2026-12-25 18:00",
	})
	// Named group task must not be rewritten by the projection.
	namedTask := createTaskDirect(t, env, store.Task{
		Title: "命名群任务", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: "named_group@chatroom", SourceTalkerName: "产品评审群",
	})

	status, raw, body := env.request(http.MethodGet, "/v1/tasks", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("GET /v1/tasks: %d %s", status, raw)
	}
	byID := v19TasksByID(t, body)
	gt := byID[groupTask.ID]
	if gt == nil {
		t.Fatalf("group task missing from list: %s", raw)
	}
	if gt["source_talker_display_name"] != v19APIRoomName {
		t.Fatalf("list display name = %v, want %q (%s)", gt["source_talker_display_name"], v19APIRoomName, raw)
	}
	if gt["source_talker"] != testGroupA || gt["source_talker_name"] != testGroupA {
		t.Fatalf("list raw names mutated: %v %v", gt["source_talker"], gt["source_talker_name"])
	}
	ft := byID[fallbackTask.ID]
	if ft == nil || ft["source_talker_display_name"] != v19APIRoomName {
		t.Fatalf("fallback-account projection = %v", ft)
	}
	nt := byID[namedTask.ID]
	if nt == nil {
		t.Fatal("named task missing")
	}
	if _, exists := nt["source_talker_display_name"]; exists {
		t.Fatalf("named task unexpectedly got display projection: %v", nt)
	}
	persisted, err := env.st.GetTask(ctx, groupTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.SourceTalkerName != testGroupA || persisted.SourceTalkerDisplayName != "" {
		t.Fatalf("list mutated persisted task: %+v", persisted)
	}

	// PATCH response + SSE carry the computed projection; DB stays raw.
	status, raw, body = env.request(http.MethodPatch, "/v1/tasks/"+groupTask.ID, map[string]any{"title": "群任务已更新"})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("PATCH task: %d %s", status, raw)
	}
	patched := body["task"].(map[string]any)
	if patched["source_talker_display_name"] != v19APIRoomName || patched["source_talker_name"] != testGroupA {
		t.Fatalf("PATCH projection = %v", patched)
	}
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool {
		return ev.name == "task.changed" &&
			strings.Contains(ev.data, `"action":"updated"`) &&
			strings.Contains(ev.data, `"source_talker_display_name":"`+v19APIRoomName+`"`)
	}); !ok {
		t.Fatalf("PATCH SSE missing display projection: %+v", sse.snapshot())
	}
	persisted, err = env.st.GetTask(ctx, groupTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.SourceTalkerName != testGroupA || persisted.SourceTalkerDisplayName != "" {
		t.Fatalf("PATCH mutated persisted task: %+v", persisted)
	}

	// Restore response + SSE project the name; persisted raw fields stay intact.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/restore", map[string]any{
		"title": "恢复群任务", "source_type": "wechat",
		"source_account": env.acc.Wxid, "source_talker": testGroupA,
		"source_talker_name": testGroupA,
	})
	if status != http.StatusCreated || body["ok"] != true {
		t.Fatalf("restore task: %d %s", status, raw)
	}
	restored := body["task"].(map[string]any)
	restoredID, _ := restored["id"].(string)
	if restored["source_talker_display_name"] != v19APIRoomName || restored["source_talker_name"] != testGroupA {
		t.Fatalf("restore projection = %v", restored)
	}
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool {
		return ev.name == "task.changed" &&
			strings.Contains(ev.data, `"restored":true`) &&
			strings.Contains(ev.data, `"source_talker_display_name":"`+v19APIRoomName+`"`)
	}); !ok {
		t.Fatalf("restore SSE missing display projection: %+v", sse.snapshot())
	}
	persisted, err = env.st.GetTask(ctx, restoredID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.SourceTalkerName != testGroupA || persisted.SourceTalkerDisplayName != "" {
		t.Fatalf("restore mutated persisted task: %+v", persisted)
	}

	// Digest renders the synthesized name and never leaks the raw chatroom ID.
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/digest", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("digest: %d %s", status, raw)
	}
	md, _ := body["markdown"].(string)
	if !strings.Contains(md, v19APIRoomName) {
		t.Fatalf("digest missing synthesized name:\n%s", md)
	}
	if strings.Contains(md, testGroupA) {
		t.Fatalf("digest leaked raw group id:\n%s", md)
	}
	for _, id := range []string{groupTask.ID, restoredID} {
		row, err := env.st.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.SourceTalkerName != testGroupA || row.SourceTalkerDisplayName != "" {
			t.Fatalf("digest mutated persisted task %s: %+v", id, row)
		}
	}
}

func TestV19TaskProjectionRenamedRoomFromContactDB(t *testing.T) {
	env := v19APIEnv(t)
	ctx := context.Background()
	msgTime := env.now.Unix() - 600

	renamedTask := createTaskDirect(t, env, store.Task{
		Title: "已改名群任务", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: v19RenamedRoom, SourceTalkerName: v19RenamedRoom,
		SourceSeq: 1, SourceTime: msgTime,
	})
	emptyNameTask := createTaskDirect(t, env, store.Task{
		Title: "已改名群空名任务", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: v19RenamedRoom, SourceTalkerName: "",
		SourceSeq: 1, SourceTime: msgTime,
	})

	// GET /v1/tasks projects the real contact.db name for both stale raw forms.
	status, raw, body := env.request(http.MethodGet, "/v1/tasks", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("GET /v1/tasks: %d %s", status, raw)
	}
	byID := v19TasksByID(t, body)
	for _, id := range []string{renamedTask.ID, emptyNameTask.ID} {
		item := byID[id]
		if item == nil || item["source_talker_display_name"] != v19RenamedRoomName {
			t.Fatalf("list projection for %s = %v (%s)", id, item, raw)
		}
		if item["source_talker"] != v19RenamedRoom {
			t.Fatalf("list raw talker changed for %s: %v", id, item["source_talker"])
		}
	}
	if byID[renamedTask.ID]["source_talker_name"] != v19RenamedRoom {
		t.Fatalf("list raw name changed: %v", byID[renamedTask.ID]["source_talker_name"])
	}
	if _, exists := byID[emptyNameTask.ID]["source_talker_name"]; exists {
		t.Fatalf("empty raw name unexpectedly set: %v", byID[emptyNameTask.ID]["source_talker_name"])
	}
	assertPersisted := func(id, wantRaw string) {
		t.Helper()
		row, err := env.st.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.SourceTalkerName != wantRaw || row.SourceTalkerDisplayName != "" {
			t.Fatalf("persisted task %s mutated: %+v", id, row)
		}
	}
	assertPersisted(renamedTask.ID, v19RenamedRoom)
	assertPersisted(emptyNameTask.ID, "")

	// PATCH response projects the real name; persisted row stays raw.
	status, raw, body = env.request(http.MethodPatch, "/v1/tasks/"+renamedTask.ID, map[string]any{"title": "已改名群任务已更新"})
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("PATCH: %d %s", status, raw)
	}
	patched := body["task"].(map[string]any)
	if patched["source_talker_display_name"] != v19RenamedRoomName || patched["source_talker_name"] != v19RenamedRoom {
		t.Fatalf("PATCH projection = %v", patched)
	}
	assertPersisted(renamedTask.ID, v19RenamedRoom)

	// Digest renders the real name and never leaks the raw room ID.
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/digest", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("digest: %d %s", status, raw)
	}
	md, _ := body["markdown"].(string)
	if !strings.Contains(md, v19RenamedRoomName) {
		t.Fatalf("digest missing renamed contact name:\n%s", md)
	}
	if strings.Contains(md, v19RenamedRoom) {
		t.Fatalf("digest leaked raw renamed room id:\n%s", md)
	}
	assertPersisted(renamedTask.ID, v19RenamedRoom)
	assertPersisted(emptyNameTask.ID, "")

	// Unavailable context fallback projects the real name from the hot snapshot.
	msgDir := filepath.Join(env.home.DecryptedDir, env.acc.Wxid, "message")
	hiddenDir := msgDir + ".v19renamed"
	if err := os.Rename(msgDir, hiddenDir); err != nil {
		t.Fatalf("hide message dir: %v", err)
	}
	restored := false
	restore := func() {
		if !restored {
			_ = os.Rename(hiddenDir, msgDir)
			restored = true
		}
	}
	t.Cleanup(restore)
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+renamedTask.ID+"/context", nil)
	if status != http.StatusOK || body["available"] != false || body["reason"] != "wechat_not_decrypted" {
		t.Fatalf("unavailable context: %d %s", status, raw)
	}
	if body["talker"] != v19RenamedRoom || body["talker_name"] != v19RenamedRoomName {
		t.Fatalf("unavailable context projection = %s", raw)
	}
	restore()

	// dismiss mute_chat still persists the raw talker ID, never the projected name.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+renamedTask.ID+"/dismiss", map[string]any{"mute_chat": true})
	if status != http.StatusOK || body["ok"] != true || body["muted_chat"] != v19RenamedRoom {
		t.Fatalf("dismiss mute_chat: %d %s", status, raw)
	}
	cfg := env.cfgMgr.Current()
	foundRaw := false
	for _, entry := range cfg.IgnoreSessions {
		if entry == v19RenamedRoom {
			foundRaw = true
		}
		if strings.Contains(entry, v19RenamedRoomName) {
			t.Fatalf("ignore_sessions contains projected name: %v", cfg.IgnoreSessions)
		}
	}
	if !foundRaw {
		t.Fatalf("ignore_sessions missing raw renamed talker: %v", cfg.IgnoreSessions)
	}
	if _, err := env.st.GetTask(ctx, renamedTask.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dismissed task still present: %v", err)
	}
}

func TestV19DismissMuteChatPersistsRawTalker(t *testing.T) {
	env := v19APIEnv(t)
	ctx := context.Background()
	task := createTaskDirect(t, env, store.Task{
		Title: "静音群任务", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testGroupA, SourceTalkerName: testGroupA,
	})
	// Projection via list must never be read back into ignore_sessions.
	status, raw, body := env.request(http.MethodGet, "/v1/tasks", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("list tasks: %d %s", status, raw)
	}
	if got := v19TasksByID(t, body)[task.ID]; got == nil || got["source_talker_display_name"] != v19APIRoomName {
		t.Fatalf("list projection missing before dismiss: %s", raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss", map[string]any{"mute_chat": true})
	if status != http.StatusOK || body["ok"] != true || body["muted_chat"] != testGroupA {
		t.Fatalf("dismiss mute_chat: %d %s", status, raw)
	}
	cfg := env.cfgMgr.Current()
	foundRaw := false
	for _, entry := range cfg.IgnoreSessions {
		if entry == testGroupA {
			foundRaw = true
		}
		if strings.Contains(entry, "成员甲") {
			t.Fatalf("ignore_sessions contains synthesized name: %v", cfg.IgnoreSessions)
		}
	}
	if !foundRaw {
		t.Fatalf("ignore_sessions missing raw talker %q: %v", testGroupA, cfg.IgnoreSessions)
	}
	if _, err := env.st.GetTask(ctx, task.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dismissed task still present: %v", err)
	}
}

func TestV19WeChatSessionsChatAndContextProjection(t *testing.T) {
	env := v19APIEnv(t)
	msgTime := env.now.Unix() - 600

	// /v1/wechat/sessions: friendly name + synthesized flag; raw talker routing.
	status, raw, body := env.request(http.MethodGet, "/v1/wechat/sessions", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("sessions: %d %s", status, raw)
	}
	sessions, ok := body["sessions"].([]any)
	if !ok {
		t.Fatalf("sessions missing: %s", raw)
	}
	var groupItem, friendItem map[string]any
	for _, rawItem := range sessions {
		item := rawItem.(map[string]any)
		switch item["talker"] {
		case testGroupA:
			groupItem = item
		case testFriendA:
			friendItem = item
		}
	}
	if groupItem == nil {
		t.Fatalf("group session missing: %s", raw)
	}
	if groupItem["name"] != v19APIRoomName || groupItem["name_synthesized"] != true || groupItem["is_group"] != true {
		t.Fatalf("group session item = %v", groupItem)
	}
	if groupItem["talker"] != testGroupA {
		t.Fatalf("group talker rewired: %v", groupItem["talker"])
	}
	if friendItem == nil || friendItem["name"] != "A联系人" {
		t.Fatalf("friend session item = %v", friendItem)
	}
	if _, exists := friendItem["name_synthesized"]; exists {
		t.Fatalf("named session set name_synthesized: %v", friendItem)
	}

	// Query matches friendly name as well as raw talker.
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?q="+url.QueryEscape("成员乙、成员丙"), nil)
	if status != http.StatusOK {
		t.Fatalf("sessions q friendly: %d %s", status, raw)
	}
	list := body["sessions"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["talker"] != testGroupA {
		t.Fatalf("sessions friendly query = %s", raw)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/sessions?q="+url.QueryEscape("group_a"), nil)
	if status != http.StatusOK {
		t.Fatalf("sessions q raw: %d %s", status, raw)
	}
	list = body["sessions"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["talker"] != testGroupA {
		t.Fatalf("sessions raw query = %s", raw)
	}

	// /v1/chat/contacts projects the friendly name and matches search on it.
	status, raw, body = env.request(http.MethodGet, "/v1/chat/contacts?type=group&q="+url.QueryEscape("成员乙、成员丙"), nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("contacts: %d %s", status, raw)
	}
	contacts, _ := body["contacts"].([]any)
	if len(contacts) != 1 {
		t.Fatalf("contacts synthesized search = %s", raw)
	}
	groupContact := contacts[0].(map[string]any)
	if groupContact["username"] != testGroupA || groupContact["display_name"] != v19APIRoomName ||
		groupContact["remark"] != "" || groupContact["nickname"] != "" {
		t.Fatalf("group contact projection = %v", groupContact)
	}

	// /v1/chat/search decorates TalkerName after raw ID resolution.
	status, raw, body = env.request(http.MethodGet, "/v1/chat/search?talker="+url.QueryEscape(testGroupA)+"&q="+url.QueryEscape("会议"), nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("chat search: %d %s", status, raw)
	}
	results, _ := body["results"].([]any)
	if len(results) == 0 {
		t.Fatalf("chat search returned no hits: %s", raw)
	}
	for _, rawHit := range results {
		hit := rawHit.(map[string]any)
		if hit["talker"] != testGroupA || hit["talker_name"] != v19APIRoomName || hit["is_group"] != true {
			t.Fatalf("chat search hit = %v", hit)
		}
	}

	// /v1/chat/history decorates TalkerName in anchored windows.
	status, raw, body = env.request(http.MethodGet, "/v1/chat/history?talker="+url.QueryEscape(testGroupA)+"&anchor_seq=1&before=0&after=1", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("chat history: %d %s", status, raw)
	}
	if body["talker"] != testGroupA || body["talker_name"] != v19APIRoomName || body["is_group"] != true {
		t.Fatalf("chat history projection = %s", raw)
	}
	if msgs, _ := body["messages"].([]any); len(msgs) == 0 {
		t.Fatalf("chat history empty: %s", raw)
	}

	// /v1/tasks/{id}/context available path returns the friendly name.
	task := createTaskDirect(t, env, store.Task{
		Title: "群上下文", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testGroupA, SourceTalkerName: testGroupA,
		SourceSeq: 1, SourceTime: msgTime + 3,
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/context", nil)
	if status != http.StatusOK || body["available"] != true {
		t.Fatalf("task context: %d %s", status, raw)
	}
	if body["talker"] != testGroupA || body["talker_name"] != v19APIRoomName {
		t.Fatalf("task context projection = %s", raw)
	}
	if msgs, _ := body["messages"].([]any); len(msgs) == 0 {
		t.Fatalf("task context empty: %s", raw)
	}

	// Stale fallback name must not override the reader's synthesized projection.
	staleTask := createTaskDirect(t, env, store.Task{
		Title: "群上下文旧名", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testGroupA, SourceTalkerName: "过时群名",
		SourceSeq: 1, SourceTime: msgTime + 3,
	})
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+staleTask.ID+"/context", nil)
	if status != http.StatusOK || body["available"] != true || body["talker_name"] != v19APIRoomName {
		t.Fatalf("task context stale fallback: %d %s", status, raw)
	}

	// Helper-level offline fallback uses the hot snapshot when raw name is empty/ID.
	if got := env.srv.taskContextFallbackName(env.acc.Wxid, testGroupA, ""); got != v19APIRoomName {
		t.Fatalf("fallback helper empty raw = %q", got)
	}
	if got := env.srv.taskContextFallbackName(env.acc.Wxid, testGroupA, testGroupA); got != v19APIRoomName {
		t.Fatalf("fallback helper raw id = %q", got)
	}
	if got := env.srv.taskContextFallbackName(env.acc.Wxid, testGroupA, "保留群名"); got != "保留群名" {
		t.Fatalf("fallback helper overrode explicit name = %q", got)
	}

	// Unavailable path (messages not decrypted) still projects the name from
	// the hot contact snapshot.
	msgDir := filepath.Join(env.home.DecryptedDir, env.acc.Wxid, "message")
	hiddenDir := msgDir + ".v19hidden"
	if err := os.Rename(msgDir, hiddenDir); err != nil {
		t.Fatalf("hide message dir: %v", err)
	}
	restored := false
	restore := func() {
		if !restored {
			_ = os.Rename(hiddenDir, msgDir)
			restored = true
		}
	}
	t.Cleanup(restore)
	status, raw, body = env.request(http.MethodGet, "/v1/tasks/"+task.ID+"/context", nil)
	if status != http.StatusOK || body["available"] != false || body["reason"] != "wechat_not_decrypted" {
		t.Fatalf("unavailable context: %d %s", status, raw)
	}
	if body["talker"] != testGroupA || body["talker_name"] != v19APIRoomName {
		t.Fatalf("unavailable context fallback projection = %s", raw)
	}
	restore()
}

func TestV19TaskDisplayColdAndInvalidAccountDegrade(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	coldTask := createTaskDirect(t, env, store.Task{
		Title: "冷缓存任务", SourceType: "wechat", SourceAccount: env.acc.Wxid,
		SourceTalker: testGroupA, SourceTalkerName: testGroupA,
	})
	badTask := createTaskDirect(t, env, store.Task{
		Title: "非法账号任务", SourceType: "wechat", SourceAccount: "../evil",
		SourceTalker: testGroupA, SourceTalkerName: testGroupA,
	})

	start := time.Now()
	status, raw, body := env.request(http.MethodGet, "/v1/tasks", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("cold list: %d %s", status, raw)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cold list blocked for %v", elapsed)
	}
	byID := v19TasksByID(t, body)
	for _, id := range []string{coldTask.ID, badTask.ID} {
		item := byID[id]
		if item == nil {
			t.Fatalf("task %s missing: %s", id, raw)
		}
		if _, exists := item["source_talker_display_name"]; exists {
			t.Fatalf("cold/invalid task %s got display name: %v", id, item)
		}
		if item["source_talker"] != testGroupA || item["source_talker_name"] != testGroupA {
			t.Fatalf("cold/invalid task %s raw fields changed: %v", id, item)
		}
	}

	status, raw, body = env.request(http.MethodGet, "/v1/tasks/digest", nil)
	if status != http.StatusOK || body["ok"] != true {
		t.Fatalf("cold digest: %d %s", status, raw)
	}
	md, _ := body["markdown"].(string)
	if !strings.Contains(md, "冷缓存任务") || !strings.Contains(md, "非法账号任务") {
		t.Fatalf("cold digest missing tasks:\n%s", md)
	}
}

func TestV19DigestMarkdownShapesAndDisplayPreference(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)

	t.Run("all_non_empty", func(t *testing.T) {
		tasks := []store.Task{
			{
				Title: "逾期任务", Deadline: "2026-12-22 18:00", Priority: "high",
				SourceTalker: "900001@chatroom", SourceTalkerName: "900001@chatroom",
				SourceTalkerDisplayName: "友善群",
			},
			{Title: "今天任务", Deadline: "2026-12-23 18:00"},
			{Title: "临期任务", Deadline: "2026-12-25 18:00"},
			{Title: "稍后任务", Deadline: "2027-01-10 10:00"},
			{Title: "今日完成", Status: "done", CompletedAt: now.Unix()},
		}
		d := buildTaskDigest(tasks, now)
		md := d.Markdown
		wantHead := "# 待办摘要（2026-12-23）\n\n> 待办 4（逾期 1 · 今日 1 · 临期 1 · 稍后 1） · 今日完成 1\n"
		if !strings.HasPrefix(md, wantHead) {
			t.Fatalf("digest head = %q, want prefix %q", md, wantHead)
		}
		for _, heading := range []string{
			"\n## 已逾期（1）\n", "\n## 今天截止（1）\n", "\n## 即将到期（1）\n",
			"\n## 稍后（1）\n", "\n## 今日完成（1）\n",
		} {
			if !strings.Contains(md, heading) {
				t.Fatalf("digest missing heading %q:\n%s", heading, md)
			}
		}
		if strings.Contains(md, "（0）") || strings.Contains(md, "900001@chatroom") {
			t.Fatalf("digest leaked zero bucket or raw room id:\n%s", md)
		}
		wantLine := "- [高] 逾期任务 — 友善群 · 截止：2026-12-22 18:00\n"
		if !strings.Contains(md, wantLine) {
			t.Fatalf("digest task line missing %q:\n%s", wantLine, md)
		}
		if strings.Contains(md, "暂无待办事项") || strings.Contains(md, "（无）") {
			t.Fatalf("non-empty digest contains empty marker:\n%s", md)
		}
	})

	t.Run("partial_empty_sections_omitted", func(t *testing.T) {
		d := buildTaskDigest([]store.Task{
			{Title: "只有逾期", Deadline: "2026-12-21 10:00"},
			{Title: "只有稍后", Deadline: "2027-02-01 10:00"},
		}, now)
		md := d.Markdown
		if !strings.Contains(md, "\n> 待办 2（逾期 1 · 稍后 1） · 今日完成 0\n") {
			t.Fatalf("partial summary missing:\n%s", md)
		}
		for _, zero := range []string{"已逾期（0）", "今天截止（0）", "即将到期（0）", "今日完成（0）"} {
			if strings.Contains(md, zero) {
				t.Fatalf("partial digest emitted zero heading %q:\n%s", zero, md)
			}
		}
		if !strings.Contains(md, "\n## 已逾期（1）\n") || !strings.Contains(md, "\n## 稍后（1）\n") {
			t.Fatalf("partial digest missing non-empty sections:\n%s", md)
		}
	})

	t.Run("done_only", func(t *testing.T) {
		d := buildTaskDigest([]store.Task{
			{Title: "完成事项", Status: "done", CompletedAt: now.Unix()},
		}, now)
		md := d.Markdown
		if !strings.Contains(md, "\n> 待办 0 · 今日完成 1\n") {
			t.Fatalf("done-only summary missing:\n%s", md)
		}
		if !strings.Contains(md, "\n## 今日完成（1）\n") {
			t.Fatalf("done-only section missing:\n%s", md)
		}
		for _, zero := range []string{"已逾期", "今天截止", "即将到期", "稍后"} {
			if strings.Contains(md, zero) {
				t.Fatalf("done-only digest emitted %q:\n%s", zero, md)
			}
		}
	})

	t.Run("all_empty", func(t *testing.T) {
		d := buildTaskDigest(nil, now)
		want := "# 待办摘要（2026-12-23）\n\n> 待办 0 · 今日完成 0\n\n暂无待办事项\n"
		if d.Markdown != want {
			t.Fatalf("empty digest = %q, want %q", d.Markdown, want)
		}
	})

	t.Run("line_prefers_display_then_name_then_talker", func(t *testing.T) {
		withAll := digestTaskLine(store.Task{
			Title: "标题", SourceTalkerDisplayName: "显示群名",
			SourceTalkerName: "备注群名", SourceTalker: "900001@chatroom",
		})
		if !strings.Contains(withAll, "— 显示群名") || strings.Contains(withAll, "备注群名") || strings.Contains(withAll, "900001@chatroom") {
			t.Fatalf("display preference line = %q", withAll)
		}
		withName := digestTaskLine(store.Task{
			Title: "标题", SourceTalkerName: "备注群名", SourceTalker: "900001@chatroom",
		})
		if !strings.Contains(withName, "— 备注群名") || strings.Contains(withName, "900001@chatroom") {
			t.Fatalf("name fallback line = %q", withName)
		}
		withTalker := digestTaskLine(store.Task{Title: "标题", SourceTalker: "900001@chatroom"})
		if !strings.Contains(withTalker, "— 900001@chatroom") {
			t.Fatalf("talker fallback line = %q", withTalker)
		}
	})
}
