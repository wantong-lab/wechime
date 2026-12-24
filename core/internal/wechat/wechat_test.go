package wechat

import (
	"bytes"
	"context"
	"crypto/aes"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"

	"wx-todo-studio/core/internal/testutil"
)

const (
	testFriend = "wxid_friend123"
	testGroup  = "123456@chatroom"
)

func buildAccount(t *testing.T, opts testutil.SyntheticAccountOptions) *testutil.SyntheticAccount {
	t.Helper()
	root := t.TempDir()
	if opts.Wxid == "" {
		opts.Wxid = "wxid_synth_acct"
	}
	if opts.IncludeNoiseDBs == false {
		// Keep noise DBs enabled for realistic discovery unless explicitly requested otherwise below.
	}
	opts.IncludeNoiseDBs = true
	acc, err := testutil.BuildSyntheticAccount(root, opts)
	if err != nil {
		t.Fatalf("build synthetic account: %v", err)
	}
	return acc
}

func baseSyntheticOptions() testutil.SyntheticAccountOptions {
	now := time.Now().Add(-time.Hour).Unix()
	return testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{
			{Username: testFriend, Remark: "小明", NickName: "小明昵称"},
			{Username: testGroup, NickName: "项目群"},
		},
		Sessions: []testutil.SessionRow{
			{Username: testFriend, Unread: 2, LastTimestamp: now + 20, SortTimestamp: now + 20},
			{Username: testGroup, LastTimestamp: now + 30, SortTimestamp: now + 30},
			{Username: "hidden_talker", Hidden: true, LastTimestamp: now + 40},
		},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: now, Type: 1, Content: "你好，周末一起吃饭吗"},
			{Talker: testFriend, Seq: 2, Time: now + 10, Type: 1, Content: "我周六要提交报告", IsSelf: true},
			{Talker: testFriend, Seq: 3, Time: now + 20, Type: 1, CompressContent: "这是zstd压缩的内容"},
			{Talker: testGroup, Seq: 1, Time: now + 25, Type: 1, Content: "张三:\n明天开会讨论项目"},
			{Talker: testGroup, Seq: 2, Time: now + 28, Type: 1, Content: "收到通知", Source: "wxid_lee"},
			{Talker: testGroup, Seq: 3, Time: now + 30, Type: 1, Content: "我说一下", IsSelf: true},
		},
		Shard: 4,
	}
}

func TestDiscoverAccountsAndCoreFilter(t *testing.T) {
	acc := buildAccount(t, baseSyntheticOptions())
	accounts, err := DiscoverAccounts(acc.Root)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 {
		t.Fatalf("accounts = %d", len(accounts))
	}
	a := accounts[0]
	if a.Wxid != "wxid_synth_acct" {
		t.Fatalf("wxid = %q", a.Wxid)
	}
	if a.FolderName != "wxid_synth_acct_a1b2" {
		t.Fatalf("folder = %q", a.FolderName)
	}
	if a.CoreDBCount != 3 {
		t.Fatalf("core count = %d", a.CoreDBCount)
	}
	if a.AllDBCount != 8 {
		t.Fatalf("all db count = %d", a.AllDBCount)
	}
	dbs, err := ListCoreDBs(a.DBStorageDir)
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, db := range dbs {
		rels = append(rels, db.Rel)
	}
	want := "contact/contact.db,message/message_4.db,session/session.db"
	if strings.Join(rels, ",") != want {
		t.Fatalf("core rels = %v, want %s", rels, want)
	}
	for _, nonCore := range []string{
		"contact/contact_fts.db", "message/message_fts.db", "message/media_0.db",
		"message/biz_message_0.db", "message/message_resource.db",
		"contact/contact.db.factory/old.db", "message/message_0.db.bak", "foo/bar.db",
	} {
		if IsCoreDB(nonCore) {
			t.Fatalf("non-core accepted: %s", nonCore)
		}
	}
	if !IsCoreDB("message/message_12.db") || !IsCoreDB("message/message_1.db") {
		t.Fatal("core message shard rejected")
	}
	if _, err := PickAccount(acc.Root, "does_not_exist"); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("expected ErrAccountNotFound, got %v", err)
	}
	empty, err := DiscoverAccounts(t.TempDir())
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty root: %v %v", empty, err)
	}
}

func TestSQLCipherVerifyAndDecryptFile(t *testing.T) {
	acc := buildAccount(t, baseSyntheticOptions())
	rel := "message/message_4.db"
	encPath := filepath.Join(acc.DBStorageDir, filepath.FromSlash(rel))
	keyHex := acc.Keys[rel]
	rawKey, err := ParseRawKey(keyHex)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRawKey("abcd"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("expected ErrInvalidKey, got %v", err)
	}
	head := make([]byte, PageSize)
	f, err := os.Open(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(f, head); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if !VerifyPage1(rawKey, head) {
		t.Fatal("VerifyPage1 failed for valid key")
	}
	wrong := make([]byte, RawKeySize)
	if VerifyPage1(wrong, head) {
		t.Fatal("VerifyPage1 accepted wrong key")
	}
	if ok, err := VerifyKeyFile(keyHex, encPath); err != nil || !ok {
		t.Fatalf("VerifyKeyFile valid: %v %v", ok, err)
	}
	wrongHex := strings.Repeat("00", RawKeySize)
	if ok, err := VerifyKeyFile(wrongHex, encPath); err != nil || ok {
		t.Fatalf("VerifyKeyFile wrong: %v %v", ok, err)
	}

	dst := filepath.Join(t.TempDir(), "plain.db")
	stats, err := DecryptFile(context.Background(), encPath, dst, rawKey, DecryptFileOptions{Workers: 2})
	if err != nil {
		t.Fatalf("DecryptFile: %v", err)
	}
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pages != fi.Size()/PageSize || stats.Bytes != fi.Size() || stats.Workers != 2 {
		t.Fatalf("stats mismatch: %+v size=%d", stats, fi.Size())
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("plaintext mode = %o", fi.Mode().Perm())
	}
	db, err := sql.Open("sqlite", "file:"+dst+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM "Msg_` + md5Hex(testFriend) + `"`).Scan(&n); err != nil {
		t.Fatalf("query plaintext: %v", err)
	}
	_ = db.Close()
	if n != 3 {
		t.Fatalf("message count = %d, want 3", n)
	}

	// Wrong key fails cleanly and leaves no output.
	badDst := filepath.Join(t.TempDir(), "bad.db")
	if _, err := DecryptFile(context.Background(), encPath, badDst, wrong); !errors.Is(err, ErrPage1MAC) {
		t.Fatalf("expected ErrPage1MAC, got %v", err)
	}
	if _, err := os.Stat(badDst); !os.IsNotExist(err) {
		t.Fatal("failed decrypt left destination file")
	}

	// Corrupted authenticated page fails with PageMACError and removes temp output.
	corruptDir := t.TempDir()
	corruptPath := filepath.Join(corruptDir, "corrupt.db")
	data, _ := os.ReadFile(encPath)
	data[PageSize+10] ^= 0xff // corrupt page 2
	if err := os.WriteFile(corruptPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	corruptDst := filepath.Join(corruptDir, "out.db")
	_, err = DecryptFile(context.Background(), corruptPath, corruptDst, rawKey)
	var pmac *PageMACError
	if !errors.Is(err, ErrPageMAC) || !errors.As(err, &pmac) || pmac.Page != 2 {
		t.Fatalf("expected page 2 MAC error, got %v", err)
	}
	if _, err := os.Stat(corruptDst); !os.IsNotExist(err) {
		t.Fatal("corrupt decrypt left destination")
	}
	entries, _ := os.ReadDir(corruptDir)
	if len(entries) != 1 || entries[0].Name() != "corrupt.db" {
		t.Fatalf("leftover temp files: %v", entries)
	}

	// Truncated and non-aligned inputs.
	trunc := filepath.Join(corruptDir, "short.db")
	_ = os.WriteFile(trunc, data[:100], 0o600)
	if _, err := DecryptFile(context.Background(), trunc, corruptDst, rawKey); !errors.Is(err, ErrTruncatedDB) {
		t.Fatalf("expected ErrTruncatedDB, got %v", err)
	}
	unaligned := filepath.Join(corruptDir, "unaligned.db")
	_ = os.WriteFile(unaligned, data[:len(data)-1], 0o600)
	if _, err := DecryptFile(context.Background(), unaligned, corruptDst, rawKey); !errors.Is(err, ErrPageSize) {
		t.Fatalf("expected ErrPageSize, got %v", err)
	}
}

func newTestService(t *testing.T, acc *testutil.SyntheticAccount, keys map[string]string, state DecryptStateStore) (*Service, string, string) {
	t.Helper()
	decRoot := t.TempDir()
	snapRoot := t.TempDir()
	if keys == nil {
		keys = acc.Keys
	}
	mem := mapKeyProvider(keys)
	svc := NewService(ServiceOptions{
		WeChatRoot:    acc.Root,
		DecryptedRoot: decRoot,
		SnapshotRoot:  snapRoot,
		State:         state,
		Keys:          mem,
		Workers:       2,
		Page1Retries:  -1,
		RetryBackoff:  5 * time.Millisecond,
	})
	return svc, decRoot, snapRoot
}

type mapKeyProvider map[string]string

func (m mapKeyProvider) GetWeChatKeys(ctx context.Context, wxid string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	return out, nil
}

func TestServiceDecryptAccountReaderAndCache(t *testing.T) {
	// Add a second message shard for the same talker to exercise multi-shard merge.
	acc2Opts := baseSyntheticOptions()
	now := time.Now().Add(-time.Hour).Unix()
	acc2Opts.ExtraMessageShards = map[int][]testutil.MessageRow{
		5: {{Talker: testFriend, Seq: 10, Time: now + 15, Type: 1, Content: "另一个分片的消息"}},
	}
	acc := buildAccount(t, acc2Opts)

	st, err := openTempStore(t)
	if err != nil {
		t.Fatal(err)
	}
	svc, decRoot, snapRoot := newTestService(t, acc, acc.Keys, st)

	ctx := context.Background()
	// Before decrypt, reader reports ErrNotDecrypted.
	if _, err := svc.ListSessions(ctx, ""); !errors.Is(err, ErrNotDecrypted) {
		t.Fatalf("expected ErrNotDecrypted before decrypt, got %v", err)
	}
	report, err := svc.DecryptAccount(ctx, "", DecryptOptions{})
	if err != nil {
		t.Fatalf("DecryptAccount: %v", err)
	}
	if !report.OK || len(report.Decrypted) != 4 || len(report.Skipped) != 0 || len(report.Failed) != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if len(report.Results) != 4 {
		t.Fatalf("results = %d", len(report.Results))
	}
	// Plaintext files private; snapshot dir cleaned even with sidecars absent.
	entries, _ := os.ReadDir(snapRoot)
	if len(entries) != 0 {
		t.Fatalf("snapshot root not clean: %v", entries)
	}
	plain := filepath.Join(decRoot, acc.Wxid, "message", "message_4.db")
	fi, err := os.Stat(plain)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("plaintext permissions = %o", fi.Mode().Perm())
	}
	// Incremental cache reuses all DBs.
	report2, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !report2.OK || len(report2.Decrypted) != 0 || len(report2.Skipped) != 4 {
		t.Fatalf("expected skipped cache hit: %+v", report2)
	}

	// WAL activity invalidates cache for that DB only.
	walPath := filepath.Join(acc.DBStorageDir, "message", "message_4.db-wal")
	if err := os.WriteFile(walPath, []byte("not-a-valid-wal"), 0o600); err != nil {
		t.Fatal(err)
	}
	report3, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !report3.OK || len(report3.Decrypted) != 1 || report3.Decrypted[0] != "message/message_4.db" || len(report3.Skipped) != 3 {
		t.Fatalf("WAL change did not trigger re-decrypt: %+v", report3)
	}
	// Cleanup snapshot sidecars as well.
	entries, _ = os.ReadDir(snapRoot)
	if len(entries) != 0 {
		t.Fatalf("snapshot root has leftovers after WAL attempt: %v", entries)
	}
	// Removing WAL changes signature again and re-decrypts.
	_ = os.Remove(walPath)
	report4, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report4.Decrypted) != 1 || report4.Decrypted[0] != "message/message_4.db" {
		t.Fatalf("WAL removal did not invalidate cache: %+v", report4)
	}

	// Reader: sessions ordered by last timestamp, contact display names applied.
	sessions, err := svc.ListSessions(ctx, "")
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 3 {
		t.Fatalf("sessions = %d: %+v", len(sessions), sessions)
	}
	byUser := map[string]Session{}
	for _, s := range sessions {
		byUser[s.Username] = s
	}
	if byUser[testFriend].DisplayName != "小明" || byUser[testFriend].Remark != "小明" || byUser[testFriend].UnreadCount != 2 {
		t.Fatalf("friend session display mismatch: %+v", byUser[testFriend])
	}
	if byUser[testGroup].DisplayName != "项目群" || !byUser[testGroup].IsGroup {
		t.Fatalf("group session mismatch: %+v", byUser[testGroup])
	}
	if !byUser["hidden_talker"].IsHidden || byUser["hidden_talker"].DisplayName != "hidden_talker" {
		t.Fatalf("hidden session mismatch: %+v", byUser["hidden_talker"])
	}
	if sessions[0].Username != "hidden_talker" {
		t.Fatalf("expected timestamp desc ordering, got %s first", sessions[0].Username)
	}

	// Reader messages: zstd decompress, multi-shard merge, self flag, sender split.
	msgs, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages friend: %v", err)
	}
	if len(msgs) != 4 {
		t.Fatalf("friend msgs = %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Content != "你好，周末一起吃饭吗" || msgs[0].IsSelf {
		t.Fatalf("msg0 = %+v", msgs[0])
	}
	if !msgs[1].IsSelf || msgs[1].Sender != "我" {
		t.Fatalf("msg1 self mismatch: %+v", msgs[1])
	}
	if msgs[2].Content != "另一个分片的消息" || msgs[2].Seq != 10 {
		t.Fatalf("extra shard content mismatch: %+v", msgs[2])
	}
	if msgs[3].Content != "这是zstd压缩的内容" || msgs[3].Seq != 3 {
		t.Fatalf("zstd content mismatch: %+v", msgs[3])
	}
	if !msgs[3].Compressed {
		t.Fatalf("zstd message not marked compressed: %+v", msgs[3])
	}
	// Start/end/after_seq filtering.
	nowUnix := now
	if got, _ := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{StartTime: nowUnix + 10, EndTime: nowUnix + 15}); len(got) != 2 || got[0].Seq != 2 || got[1].Seq != 10 {
		t.Fatalf("start/end filter got %d: %+v", len(got), got)
	}
	if got, _ := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{AfterSeq: 2}); len(got) != 2 || got[0].Seq != 10 || got[1].Seq != 3 {
		t.Fatalf("after_seq filter: %+v", got)
	}
	if got, _ := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{Limit: 2}); len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("limit filter: %+v", got)
	}
	// Chatroom splitting.
	gmsgs, err := svc.GetMessages(ctx, acc.Wxid, testGroup, MessageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(gmsgs) != 3 {
		t.Fatalf("group msgs = %d", len(gmsgs))
	}
	if gmsgs[0].Sender != "张三" || gmsgs[0].Content != "明天开会讨论项目" {
		t.Fatalf("chatroom sender split: %+v", gmsgs[0])
	}
	if gmsgs[1].Sender != "wxid_lee" || gmsgs[1].Content != "收到通知" {
		t.Fatalf("chatroom source fallback: %+v", gmsgs[1])
	}
	if gmsgs[2].Sender != "我" || gmsgs[2].Content != "我说一下" {
		t.Fatalf("chatroom self: %+v", gmsgs[2])
	}
}

func TestDecryptAccountFailuresAndStatusMasking(t *testing.T) {
	acc := buildAccount(t, baseSyntheticOptions())
	keys := map[string]string{}
	for rel, k := range acc.Keys {
		keys[rel] = k
	}
	wrongKey := strings.Repeat("ab", RawKeySize)
	keys["contact/contact.db"] = wrongKey
	st, err := openTempStore(t)
	if err != nil {
		t.Fatal(err)
	}
	svc, decRoot, snapRoot := newTestService(t, acc, keys, st)
	report, err := svc.DecryptAccount(context.Background(), "", DecryptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.OK || len(report.Failed) != 1 || report.Failed[0].DB != "contact/contact.db" {
		t.Fatalf("expected contact failure: %+v", report)
	}
	if len(report.Decrypted) != 2 {
		t.Fatalf("expected 2 decrypted: %+v", report)
	}
	rawJSON, _ := json.Marshal(report)
	if strings.Contains(string(rawJSON), wrongKey) || strings.Contains(string(rawJSON), acc.Keys["contact/contact.db"]) {
		t.Fatalf("decrypt report leaked key material: %s", rawJSON)
	}
	entries, _ := os.ReadDir(snapRoot)
	if len(entries) != 0 {
		t.Fatalf("snapshot leftovers after failure: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(decRoot, acc.Wxid, "contact", "contact.db")); !os.IsNotExist(err) {
		t.Fatal("failed DB should not have plaintext output")
	}
	// Missing key also fails cleanly.
	delete(keys, "session/session.db")
	svc2, _, snapRoot2 := newTestService(t, acc, keys, nil)
	rep2, err := svc2.DecryptAccount(context.Background(), "", DecryptOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.OK || len(rep2.Failed) != 2 {
		t.Fatalf("expected 2 failures, got %+v", rep2)
	}
	if entries, _ := os.ReadDir(snapRoot2); len(entries) != 0 {
		t.Fatalf("snapshot leftovers: %v", entries)
	}

	// Status exposes only masked previews.
	keys["contact/contact.db"] = acc.Keys["contact/contact.db"]
	mem := mapKeyProvider(acc.Keys)
	svc3 := NewService(ServiceOptions{
		WeChatRoot:    acc.Root,
		DecryptedRoot: t.TempDir(),
		SnapshotRoot:  t.TempDir(),
		Keys:          mem,
		Page1Retries:  -1,
	})
	status, err := svc3.Status(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Available || !status.KeysImported || status.DecryptedReady {
		t.Fatalf("unexpected initial status: %+v", status)
	}
	if len(status.Accounts) != 1 || status.Accounts[0].KeyCount != 3 {
		t.Fatalf("key count mismatch: %+v", status.Accounts)
	}
	sJSON, _ := json.Marshal(status)
	for _, k := range acc.Keys {
		if strings.Contains(string(sJSON), k) {
			t.Fatalf("status leaked raw key: %s", sJSON)
		}
	}
	if !strings.Contains(string(sJSON), "****") {
		t.Fatalf("status missing masked preview: %s", sJSON)
	}
}

func TestReaderContactFallbackVariantsAndName2Id(t *testing.T) {
	now := time.Now().Unix()
	for _, variant := range []string{"user_name", "username_nickname"} {
		opts := testutil.SyntheticAccountOptions{
			Wxid:           "wxid_variant_" + variant,
			ContactVariant: variant,
			Contacts:       []testutil.Contact{{Username: testFriend, Remark: "备注-" + variant, NickName: "昵称"}},
			Sessions:       []testutil.SessionRow{{Username: testFriend, LastTimestamp: now}},
		}
		acc := buildAccount(t, opts)
		svc, _, _ := newTestService(t, acc, acc.Keys, nil)
		if _, err := svc.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{}); err != nil {
			t.Fatal(err)
		}
		sessions, err := svc.ListSessions(context.Background(), acc.Wxid)
		if err != nil {
			t.Fatal(err)
		}
		if len(sessions) != 1 || sessions[0].DisplayName != "备注-"+variant {
			t.Fatalf("variant %s display mismatch: %+v", variant, sessions)
		}
	}

	// Fallback to Name2Id when session DB is absent.
	opts := testutil.SyntheticAccountOptions{
		Wxid:          "wxid_name2id",
		SkipSessionDB: true,
		Contacts:      []testutil.Contact{{Username: testFriend, Remark: "备用联系人"}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: now, Content: "消息"},
		},
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	if _, err := svc.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{}); err != nil {
		t.Fatal(err)
	}
	sessions, err := svc.ListSessions(context.Background(), acc.Wxid)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Username != testFriend || sessions[0].DisplayName != "备用联系人" || sessions[0].LastTimestamp != now {
		t.Fatalf("Name2Id fallback mismatch: %+v", sessions)
	}
}

func TestLazySnapshotRetryOnTransientPage1Failure(t *testing.T) {
	acc := buildAccount(t, baseSyntheticOptions())
	rel := "session/session.db"
	encPath := filepath.Join(acc.DBStorageDir, filepath.FromSlash(rel))
	orig, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt page 1 initially; restore shortly after the first failure.
	bad := append([]byte(nil), orig...)
	bad[100] ^= 0xff
	if err := os.WriteFile(encPath, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	restoreDone := make(chan struct{})
	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = os.WriteFile(encPath, orig, 0o600)
		close(restoreDone)
	}()
	decRoot := t.TempDir()
	snapRoot := t.TempDir()
	svc := NewService(ServiceOptions{
		WeChatRoot:    acc.Root,
		DecryptedRoot: decRoot,
		SnapshotRoot:  snapRoot,
		Keys:          mapKeyProvider(acc.Keys),
		Page1Retries:  2,
		RetryBackoff:  150 * time.Millisecond,
	})
	report, err := svc.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{Only: []string{rel}})
	if err != nil {
		t.Fatal(err)
	}
	<-restoreDone
	if !report.OK || len(report.Decrypted) != 1 {
		t.Fatalf("transient failure did not recover: %+v", report)
	}
	if entries, _ := os.ReadDir(snapRoot); len(entries) != 0 {
		t.Fatalf("snapshot leftovers: %v", entries)
	}
}

type memStateStore struct {
	mu sync.Mutex
	m  map[string]DecryptState
}

func openTempStore(t *testing.T) (*memStateStore, error) {
	t.Helper()
	return &memStateStore{m: map[string]DecryptState{}}, nil
}

func (s *memStateStore) makeKey(account, rel string) string { return account + "\x00" + rel }

func (s *memStateStore) GetDecryptState(ctx context.Context, account, rel string) (*DecryptState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.m[s.makeKey(account, rel)]
	if !ok {
		return nil, nil
	}
	cp := st
	return &cp, nil
}

func (s *memStateStore) UpsertDecryptState(ctx context.Context, st DecryptState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[s.makeKey(st.Account, st.RelPath)] = st
	return nil
}

func TestDecryptMergesEncryptedWAL(t *testing.T) {
	// Build base synthetic account, then create a variant plaintext DB with an
	// extra message row to derive authenticated WAL frames from.
	now := time.Now().Add(-time.Hour).Unix()
	opts := baseSyntheticOptions()
	opts.Messages = []testutil.MessageRow{
		{Talker: testFriend, Seq: 1, Time: now, Type: 1, Content: "基础消息"},
	}
	opts.Sessions = []testutil.SessionRow{{Username: testFriend, LastTimestamp: now}}
	acc := buildAccount(t, opts)
	rel := "message/message_4.db"
	encPath := filepath.Join(acc.DBStorageDir, "message", "message_4.db")
	rawKey, err := ParseRawKey(acc.Keys[rel])
	if err != nil {
		t.Fatal(err)
	}
	basePlainPath := filepath.Join(t.TempDir(), "base_plain.db")
	if _, err := DecryptFile(context.Background(), encPath, basePlainPath, rawKey); err != nil {
		t.Fatalf("decrypt base plain: %v", err)
	}
	encHead, err := os.Open(encPath)
	if err != nil {
		t.Fatal(err)
	}
	salt := make([]byte, SaltSize)
	if _, err := io.ReadFull(encHead, salt); err != nil {
		t.Fatal(err)
	}
	_ = encHead.Close()
	basePlain, err := os.ReadFile(basePlainPath)
	if err != nil {
		t.Fatal(err)
	}
	// Copy base plaintext and insert a new message with SQLite (header has 80-byte reserve).
	variantPath := filepath.Join(t.TempDir(), "variant_plain.db")
	if err := os.WriteFile(variantPath, basePlain, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(variantPath)+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO "Msg_`+md5Hex(testFriend)+`"(sort_seq, create_time, local_type, message_content, compress_content, status, source) VALUES (?,?,?,?,?,?,?)`,
		int64(99), now+50, 1, "WAL新增消息", nil, 0, ""); err != nil {
		_ = db.Close()
		t.Fatalf("insert into reserved-layout plaintext: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// Any journal sidecars must not leak into the variant read.
	_ = os.Remove(variantPath + "-journal")
	variantPlain, err := os.ReadFile(variantPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(variantPlain)%PageSize != 0 || len(variantPlain) != len(basePlain) {
		// Adding one tiny row may allocate a new page; support both, but ensure alignment.
		if len(variantPlain)%PageSize != 0 {
			t.Fatalf("variant size not aligned: %d", len(variantPlain))
		}
	}
	basePages := len(basePlain) / PageSize
	variantPages := len(variantPlain) / PageSize
	frames := map[uint32][]byte{}
	for i := 0; i < variantPages; i++ {
		page := append([]byte(nil), variantPlain[i*PageSize:(i+1)*PageSize]...)
		if i >= basePages {
			frames[uint32(i+1)] = page
			continue
		}
		if !bytesEqual(basePlain[i*PageSize:(i+1)*PageSize], page) {
			frames[uint32(i+1)] = page
		}
	}
	if len(frames) == 0 {
		t.Fatal("variant did not change any pages")
	}
	walBytes, err := testutil.BuildEncryptedWAL("", rawKey, salt, frames, uint32(variantPages))
	if err != nil {
		t.Fatalf("build wal: %v", err)
	}
	if err := os.WriteFile(encPath+"-wal", walBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(encPath+"-shm", []byte("dummy-shm"), 0o600); err != nil {
		t.Fatal(err)
	}

	decRoot := t.TempDir()
	snapRoot := t.TempDir()
	svc := NewService(ServiceOptions{
		WeChatRoot:    acc.Root,
		DecryptedRoot: decRoot,
		SnapshotRoot:  snapRoot,
		Keys:          mapKeyProvider(acc.Keys),
		Workers:       2,
		Page1Retries:  -1,
	})
	report, err := svc.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK {
		t.Fatalf("decrypt with WAL failed: %+v", report)
	}
	var msgResult *DBResult
	for i := range report.Results {
		if report.Results[i].Rel == rel {
			msgResult = &report.Results[i]
		}
	}
	if msgResult == nil || msgResult.WALFrames != len(frames) || msgResult.WALNote != "" {
		t.Fatalf("WAL frames not applied: %+v", msgResult)
	}
	if entries, _ := os.ReadDir(snapRoot); len(entries) != 0 {
		t.Fatalf("snapshot leftovers: %v", entries)
	}
	// Plaintext output must contain no sidecars and reflect WAL-inserted row.
	accountPlainDir := filepath.Join(decRoot, acc.Wxid)
	if _, err := os.Stat(filepath.Join(accountPlainDir, "message", "message_4.db-wal")); !os.IsNotExist(err) {
		t.Fatal("plaintext -wal should not exist")
	}
	if _, err := os.Stat(filepath.Join(accountPlainDir, "message", "message_4.db-shm")); !os.IsNotExist(err) {
		t.Fatal("plaintext -shm should not exist")
	}
	msgs, err := svc.GetMessages(context.Background(), acc.Wxid, testFriend, MessageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range msgs {
		if m.Seq == 99 && m.Content == "WAL新增消息" {
			found = true
		}
	}
	if !found {
		t.Fatalf("WAL row missing from reader: %+v", msgs)
	}
}

func TestWALChecksumValidation(t *testing.T) {
	rawKey := bytes.Repeat([]byte{0x42}, RawKeySize)
	salt := bytes.Repeat([]byte{0x11}, SaltSize)
	page2 := make([]byte, PageSize)
	for i := 0; i < UsableSize; i++ {
		page2[i] = byte(i*7 + 3)
	}
	walBytes, err := testutil.BuildEncryptedWAL("", rawKey, salt, map[uint32][]byte{2: page2}, 2)
	if err != nil {
		t.Fatal(err)
	}
	macKey, err := DeriveMacKey(rawKey, salt)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		t.Fatal(err)
	}
	basePlain := make([]byte, 2*PageSize)
	copy(basePlain[:16], SQLiteMagic)
	binary.BigEndian.PutUint16(basePlain[16:18], PageSize)
	basePlain[18], basePlain[19] = 2, 2
	basePlain[20] = ReserveSize
	binary.BigEndian.PutUint32(basePlain[28:32], 2)

	run := func(wal []byte) (walApplyResult, []byte, error) {
		dir := t.TempDir()
		walPath := filepath.Join(dir, "data.db-wal")
		plainPath := filepath.Join(dir, "data.db")
		if err := os.WriteFile(walPath, wal, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plainPath, basePlain, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := applyWAL(context.Background(), walPath, plainPath, block, macKey)
		out, _ := os.ReadFile(plainPath)
		return res, out, err
	}

	// Valid WAL merges the committed frame and patches header sizes.
	res, out, err := run(walBytes)
	if err != nil || res.FramesApplied != 1 || res.FramesSeen != 1 || res.Reason != "" {
		t.Fatalf("valid WAL apply failed: %+v %v", res, err)
	}
	if !bytes.Equal(out[PageSize:], page2) {
		t.Fatal("valid WAL page data not applied")
	}
	if out[18] != 1 || out[19] != 1 || binary.BigEndian.Uint32(out[28:32]) != 2 {
		t.Fatalf("patched header wrong: %v pages=%d", out[18:20], binary.BigEndian.Uint32(out[28:32]))
	}

	// Corrupt header checksum: ignore the whole WAL without modifying plaintext.
	badHeader := append([]byte(nil), walBytes...)
	badHeader[24] ^= 0x01
	res, out, err = run(badHeader)
	if err != nil || res.FramesApplied != 0 || res.Reason != "WAL header checksum mismatch" {
		t.Fatalf("bad header checksum result: %+v %v", res, err)
	}
	if !bytes.Equal(out, basePlain) {
		t.Fatal("plaintext modified for bad WAL header checksum")
	}

	// Corrupt frame header checksum (payload/HMAC remain valid): must not apply.
	badFrame := append([]byte(nil), walBytes...)
	badFrame[32+16] ^= 0x01
	res, out, err = run(badFrame)
	if err != nil || res.FramesApplied != 0 || res.Reason != "WAL frame checksum mismatch" {
		t.Fatalf("bad frame checksum result: %+v %v", res, err)
	}
	if !bytes.Equal(out, basePlain) {
		t.Fatal("plaintext modified for bad WAL frame checksum")
	}

	// Invalid commit size with a validly recomputed checksum is rejected.
	badSize := append([]byte(nil), walBytes...)
	binary.BigEndian.PutUint32(badSize[32+4:32+8], 1<<25)
	hs0, hs1 := binary.BigEndian.Uint32(badSize[24:28]), binary.BigEndian.Uint32(badSize[28:32])
	fs0, fs1 := walChecksumBytes(badSize[32:40], true, hs0, hs1)
	fs0, fs1 = walChecksumBytes(badSize[32+24:32+24+PageSize], true, fs0, fs1)
	binary.BigEndian.PutUint32(badSize[32+16:32+20], fs0)
	binary.BigEndian.PutUint32(badSize[32+20:32+24], fs1)
	res, out, err = run(badSize)
	if err != nil || res.FramesApplied != 0 || res.Reason != "invalid WAL commit size" {
		t.Fatalf("bad commit size result: %+v %v", res, err)
	}
	if !bytes.Equal(out, basePlain) {
		t.Fatal("plaintext modified for invalid WAL commit size")
	}
}

func TestDecryptAccountCancellableLockAndStaleCleanup(t *testing.T) {
	opts := baseSyntheticOptions()
	acc := buildAccount(t, opts)
	decRoot := t.TempDir()
	snapRoot := t.TempDir()
	svc := NewService(ServiceOptions{
		WeChatRoot:    acc.Root,
		DecryptedRoot: decRoot,
		SnapshotRoot:  snapRoot,
		Keys:          mapKeyProvider(acc.Keys),
		Page1Retries:  -1,
	})

	// Holding the decrypt slot must not block cancellation.
	svc.decryptSem <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded while waiting for decrypt lock, got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("DecryptAccount ignored context cancellation while waiting for lock")
	}
	<-svc.decryptSem

	// Plant stale crash residue; next decrypt must sweep it.
	staleSnap := filepath.Join(snapRoot, "snap-crash123")
	if err := os.MkdirAll(staleSnap, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleSnap, "data.db"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staleSnap, "data.db-wal"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	accPlain := filepath.Join(decRoot, acc.Wxid, "message")
	if err := os.MkdirAll(accPlain, 0o700); err != nil {
		t.Fatal(err)
	}
	staleWork := filepath.Join(accPlain, "message_4.db.work-deadbeef")
	staleTmp := filepath.Join(accPlain, ".message_4.db.tmp-123")
	if err := os.WriteFile(staleWork, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleTmp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	report, err := svc.DecryptAccount(context.Background(), acc.Wxid, DecryptOptions{})
	if err != nil || !report.OK {
		t.Fatalf("decrypt after stale sweep: %+v %v", report, err)
	}
	if entries, _ := os.ReadDir(snapRoot); len(entries) != 0 {
		t.Fatalf("stale snapshot not cleaned: %v", entries)
	}
	for _, p := range []string{staleWork, staleTmp} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("stale temp file not cleaned: %s", p)
		}
	}
}

func TestZstdDecodedMemoryCap(t *testing.T) {
	// A frame claiming 65 MiB decoded output exceeds the 64 MiB decoder cap.
	big := make([]byte, 65<<20)
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		t.Fatal(err)
	}
	payload := enc.EncodeAll(big, nil)
	_ = enc.Close()
	if got := decodeContent(payload); got != "" {
		t.Fatalf("oversized zstd payload was decoded (%d bytes)", len(got))
	}
	// Normal compressed content still decodes.
	enc2, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	okPayload := enc2.EncodeAll([]byte("正常zstd内容"), nil)
	_ = enc2.Close()
	if got := decodeContent(okPayload); got != "正常zstd内容" {
		t.Fatalf("normal zstd decode = %q", got)
	}
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSanitizeErrRedactsFilesystemPaths(t *testing.T) {
	perr := &os.PathError{Op: "open", Path: "/Users/alice/Library/Containers/.../wxid_private_123/contact.db", Err: os.ErrPermission}
	got := sanitizeErr(fmt.Errorf("wechat: snapshot: %w", perr))
	if strings.Contains(got, "alice") || strings.Contains(got, "wxid_private") || strings.Contains(got, "/Users/") {
		t.Fatalf("sanitizeErr leaked path: %q", got)
	}
	if !strings.Contains(got, "permission denied") {
		t.Fatalf("sanitizeErr lost cause: %q", got)
	}
}

func TestGetMessagesLatestLimitAcrossShards(t *testing.T) {
	base := int64(1700000000)
	// 250 messages spread over five message shards (50 each) so total exceeds
	// the 200-message window while each synthetic DB stays small.
	opts := baseSyntheticOptions()
	var msgs []testutil.MessageRow
	for i := 1; i <= 50; i++ {
		msgs = append(msgs, testutil.MessageRow{
			Talker: testFriend, Seq: int64(i), Time: base + int64(i), Type: 1,
			Content: fmt.Sprintf("消息-%03d", i),
		})
	}
	opts.Messages = msgs
	opts.ExtraMessageShards = map[int][]testutil.MessageRow{}
	for shard := 5; shard <= 8; shard++ {
		rows := make([]testutil.MessageRow, 0, 50)
		from := (shard-4)*50 + 1
		for i := from; i < from+50; i++ {
			rows = append(rows, testutil.MessageRow{
				Talker: testFriend, Seq: int64(i), Time: base + int64(i), Type: 1,
				Content: fmt.Sprintf("消息-%03d", i),
			})
		}
		opts.ExtraMessageShards[shard] = rows
	}
	opts.Sessions = []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 250}}
	acc := buildAccount(t, opts)
	decRoot := t.TempDir()
	svc := NewService(ServiceOptions{
		WeChatRoot: acc.Root, DecryptedRoot: decRoot, SnapshotRoot: t.TempDir(),
		Keys: mapKeyProvider(acc.Keys), Page1Retries: -1,
	})
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}

	// Latest returns the globally newest Limit messages across shards in ascending order.
	latest, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{Limit: 200, Latest: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != 200 || latest[0].Seq != 51 || latest[len(latest)-1].Seq != 250 {
		t.Fatalf("latest 200 range wrong: len=%d first=%d last=%d", len(latest), latest[0].Seq, latest[len(latest)-1].Seq)
	}
	for i := 1; i < len(latest); i++ {
		if latest[i].Time < latest[i-1].Time || (latest[i].Time == latest[i-1].Time && latest[i].Seq < latest[i-1].Seq) {
			t.Fatalf("latest result not ascending at %d: %+v %+v", i, latest[i-1], latest[i])
		}
	}
	// A small Latest limit exercises per-shard DESC LIMIT (an ascending shard
	// query would incorrectly yield seq 1..5 / 51..55 / ...).
	latest5, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{Limit: 5, Latest: true})
	if err != nil || len(latest5) != 5 || latest5[0].Seq != 246 || latest5[4].Seq != 250 {
		t.Fatalf("latest 5 across shards: %+v %v", latest5, err)
	}
	latest2, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{Limit: 2, Latest: true})
	if err != nil || len(latest2) != 2 || latest2[0].Seq != 249 || latest2[1].Seq != 250 {
		t.Fatalf("latest 2 across shards: %+v %v", latest2, err)
	}
	// Default/earliest semantics remain unchanged.
	oldest, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{Limit: 200})
	if err != nil || len(oldest) != 200 || oldest[0].Seq != 1 || oldest[len(oldest)-1].Seq != 200 {
		t.Fatalf("oldest 200 mismatch: err=%v first=%d last=%d", err, oldest[0].Seq, oldest[len(oldest)-1].Seq)
	}
	// Filters combine with Latest (AfterSeq > 200 => newest 5 of 201..250).
	filtered, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{AfterSeq: 200, Limit: 5, Latest: true})
	if err != nil || len(filtered) != 5 || filtered[0].Seq != 246 || filtered[4].Seq != 250 {
		t.Fatalf("filtered latest mismatch: %+v %v", filtered, err)
	}
}
