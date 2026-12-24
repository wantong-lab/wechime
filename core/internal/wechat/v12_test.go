package wechat

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/testutil"
)

func TestSenderAttributionName2IdAndRealSenderID(t *testing.T) {
	const wxidMe = "wxid_me"
	const wxidABC = "wxid_abc"
	intPtr := func(v int64) *int64 { return &v }
	status4 := 4
	status2 := 2
	now := time.Now().Add(-time.Hour).Unix()

	// Name2Id (is_session) with implicit rowid. Talkers sorted:
	// 123456@chatroom=1, wxid_friend123=2, then extras wxid_me=3, wxid_abc=4.
	friendID := int64(2)
	meID := int64(3)
	abcID := int64(4)

	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Wxid:                wxidMe,
		IncludeNoiseDBs:     true,
		Name2IdWithSession:  true,
		Name2IdExtraUsers:   []string{wxidMe, wxidABC},
		IncludeRealSenderID: true,
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明"},
			{Username: testGroup, Remark: "项目群"},
			{Username: wxidABC, Remark: "王工"},
		},
		Sessions: []testutil.SessionRow{
			{Username: testFriend, LastTimestamp: now + 60},
			{Username: testGroup, LastTimestamp: now + 60},
		},
		Messages: []testutil.MessageRow{
			// 1:1 chat with status=4 (not 2) resolved via Name2Id.
			{Talker: testFriend, Seq: 1, Time: now, Content: "明天一起吃饭吗", StatusOverride: &status4, RealSenderID: intPtr(friendID)},
			{Talker: testFriend, Seq: 2, Time: now + 10, Content: "我来安排", StatusOverride: &status4, RealSenderID: intPtr(meID)},
			{Talker: testFriend, Seq: 3, Time: now + 20, Content: "未知发送者", StatusOverride: &status4},
			{Talker: testFriend, Seq: 4, Time: now + 30, Content: "旧状态自消息", StatusOverride: &status2},
			// Chatroom attribution.
			{Talker: testGroup, Seq: 1, Time: now + 40, Content: wxidABC + ":\n明天开会", StatusOverride: &status4, RealSenderID: intPtr(abcID)},
			{Talker: testGroup, Seq: 2, Time: now + 50, Content: "我自己在群里说的", StatusOverride: &status4, RealSenderID: intPtr(meID)},
			{Talker: testGroup, Seq: 3, Time: now + 60, Content: wxidMe + ":\n群里自述", StatusOverride: &status4},
			{Talker: testGroup, Seq: 4, Time: now + 70, Content: testFriend + ":\n别人发言", StatusOverride: &status4},
			{Talker: testGroup, Seq: 5, Time: now + 80, Content: "无前缀群消息", StatusOverride: &status4, RealSenderID: intPtr(friendID)},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	friendMsgs, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages friend: %v", err)
	}
	if len(friendMsgs) != 4 {
		t.Fatalf("friend msgs = %d", len(friendMsgs))
	}
	if friendMsgs[0].IsSelf || friendMsgs[0].Sender != testFriend {
		t.Fatalf("status=4 other via Name2Id = %+v", friendMsgs[0])
	}
	if !friendMsgs[1].IsSelf || friendMsgs[1].Sender != "我" {
		t.Fatalf("status=4 self via Name2Id = %+v", friendMsgs[1])
	}
	if friendMsgs[2].IsSelf || friendMsgs[2].Sender != "" {
		t.Fatalf("null real_sender_id fallback = %+v", friendMsgs[2])
	}
	if !friendMsgs[3].IsSelf || friendMsgs[3].Sender != "我" {
		t.Fatalf("legacy status=2 fallback = %+v", friendMsgs[3])
	}

	groupMsgs, err := svc.GetMessages(ctx, acc.Wxid, testGroup, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages group: %v", err)
	}
	if len(groupMsgs) != 5 {
		t.Fatalf("group msgs = %d", len(groupMsgs))
	}
	if groupMsgs[0].IsSelf || groupMsgs[0].Sender != wxidABC || groupMsgs[0].Content != "明天开会" {
		t.Fatalf("chatroom mapped other = %+v", groupMsgs[0])
	}
	if !groupMsgs[1].IsSelf || groupMsgs[1].Sender != "我" {
		t.Fatalf("chatroom mapped self = %+v", groupMsgs[1])
	}
	if !groupMsgs[2].IsSelf || groupMsgs[2].Sender != "我" || groupMsgs[2].Content != "群里自述" {
		t.Fatalf("chatroom :\\n + SelfWxid self = %+v", groupMsgs[2])
	}
	if groupMsgs[3].IsSelf || groupMsgs[3].Sender != testFriend || groupMsgs[3].Content != "别人发言" {
		t.Fatalf("chatroom :\\n other = %+v", groupMsgs[3])
	}
	if groupMsgs[4].IsSelf || groupMsgs[4].Sender != testFriend {
		t.Fatalf("chatroom mapped sender fallback = %+v", groupMsgs[4])
	}

	// Context inherits the same attribution and resolves contact display names.
	ctxRes, err := svc.GetContextAround(ctx, acc.Wxid, testGroup, 1, 0, 0, 1)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	if len(ctxRes.Messages) != 2 {
		t.Fatalf("context msgs = %d: %+v", len(ctxRes.Messages), ctxRes.Messages)
	}
	if m := ctxRes.Messages[0]; m.Seq != 1 || m.IsSelf || m.Sender != wxidABC || m.SenderName != "王工" || !m.IsAnchor {
		t.Fatalf("context mapped sender = %+v", m)
	}
	if m := ctxRes.Messages[1]; m.Seq != 2 || !m.IsSelf || m.Sender != "我" || m.SenderName != "我" {
		t.Fatalf("context mapped self = %+v", m)
	}
}

func TestSenderAttributionMissingName2IdFallsBackToStatus(t *testing.T) {
	status4 := 4
	status2 := 2
	now := time.Now().Add(-time.Hour).Unix()
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Wxid:                "wxid_me",
		IncludeNoiseDBs:     true,
		SkipName2Id:         true,
		IncludeRealSenderID: true,
		Contacts:            []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions:            []testutil.SessionRow{{Username: testFriend, LastTimestamp: now + 30}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: now, Content: "状态4但无映射", StatusOverride: &status4, RealSenderID: func() *int64 { v := int64(9); return &v }()},
			{Talker: testFriend, Seq: 2, Time: now + 10, Content: "状态2旧规则", StatusOverride: &status2},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if _, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil {
		t.Fatal(err)
	}
	msgs, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 || msgs[0].IsSelf || !msgs[1].IsSelf {
		t.Fatalf("missing Name2Id fallback mismatch: %+v", msgs)
	}
}

func TestResolveKeyForPage1RawAndPBKDF2(t *testing.T) {
	acc := buildAccount(t, baseSyntheticOptions())
	rel := "contact/contact.db"
	encPath := filepath.Join(acc.DBStorageDir, filepath.FromSlash(rel))
	rawKey, err := ParseRawKey(acc.Keys[rel])
	if err != nil {
		t.Fatal(err)
	}
	p1 := make([]byte, PageSize)
	f, err := os.Open(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(f, p1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	// x'...' and X"..." wrappers accepted by ParseRawKey.
	for _, wrapped := range []string{"x'" + acc.Keys[rel] + "'", "X\"" + strings.ToUpper(acc.Keys[rel]) + "\""} {
		got, perr := ParseRawKey(wrapped)
		if perr != nil || !bytes.Equal(got, rawKey) {
			t.Fatalf("ParseRawKey(%q) = %x %v", wrapped, got, perr)
		}
	}

	gotRaw, method, err := ResolveKeyForPage1(acc.Keys[rel], p1)
	if err != nil || method != "raw" || !bytes.Equal(gotRaw, rawKey) {
		t.Fatalf("raw resolve = %x %q %v", gotRaw, method, err)
	}
	if _, m, err := ResolveKeyFile(acc.Keys[rel], encPath); err != nil || m != "raw" {
		t.Fatalf("ResolveKeyFile raw = %q %v", m, err)
	}

	// Decrypt contact.db to plaintext, then re-encrypt with passphrase-derived keys.
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	if _, err := svc.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{}); err != nil {
		t.Fatal(err)
	}
	plainPath := filepath.Join(decRoot, acc.Wxid, "contact", "contact.db")
	passBytes := bytes.Repeat([]byte{0x5a}, RawKeySize)
	passHex := hex.EncodeToString(passBytes)

	makePassDB := func(iter int) ([]byte, []byte) {
		salt := make([]byte, SaltSize)
		if _, err := rand.Read(salt); err != nil {
			t.Fatal(err)
		}
		derived, err := pbkdf2.Key(sha512.New, string(passBytes), salt, iter, RawKeySize)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "pass.db")
		if err := testutil.EncryptSQLCipher4(plainPath, out, derived, salt); err != nil {
			t.Fatalf("encrypt passphrase db: %v", err)
		}
		pg := make([]byte, PageSize)
		pf, err := os.Open(out)
		if err != nil {
			t.Fatal(err)
		}
		_, rerr := io.ReadFull(pf, pg)
		_ = pf.Close()
		if rerr != nil {
			t.Fatal(rerr)
		}
		return derived, pg
	}

	for _, tc := range []struct {
		iter   int
		method string
	}{
		{256000, "pbkdf2_256000"},
		{64000, "pbkdf2_64000"},
	} {
		derived, pg := makePassDB(tc.iter)
		got, method, err := ResolveKeyForPage1(passHex, pg)
		if err != nil || method != tc.method || !bytes.Equal(got, derived) {
			t.Fatalf("passphrase iter=%d: method=%q err=%v match=%v", tc.iter, method, err, bytes.Equal(got, derived))
		}
		// DeriveKeyFromPassphrase matches the standard PBKDF2 derivation.
		d2, derr := DeriveKeyFromPassphrase(passBytes, pg[:SaltSize], tc.iter)
		if derr != nil || !bytes.Equal(d2, derived) {
			t.Fatalf("DeriveKeyFromPassphrase iter=%d mismatch: %v", tc.iter, derr)
		}
	}

	if _, _, err := ResolveKeyForPage1(strings.Repeat("00", RawKeySize), p1); !errors.Is(err, ErrPage1MAC) {
		t.Fatalf("wrong key err = %v, want ErrPage1MAC", err)
	}
	if _, _, err := ResolveKeyForPage1(acc.Keys[rel], p1[:100]); !errors.Is(err, ErrPage1MAC) {
		t.Fatalf("short page err = %v, want ErrPage1MAC", err)
	}
	if _, _, err := ResolveKeyForPage1("not-hex", p1); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("invalid key err = %v, want ErrInvalidKey", err)
	}
}

func TestDecryptAccountCrossDBKeyReuse(t *testing.T) {
	// Same raw key across all DBs so a newly rolled shard (message_5.db) can
	// be unlocked by reusing an existing account key.
	fixedKey := strings.Repeat("7c", RawKeySize)
	now := time.Now().Add(-time.Hour).Unix()
	opts := baseSyntheticOptions()
	opts.KeyHex = fixedKey
	opts.ExtraMessageShards = map[int][]testutil.MessageRow{
		5: {{Talker: testFriend, Seq: 10, Time: now + 100, Type: 1, Content: "新分片消息"}},
	}
	acc := buildAccount(t, opts)
	keys := map[string]string{}
	for rel, k := range acc.Keys {
		keys[rel] = k
	}
	if _, ok := keys["message/message_5.db"]; !ok {
		t.Fatal("fixture missing message_5.db key")
	}
	delete(keys, "message/message_5.db")

	svc, decRoot, _ := newTestService(t, acc, keys, nil)
	report, err := svc.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{})
	if err != nil {
		t.Fatalf("DecryptAccount: %v", err)
	}
	if !report.OK || len(report.Failed) != 0 {
		t.Fatalf("cross-DB reuse failed: %+v", report)
	}
	found := false
	for _, rel := range report.Decrypted {
		if rel == "message/message_5.db" {
			found = true
		}
	}
	if !found {
		t.Fatalf("message_5.db not decrypted: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(decRoot, acc.Wxid, "message", "message_5.db")); err != nil {
		t.Fatalf("missing plaintext shard: %v", err)
	}
	msgs, err := svc.GetMessages(context.Background(), acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 4 {
		t.Fatalf("messages after cross-DB decrypt = %d", len(msgs))
	}

	// With zero usable keys the same shard still fails cleanly.
	svcNoKeys, _, _ := newTestService(t, acc, map[string]string{}, nil)
	repFail, err := svcNoKeys.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if repFail.OK || len(repFail.Failed) == 0 {
		t.Fatalf("expected failures with no keys: %+v", repFail)
	}
}
