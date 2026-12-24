package wechat

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/testutil"
)

func TestV17FilterMessageDBsKeepsEqualSecondCrossShard(t *testing.T) {
	// Two shards share the same TimeStamp start second. A query starting at
	// that exact second must not prune the earlier shard (endTime == lower).
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: 1000, Content: "同秒分片4"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {{Talker: testFriend, Seq: 2, Time: 1200, Content: "同起始分片5"}},
		},
		Shard:           4,
		ShardTimestamps: map[int]int64{4: 1000, 5: 1000},
	}
	acc := buildAccount(t, opts)
	svc, _, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	got, err := svc.GetMessages(ctx, acc.Wxid, testFriend, MessageQuery{StartTime: 1000, EndTime: 1300})
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("equal-second cross-shard query = %+v, want both shards' messages", got)
	}
}

func TestV17LocateAttachmentFileWithSizeRejectsMismatch(t *testing.T) {
	accountDir := t.TempDir()
	ts := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local).Unix()
	root := filepath.Join(accountDir, "msg", "file")
	// Same filename in current and previous months with different sizes,
	// simulating cross-group/month attachment mixups.
	curPath := filepath.Join(root, "2026-12", "通知.docx")
	prevPath := filepath.Join(root, "2026-11", "通知.docx")
	writeFile(t, curPath, []byte("current-size-10"))
	writeFile(t, prevPath, []byte("previous-month-size-22"))

	got, err := LocateAttachmentFileWithSize(accountDir, "通知.docx", ts, int64(len("current-size-10")))
	if err != nil || got != curPath {
		t.Fatalf("current-size match = %q %v", got, err)
	}
	got, err = LocateAttachmentFileWithSize(accountDir, "通知.docx", ts, int64(len("previous-month-size-22")))
	if err != nil || got != prevPath {
		t.Fatalf("prev-size match = %q %v, want %s", got, err, prevPath)
	}
	// Unknown expected size is rejected instead of returning a mismatched file.
	if got, err := LocateAttachmentFileWithSize(accountDir, "通知.docx", ts, 999); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("mismatched size accepted: %q %v", got, err)
	}
	// Size 0 keeps legacy behavior (ignore expected size).
	if got, err := LocateAttachmentFileWithSize(accountDir, "通知.docx", ts, 0); err != nil || got != curPath {
		t.Fatalf("legacy size=0 = %q %v", got, err)
	}
}

func TestV17MergeSelfAliasesForMatchingKeepsAll16(t *testing.T) {
	configured := make([]string, 0, 16)
	for i := 0; i < 16; i++ {
		configured = append(configured, "别名"+string(rune('A'+i)))
	}
	derived := []string{"派生1", "派生2"}
	got := MergeSelfAliasesForMatching(configured, derived)
	if len(got) != MaxSelfAliasesMatch || len(got) != 16 {
		t.Fatalf("matching aliases len = %d, want 16: %v", len(got), got)
	}
	for i := 0; i < 16; i++ {
		if got[i] != configured[i] {
			t.Fatalf("configured alias[%d] = %q, want %q", i, got[i], configured[i])
		}
	}
	// Prompt-facing MergeSelfAliases remains capped at 8.
	if display := MergeSelfAliases(configured, derived); len(display) != MaxSelfAliases || len(display) != 8 {
		t.Fatalf("display aliases len = %d, want 8", len(display))
	}
	// 10 configured + derived filling up to 16, with raw/generic skipped.
	mixedCfg := []string{"甲", "乙", "丙", "丁", "戊", "己", "庚", "辛", "壬", "癸", "wxid_raw", "我"}
	got = MergeSelfAliasesForMatching(mixedCfg, []string{"派生A", "派生B", "派生C", "派生D", "派生E", "派生F", "派生G", "派生H"})
	if len(got) != 16 || got[9] != "癸" || got[10] != "派生A" || got[15] != "派生F" {
		t.Fatalf("mixed matching aliases = %v", got)
	}
}

func TestV17ApplyWALAppliesBeyond8192FramesAndMarksTruncated(t *testing.T) {
	rawKey := bytes.Repeat([]byte{0x42}, RawKeySize)
	salt := bytes.Repeat([]byte{0x11}, SaltSize)
	basePlain := make([]byte, 2*PageSize)
	copy(basePlain[:16], SQLiteMagic)
	binary.BigEndian.PutUint16(basePlain[16:18], PageSize)
	basePlain[18], basePlain[19] = 2, 2
	basePlain[20] = ReserveSize
	binary.BigEndian.PutUint32(basePlain[28:32], 2)

	page2 := make([]byte, PageSize)
	for i := 0; i < UsableSize; i++ {
		page2[i] = byte(i*13 + 7)
	}
	oneFrameWAL, err := testutil.BuildEncryptedWAL("", rawKey, salt, map[uint32][]byte{2: page2}, 2)
	if err != nil {
		t.Fatal(err)
	}
	header := append([]byte(nil), oneFrameWAL[:32]...)
	encPage := append([]byte(nil), oneFrameWAL[32+24:32+24+PageSize]...)
	cksum0 := binary.BigEndian.Uint32(header[24:28])
	cksum1 := binary.BigEndian.Uint32(header[28:32])

	// Build a single committed transaction of 8200 frames (> old 8192 cap,
	// within the 65536 bound) all writing page 2.
	const frames = 8200
	wal := make([]byte, 0, 32+frames*(24+PageSize))
	wal = append(wal, header...)
	for i := 0; i < frames; i++ {
		fh := make([]byte, 24)
		binary.BigEndian.PutUint32(fh[0:4], 2)
		if i == frames-1 {
			binary.BigEndian.PutUint32(fh[4:8], 2)
		}
		copy(fh[8:12], header[16:20])
		copy(fh[12:16], header[20:24])
		c0, c1 := walChecksumBytes(fh[:8], true, cksum0, cksum1)
		c0, c1 = walChecksumBytes(encPage, true, c0, c1)
		binary.BigEndian.PutUint32(fh[16:20], c0)
		binary.BigEndian.PutUint32(fh[20:24], c1)
		cksum0, cksum1 = c0, c1
		wal = append(wal, fh...)
		wal = append(wal, encPage...)
	}

	macKey, err := DeriveMacKey(rawKey, salt)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		t.Fatal(err)
	}
	run := func(walBytes []byte) (walApplyResult, []byte, error) {
		dir := t.TempDir()
		walPath := filepath.Join(dir, "data.db-wal")
		plainPath := filepath.Join(dir, "data.db")
		if err := os.WriteFile(walPath, walBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plainPath, basePlain, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := applyWAL(context.Background(), walPath, plainPath, block, macKey)
		out, _ := os.ReadFile(plainPath)
		return res, out, err
	}

	res, out, err := run(wal)
	if err != nil {
		t.Fatalf("large WAL apply: %v", err)
	}
	if res.Truncated || !res.Applied || res.FramesApplied != frames || res.FramesSeen != frames {
		t.Fatalf("large WAL result = %+v, want frames=%d applied without truncation", res, frames)
	}
	if !bytes.Equal(out[PageSize:], page2) {
		t.Fatal("large WAL page data not applied")
	}

	// A trailing partial frame after a committed transaction marks truncated
	// so the decrypt state is not cached as clean.
	partial := append(append([]byte(nil), oneFrameWAL...), []byte{1, 2, 3, 4}...)
	res, _, err = run(partial)
	if err != nil {
		t.Fatalf("partial WAL apply: %v", err)
	}
	if !res.Truncated || res.FramesApplied != 1 {
		t.Fatalf("partial WAL result = %+v, want Truncated with committed frame applied", res)
	}
}

func TestV17SelfAliasesMatchingPrefixSanity(t *testing.T) {
	// Raw/generic values are never emitted from matching merge.
	got := MergeSelfAliasesForMatching([]string{"wxid_x", "gh_x", "@chatroom", "我", "真实称呼"}, []string{"群名片"})
	if len(got) != 2 || got[0] != "真实称呼" || got[1] != "群名片" {
		t.Fatalf("filtered aliases = %v", got)
	}
	if strings.Contains(strings.Join(got, ","), "wxid_") {
		t.Fatalf("raw id leaked: %v", got)
	}
}
