package wechat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestV20FinalStrictContextBidirectionalShardCompleteness(t *testing.T) {
	const base = int64(1799600000)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "张三:\n明天提交报告"},
			{Talker: testGroup, Seq: 2, Time: base + 20, Type: 1, Content: "李四:\n收到"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {{Talker: testGroup, Seq: 3, Time: base + 40, Type: 1, Content: "王五:\n补充跨片消息"}},
		},
		Shard: 4,
	})
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("baseline strict = %+v err=%v", res, err)
	}
	srcDir := filepath.Join(acc.DBStorageDir, "message")
	decDir := filepath.Join(decRoot, acc.Wxid, "message")

	// Encrypted shard message_5.db disappears while stale plaintext shards 4/5
	// remain: bidirectional set comparison must degrade to unavailable.
	srcShard5 := filepath.Join(srcDir, "message_5.db")
	srcBackup := filepath.Join(t.TempDir(), "src_message_5.db")
	if err := os.Rename(srcShard5, srcBackup); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
		t.Fatalf("missing encrypted shard with stale plaintext = %+v err=%v", res, err)
	}
	if err := os.Rename(srcBackup, srcShard5); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("restored encrypted shard strict = %+v err=%v", res, err)
	}

	// Missing decrypted shard must degrade as well.
	decShard5 := filepath.Join(decDir, "message_5.db")
	decBackup := filepath.Join(t.TempDir(), "dec_message_5.db")
	if err := os.Rename(decShard5, decBackup); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
		t.Fatalf("missing decrypted shard = %+v err=%v", res, err)
	}
	if err := os.Rename(decBackup, decShard5); err != nil {
		t.Fatal(err)
	}

	// Extra stale plaintext shard with no encrypted counterpart must degrade.
	extraPlain := filepath.Join(decDir, "message_6.db")
	if err := os.WriteFile(extraPlain, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
		t.Fatalf("extra stale plaintext shard = %+v err=%v", res, err)
	}
	if err := os.Remove(extraPlain); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("final restored strict = %+v err=%v", res, err)
	}
}

func TestV20FinalStrictContextBracketedRealTaskAcceptedPlaceholderRejected(t *testing.T) {
	const base = int64(1799700000)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "张三:\n[紧急] 今天交周报"},
			{Talker: testGroup, Seq: 2, Time: base + 10, Type: 1, Content: "李四:\n[图片]"},
			{Talker: testGroup, Seq: 3, Time: base + 20, Type: 1, Content: "王五:\n[语音 12秒]"},
			{Talker: testGroup, Seq: 4, Time: base + 30, Type: 1, Content: "赵六:\n[项目通知] 周五核对材料"},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base)
	if err != nil || res.ContextStatus != StrictContextCaptured || len(res.Messages) == 0 {
		t.Fatalf("bracketed real task rejected = %+v err=%v", res, err)
	}
	if !strings.Contains(res.Messages[0].Content, "[紧急] 今天交周报") {
		t.Fatalf("bracketed task content mangled: %q", res.Messages[0].Content)
	}
	// Another real authored bracketed task word on a different line is accepted.
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 4, base+30); err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("bracketed non-placeholder task rejected = %+v err=%v", res, err)
	}
	// Exact WeChat media placeholders stored as plain Type 1 text are not authored tasks.
	for _, tc := range []struct {
		seq  int64
		time int64
	}{
		{2, base + 10},
		{3, base + 20},
	} {
		res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, tc.seq, tc.time)
		if err != nil || res.ContextStatus != StrictContextAnchorMissing || len(res.Messages) != 0 {
			t.Fatalf("placeholder seq=%d accepted: %+v err=%v", tc.seq, res, err)
		}
	}
}

func TestV20FinalContextCancellationDiscoveryAndReaders(t *testing.T) {
	const base = int64(1799800000)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "张三:\n明天提交报告"},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := DiscoverAccountsContext(cancelled, acc.Root); !errors.Is(err, context.Canceled) {
		t.Fatalf("DiscoverAccountsContext canceled err=%v", err)
	}
	if _, err := ListCoreDBsContext(cancelled, acc.DBStorageDir); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListCoreDBsContext canceled err=%v", err)
	}
	if _, err := svc.AccountsContext(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("AccountsContext canceled err=%v", err)
	}
	if _, err := svc.ResolveAccountContext(cancelled, acc.Wxid); !errors.Is(err, context.Canceled) {
		t.Fatalf("ResolveAccountContext canceled err=%v", err)
	}
	if _, _, err := svc.ReaderForContext(cancelled, acc.Wxid); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReaderForContext canceled err=%v", err)
	}
	r := svc.NewReader(acc.Wxid)
	if _, err := r.ListSessions(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListSessions canceled err=%v", err)
	}
	if _, err := r.GetMessages(cancelled, testGroup, MessageQuery{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetMessages canceled err=%v", err)
	}
	if _, err := r.HasMessages(cancelled, testGroup, MessageQuery{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("HasMessages canceled err=%v", err)
	}
	if _, err := r.GetMessagesBeforeWatermark(cancelled, testGroup, base, 1, base-100, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetMessagesBeforeWatermark canceled err=%v", err)
	}
	if _, err := r.GetContextAround(cancelled, testGroup, 1, base, 1, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetContextAround canceled err=%v", err)
	}
	if _, err := r.SearchMessages(cancelled, ChatSearchQuery{Q: "报告"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("SearchMessages canceled err=%v", err)
	}
	if _, err := r.GetChatHistory(cancelled, testGroup, ChatHistoryOptions{HasAnchor: true, AnchorSeq: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetChatHistory canceled err=%v", err)
	}
	if res, err := r.GetStrictContext(cancelled, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextUnavailable {
		t.Fatalf("GetStrictContext canceled = %+v err=%v", res, err)
	}
	if res, err := svc.GetStrictDismissContext(cancelled, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextUnavailable {
		t.Fatalf("GetStrictDismissContext canceled = %+v err=%v", res, err)
	}
}

func TestV20Final2ServiceMethodsHonorContextCancellation(t *testing.T) {
	const base = int64(1799900000)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "张三:\n明天提交报告"},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.ListContacts(cancelled, acc.Wxid, ContactsQuery{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Service.ListContacts canceled err=%v", err)
	}
	if _, err := svc.SearchChat(cancelled, acc.Wxid, ChatSearchQuery{Q: "报告"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Service.SearchChat canceled err=%v", err)
	}
	if _, err := svc.GetChatHistory(cancelled, acc.Wxid, testGroup, ChatHistoryOptions{HasAnchor: true, AnchorSeq: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Service.GetChatHistory canceled err=%v", err)
	}
	if _, err := svc.GetContextAround(cancelled, acc.Wxid, testGroup, 1, base, 1, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("Service.GetContextAround canceled err=%v", err)
	}
	if aliases := svc.SelfAliases(cancelled, acc.Wxid, testGroup); len(aliases) != 0 {
		t.Fatalf("Service.SelfAliases canceled = %v", aliases)
	}
	if _, err := svc.Status(cancelled, acc.Wxid); !errors.Is(err, context.Canceled) {
		t.Fatalf("Service.Status canceled err=%v", err)
	}

	// A cancelled ctx must return ctx.Err() instead of ErrNoAccounts when no
	// account directory exists at all.
	missing := &Service{wechatRoot: filepath.Join(t.TempDir(), "missing-root")}
	if _, err := missing.ResolveAccountContext(cancelled, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("missing-root ResolveAccountContext canceled err=%v, want context.Canceled", err)
	}
	if _, _, err := missing.ReaderForContext(cancelled, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("missing-root ReaderForContext canceled err=%v, want context.Canceled", err)
	}
	if _, err := missing.ResolveAccountContext(ctx, ""); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("missing-root active ctx err=%v, want ErrNoAccounts", err)
	}
}
