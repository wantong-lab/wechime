package wechat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// shardTableMeta is the lazily-loaded per-table schema metadata cached for one
// message shard file version.
type shardTableMeta struct {
	hasRealSender bool
	hasPackedInfo bool
	epochSort     bool
}

// cachedShard is one read-only message_<N>.db connection plus metadata loaded
// once per (path, size, mtimeNS) file version. Immutable fields are written
// before publication and never mutated. Per-table metadata is cached lazily
// under tableMu. Refcount bookkeeping is guarded by the owning shardCache.mu.
type cachedShard struct {
	path      string
	size      int64
	mtimeNS   int64
	db        *sql.DB
	startTime int64
	msgTables map[string]bool
	idMap     map[int64]string

	tableMu   sync.RWMutex
	tableMeta map[string]shardTableMeta

	// Guarded by shardCache.mu.
	refs     int
	evicted  bool
	dbClosed bool
}

// tableMetaFor returns the cached (or lazily loaded) metadata for table. Values
// are only cached when the load completed without context cancellation so a
// canceled request never poisons the cache.
func (sh *cachedShard) tableMetaFor(ctx context.Context, table string) shardTableMeta {
	if sh == nil || sh.db == nil || !msgTableNameRe.MatchString(table) {
		return shardTableMeta{}
	}
	sh.tableMu.RLock()
	tm, ok := sh.tableMeta[table]
	sh.tableMu.RUnlock()
	if ok {
		return tm
	}
	if ctx.Err() != nil {
		return shardTableMeta{}
	}
	loaded := shardTableMeta{
		hasRealSender: hasColumn(ctx, sh.db, table, "real_sender_id"),
		hasPackedInfo: hasColumn(ctx, sh.db, table, "packed_info_data"),
		epochSort:     usesEpochMillisSortSeq(ctx, sh.db, table),
	}
	if ctx.Err() != nil {
		return shardTableMeta{}
	}
	sh.tableMu.Lock()
	if existing, found := sh.tableMeta[table]; found {
		sh.tableMu.Unlock()
		return existing
	}
	if sh.tableMeta == nil {
		sh.tableMeta = make(map[string]shardTableMeta)
	}
	sh.tableMeta[table] = loaded
	sh.tableMu.Unlock()
	return loaded
}

// shardSQLMeta builds the preloaded query metadata for a cached shard table so
// queryMessagesSQLWithMeta skips sqlite_master, PRAGMA table_info and Name2Id
// reloads for every query.
func shardSQLMeta(sh *cachedShard, tm shardTableMeta, orderBySortSeq bool) messageSQLMeta {
	var idMap map[int64]string
	if sh != nil {
		idMap = sh.idMap
	}
	return messageSQLMeta{
		skipTableCheck: true,
		idMap:          idMap,
		idMapLoaded:    true,
		orderBySortSeq: orderBySortSeq,
		hasRealSender:  tm.hasRealSender,
		hasPackedInfo:  tm.hasPackedInfo,
		columnsLoaded:  true,
	}
}

type shardLease struct {
	cache      *shardCache
	shard      *cachedShard
	standalone bool
}

func (l *shardLease) release() {
	if l == nil || l.shard == nil {
		return
	}
	sh, cache, standalone := l.shard, l.cache, l.standalone
	l.shard = nil
	l.cache = nil
	l.standalone = false
	if cache != nil {
		cache.release(sh)
		return
	}
	if standalone && sh.db != nil {
		_ = sh.db.Close()
	}
}

// shardCache is a Service-level, ref-counted read cache of read-only
// message_<N>.db shard handles keyed by absolute path and validated by
// (size, mtimeNS). Entries are only closed once no in-flight query holds a
// reference, and db.Close always runs outside the cache mutex.
type shardCache struct {
	mu      sync.Mutex
	entries map[string]*cachedShard
	closed  bool
}

func newShardCache() *shardCache {
	return &shardCache{entries: make(map[string]*cachedShard)}
}

// evictLocked removes path from the cache and returns the *sql.DB to close
// outside the lock when no borrower holds a reference. Callers hold c.mu.
func (c *shardCache) evictLocked(path string) *sql.DB {
	sh := c.entries[path]
	if sh == nil {
		return nil
	}
	delete(c.entries, path)
	sh.evicted = true
	if sh.refs == 0 && !sh.dbClosed {
		sh.dbClosed = true
		return sh.db
	}
	return nil
}

// invalidate drops any cached shard for path immediately. In-flight borrowers
// keep a usable handle until release closes it.
func (c *shardCache) invalidate(path string) {
	if c == nil || path == "" {
		return
	}
	abs := absShardPath(path)
	c.mu.Lock()
	db := c.evictLocked(abs)
	c.mu.Unlock()
	if db != nil {
		_ = db.Close()
	}
}

// release drops one borrower reference and closes the handle once the entry
// was evicted (or cache closed) and no other query holds a reference.
func (c *shardCache) release(sh *cachedShard) {
	if c == nil || sh == nil {
		return
	}
	c.mu.Lock()
	if sh.refs <= 0 {
		c.mu.Unlock()
		return
	}
	sh.refs--
	var toClose *sql.DB
	if sh.refs == 0 && sh.evicted && !sh.dbClosed {
		sh.dbClosed = true
		toClose = sh.db
	}
	c.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
}

// close marks the cache closed, drops every entry and closes all idle handles.
// In-flight borrowers keep their handle until release; new acquisitions fall
// back to uncached temporary handles and never gain cache residency.
func (c *shardCache) close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	var toClose []*sql.DB
	for path := range c.entries {
		if db := c.evictLocked(path); db != nil {
			toClose = append(toClose, db)
		}
	}
	c.mu.Unlock()
	var firstErr error
	for _, db := range toClose {
		if err := db.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func absShardPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

func loadShardStartTime(ctx context.Context, db *sql.DB) int64 {
	if db == nil {
		return 0
	}
	var raw any
	if err := db.QueryRowContext(ctx, "SELECT timestamp FROM TimeStamp LIMIT 1").Scan(&raw); err != nil {
		return 0
	}
	ts := asInt64(raw)
	if ts < 0 {
		return 0
	}
	return ts
}

// openCachedShard opens path read-only and preloads the immutable per-version
// metadata once: TimeStamp startTime, Msg_ table names and Name2Id map.
func openCachedShard(ctx context.Context, path string, size, mtimeNS int64) (*cachedShard, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = db.Close()
		}
	}()
	startTime := loadShardStartTime(ctx, db)
	msgTables, err := loadMessageTableNames(ctx, db)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	idMap := loadName2Id(ctx, db)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ok = true
	return &cachedShard{
		path:      path,
		size:      size,
		mtimeNS:   mtimeNS,
		db:        db,
		startTime: startTime,
		msgTables: msgTables,
		idMap:     idMap,
		tableMeta: make(map[string]shardTableMeta),
	}, nil
}

func openStandaloneShardLease(ctx context.Context, path string, size, mtimeNS int64) (*shardLease, error) {
	sh, err := openCachedShard(ctx, path, size, mtimeNS)
	if err != nil {
		return nil, err
	}
	return &shardLease{shard: sh, standalone: true}, nil
}

// acquire returns a borrowed shard handle for path, opening and preloading a
// new read-only handle on a (path, size, mtimeNS) cache miss. Opening and
// metadata preload happen outside c.mu so slow I/O on one shard never blocks
// other shards. Missing/unreadable files are never cached.
func (c *shardCache) acquire(ctx context.Context, path string) (*shardLease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	abs := absShardPath(path)
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fi, err := os.Stat(abs)
		if err != nil {
			c.invalidate(abs)
			if errors.Is(err, os.ErrNotExist) {
				return nil, ErrNotDecrypted
			}
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			c.invalidate(abs)
			return nil, fmt.Errorf("not a regular file: %s", filepath.Base(abs))
		}
		size := fi.Size()
		mtimeNS := fi.ModTime().UnixNano()

		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return openStandaloneShardLease(ctx, abs, size, mtimeNS)
		}
		if c.entries == nil {
			c.entries = make(map[string]*cachedShard)
		}
		if existing := c.entries[abs]; existing != nil {
			if existing.size == size && existing.mtimeNS == mtimeNS {
				existing.refs++
				c.mu.Unlock()
				return &shardLease{cache: c, shard: existing}, nil
			}
			staleDB := c.evictLocked(abs)
			c.mu.Unlock()
			if staleDB != nil {
				_ = staleDB.Close()
			}
		} else {
			c.mu.Unlock()
		}

		// Slow I/O (open + TimeStamp/sqlite_master/Name2Id) runs unlocked.
		sh, err := openCachedShard(ctx, abs, size, mtimeNS)
		if err != nil {
			return nil, err
		}

		// Verify the file did not change while metadata was loading; publish
		// only metadata that matches the current file version.
		cur, statErr := os.Stat(abs)
		if statErr != nil {
			_ = sh.db.Close()
			c.invalidate(abs)
			if errors.Is(statErr, os.ErrNotExist) {
				return nil, ErrNotDecrypted
			}
			return nil, statErr
		}
		if !cur.Mode().IsRegular() {
			_ = sh.db.Close()
			c.invalidate(abs)
			return nil, fmt.Errorf("not a regular file: %s", filepath.Base(abs))
		}
		if cur.Size() != size || cur.ModTime().UnixNano() != mtimeNS {
			_ = sh.db.Close()
			continue
		}

		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return &shardLease{shard: sh, standalone: true}, nil
		}
		if existing := c.entries[abs]; existing != nil {
			if existing.size == size && existing.mtimeNS == mtimeNS {
				// Double-check dedup: another goroutine published this version.
				existing.refs++
				c.mu.Unlock()
				_ = sh.db.Close()
				return &shardLease{cache: c, shard: existing}, nil
			}
			// A different (older or newer) version is cached; drop it.
			staleDB := c.evictLocked(abs)
			c.mu.Unlock()
			_ = sh.db.Close()
			if staleDB != nil {
				_ = staleDB.Close()
			}
			continue
		}
		if c.entries == nil {
			c.entries = make(map[string]*cachedShard)
		}
		sh.refs = 1
		c.entries[abs] = sh
		c.mu.Unlock()
		return &shardLease{cache: c, shard: sh}, nil
	}
	// File kept changing under us; serve one uncached consistent snapshot.
	fi, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotDecrypted
		}
		return nil, err
	}
	return openStandaloneShardLease(ctx, abs, fi.Size(), fi.ModTime().UnixNano())
}

// borrowShard returns a ref-counted shard handle for one read-only message DB.
// Readers created by Service.NewReader share the Service-level cache; standalone
// NewReader readers (nil cache) get a temporary handle closed on release.
func (r *Reader) borrowShard(ctx context.Context, path string) (*shardLease, error) {
	if r != nil && r.shardCache != nil {
		return r.shardCache.acquire(ctx, path)
	}
	abs := absShardPath(path)
	fi, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotDecrypted
		}
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", filepath.Base(abs))
	}
	return openStandaloneShardLease(ctx, abs, fi.Size(), fi.ModTime().UnixNano())
}

// Close closes all idle cached shard handles and prevents new cache residency.
// In-flight queries keep their handles until released.
func (s *Service) Close() error {
	if s == nil || s.shardCache == nil {
		return nil
	}
	return s.shardCache.close()
}

// invalidateShard drops any cached shard handle for path (for example after a
// freshly decrypted plaintext database is atomically installed).
func (s *Service) invalidateShard(path string) {
	if s == nil || s.shardCache == nil || path == "" {
		return
	}
	s.shardCache.invalidate(path)
}
