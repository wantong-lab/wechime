package wechat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/testutil"
)

func cachedShardEntry(t *testing.T, svc *Service, path string) *cachedShard {
	t.Helper()
	abs := absShardPath(path)
	svc.shardCache.mu.Lock()
	defer svc.shardCache.mu.Unlock()
	return svc.shardCache.entries[abs]
}

func cachedShardRefs(t *testing.T, svc *Service, path string) int {
	t.Helper()
	abs := absShardPath(path)
	svc.shardCache.mu.Lock()
	defer svc.shardCache.mu.Unlock()
	if sh := svc.shardCache.entries[abs]; sh != nil {
		return sh.refs
	}
	return 0
}

func mapHasValue(m map[int64]string, want string) bool {
	for _, v := range m {
		if v == want {
			return true
		}
	}
	return false
}

func TestShardCacheReuseInvalidationAndMissingFiles(t *testing.T) {
	const base = int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 1010}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base + 10, Type: 1, Content: "旧内容一"},
			{Talker: testFriend, Seq: 2, Time: base + 20, Type: 1, Content: "旧内容二"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {{Talker: testFriend, Seq: 10, Time: base + 1010, Type: 1, Content: "新分片消息"}},
		},
		ShardTimestamps: map[int]int64{4: base, 5: base + 1000},
		Shard:           4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := svc.NewReader(acc.Wxid)
	if r.shardCache == nil {
		t.Fatal("Service.NewReader did not attach the service shard cache")
	}
	shard4 := absShardPath(filepath.Join(decRoot, acc.Wxid, "message", "message_4.db"))
	shard5 := absShardPath(filepath.Join(decRoot, acc.Wxid, "message", "message_5.db"))
	table := "Msg_" + md5Hex(testFriend)

	msgs, err := r.GetMessages(ctx, testFriend, MessageQuery{})
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 3 || msgs[0].Seq != 1 || msgs[1].Seq != 2 || msgs[2].Seq != 10 {
		t.Fatalf("GetMessages across shards = %+v", msgs)
	}
	entry4 := cachedShardEntry(t, svc, shard4)
	if entry4 == nil {
		t.Fatal("message_4.db was not cached after GetMessages")
	}
	if entry4.path != shard4 || entry4.size <= 0 || entry4.mtimeNS <= 0 {
		t.Fatalf("cached shard metadata = path=%q size=%d mtimeNS=%d", entry4.path, entry4.size, entry4.mtimeNS)
	}
	if entry4.startTime != base {
		t.Fatalf("cached startTime = %d, want %d", entry4.startTime, base)
	}
	if len(entry4.msgTables) != 1 || !entry4.msgTables[table] {
		t.Fatalf("cached msgTables = %v", entry4.msgTables)
	}
	if len(entry4.idMap) != 1 || !mapHasValue(entry4.idMap, testFriend) {
		t.Fatalf("cached idMap = %v", entry4.idMap)
	}
	if refs := cachedShardRefs(t, svc, shard4); refs != 0 {
		t.Fatalf("refs after GetMessages = %d, want 0", refs)
	}

	// Repeated reads reuse the exact cached shard handle (no reopen/reload).
	if _, err := r.GetMessages(ctx, testFriend, MessageQuery{}); err != nil {
		t.Fatalf("second GetMessages: %v", err)
	}
	entry4Again := cachedShardEntry(t, svc, shard4)
	if entry4Again != entry4 || entry4Again.db != entry4.db {
		t.Fatal("repeated read did not reuse the cached shard handle")
	}

	// Time-range pruning reads cached startTime: StartTime >= shard5 start
	// prunes shard4 whose [start, nextStart) window ends at base+1000.
	ranged, err := r.GetMessages(ctx, testFriend, MessageQuery{StartTime: base + 1000})
	if err != nil || len(ranged) != 1 || ranged[0].Seq != 10 {
		t.Fatalf("time-range GetMessages = %+v %v", ranged, err)
	}
	if entry4AfterRange := cachedShardEntry(t, svc, shard4); entry4AfterRange != entry4 {
		t.Fatal("pruned shard4 unexpectedly reopened")
	}

	// borrow/release refcount bookkeeping.
	lease, err := r.borrowShard(ctx, shard4)
	if err != nil {
		t.Fatalf("borrowShard: %v", err)
	}
	if refs := cachedShardRefs(t, svc, shard4); refs != 1 {
		t.Fatalf("refs while borrowed = %d, want 1", refs)
	}
	lease.release()
	if refs := cachedShardRefs(t, svc, shard4); refs != 0 {
		t.Fatalf("refs after release = %d, want 0", refs)
	}

	// (size, mtimeNS) invalidation: mutate the plaintext shard and bump mtime.
	oldDB := entry4.db
	rawDB, err := sql.Open("sqlite", shard4)
	if err != nil {
		t.Fatalf("open writable shard: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx,
		fmt.Sprintf(`UPDATE "%s" SET message_content = ? WHERE sort_seq = 1`, table),
		"新内容一"); err != nil {
		_ = rawDB.Close()
		t.Fatalf("update shard: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close writable shard: %v", err)
	}
	fi, err := os.Stat(shard4)
	if err != nil {
		t.Fatalf("stat updated shard: %v", err)
	}
	bumped := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(shard4, bumped, bumped); err != nil {
		t.Fatalf("bump shard mtime: %v", err)
	}

	reloaded, err := r.GetMessages(ctx, testFriend, MessageQuery{})
	if err != nil || len(reloaded) != 3 {
		t.Fatalf("GetMessages after shard change = %+v %v", reloaded, err)
	}
	if reloaded[0].Content != "新内容一" {
		t.Fatalf("updated content not read: %+v", reloaded[0])
	}
	entry4New := cachedShardEntry(t, svc, shard4)
	if entry4New == nil || entry4New == entry4 {
		t.Fatal("changed shard did not replace cached entry")
	}
	if entry4New.size != fi.Size() || entry4New.mtimeNS != bumped.UnixNano() {
		t.Fatalf("new cached signature = (%d,%d), want (%d,%d)",
			entry4New.size, entry4New.mtimeNS, fi.Size(), bumped.UnixNano())
	}
	svc.shardCache.mu.Lock()
	oldEvicted, oldClosed := entry4.evicted, entry4.dbClosed
	svc.shardCache.mu.Unlock()
	if !oldEvicted || !oldClosed {
		t.Fatalf("stale entry state: evicted=%v dbClosed=%v", oldEvicted, oldClosed)
	}
	if err := oldDB.PingContext(ctx); err == nil {
		t.Fatal("stale cached shard db was not closed after signature change")
	}

	// Missing file: cached entry is dropped and missing path is never cached.
	lease5, err := r.borrowShard(ctx, shard5)
	if err != nil {
		t.Fatalf("borrow shard5: %v", err)
	}
	entry5 := lease5.shard
	lease5.release()
	if cachedShardEntry(t, svc, shard5) != entry5 {
		t.Fatal("shard5 not cached")
	}
	if err := os.Remove(shard5); err != nil {
		t.Fatalf("remove shard5: %v", err)
	}
	if _, err := r.borrowShard(ctx, shard5); !errors.Is(err, ErrNotDecrypted) {
		t.Fatalf("borrow missing shard err = %v, want ErrNotDecrypted", err)
	}
	if cachedShardEntry(t, svc, shard5) != nil {
		t.Fatal("missing shard remained cached")
	}
	svc.shardCache.mu.Lock()
	entry5Evicted, entry5Closed := entry5.evicted, entry5.dbClosed
	svc.shardCache.mu.Unlock()
	if !entry5Evicted || !entry5Closed {
		t.Fatalf("missing shard entry state: evicted=%v dbClosed=%v", entry5Evicted, entry5Closed)
	}
	afterMissing, err := r.GetMessages(ctx, testFriend, MessageQuery{})
	if err != nil || len(afterMissing) != 2 {
		t.Fatalf("GetMessages with missing shard5 = %+v %v", afterMissing, err)
	}

	missingPath := absShardPath(filepath.Join(decRoot, acc.Wxid, "message", "message_77.db"))
	if _, err := r.borrowShard(ctx, missingPath); !errors.Is(err, ErrNotDecrypted) {
		t.Fatalf("borrow never-existing shard err = %v", err)
	}
	if cachedShardEntry(t, svc, missingPath) != nil {
		t.Fatal("never-existing shard was cached")
	}

	// Unreadable/corrupt file: error propagates and nothing is cached.
	garbage := filepath.Join(t.TempDir(), "garbage_message.db")
	if err := os.WriteFile(garbage, []byte("this is not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.borrowShard(ctx, garbage); err == nil {
		t.Fatal("expected error opening corrupt shard")
	}
	if cachedShardEntry(t, svc, garbage) != nil {
		t.Fatal("corrupt/unreadable shard was cached")
	}
}

func TestShardCacheInFlightBorrowSurvivesInvalidateAndClose(t *testing.T) {
	const base = int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 10}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base + 10, Type: 1, Content: "在途查询消息"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := svc.NewReader(acc.Wxid)
	path := absShardPath(filepath.Join(decRoot, acc.Wxid, "message", "message_4.db"))
	table := "Msg_" + md5Hex(testFriend)

	lease, err := r.borrowShard(ctx, path)
	if err != nil {
		t.Fatalf("borrow: %v", err)
	}
	oldShard := lease.shard
	oldDB := oldShard.db
	queryCount := func(db *sql.DB) (int, error) {
		var n int
		err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM "%s"`, table)).Scan(&n)
		return n, err
	}
	if n, err := queryCount(oldDB); err != nil || n != 1 {
		t.Fatalf("in-flight query before invalidate = %d %v", n, err)
	}

	// Invalidate while borrowed: entry leaves the cache but the handle stays open.
	svc.invalidateShard(path)
	if cachedShardEntry(t, svc, path) != nil {
		t.Fatal("invalidated shard remained in cache")
	}
	svc.shardCache.mu.Lock()
	evicted := oldShard.evicted
	refs := oldShard.refs
	closed := oldShard.dbClosed
	svc.shardCache.mu.Unlock()
	if !evicted || refs != 1 || closed {
		t.Fatalf("invalidated borrowed entry state: evicted=%v refs=%d dbClosed=%v", evicted, refs, closed)
	}
	if n, err := queryCount(oldDB); err != nil || n != 1 {
		t.Fatalf("in-flight handle broke after invalidation: %d %v", n, err)
	}

	// A new borrow opens a fresh handle while the old in-flight lease lives on.
	lease2, err := r.borrowShard(ctx, path)
	if err != nil {
		t.Fatalf("re-borrow: %v", err)
	}
	if lease2.shard == oldShard || lease2.shard.db == oldDB {
		t.Fatal("invalidated shard did not reopen a fresh handle")
	}
	lease2.release()
	if n, err := queryCount(oldDB); err != nil || n != 1 {
		t.Fatalf("in-flight handle broke after fresh borrow: %d %v", n, err)
	}

	// Releasing the last reference closes the evicted handle.
	lease.release()
	if err := oldDB.PingContext(ctx); err == nil {
		t.Fatal("evicted handle not closed after last release")
	}
	svc.shardCache.mu.Lock()
	closed = oldShard.dbClosed
	refs = oldShard.refs
	svc.shardCache.mu.Unlock()
	if !closed || refs != 0 {
		t.Fatalf("released entry state: refs=%d dbClosed=%v", refs, closed)
	}

	// Service.Close while another lease is in flight: the lease stays usable.
	lease3, err := r.borrowShard(ctx, path)
	if err != nil {
		t.Fatalf("borrow before close: %v", err)
	}
	closeShard := lease3.shard
	closeDB := closeShard.db
	if err := svc.Close(); err != nil {
		t.Fatalf("Service.Close: %v", err)
	}
	if cachedShardEntry(t, svc, path) != nil {
		t.Fatal("Close left cached shard entries")
	}
	svc.shardCache.mu.Lock()
	closeEvicted, closeRefs := closeShard.evicted, closeShard.refs
	svc.shardCache.mu.Unlock()
	if !closeEvicted || closeRefs != 1 {
		t.Fatalf("inflight entry after Close: evicted=%v refs=%d", closeEvicted, closeRefs)
	}
	if n, err := queryCount(closeDB); err != nil || n != 1 {
		t.Fatalf("in-flight handle broke after Service.Close: %d %v", n, err)
	}
	// Reads after Close still work via uncached temporary handles but gain no cache residency.
	msgs, err := r.GetMessages(ctx, testFriend, MessageQuery{})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("GetMessages after Close = %+v %v", msgs, err)
	}
	svc.shardCache.mu.Lock()
	entriesAfterClose := len(svc.shardCache.entries)
	svc.shardCache.mu.Unlock()
	if entriesAfterClose != 0 {
		t.Fatalf("cache gained %d entries after Close", entriesAfterClose)
	}
	lease3.release()
	if err := closeDB.PingContext(ctx); err == nil {
		t.Fatal("in-flight handle not closed after release following Close")
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("second Service.Close should be idempotent: %v", err)
	}
}

func TestShardCacheConcurrentQueriesInvalidateAndClose(t *testing.T) {
	const base = int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 200}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base + 10, Type: 1, Content: "并发测试消息一"},
			{Talker: testFriend, Seq: 2, Time: base + 20, Type: 1, Content: "并发测试消息二"},
			{Talker: testFriend, Seq: 3, Time: base + 30, Type: 1, Content: "并发测试消息三"},
		},
		ExtraMessageShards: map[int][]testutil.MessageRow{
			5: {
				{Talker: testFriend, Seq: 10, Time: base + 1010, Type: 1, Content: "并发测试新分片"},
			},
		},
		ShardTimestamps: map[int]int64{4: base, 5: base + 1000},
		Shard:           4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := svc.NewReader(acc.Wxid)
	path4 := absShardPath(filepath.Join(decRoot, acc.Wxid, "message", "message_4.db"))
	path5 := absShardPath(filepath.Join(decRoot, acc.Wxid, "message", "message_5.db"))

	const workers = 4
	const iterations = 25
	start := make(chan struct{})
	errCh := make(chan error, workers*2)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				if _, err := r.GetMessages(ctx, testFriend, MessageQuery{StartTime: base}); err != nil {
					errCh <- fmt.Errorf("worker %d GetMessages iter %d: %w", id, i, err)
					return
				}
				if _, err := r.GetContextAround(ctx, testFriend, 1, 0, 1, 1); err != nil {
					errCh <- fmt.Errorf("worker %d GetContextAround iter %d: %w", id, i, err)
					return
				}
				if _, err := r.SearchMessages(ctx, ChatSearchQuery{
					Q: "并发测试", Talkers: []string{testFriend}, Limit: 10,
				}); err != nil {
					errCh <- fmt.Errorf("worker %d SearchMessages iter %d: %w", id, i, err)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}(w)
	}
	close(start)
	for i := 0; i < 20; i++ {
		svc.invalidateShard(path4)
		if i%3 == 0 {
			svc.invalidateShard(path5)
		}
		time.Sleep(time.Millisecond)
	}
	if err := svc.Close(); err != nil {
		errCh <- fmt.Errorf("Service.Close: %w", err)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err == nil {
			continue
		}
		if strings.Contains(err.Error(), "database is closed") {
			t.Errorf("in-flight query saw closed database: %v", err)
			continue
		}
		t.Errorf("concurrent query failed: %v", err)
	}
	svc.shardCache.mu.Lock()
	remaining := len(svc.shardCache.entries)
	svc.shardCache.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("cache retained %d entries after Close", remaining)
	}
}

func TestGetContextAroundAnchorOrderBySortSeqUsesCachedEpochSort(t *testing.T) {
	const base = int64(1798020000)
	const seq = base*1000 + 5
	table := "Msg_" + md5Hex(testFriend)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 20}},
		Messages: []testutil.MessageRow{
			// Same sort_seq; inserted first with the later create_time. ORDER BY
			// sort_seq (index order) picks this row; ORDER BY create_time picks
			// the second row instead.
			{Talker: testFriend, Seq: seq, Time: base + 20, Type: 1, Content: "索引顺序锚点"},
			{Talker: testFriend, Seq: seq, Time: base + 10, Type: 1, Content: "时间顺序锚点"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	plainPath := filepath.Join(decRoot, acc.Wxid, "message", "message_4.db")
	idxDB, err := sql.Open("sqlite", plainPath)
	if err != nil {
		t.Fatalf("open plaintext shard: %v", err)
	}
	if _, err := idxDB.ExecContext(ctx,
		fmt.Sprintf(`CREATE INDEX "idx_test_sort_seq" ON "%s" (sort_seq)`, table)); err != nil {
		_ = idxDB.Close()
		t.Fatalf("create sort_seq index: %v", err)
	}
	if err := idxDB.Close(); err != nil {
		t.Fatalf("close indexed shard: %v", err)
	}

	r := svc.NewReader(acc.Wxid)
	res, err := r.GetContextAround(ctx, testFriend, seq, 0, 0, 0)
	if err != nil {
		t.Fatalf("GetContextAround: %v", err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Seq != seq || !res.Messages[0].IsAnchor {
		t.Fatalf("anchored context = %+v", res.Messages)
	}
	if res.Messages[0].Content != "索引顺序锚点" {
		t.Fatalf("anchor content = %q; anchor query must ORDER BY sort_seq (cached epochSort), not create_time",
			res.Messages[0].Content)
	}
	entry := cachedShardEntry(t, svc, plainPath)
	if entry == nil {
		t.Fatal("context read did not cache message_4.db")
	}
	tm := entry.tableMetaFor(ctx, table)
	if !tm.epochSort {
		t.Fatal("cached table meta epochSort = false for epoch-ms sort_seq table")
	}

	// Verify the query shape actually eliminates the temp B-tree for ORDER BY.
	planDB, err := openReadOnly(plainPath)
	if err != nil {
		t.Fatalf("open plan db: %v", err)
	}
	defer planDB.Close()
	queryPlan := func(orderClause string) string {
		t.Helper()
		rows, err := planDB.QueryContext(ctx,
			fmt.Sprintf(`EXPLAIN QUERY PLAN SELECT sort_seq, create_time FROM "%s" WHERE sort_seq = ? ORDER BY %s LIMIT 1`,
				table, orderClause), seq)
		if err != nil {
			t.Fatalf("explain query plan: %v", err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatalf("scan query plan: %v", err)
			}
			details = append(details, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate query plan: %v", err)
		}
		return strings.Join(details, " | ")
	}
	sortPlan := queryPlan("sort_seq ASC")
	if strings.Contains(strings.ToUpper(sortPlan), "TEMP B-TREE") {
		t.Fatalf("ORDER BY sort_seq plan still uses temp B-tree: %s", sortPlan)
	}
	timePlan := queryPlan("create_time ASC, sort_seq ASC")
	if !strings.Contains(strings.ToUpper(timePlan), "TEMP B-TREE") {
		t.Fatalf("expected ORDER BY create_time plan to need temp B-tree, got: %s", timePlan)
	}
}

func TestDecryptInstallCleansStaleWALSHMAndInvalidatesShardCache(t *testing.T) {
	const base = int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 10}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base + 10, Type: 1, Content: "解密清理测试消息"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("initial decrypt: %+v %v", report, err)
	}
	plainPath := filepath.Join(decRoot, acc.Wxid, "message", "message_4.db")
	sourcePath := filepath.Join(acc.DBStorageDir, "message", "message_4.db")
	const rel = "message/message_4.db"
	r := svc.NewReader(acc.Wxid)

	readAndCapture := func() (*cachedShard, *sql.DB) {
		t.Helper()
		msgs, err := r.GetMessages(ctx, testFriend, MessageQuery{})
		if err != nil || len(msgs) != 1 {
			t.Fatalf("GetMessages = %+v %v", msgs, err)
		}
		entry := cachedShardEntry(t, svc, plainPath)
		if entry == nil {
			t.Fatal("expected cached shard after read")
		}
		return entry, entry.db
	}
	createStaleSidecars := func() {
		t.Helper()
		for _, side := range []string{"-wal", "-shm"} {
			if err := os.WriteFile(plainPath+side, []byte("stale-"+side), 0o600); err != nil {
				t.Fatalf("write stale %s: %v", side, err)
			}
		}
	}
	assertStaleSidecarsGone := func(stage string) {
		t.Helper()
		for _, side := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(plainPath + side); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: stale %s still present (err=%v)", stage, side, err)
			}
		}
	}

	// Normal atomic-rename decrypt install.
	oldEntry, oldDB := readAndCapture()
	createStaleSidecars()
	report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{
		Force: true,
		Only:  []string{rel},
	})
	if err != nil || !report.OK || len(report.Decrypted) != 1 || report.Decrypted[0] != rel {
		t.Fatalf("force decrypt: %+v %v", report, err)
	}
	assertStaleSidecarsGone("rename install")
	if cachedShardEntry(t, svc, plainPath) != nil {
		t.Fatal("cached shard survived atomic plaintext install")
	}
	svc.shardCache.mu.Lock()
	oldEvicted, oldClosed := oldEntry.evicted, oldEntry.dbClosed
	svc.shardCache.mu.Unlock()
	if !oldEvicted || !oldClosed {
		t.Fatalf("old shard entry state: evicted=%v dbClosed=%v", oldEvicted, oldClosed)
	}
	if err := oldDB.PingContext(ctx); err == nil {
		t.Fatal("old cached shard db not closed after decrypt install")
	}

	// Plaintext-copy branch: replace the encrypted source with a plaintext DB.
	newEntry, newDB := readAndCapture()
	createStaleSidecars()
	plainBytes, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatalf("read plaintext db: %v", err)
	}
	if err := os.WriteFile(sourcePath, plainBytes, 0o600); err != nil {
		t.Fatalf("replace source with plaintext db: %v", err)
	}
	report2, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{
		Force: true,
		Only:  []string{rel},
	})
	if err != nil || !report2.OK || len(report2.Decrypted) != 1 || report2.Decrypted[0] != rel {
		t.Fatalf("plaintext-copy decrypt: %+v %v", report2, err)
	}
	assertStaleSidecarsGone("plaintext-copy install")
	if cachedShardEntry(t, svc, plainPath) != nil {
		t.Fatal("cached shard survived plaintext-copy install")
	}
	svc.shardCache.mu.Lock()
	newEvicted, newClosed := newEntry.evicted, newEntry.dbClosed
	svc.shardCache.mu.Unlock()
	if !newEvicted || !newClosed {
		t.Fatalf("shard entry state after plaintext copy: evicted=%v dbClosed=%v", newEvicted, newClosed)
	}
	if err := newDB.PingContext(ctx); err == nil {
		t.Fatal("cached shard db not closed after plaintext-copy install")
	}
	// Subsequent read still serves the freshly installed plaintext DB.
	readAndCapture()
	if cachedShardEntry(t, svc, plainPath) == nil {
		t.Fatal("fresh cached shard missing after post-install read")
	}
}

func TestStandaloneNewReaderWorksWithoutShardCache(t *testing.T) {
	const base = int64(1798020000)
	opts := testutil.SyntheticAccountOptions{
		Contacts: []testutil.Contact{{Username: testFriend, Remark: "小明"}},
		Sessions: []testutil.SessionRow{{Username: testFriend, LastTimestamp: base + 20}},
		Messages: []testutil.MessageRow{
			{Talker: testFriend, Seq: 1, Time: base + 10, Type: 1, Content: "独立读者消息一"},
			{Talker: testFriend, Seq: 2, Time: base + 20, Type: 1, Content: "独立读者消息二"},
		},
		Shard: 4,
	}
	acc := buildAccount(t, opts)
	svc, decRoot, _ := newTestService(t, acc, acc.Keys, nil)
	t.Cleanup(func() { _ = svc.Close() })
	ctx := context.Background()
	if report, err := svc.DecryptAccount(ctx, acc.Wxid, DecryptOptions{}); err != nil || !report.OK {
		t.Fatalf("decrypt: %+v %v", report, err)
	}
	r := NewReader(filepath.Join(decRoot, acc.Wxid))
	r.SelfWxid = acc.Wxid
	if r.shardCache != nil {
		t.Fatal("standalone NewReader unexpectedly has a service shard cache")
	}
	msgs, err := r.GetMessages(ctx, testFriend, MessageQuery{StartTime: base})
	if err != nil || len(msgs) != 2 {
		t.Fatalf("standalone GetMessages = %+v %v", msgs, err)
	}
	res, err := r.GetContextAround(ctx, testFriend, 2, 0, 1, 0)
	if err != nil || len(res.Messages) != 2 || !res.Messages[1].IsAnchor {
		t.Fatalf("standalone GetContextAround = %+v %v", res, err)
	}
	hits, err := r.SearchMessages(ctx, ChatSearchQuery{
		Q: "独立读者", Talkers: []string{testFriend}, Limit: 10,
	})
	if err != nil || hits.TotalMatched != 2 {
		t.Fatalf("standalone SearchMessages = %+v %v", hits, err)
	}
}
