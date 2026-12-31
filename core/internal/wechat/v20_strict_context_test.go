package wechat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestV20StrictContextAccountRequiredAndUnavailableDegrade(t *testing.T) {
	const base = int64(1799000000)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "张三:\n#2 [附图 img_1] 明天提交报告 13800138000 wxid_leak"},
			{Talker: testGroup, Seq: 2, Time: base + 20, Type: 1, Content: "李四:\n好的我看看", Source: "wxid_li"},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()

	if _, err := svc.GetStrictDismissContext(ctx, "", testGroup, 1, 0); !errors.Is(err, ErrAccountRequired) {
		t.Fatalf("empty account err = %v", err)
	}
	if _, err := svc.GetStrictDismissContext(ctx, "  ", testGroup, 1, 0); !errors.Is(err, ErrAccountRequired) {
		t.Fatalf("blank account err = %v", err)
	}
	res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, 0)
	if err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
		t.Fatalf("pre-decrypt strict result = %+v err=%v", res, err)
	}
	if res.ContextDigest != ContextDigest(nil) {
		t.Fatalf("unavailable digest = %q", res.ContextDigest)
	}
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	res, err = svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, 0)
	if err != nil || res.ContextStatus != StrictContextCaptured || len(res.Messages) != 2 {
		t.Fatalf("strict captured = %+v err=%v", res, err)
	}
	anchor := res.Messages[0]
	if !anchor.IsAnchor || !anchor.IsSelf && anchor.Sender == "" {
		t.Fatalf("anchor shape = %+v", anchor)
	}
	if strings.Contains(anchor.Content, "#2") || strings.Contains(anchor.Content, "[附图") ||
		strings.Contains(anchor.Content, "13800138000") || strings.Contains(anchor.Content, "wxid_leak") {
		t.Fatalf("strict snippet not scrubbed: %q", anchor.Content)
	}
	if anchor.Sender != "other_1" || res.Messages[1].Sender != "other_2" {
		t.Fatalf("anonymous roles = %q %q", anchor.Sender, res.Messages[1].Sender)
	}
	if !anchor.IsSelf && anchor.Role != "other_1" {
		t.Fatalf("role field = %+v", anchor)
	}

	// Missing decrypted shard -> whole strict read degrades to unavailable.
	plain := filepath.Join(svc.DecryptedRoot(), acc.Wxid, "message", "message_4.db")
	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	svc.invalidateShard(plain)
	res, err = svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 1, 0)
	if err != nil || res.ContextStatus != StrictContextUnavailable || len(res.Messages) != 0 {
		t.Fatalf("missing shard strict = %+v err=%v", res, err)
	}
}

func TestV20StrictContextUniqueTypedAnchorWindowRolesAndDigest(t *testing.T) {
	const base = int64(1799100000)
	quoteXML := `<msg><appmsg><title>收到，马上处理</title><type>57</type>` +
		`<refermsg><type>1</type><displayname>王工</displayname><content>合同需要重新审核</content></refermsg></appmsg></msg>`
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 1, Content: "张三:\n[前文] 太早了"},
			{Talker: testGroup, Seq: 2, Time: base + 100, Type: 1, Content: "张三:\n前一条 13800138000"},
			{Talker: testGroup, Seq: 3, Time: base + 200, Type: 1, Content: "李四:\n最近前一条"},
			// anchor is quote reply at base+300
			{Talker: testGroup, Seq: 4, Time: base + 300, Type: 49, Content: "张三:\n" + quoteXML},
			{Talker: testGroup, Seq: 5, Time: base + 400, Type: 1, Content: "收到后一条", IsSelf: true},
			{Talker: testGroup, Seq: 6, Time: base + 500, Type: 1, Content: "张三:\n更后一条"},
			{Talker: testGroup, Seq: 7, Time: base + 901, Type: 1, Content: "张三:\n窗口外"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {
				{Talker: testGroup, Seq: 8, Time: base + 250, Type: 1, Content: "张三:\n跨片前一条"},
				{Talker: testGroup, Seq: 9, Time: base + 350, Type: 49, Content: `<msg><appmsg><title>文件</title><type>6</type></appmsg></msg>`},
			},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 4, base+300)
	if err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("quote anchor strict = %+v err=%v", res, err)
	}
	// 2 nearest valid text before (seq 8 at +250, seq 3 at +200), anchor quote,
	// 1 nearest valid text after (self seq 5 at +400). File appmsg after is skipped.
	if len(res.Messages) != 4 {
		t.Fatalf("window len = %d: %+v", len(res.Messages), res.Messages)
	}
	if res.Messages[2].Seq != 4 || !res.Messages[2].IsAnchor ||
		res.Messages[2].Content != "收到，马上处理" || res.Messages[2].MsgType != 49 || res.Messages[2].AppMsgType != 57 {
		t.Fatalf("quote anchor message = %+v", res.Messages[2])
	}
	if res.Messages[0].Sender != "other_1" || res.Messages[1].Sender != "other_2" ||
		res.Messages[2].Sender != "other_2" || res.Messages[3].Sender != "self" || !res.Messages[3].IsSelf {
		t.Fatalf("roles = %+v", res.Messages)
	}
	if strings.Contains(res.Messages[1].Content, "13800138000") {
		t.Fatalf("neighbor phone leaked: %q", res.Messages[1].Content)
	}
	// Canonical digest verifies sha256(canonical_context_json).
	raw, _ := json.Marshal(res.Messages)
	sum := sha256.Sum256(raw)
	if res.ContextDigest != hex.EncodeToString(sum[:]) {
		t.Fatalf("digest mismatch: %q", res.ContextDigest)
	}
	var parsed []DismissContextMessage
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if ContextDigest(parsed) != res.ContextDigest {
		t.Fatalf("canonical digest not stable after JSON roundtrip")
	}

	// Anchor passed with mismatched create_time -> zero unique matches.
	res, err = svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 4, base+301)
	if err != nil || res.ContextStatus != StrictContextAnchorMissing {
		t.Fatalf("wrong anchor time strict = %+v err=%v", res, err)
	}
	// Anchor seq that only exists with wrong timestamp still resolves via seq
	// uniqueness (create_time must match when supplied).
	res, err = svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 4, 0)
	if err != nil || res.ContextStatus != StrictContextCaptured || len(res.Messages) != 4 {
		t.Fatalf("seq-only anchor strict = %+v err=%v", res, err)
	}
}

func TestV20StrictContextAnchorMissingDuplicateAndDisallowedType(t *testing.T) {
	const base = int64(1799200000)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testGroup, Remark: "项目群"}},
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base, Type: 3, Content: "[图片]"},
			{Talker: testGroup, Seq: 2, Time: base + 10, Type: 1, Content: "张三:\n唯一文本"},
			{Talker: testGroup, Seq: 3, Time: base + 20, Type: 49, Content: `<msg><appmsg><title>链接</title><type>5</type></appmsg></msg>`},
			{Talker: testGroup, Seq: 4, Time: base + 30, Type: 1, Content: "李四:\n跨片重复"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {{Talker: testGroup, Seq: 4, Time: base + 30, Type: 1, Content: "李四:\n跨片重复"}},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	for _, tc := range []struct {
		name string
		seq  int64
		time int64
	}{
		{"disallowed_image", 1, base},
		{"disallowed_link", 3, base + 20},
		{"duplicate_across_shards", 4, base + 30},
		{"missing", 99, base + 999},
		{"no_anchor", 0, 0},
	} {
		res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, tc.seq, tc.time)
		if err != nil || res.ContextStatus != StrictContextAnchorMissing || len(res.Messages) != 0 {
			t.Fatalf("%s strict = %+v err=%v", tc.name, res, err)
		}
	}
	// Timestamp-only anchor requires exactly one row at create_time across all shards.
	res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 0, base+30)
	if err != nil || res.ContextStatus != StrictContextAnchorMissing {
		t.Fatalf("duplicate timestamp anchor = %+v err=%v", res, err)
	}
	res, err = svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 0, base+10)
	if err != nil || res.ContextStatus != StrictContextCaptured || !res.Messages[0].IsAnchor {
		t.Fatalf("unique timestamp anchor = %+v err=%v", res, err)
	}
}

func TestV20StrictContextRuneBudgetsAndNoContactRead(t *testing.T) {
	const base = int64(1799300000)
	long := strings.Repeat("长", 200)
	acc := buildAccount(t, testutil.SyntheticAccountOptions{
		SkipContactDB: true,
		Messages: []testutil.MessageRow{
			{Talker: testGroup, Seq: 1, Time: base - 20, Type: 1, Content: "张三:\n" + long},
			{Talker: testGroup, Seq: 2, Time: base - 10, Type: 1, Content: "李四:\n" + long},
			{Talker: testGroup, Seq: 3, Time: base, Type: 1, Content: "张三:\n" + long},
			{Talker: testGroup, Seq: 4, Time: base + 10, Type: 1, Content: "李四:\n" + long},
		},
		Shard: 4,
	})
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	res, err := svc.GetStrictDismissContext(ctx, acc.Wxid, testGroup, 3, base)
	if err != nil || res.ContextStatus != StrictContextCaptured {
		t.Fatalf("strict no-contact = %+v err=%v", res, err)
	}
	total := 0
	var anchorFound bool
	for _, m := range res.Messages {
		n := len([]rune(m.Content))
		total += n
		if m.IsAnchor {
			anchorFound = true
			if n != StrictAnchorMaxRunes {
				t.Fatalf("anchor runes = %d", n)
			}
		} else if n != StrictNeighborMaxRunes {
			t.Fatalf("neighbor runes = %d", n)
		}
	}
	if !anchorFound || total > StrictTotalBodyMaxRunes {
		t.Fatalf("total runes = %d anchorFound=%v", total, anchorFound)
	}
}
