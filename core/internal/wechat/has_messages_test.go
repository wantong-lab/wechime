package wechat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

type hasMsgRow struct {
	Seq  int64
	Time int64
}

// writeHasMessagesShard creates a plaintext message_<N>.db shard directly
// under root/message. Only the columns HasMessages inspects are populated.
func writeHasMessagesShard(t *testing.T, root string, shard int, tables map[string][]hasMsgRow, shardTS int64, withTimeStamp bool) {
	t.Helper()
	dir := filepath.Join(root, "message")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir message dir: %v", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("message_%d.db", shard))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open shard %d: %v", shard, err)
	}
	defer db.Close()
	if withTimeStamp {
		if _, err := db.Exec(`CREATE TABLE TimeStamp (timestamp INTEGER)`); err != nil {
			t.Fatalf("create TimeStamp: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO TimeStamp(timestamp) VALUES (?)`, shardTS); err != nil {
			t.Fatalf("insert TimeStamp: %v", err)
		}
	}
	for table, rows := range tables {
		if _, err := db.Exec(fmt.Sprintf(
			`CREATE TABLE "%s" (sort_seq INTEGER, create_time INTEGER, local_type INTEGER,
				message_content BLOB, compress_content BLOB, status INTEGER, source TEXT)`, table)); err != nil {
			t.Fatalf("create table %s: %v", table, err)
		}
		for _, r := range rows {
			if _, err := db.Exec(fmt.Sprintf(
				`INSERT INTO "%s"(sort_seq, create_time, local_type, status) VALUES (?,?,?,?)`, table),
				r.Seq, r.Time, 1, 0); err != nil {
				t.Fatalf("insert row into %s: %v", table, err)
			}
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close shard %d: %v", shard, err)
	}
}

func TestV18HasMessagesEpochSortFastPathPredicates(t *testing.T) {
	ctx := context.Background()
	base := int64(1798020000)
	talker := "wxid_epoch_contact"
	table := "Msg_" + md5Hex(talker)
	root := t.TempDir()
	writeHasMessagesShard(t, root, 4, map[string][]hasMsgRow{
		table: {
			{Seq: base*1000 + 500, Time: base},
			{Seq: (base+10)*1000 + 250, Time: base + 10},
		},
	}, base, true)

	db, err := openReadOnly(filepath.Join(root, "message", "message_4.db"))
	if err != nil {
		t.Fatalf("open plaintext shard: %v", err)
	}
	epoch := usesEpochMillisSortSeq(ctx, db, table)
	_ = db.Close()
	if !epoch {
		t.Fatal("test shard was not classified as epoch-ms sort_seq")
	}

	r := NewReader(root)
	cases := []struct {
		name string
		q    MessageQuery
		want bool
	}{
		{"unbounded", MessageQuery{}, true},
		{"start inclusive equal", MessageQuery{StartTime: base + 10}, true},
		{"start inclusive younger row", MessageQuery{StartTime: base}, true},
		{"start after newest", MessageQuery{StartTime: base + 11}, false},
		{"end forces exact includes boundary", MessageQuery{EndTime: base}, true},
		{"start+end includes newest", MessageQuery{StartTime: base + 1, EndTime: base + 10}, true},
		{"start+end excludes all", MessageQuery{StartTime: base + 11, EndTime: base + 20}, false},
		{"watermark earlier second", MessageQuery{WatermarkTS: base, WatermarkSeq: base*1000 + 500}, true},
		{"watermark same-second higher seq", MessageQuery{WatermarkTS: base + 10, WatermarkSeq: (base+10)*1000 + 249}, true},
		{"watermark same-second exact newest", MessageQuery{WatermarkTS: base + 10, WatermarkSeq: (base+10)*1000 + 250}, false},
		{"watermark same-second above newest", MessageQuery{WatermarkTS: base + 10, WatermarkSeq: (base+10)*1000 + 251}, false},
		{"afterseq below newest", MessageQuery{AfterSeq: (base+10)*1000 + 249}, true},
		{"afterseq equal newest", MessageQuery{AfterSeq: (base+10)*1000 + 250}, false},
		{"afterseq above newest", MessageQuery{AfterSeq: (base+10)*1000 + 251}, false},
		{"watermark+end same second lower seq", MessageQuery{WatermarkTS: base, WatermarkSeq: base*1000 + 499, EndTime: base}, true},
		{"watermark+end same second exact", MessageQuery{WatermarkTS: base, WatermarkSeq: base*1000 + 500, EndTime: base}, false},
		// Combined monotone predicates on the epoch-ms fast path: every provided
		// predicate must hold on the max-sort_seq row.
		{"combined watermark+start excludes older max", MessageQuery{WatermarkTS: base, WatermarkSeq: base*1000 + 500, StartTime: base + 11}, false},
		{"combined watermark+start includes newest", MessageQuery{WatermarkTS: base, WatermarkSeq: base*1000 + 500, StartTime: base + 10}, true},
		{"combined watermark+afterseq fails newest", MessageQuery{WatermarkTS: base + 10, WatermarkSeq: (base+10)*1000 + 249, AfterSeq: (base+10)*1000 + 250}, false},
		{"combined start+afterseq excludes older max", MessageQuery{StartTime: base + 11, AfterSeq: base*1000 + 500}, false},
		{"combined start+afterseq includes newest", MessageQuery{StartTime: base, AfterSeq: base*1000 + 500}, true},
	}
	for _, tc := range cases {
		got, err := r.HasMessages(ctx, talker, tc.q)
		if err != nil {
			t.Fatalf("%s: HasMessages error: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: HasMessages = %v, want %v (q=%+v)", tc.name, got, tc.want, tc.q)
		}
	}
}

func TestV18HasMessagesMultiShardEmptyAndMissingTables(t *testing.T) {
	ctx := context.Background()
	base := int64(1798020000)
	talker := "wxid_multi_shard"
	other := "wxid_other_contact"
	table := "Msg_" + md5Hex(talker)
	root := t.TempDir()
	// Newest shard: table exists but is empty. Middle shard: table absent.
	// Oldest shard: matching row. Iteration must walk newest-first without error.
	writeHasMessagesShard(t, root, 6, map[string][]hasMsgRow{table: {}}, base+200, true)
	writeHasMessagesShard(t, root, 5, map[string][]hasMsgRow{"Msg_" + md5Hex(other): {{Seq: 1, Time: base + 100}}}, base+100, true)
	writeHasMessagesShard(t, root, 4, map[string][]hasMsgRow{table: {{Seq: base*1000 + 10, Time: base + 10}}}, base, true)

	r := NewReader(root)
	got, err := r.HasMessages(ctx, talker, MessageQuery{})
	if err != nil || !got {
		t.Fatalf("multi-shard HasMessages = %v err=%v, want true", got, err)
	}
	// StartTime prunes the old shard (endTime=base+100 < base+101); newest two
	// shards have no matching rows.
	got, err = r.HasMessages(ctx, talker, MessageQuery{StartTime: base + 101})
	if err != nil || got {
		t.Fatalf("pruned old shard HasMessages = %v err=%v, want false", got, err)
	}
	// Unknown talker table nowhere present.
	if got, err := r.HasMessages(ctx, "wxid_absent", MessageQuery{}); err != nil || got {
		t.Fatalf("absent table HasMessages = %v err=%v, want false nil", got, err)
	}

	// Empty table on its own returns false, nil.
	emptyRoot := t.TempDir()
	writeHasMessagesShard(t, emptyRoot, 4, map[string][]hasMsgRow{table: {}}, base, false)
	if got, err := NewReader(emptyRoot).HasMessages(ctx, talker, MessageQuery{}); err != nil || got {
		t.Fatalf("empty table HasMessages = %v err=%v, want false nil", got, err)
	}

	// A time range whose lower bound is past the old shard's [start, nextStart)
	// window prunes that shard entirely instead of querying it.
	pruneRoot := t.TempDir()
	writeHasMessagesShard(t, pruneRoot, 4, map[string][]hasMsgRow{
		table: {{Seq: 5, Time: base + 150}},
	}, base, true)
	writeHasMessagesShard(t, pruneRoot, 6, map[string][]hasMsgRow{table: {}}, base+100, true)
	pr := NewReader(pruneRoot)
	if got, err := pr.HasMessages(ctx, talker, MessageQuery{StartTime: base + 101}); err != nil || got {
		t.Fatalf("pruned old shard HasMessages = %v err=%v, want false nil", got, err)
	}
	if got, err := pr.HasMessages(ctx, talker, MessageQuery{}); err != nil || !got {
		t.Fatalf("unbounded old shard HasMessages = %v err=%v, want true nil", got, err)
	}
}

func TestV18HasMessagesLegacySortSeqResetExactFallback(t *testing.T) {
	ctx := context.Background()
	base := int64(1798020000)
	talker := "wxid_legacy_seq"
	table := "Msg_" + md5Hex(talker)
	root := t.TempDir()
	writeHasMessagesShard(t, root, 4, map[string][]hasMsgRow{
		table: {
			{Seq: 5, Time: base},
			{Seq: 9, Time: base},
			{Seq: 1, Time: base + 5}, // per-second sort_seq reset
		},
	}, base, true)

	db, err := openReadOnly(filepath.Join(root, "message", "message_4.db"))
	if err != nil {
		t.Fatalf("open plaintext shard: %v", err)
	}
	epoch := usesEpochMillisSortSeq(ctx, db, table)
	_ = db.Close()
	if epoch {
		t.Fatal("small/reset sort_seq table wrongly classified as epoch-ms")
	}

	r := NewReader(root)
	cases := []struct {
		name string
		q    MessageQuery
		want bool
	}{
		{"unbounded", MessageQuery{}, true},
		{"start inclusive same-second", MessageQuery{StartTime: base}, true},
		{"start after newest", MessageQuery{StartTime: base + 6}, false},
		{"afterseq before reset max", MessageQuery{AfterSeq: 5}, true},
		{"afterseq at reset max", MessageQuery{AfterSeq: 9}, false},
		{"watermark older second includes newer time", MessageQuery{WatermarkTS: base, WatermarkSeq: 9}, true},
		{"watermark+end excludes newer time row", MessageQuery{WatermarkTS: base, WatermarkSeq: 9, EndTime: base}, false},
		{"watermark+end seq below max", MessageQuery{WatermarkTS: base, WatermarkSeq: 8, EndTime: base}, true},
		{"watermark+end seq at max", MessageQuery{WatermarkTS: base, WatermarkSeq: 9, EndTime: base + 5}, true},
	}
	for _, tc := range cases {
		got, err := r.HasMessages(ctx, talker, tc.q)
		if err != nil {
			t.Fatalf("%s: HasMessages error: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: HasMessages = %v, want %v (q=%+v)", tc.name, got, tc.want, tc.q)
		}
	}

	// Same-second boundary without any newer-time row.
	root2 := t.TempDir()
	writeHasMessagesShard(t, root2, 4, map[string][]hasMsgRow{
		table: {
			{Seq: 1, Time: base},
			{Seq: 2, Time: base},
		},
	}, base, false)
	r2 := NewReader(root2)
	for _, tc := range []struct {
		name string
		q    MessageQuery
		want bool
	}{
		{"same-second exact max", MessageQuery{WatermarkTS: base, WatermarkSeq: 2}, false},
		{"same-second lower seq", MessageQuery{WatermarkTS: base, WatermarkSeq: 1}, true},
		{"boundary exact", MessageQuery{StartTime: base}, true},
		{"past second", MessageQuery{StartTime: base + 1}, false},
	} {
		got, err := r2.HasMessages(ctx, talker, tc.q)
		if err != nil || got != tc.want {
			t.Fatalf("%s: HasMessages = %v err=%v, want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestV18HasMessagesValidationCancelAndDBError(t *testing.T) {
	ctx := context.Background()
	base := int64(1798020000)
	talker := "wxid_cancel_contact"
	table := "Msg_" + md5Hex(talker)
	root := t.TempDir()
	writeHasMessagesShard(t, root, 4, map[string][]hasMsgRow{
		table: {{Seq: base*1000 + 1, Time: base}},
	}, base, true)
	r := NewReader(root)

	if got, err := r.HasMessages(ctx, "  ", MessageQuery{}); got || !errors.Is(err, ErrInvalidTalker) {
		t.Fatalf("invalid talker = %v err=%v, want ErrInvalidTalker", got, err)
	}
	if got, err := NewReader(t.TempDir()).HasMessages(ctx, talker, MessageQuery{}); got || !errors.Is(err, ErrNotDecrypted) {
		t.Fatalf("missing shard = %v err=%v, want ErrNotDecrypted", got, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := r.HasMessages(canceled, talker, MessageQuery{}); got || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled HasMessages = %v err=%v, want context.Canceled", got, err)
	}

	// Corrupt shard surfaces a SQL/metadata error instead of a false negative.
	badRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badRoot, "message"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badRoot, "message", "message_4.db"), []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := NewReader(badRoot).HasMessages(ctx, talker, MessageQuery{})
	if got || err == nil {
		t.Fatalf("corrupt shard HasMessages = %v err=%v, want error", got, err)
	}
	if errors.Is(err, ErrNotDecrypted) {
		t.Fatalf("corrupt shard misclassified as ErrNotDecrypted: %v", err)
	}
}

func TestV18HasMessagesHelpersRejectInvalidTableName(t *testing.T) {
	ctx := context.Background()
	bad := `Msg_bad" OR 1=1`
	for name, fn := range map[string]func(context.Context, *sql.DB, string, MessageQuery) (bool, error){
		"epoch": shardHasMessageEpochSort,
		"exact": shardHasMessageExact,
	} {
		got, err := fn(ctx, nil, bad, MessageQuery{})
		if got || err == nil || !strings.Contains(err.Error(), "invalid message table") {
			t.Fatalf("%s invalid table = %v err=%v, want invalid message table error", name, got, err)
		}
	}
}

func TestV18ServiceHasMessagesWrapper(t *testing.T) {
	ctx := context.Background()
	base := int64(1798020000)
	talker := "wxid_service_has_messages"
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: talker, Remark: "联系人"}},
		Sessions: []testutil.SessionRow{{Username: talker, LastTimestamp: base + 10}},
		Messages: []testutil.MessageRow{
			{Talker: talker, Seq: base*1000 + 500, Time: base, Type: 1, Content: "第一条"},
			{Talker: talker, Seq: (base+10)*1000 + 250, Time: base + 10, Type: 1, Content: "第二条"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	t.Cleanup(func() { _ = svc.Close() })

	// Before decrypt: same ErrNotDecrypted contract as GetMessages.
	if got, err := svc.HasMessages(ctx, acc.Wxid, talker, MessageQuery{}); got || !errors.Is(err, ErrNotDecrypted) {
		t.Fatalf("pre-decrypt HasMessages = %v err=%v, want ErrNotDecrypted", got, err)
	}
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	if got, err := svc.HasMessages(ctx, acc.Wxid, talker, MessageQuery{
		WatermarkTS: base + 10, WatermarkSeq: (base+10)*1000 + 250,
	}); err != nil || got {
		t.Fatalf("Service exact watermark HasMessages = %v err=%v, want false nil", got, err)
	}
	if got, err := svc.HasMessages(ctx, acc.Wxid, talker, MessageQuery{
		WatermarkTS: base + 10, WatermarkSeq: (base+10)*1000 + 249,
	}); err != nil || !got {
		t.Fatalf("Service same-second watermark HasMessages = %v err=%v, want true nil", got, err)
	}
	if got, err := svc.HasMessages(ctx, acc.Wxid, "wxid_unknown_talker", MessageQuery{}); err != nil || got {
		t.Fatalf("Service unknown talker HasMessages = %v err=%v, want false nil", got, err)
	}
}
