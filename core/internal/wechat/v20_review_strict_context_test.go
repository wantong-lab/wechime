package wechat

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestV20ReviewStrictContextMissingUnreadableEncryptedShardsUnavailable(t *testing.T) {
	const base = int64(1799400000)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "张三:\n明天提交报告"},
			{Talker: testGroup, Seq: 2, Time: base + 20, Type: 1, Content: "李四:\n收到"},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("baseline strict = %+v err=%v", res, err)
	}
	srcDir := filepath.Join(acc.DBStorageDir, "message")
	backup := srcDir + ".review-bak"
	// Missing expected encrypted message directory.
	if err := os.Rename(srcDir, backup); err != nil {
		t.Fatal(err)
	}
	res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base)
	if err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
		t.Fatalf("missing encrypted dir strict = %+v err=%v", res, err)
	}
	// Empty encrypted message directory (zero expected shards).
	if err := os.Mkdir(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	res, err = svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base)
	if err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
		t.Fatalf("empty encrypted dir strict = %+v err=%v", res, err)
	}
	// Restore original encrypted directory.
	if err := os.Remove(srcDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, srcDir); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base); err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("restored strict = %+v err=%v", res, err)
	}
	// Unreadable encrypted shard (chmod 000) must degrade to unavailable even
	// when the cached decrypted copy is still present.
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	changed := 0
	for _, ent := range entries {
		if ent.IsDir() || !messageDBNameRe.MatchString(ent.Name()) {
			continue
		}
		p := filepath.Join(srcDir, ent.Name())
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		changed++
		defer func(path string) { _ = os.Chmod(path, 0o600) }(p)
	}
	if changed == 0 {
		t.Fatal("no encrypted message shards to chmod")
	}
	if os.Geteuid() != 0 {
		res, err = svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base)
		if err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
			t.Fatalf("unreadable encrypted shard strict = %+v err=%v", res, err)
		}
	}
	// Cancelled context also degrades immediately without reading.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	res, err = svc.GetStrictDismissContext(cancelled, acc.Wxid, testGroup, 1, base)
	if err != nil || res.ContextStatus != StrictContextUnavailable {
		t.Fatalf("cancelled strict = %+v err=%v", res, err)
	}
}

func TestV20ReviewStrictContextEmptyQuotePlaceholderRejected(t *testing.T) {
	const base = int64(1799500000)
	quoteXML := `<msg><appmsg><title></title><type>57</type></appmsg></msg>`
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 49, Content: "张三:\n" + quoteXML},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, base)
	if err != nil || res.ContextStatus != StrictContextAnchorMissing || len(res.Messages) != 0 {
		t.Fatalf("empty quote placeholder strict = %+v err=%v", res, err)
	}
}
