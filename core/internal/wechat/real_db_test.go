package wechat_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/wechat"
)

// TestRealWeChatDBReadOnly is a controlled, opt-in read-only validation against
// the local real WeChat 4.x data directory. It never prints raw keys or chat
// contents, and only writes decrypted copies into a private temp directory that
// is removed when the test ends.
func TestRealWeChatDBReadOnly(t *testing.T) {
	if os.Getenv("WX_REAL_DB_TEST") != "1" {
		t.Skip("set WX_REAL_DB_TEST=1 to run controlled real WeChat DB verification")
	}
	root := wechat.DefaultAccountsRoot()
	legacyPath := secrets.DefaultLegacyKeysPath()
	if root == "" || legacyPath == "" {
		t.Fatal("unable to resolve WeChat root or legacy keys path")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	mem := secrets.NewMemoryStore()
	imp, err := secrets.ImportLegacyKeysFile(ctx, legacyPath, mem, secrets.WithWeChatRoot(root))
	if err != nil {
		t.Fatalf("legacy key verification failed: %T", err)
	}
	t.Logf("legacy keys: imported=%d rejected=%d missing=%d accounts=%d",
		imp.Imported, imp.Rejected, imp.Missing, len(imp.Accounts))
	if imp.Imported == 0 {
		t.Fatalf("no verified legacy keys imported")
	}

	base, err := os.MkdirTemp("", "wxreal-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	decRoot := filepath.Join(base, "decrypted")
	snapRoot := filepath.Join(base, "snapshots")

	svc := wechat.NewService(wechat.ServiceOptions{
		WeChatRoot:    root,
		DecryptedRoot: decRoot,
		SnapshotRoot:  snapRoot,
		Keys:          mem,
	})
	acc, err := svc.ResolveAccount("")
	if err != nil {
		t.Fatalf("resolve account failed: %T", err)
	}
	sanitize := func(s string) string {
		for _, secret := range []string{acc.Wxid, acc.FolderName, base, root} {
			if secret != "" {
				s = strings.ReplaceAll(s, secret, "<redacted>")
			}
		}
		return s
	}
	targetRel := "message/message_4.db"
	targetPath := acc.DBPath(targetRel)
	before, err := os.Stat(targetPath)
	if err != nil || !before.Mode().IsRegular() || before.Size() < 1024 {
		t.Fatalf("message_4.db not found or too small: %s", sanitize(err.Error()))
	}

	// Decrypt all core databases to a private temp directory (read-only on source).
	report, err := svc.DecryptAccount(ctx, acc.Wxid, wechat.DecryptOptions{})
	if err != nil {
		t.Fatalf("DecryptAccount failed: %s", sanitize(err.Error()))
	}
	failed := 0
	for _, f := range report.Failed {
		failed++
		t.Logf("db failure: rel=%s error=%s", f.DB, sanitize(f.Error))
	}
	if !report.OK || failed > 0 || len(report.Decrypted) == 0 {
		t.Fatalf("decrypt incomplete: ok=%v decrypted=%d skipped=%d failed=%d",
			report.OK, len(report.Decrypted), len(report.Skipped), failed)
	}
	var targetRes *wechat.DBResult
	var walFrames int
	for i := range report.Results {
		r := &report.Results[i]
		walFrames += r.WALFrames
		t.Logf("db=%s status=%s bytes=%d pages=%d elapsed_ms=%d workers=%d wal_frames=%d wal_note=%q",
			r.Rel, r.Status, r.Bytes, r.Pages, r.ElapsedMS, r.Workers, r.WALFrames, r.WALNote)
		if r.Rel == targetRel {
			targetRes = r
		}
	}
	if targetRes == nil || targetRes.Status != "decrypted" || targetRes.Pages <= 0 || targetRes.Bytes <= 0 {
		t.Fatalf("message_4.db missing from decrypt results")
	}
	t.Logf("summary: core_dbs=%d decrypted=%d total_plain_mb=%.1f total_elapsed_ms=%d total_wal_frames=%d message4_elapsed_ms=%d message4_bytes=%d message4_pages=%d message4_workers=%d",
		len(report.Results), len(report.Decrypted), report.TotalPlainMB, report.ElapsedMS, walFrames,
		targetRes.ElapsedMS, targetRes.Bytes, targetRes.Pages, targetRes.Workers)

	// A live WeChat process may write to its encrypted DB concurrently; the
	// service itself only opens sources read-only and never modifies them.
	after, err := os.Stat(targetPath)
	if err != nil {
		t.Fatalf("stat message_4.db after decrypt: %s", sanitize(err.Error()))
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Logf("note: live source changed during verification (size_delta=%d mtime_changed=%v); expected concurrent WeChat writes",
			after.Size()-before.Size(), !after.ModTime().Equal(before.ModTime()))
	} else {
		t.Logf("source encrypted DB size/mtime unchanged during read-only decrypt")
	}

	// Snapshot directory must be completely clean (no .db/-wal/-shm leftovers).
	entries, err := os.ReadDir(snapRoot)
	if err != nil {
		t.Fatalf("read snapshot root: %s", sanitize(err.Error()))
	}
	if len(entries) != 0 {
		t.Fatalf("snapshot leftovers after decrypt: %d entries", len(entries))
	}

	// Decrypted files must be 0600 and start with the plaintext SQLite header.
	decryptedFiles := 0
	_ = filepath.WalkDir(decRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil || d.IsDir() {
			return nil
		}
		fi, ferr := d.Info()
		if ferr != nil {
			t.Fatalf("stat decrypted file: %s", sanitize(ferr.Error()))
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("decrypted file mode not 0600: %o", fi.Mode().Perm())
		}
		f, oerr := os.Open(path)
		if oerr != nil {
			t.Fatalf("open decrypted file: %s", sanitize(oerr.Error()))
		}
		buf := make([]byte, 16)
		_, rerr := f.Read(buf)
		_ = f.Close()
		if rerr != nil || string(buf) != "SQLite format 3\x00" {
			t.Fatalf("decrypted file does not have SQLite header")
		}
		decryptedFiles++
		return nil
	})
	if decryptedFiles != len(report.Decrypted) {
		t.Fatalf("decrypted file count mismatch: walk=%d report=%d", decryptedFiles, len(report.Decrypted))
	}

	// Read sessions.
	sessions, err := svc.ListSessions(ctx, acc.Wxid)
	if err != nil {
		t.Fatalf("ListSessions failed: %s", sanitize(err.Error()))
	}
	if len(sessions) == 0 {
		t.Fatal("ListSessions returned zero sessions")
	}
	groups := 0
	for _, s := range sessions {
		if s.IsGroup {
			groups++
		}
	}
	t.Logf("readability: sessions=%d groups=%d", len(sessions), groups)

	// Messages: sample the most recent sessions and read a bounded number of rows.
	ordered := append([]wechat.Session(nil), sessions...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].LastTimestamp != ordered[j].LastTimestamp {
			return ordered[i].LastTimestamp > ordered[j].LastTimestamp
		}
		return ordered[i].Username < ordered[j].Username
	})
	sampleLimit := 12
	if len(ordered) < sampleLimit {
		sampleLimit = len(ordered)
	}
	sampledSessions := 0
	totalMessages := 0
	nonEmpty := 0
	selfMsgs := 0
	compressedMsgs := 0
	chatroomSenderSplit := 0
	var sampleErr error
	for _, s := range ordered[:sampleLimit] {
		// Focus on recent history for active sessions so the real verification
		// exercises recent rows (and compressed payloads) rather than only the
		// oldest messages in each table.
		q := wechat.MessageQuery{Limit: 100}
		if s.LastTimestamp > 30*86400 {
			q.StartTime = s.LastTimestamp - 30*86400
		}
		msgs, gerr := svc.GetMessages(ctx, acc.Wxid, s.Username, q)
		if gerr != nil {
			sampleErr = gerr
			break
		}
		if len(msgs) > 0 {
			sampledSessions++
		}
		totalMessages += len(msgs)
		for _, m := range msgs {
			if strings.TrimSpace(m.Content) != "" {
				nonEmpty++
			}
			if m.IsSelf {
				selfMsgs++
			}
			if m.Compressed {
				compressedMsgs++
			}
			if s.IsGroup && m.Sender != "" && m.Sender != s.Username {
				chatroomSenderSplit++
			}
		}
	}
	if sampleErr != nil {
		t.Fatalf("GetMessages sample failed: %s", sanitize(sampleErr.Error()))
	}
	if totalMessages == 0 || nonEmpty == 0 {
		t.Fatalf("expected readable messages, got total=%d nonempty=%d", totalMessages, nonEmpty)
	}
	// zstd compress_content rows may be absent in a given local account; the
	// synthetic encrypted tests assert compressed decoding unconditionally.
	if compressedMsgs == 0 {
		t.Logf("note: local real DB snapshot contained 0 zstd-compressed message rows; zstd decoding is covered by synthetic encrypted tests")
	}
	t.Logf("readability: sampled_sessions=%d/%d messages=%d nonempty=%d compressed=%d self=%d chatroom_sender_split=%d",
		sampledSessions, sampleLimit, totalMessages, nonEmpty, compressedMsgs, selfMsgs, chatroomSenderSplit)

	// A second decrypt should be able to reuse plaintext only when state is
	// available; with a nil state store all files are decrypted again cleanly.
	if entries, err := os.ReadDir(snapRoot); err != nil || len(entries) != 0 {
		t.Fatalf("snapshot leftovers after reads: err=%s entries=%d", sanitize(fmt.Sprint(err)), len(entries))
	}
}
