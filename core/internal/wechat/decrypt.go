package wechat

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"wx-todo-studio/core/internal/config"
)

// DecryptState is the incremental decryption cache record for one database.
// Both the encrypted DB and its -wal file size/mtime are tracked so
// uncheckpointed WAL activity triggers re-decryption.
type DecryptState struct {
	Account    string `json:"account"`
	RelPath    string `json:"rel_path"`
	DBSize     int64  `json:"db_size"`
	DBMtimeNS  int64  `json:"db_mtime_ns"`
	WALSize    int64  `json:"wal_size"`
	WALMtimeNS int64  `json:"wal_mtime_ns"`
	PlainPath  string `json:"plain_path"`
	PlainSize  int64  `json:"plain_size"`
	Mode       string `json:"mode"`
	UpdatedAt  int64  `json:"updated_at"`
}

// DecryptStateStore persists decryption cache state (SQLite app.db in production).
type DecryptStateStore interface {
	// GetDecryptState returns (nil, nil) when no record exists.
	GetDecryptState(ctx context.Context, account, rel string) (*DecryptState, error)
	UpsertDecryptState(ctx context.Context, st DecryptState) error
}

// decryptStateDeleter optionally removes a stale decrypt-state row after a
// truncated replay so the next sync retries cleanly.
type decryptStateDeleter interface {
	DeleteDecryptState(ctx context.Context, account, rel string) error
}

// KeyProvider resolves per-database WeChat raw keys for an account.
// secrets.Store satisfies this interface.
type KeyProvider interface {
	GetWeChatKeys(ctx context.Context, wxid string) (map[string]string, error)
}

// DecryptOptions configures one DecryptAccount run.
type DecryptOptions struct {
	Wxid    string
	Force   bool
	Keys    map[string]string // explicit per-db key overrides (tests/tools)
	Only    []string          // optional subset of core relative DB paths
	Workers int               // page decrypt worker override (0 = NumCPU)
}

// DBResult reports one database's outcome without any key material.
type DBResult struct {
	Rel       string `json:"rel"`
	Status    string `json:"status"` // decrypted | skipped | failed
	Bytes     int64  `json:"bytes,omitempty"`
	Pages     int64  `json:"pages,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms,omitempty"`
	Workers   int    `json:"workers,omitempty"`
	WALFrames int    `json:"wal_frames,omitempty"`
	WALNote   string `json:"wal_note,omitempty"`
	Error     string `json:"error,omitempty"`
}

// DBFailure is a failed database entry in a decrypt report.
type DBFailure struct {
	DB    string `json:"db"`
	Error string `json:"error"`
}

// DecryptReport summarizes an account decryption run. It never contains raw keys.
type DecryptReport struct {
	OK              bool        `json:"ok"`
	Account         string      `json:"account"`
	Decrypted       []string    `json:"decrypted"`
	Skipped         []string    `json:"skipped"`
	Failed          []DBFailure `json:"failed"`
	Results         []DBResult  `json:"results,omitempty"`
	TotalPlainBytes int64       `json:"total_plain_bytes"`
	TotalPlainMB    float64     `json:"total_plain_mb"`
	ElapsedMS       int64       `json:"elapsed_ms"`
	Message         string      `json:"message"`
}

// ServiceOptions configures the read-only WeChat service.
type ServiceOptions struct {
	WeChatRoot    string
	DecryptedRoot string
	SnapshotRoot  string
	State         DecryptStateStore
	Keys          KeyProvider
	Workers       int
	// Page1Retries is the number of retries after a transient page-1 failure.
	// Negative disables retries; zero uses the default (2).
	Page1Retries int
	RetryBackoff time.Duration
	Now          func() time.Time
}

// Service owns read-only discovery, decryption and readers for WeChat accounts.
type Service struct {
	wechatRoot    string
	decryptedRoot string
	snapshotRoot  string
	state         DecryptStateStore
	keys          KeyProvider
	workers       int
	page1Retries  int
	retryBackoff  time.Duration
	now           func() time.Time

	// decryptSem serializes snapshot/decrypt operations while remaining
	// cancellable through context (a waiter can abort if shutdown cancels ctx).
	decryptSem chan struct{}

	xorMu    sync.Mutex
	xorCache map[string]byte

	// autoKeyNeg caches failed transparent V2 image key derivations per account
	// so repeated reads during the cooldown do not re-walk msg/attach.
	autoKeyNegMu sync.Mutex
	autoKeyNeg   map[string]time.Time
	autoKeyNow   func() time.Time
	autoDeriveFn func(string, *Account) (*OfflineImageKeyResult, error)

	// contactCache holds immutable contact.db snapshots keyed by decrypted
	// account root and validated against contact.db (size, mtimeNS). Readers
	// share the maps read-only, avoiding a full contact.db reload per request.
	contactCacheMu  sync.RWMutex
	contactCache    map[string]*contactCacheSnapshot
	contactInflight map[string]*contactLoadCall
	contactWarming  map[string]struct{}
	// contactLoader loads one contact.db snapshot; tests may substitute a
	// blocking loader to exercise singleflight/non-blocking behaviour.
	contactLoader func(ctx context.Context, root string) (contactCache, bool)

	// shardCache holds ref-counted read-only message_<N>.db handles keyed by
	// absolute path and validated by (size, mtimeNS). Readers created by
	// NewReader share it; Service.Close closes idle handles on shutdown.
	shardCache *shardCache
}

// NewService constructs a Service, defaulting paths from WX_TODO_HOME.
func NewService(opts ServiceOptions) *Service {
	if opts.WeChatRoot == "" {
		opts.WeChatRoot = DefaultAccountsRoot()
	}
	if opts.DecryptedRoot == "" || opts.SnapshotRoot == "" {
		home, err := config.ResolveHome("")
		if err == nil {
			if opts.DecryptedRoot == "" {
				opts.DecryptedRoot = home.DecryptedDir
			}
			if opts.SnapshotRoot == "" {
				opts.SnapshotRoot = home.SnapshotRoot
			}
		}
	}
	retries := opts.Page1Retries
	if retries == 0 {
		retries = 2
	} else if retries < 0 {
		retries = 0
	}
	backoff := opts.RetryBackoff
	if backoff <= 0 {
		backoff = 150 * time.Millisecond
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		wechatRoot:      opts.WeChatRoot,
		decryptedRoot:   opts.DecryptedRoot,
		snapshotRoot:    opts.SnapshotRoot,
		state:           opts.State,
		keys:            opts.Keys,
		workers:         opts.Workers,
		page1Retries:    retries,
		retryBackoff:    backoff,
		now:             nowFn,
		decryptSem:      make(chan struct{}, 1),
		autoKeyNow:      nowFn,
		autoDeriveFn:    DeriveV2ImageKeyOffline,
		contactCache:    make(map[string]*contactCacheSnapshot),
		contactInflight: make(map[string]*contactLoadCall),
		contactWarming:  make(map[string]struct{}),
		contactLoader:   loadContactCache,
		shardCache:      newShardCache(),
	}
}

// WeChatRoot returns the configured xwechat_files root.
func (s *Service) WeChatRoot() string { return s.wechatRoot }

// DecryptedRoot returns the decrypted plaintext root.
func (s *Service) DecryptedRoot() string { return s.decryptedRoot }

// Accounts discovers accounts under the configured root.
func (s *Service) Accounts() ([]Account, error) {
	return s.AccountsContext(context.Background())
}

// AccountsContext discovers accounts under the configured root with ctx.
func (s *Service) AccountsContext(ctx context.Context) ([]Account, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil {
		return []Account{}, nil
	}
	return DiscoverAccountsContext(ctx, s.wechatRoot)
}

// ResolveAccount returns the requested account (or the largest when empty).
func (s *Service) ResolveAccount(wxid string) (*Account, error) {
	return s.ResolveAccountContext(context.Background(), wxid)
}

// ResolveAccountContext resolves an account while honoring ctx cancellation.
// An already-cancelled ctx always returns ctx.Err() rather than ErrNoAccounts.
func (s *Service) ResolveAccountContext(ctx context.Context, wxid string) (*Account, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil {
		return nil, ErrNoAccounts
	}
	return PickAccountContext(ctx, s.wechatRoot, wxid)
}

// NewReader returns a reader rooted at the account's decrypted directory,
// attaching the Service-level contact.db snapshot when its (size, mtime)
// signature matches the cached copy.
func (s *Service) NewReader(wxid string) *Reader {
	r := &Reader{
		Root:       filepath.Join(s.decryptedRoot, wxid),
		SelfWxid:   wxid,
		shardCache: s.shardCache,
	}
	s.attachContactCache(r)
	return r
}

// finalizePlainInstall cleans up stale SQLite sidecars left by the previous
// file version and invalidates any cached shard handle so the freshly
// installed plaintext file (and any old inode FD) is picked up immediately.
func (s *Service) finalizePlainInstall(plainPath string) {
	if s == nil || strings.TrimSpace(plainPath) == "" {
		return
	}
	_ = os.Remove(plainPath + "-wal")
	_ = os.Remove(plainPath + "-shm")
	s.invalidateShard(plainPath)
}

// ReaderFor resolves wxid (or primary account when empty) and returns its reader.
func (s *Service) ReaderFor(wxid string) (*Reader, *Account, error) {
	return s.ReaderForContext(context.Background(), wxid)
}

// ReaderForContext is ReaderFor with cancellation-aware account resolution.
func (s *Service) ReaderForContext(ctx context.Context, wxid string) (*Reader, *Account, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	acc, err := s.ResolveAccountContext(ctx, wxid)
	if err != nil {
		return nil, nil, err
	}
	return s.NewReader(acc.Wxid), acc, nil
}

// ListSessions lists sessions for the resolved account.
func (s *Service) ListSessions(ctx context.Context, wxid string) ([]Session, error) {
	r, _, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	return r.ListSessions(ctx)
}

// GetMessages reads messages for a talker in the resolved account.
func (s *Service) GetMessages(ctx context.Context, wxid, talker string, q MessageQuery) ([]Message, error) {
	r, _, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	return r.GetMessages(ctx, talker, q)
}

// HasMessages reports whether talker has at least one message matching q in
// the resolved account without decoding message payloads.
func (s *Service) HasMessages(ctx context.Context, wxid, talker string, q MessageQuery) (bool, error) {
	r, _, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return false, err
	}
	return r.HasMessages(ctx, talker, q)
}

// GetMessagesBeforeWatermark reads read-only pre-watermark context messages
// for a talker in the resolved account.
func (s *Service) GetMessagesBeforeWatermark(ctx context.Context, wxid, talker string, wmTS, wmSeq, minTS int64, limit int) ([]Message, error) {
	r, _, err := s.ReaderForContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	return r.GetMessagesBeforeWatermark(ctx, talker, wmTS, wmSeq, minTS, limit)
}

// DecryptAccount snapshots and decrypts the core databases of an account.
// wxid empty selects the primary (largest) account. opts.Wxid is used when
// the wxid argument is empty.
func (s *Service) DecryptAccount(ctx context.Context, wxid string, opts DecryptOptions) (*DecryptReport, error) {
	t0 := s.now()
	if wxid == "" {
		wxid = opts.Wxid
	}
	acc, err := s.ResolveAccountContext(ctx, wxid)
	if err != nil {
		return nil, err
	}
	report := &DecryptReport{
		Account:   acc.Wxid,
		Decrypted: []string{},
		Skipped:   []string{},
		Failed:    []DBFailure{},
	}

	select {
	case s.decryptSem <- struct{}{}:
		defer func() { <-s.decryptSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.cleanupStaleSnapshots()
	s.cleanupStaleTempFiles(filepath.Join(s.decryptedRoot, acc.Wxid))

	keys := opts.Keys
	if keys == nil && s.keys != nil {
		keys, err = s.keys.GetWeChatKeys(ctx, acc.Wxid)
		if err != nil {
			return nil, fmt.Errorf("wechat: load account keys: %w", err)
		}
	}
	if keys == nil {
		keys = map[string]string{}
	}
	normKeys := make(map[string]string, len(keys))
	for rel, kh := range keys {
		normKeys[normalizeRel(rel)] = kh
	}
	crossKeys := uniqueKeyCandidates(normKeys)

	allDBs, err := ListCoreDBsContext(ctx, acc.DBStorageDir)
	if err != nil {
		return nil, err
	}
	dbs := filterDBs(allDBs, opts.Only)
	if len(dbs) == 0 {
		report.ElapsedMS = s.now().Sub(t0).Milliseconds()
		report.Message = "no core WeChat databases found for account"
		return report, nil
	}
	if err := os.MkdirAll(s.snapshotRoot, 0o700); err != nil {
		return nil, fmt.Errorf("wechat: create snapshot root: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(s.decryptedRoot, acc.Wxid), 0o700); err != nil {
		return nil, fmt.Errorf("wechat: create decrypted root: %w", err)
	}

	for _, db := range dbs {
		if err := ctx.Err(); err != nil {
			report.Failed = append(report.Failed, DBFailure{DB: db.Rel, Error: ctx.Err().Error()})
			break
		}
		res, plainSize, failure := s.decryptOne(ctx, acc, db, normKeys[db.Rel], crossKeys, opts.Force, opts.Workers)
		report.Results = append(report.Results, res)
		switch res.Status {
		case "decrypted":
			report.Decrypted = append(report.Decrypted, db.Rel)
			report.TotalPlainBytes += plainSize
		case "skipped":
			report.Skipped = append(report.Skipped, db.Rel)
			report.TotalPlainBytes += plainSize
		default:
			report.Failed = append(report.Failed, DBFailure{DB: db.Rel, Error: failure})
		}
	}
	report.TotalPlainMB = float64(report.TotalPlainBytes) / (1024 * 1024)
	report.ElapsedMS = s.now().Sub(t0).Milliseconds()
	report.OK = len(report.Failed) == 0
	if report.OK {
		// Refresh the immutable contact snapshot so API projections are hot
		// immediately after a decrypt without blocking this call.
		s.TriggerContactWarm(acc.Wxid)
	} else {
		for _, rel := range report.Decrypted {
			if rel == "contact/contact.db" {
				s.TriggerContactWarm(acc.Wxid)
				break
			}
		}
	}
	report.Message = fmt.Sprintf(
		"%s: decrypted %d, reused %d, failed %d",
		acc.Wxid, len(report.Decrypted), len(report.Skipped), len(report.Failed),
	)
	return report, nil
}

func normalizeRel(rel string) string {
	r := filepath.ToSlash(trimRel(rel))
	return r
}

// uniqueKeyCandidates returns deterministic, deduplicated normalized key hex
// candidates from an account key map for cross-DB key reuse (for example when
// WeChat 4.2.x rolls a new message_<N>.db shard without its own stored key).
func uniqueKeyCandidates(normKeys map[string]string) []string {
	rels := make([]string, 0, len(normKeys))
	for rel := range normKeys {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	seen := make(map[string]struct{}, len(rels))
	out := make([]string, 0, len(rels))
	for _, rel := range rels {
		raw := strings.TrimSpace(normKeys[rel])
		if raw == "" {
			continue
		}
		parsed, err := ParseRawKey(raw)
		if err != nil {
			continue
		}
		norm := hex.EncodeToString(parsed)
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

func trimRel(rel string) string {
	for len(rel) > 2 && rel[0] == '.' && (rel[1] == '/' || rel[1] == '\\') {
		rel = rel[2:]
	}
	return rel
}

func filterDBs(dbs []DBFile, only []string) []DBFile {
	if len(only) == 0 {
		return dbs
	}
	allow := make(map[string]struct{}, len(only))
	for _, rel := range only {
		allow[normalizeRel(rel)] = struct{}{}
	}
	out := make([]DBFile, 0, len(dbs))
	for _, db := range dbs {
		if _, ok := allow[db.Rel]; ok {
			out = append(out, db)
		}
	}
	return out
}

type fileSignature struct {
	Size    int64
	MtimeNS int64
}

type sourceSignature struct {
	DB  fileSignature
	WAL fileSignature
}

func statSignature(dbPath string) (sourceSignature, error) {
	var sig sourceSignature
	di, err := os.Stat(dbPath)
	if err != nil {
		return sig, err
	}
	sig.DB = fileSignature{Size: di.Size(), MtimeNS: di.ModTime().UnixNano()}
	if wi, err := os.Stat(dbPath + "-wal"); err == nil && wi.Mode().IsRegular() {
		sig.WAL = fileSignature{Size: wi.Size(), MtimeNS: wi.ModTime().UnixNano()}
	}
	return sig, nil
}

func (s *Service) decryptOne(ctx context.Context, acc *Account, db DBFile, keyHex string, crossKeys []string, force bool, workers int) (DBResult, int64, string) {
	t0 := s.now()
	res := DBResult{Rel: db.Rel}
	plainPath := filepath.Join(s.decryptedRoot, acc.Wxid, filepath.FromSlash(db.Rel))

	sig, err := statSignature(db.Path)
	if err != nil {
		res.Status = "failed"
		res.Error = sanitizeErr(err)
		return res, 0, res.Error
	}

	// Incremental reuse: signature of both .db and -wal plus an intact plaintext copy.
	if !force && s.state != nil {
		cached, err := s.state.GetDecryptState(ctx, acc.Wxid, db.Rel)
		if err != nil {
			res.Status = "failed"
			res.Error = "read decrypt state: " + sanitizeErr(err)
			return res, 0, res.Error
		}
		if cached != nil && cached.Mode != "truncated" &&
			cached.DBSize == sig.DB.Size && cached.DBMtimeNS == sig.DB.MtimeNS &&
			cached.WALSize == sig.WAL.Size && cached.WALMtimeNS == sig.WAL.MtimeNS {
			if pi, statErr := os.Stat(plainPath); statErr == nil && pi.Mode().IsRegular() && pi.Size() > 0 && pi.Size() == cached.PlainSize {
				res.Status = "skipped"
				res.Bytes = pi.Size()
				return res, pi.Size(), ""
			}
		}
	}

	var rawKey []byte
	if strings.TrimSpace(keyHex) == "" {
		if len(crossKeys) == 0 {
			res.Status = "failed"
			res.Error = "no key configured for " + db.Rel
			return res, 0, res.Error
		}
		// rawKey stays nil: decryptAttempt resolves a reusable key from the
		// private snapshot page 1 before decrypting.
	} else {
		var parseErr error
		rawKey, parseErr = ParseRawKey(keyHex)
		if parseErr != nil {
			res.Status = "failed"
			res.Error = "invalid key format for " + db.Rel
			return res, 0, res.Error
		}
	}

	if err := os.MkdirAll(filepath.Dir(plainPath), 0o700); err != nil {
		res.Status = "failed"
		res.Error = "create plaintext directory: " + sanitizeErr(err)
		return res, 0, res.Error
	}

	attempts := 1 + s.page1Retries
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		attemptRes, plainSize, err := s.decryptAttempt(ctx, acc, db, plainPath, rawKey, crossKeys, sig, workers)
		if err == nil {
			attemptRes.ElapsedMS = s.now().Sub(t0).Milliseconds()
			return attemptRes, plainSize, ""
		}
		res = attemptRes
		lastErr = err
		if errors.Is(err, errNoReusableKey) {
			break
		}
		if !retryableDecryptError(err) || attempt == attempts-1 {
			break
		}
		// Re-stat so a retry snapshots the freshest stable view.
		if newSig, statErr := statSignature(db.Path); statErr == nil {
			sig = newSig
		}
		timer := time.NewTimer(s.retryBackoff * time.Duration(attempt+1))
		select {
		case <-ctx.Done():
			timer.Stop()
			lastErr = ctx.Err()
			attempt = attempts
		case <-timer.C:
		}
	}
	res.Status = "failed"
	if errors.Is(lastErr, errNoReusableKey) {
		res.Error = "no key configured for " + db.Rel
	} else {
		res.Error = sanitizeErr(lastErr)
	}
	res.ElapsedMS = s.now().Sub(t0).Milliseconds()
	return res, 0, res.Error
}

func retryableDecryptError(err error) bool {
	return errors.Is(err, ErrPage1MAC) || errors.Is(err, ErrPage1Header) ||
		errors.Is(err, ErrTruncatedDB) || errors.Is(err, ErrPageSize)
}

// cleanupStaleSnapshots removes snapshot directories left behind by an abrupt
// crash (SIGKILL/OOM). Called under decryptSem so no live snapshot is active.
func (s *Service) cleanupStaleSnapshots() {
	if strings.TrimSpace(s.snapshotRoot) == "" {
		return
	}
	entries, err := os.ReadDir(s.snapshotRoot)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if !ent.IsDir() || !strings.HasPrefix(ent.Name(), "snap-") {
			continue
		}
		cleanupSnapshotDir(filepath.Join(s.snapshotRoot, ent.Name()))
	}
}

// cleanupStaleTempFiles removes leftover .work-* and hidden .*.tmp-* files
// under one decrypted account directory after an abrupt interrupted decrypt.
func (s *Service) cleanupStaleTempFiles(accountDir string) {
	if strings.TrimSpace(accountDir) == "" {
		return
	}
	_ = filepath.WalkDir(accountDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil || d.IsDir() {
			return nil
		}
		base := d.Name()
		if strings.Contains(base, ".work-") || (strings.HasPrefix(base, ".") && strings.Contains(base, ".tmp-")) {
			_ = os.Remove(path)
		}
		return nil
	})
}

func sanitizeErr(err error) string {
	if err == nil {
		return ""
	}
	// Never expose live filesystem paths (which include user names and wxids)
	// through API responses or persisted sync run errors.
	var pe *os.PathError
	if errors.As(err, &pe) {
		msg := fmt.Sprintf("%s failed: %v", pe.Op, pe.Err)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return msg
	}
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

var errNoReusableKey = errors.New("no reusable key found in snapshot page 1")

func (s *Service) decryptAttempt(ctx context.Context, acc *Account, db DBFile, plainPath string, rawKey []byte, crossKeys []string, sig sourceSignature, workers int) (DBResult, int64, error) {
	res := DBResult{Rel: db.Rel}
	snapDir, err := os.MkdirTemp(s.snapshotRoot, "snap-*")
	if err != nil {
		return res, 0, fmt.Errorf("create snapshot dir: %w", err)
	}
	if err := os.Chmod(snapDir, 0o700); err != nil {
		cleanupSnapshotDir(snapDir)
		return res, 0, fmt.Errorf("chmod snapshot dir: %w", err)
	}
	defer cleanupSnapshotDir(snapDir)

	snapDB := filepath.Join(snapDir, "data.db")
	snapWAL := filepath.Join(snapDir, "data.db-wal")
	snapSHM := filepath.Join(snapDir, "data.db-shm")

	if err := copyFileToSnapshot(db.Path, snapDB); err != nil {
		return res, 0, fmt.Errorf("snapshot db: %w", err)
	}
	walCopied, err := copyOptionalToSnapshot(db.Path+"-wal", snapWAL)
	if err != nil {
		return res, 0, fmt.Errorf("snapshot wal: %w", err)
	}
	_, _ = copyOptionalToSnapshot(db.Path+"-shm", snapSHM) // cleanup target only; not needed for offline decrypt

	// Detect already-plaintext source DB (robustness for non-encrypted copies).
	head := make([]byte, SaltSize)
	headFile, err := os.Open(snapDB)
	if err != nil {
		return res, 0, fmt.Errorf("open snapshot db: %w", err)
	}
	_, readErr := io.ReadFull(headFile, head)
	_ = headFile.Close()
	if readErr == nil && bytes.Equal(head, SQLiteMagic) {
		tmp, err := copyPlainToDestination(snapDB, plainPath)
		if err != nil {
			return res, 0, err
		}
		plainSize := tmp
		s.finalizePlainInstall(plainPath)
		res.Status = "decrypted"
		res.Bytes = plainSize
		if s.state != nil {
			if err := s.state.UpsertDecryptState(ctx, stateFor(acc.Wxid, db.Rel, sig, plainPath, plainSize, "plaintext", s.now())); err != nil {
				_ = os.Remove(plainPath)
				return res, 0, fmt.Errorf("save decrypt state: %w", err)
			}
		}
		return res, plainSize, nil
	}

	// Snapshot page 1 verification (transient mid-write failures retried by caller).
	p1, err := readPage1(snapDB)
	if err != nil {
		return res, 0, err
	}
	if len(p1) < PageSize {
		return res, 0, ErrTruncatedDB
	}
	if len(rawKey) == 0 {
		// Cross-DB key reuse: try each unique stored key against this DB's
		// snapshot page 1 (raw key first, then WeChat 4.2.x passphrase PBKDF2).
		for _, candidate := range crossKeys {
			resolved, _, rerr := ResolveKeyForPage1(candidate, p1)
			if rerr != nil {
				continue
			}
			rawKey = resolved
			break
		}
		if len(rawKey) == 0 {
			return res, 0, errNoReusableKey
		}
	}
	if !VerifyPage1(rawKey, p1) {
		if !verifyPage1MAC(rawKey, p1) {
			return res, 0, ErrPage1MAC
		}
		return res, 0, ErrPage1Header
	}
	macKey, err := DeriveMacKey(rawKey, p1[:SaltSize])
	if err != nil {
		return res, 0, err
	}

	// Decrypt into a private work file, merge any WAL, then atomically install.
	workPath := plainPath + ".work-" + randomSuffix()
	workInstalled := false
	defer func() {
		if !workInstalled {
			_ = os.Remove(workPath)
		}
	}()

	var stat DecryptStats
	if err := decryptFileTo(ctx, snapDB, workPath, rawKey, DecryptFileOptions{Workers: workers}, &stat); err != nil {
		return res, 0, err
	}
	res.Pages = stat.Pages
	res.Workers = stat.Workers
	res.ElapsedMS = stat.ElapsedMS

	// Merge committed WAL frames when present. WAL format/auth problems are
	// non-fatal: we keep the authenticated main database pages.
	walTruncated := false
	if walCopied {
		block, err := aes.NewCipher(rawKey)
		if err != nil {
			return res, 0, err
		}
		walRes, err := applyWAL(ctx, snapWAL, workPath, block, macKey)
		if err != nil {
			return res, 0, err
		}
		res.WALFrames = walRes.FramesApplied
		res.WALNote = walRes.Reason
		walTruncated = walRes.Truncated
	}

	if err := os.Chmod(workPath, 0o600); err != nil {
		return res, 0, fmt.Errorf("chmod plaintext: %w", err)
	}
	wi, err := os.Stat(workPath)
	if err != nil {
		return res, 0, fmt.Errorf("stat plaintext: %w", err)
	}
	if err := os.Rename(workPath, plainPath); err != nil {
		return res, 0, fmt.Errorf("install plaintext db: %w", err)
	}
	workInstalled = true
	_ = os.Chmod(plainPath, 0o600)
	s.finalizePlainInstall(plainPath)
	plainSize := wi.Size()
	// A truncated WAL replay (e.g. a committed transaction over the bounded
	// frame cap or a mid-write truncated WAL) must NOT cache a clean signature;
	// drop/invalidate any prior state so the next sync retries cleanly.
	if s.state != nil {
		if walTruncated {
			if deleter, ok := s.state.(decryptStateDeleter); ok {
				if derr := deleter.DeleteDecryptState(ctx, acc.Wxid, db.Rel); derr != nil {
					return res, 0, fmt.Errorf("invalidate decrypt state: %w", derr)
				}
			} else {
				sentinel := stateFor(acc.Wxid, db.Rel, sig, plainPath, plainSize, "truncated", s.now())
				sentinel.WALSize = -1
				sentinel.WALMtimeNS = -1
				if uerr := s.state.UpsertDecryptState(ctx, sentinel); uerr != nil {
					return res, 0, fmt.Errorf("invalidate decrypt state: %w", uerr)
				}
			}
		} else if err := s.state.UpsertDecryptState(ctx, stateFor(acc.Wxid, db.Rel, sig, plainPath, plainSize, "decrypted", s.now())); err != nil {
			return res, 0, fmt.Errorf("save decrypt state: %w", err)
		}
	}
	res.Status = "decrypted"
	res.Bytes = plainSize
	return res, plainSize, nil
}

func stateFor(account, rel string, sig sourceSignature, plainPath string, plainSize int64, mode string, now time.Time) DecryptState {
	return DecryptState{
		Account:    account,
		RelPath:    rel,
		DBSize:     sig.DB.Size,
		DBMtimeNS:  sig.DB.MtimeNS,
		WALSize:    sig.WAL.Size,
		WALMtimeNS: sig.WAL.MtimeNS,
		PlainPath:  plainPath,
		PlainSize:  plainSize,
		Mode:       mode,
		UpdatedAt:  now.Unix(),
	}
}

func readPage1(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open snapshot page 1: %w", err)
	}
	defer f.Close()
	buf := make([]byte, PageSize)
	n, err := io.ReadFull(f, buf)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return buf[:n], nil
		}
		return nil, fmt.Errorf("read snapshot page 1: %w", err)
	}
	return buf, nil
}

func copyFileToSnapshot(src, dst string) error {
	in, err := os.Open(src) // strictly read-only on live data
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = out.Close()
		if !ok {
			_ = os.Remove(dst)
		}
	}()
	if _, err := io.CopyBuffer(out, in, make([]byte, 256*1024)); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}

// copyOptionalToSnapshot copies path if it exists; missing files are not an error.
func copyOptionalToSnapshot(src, dst string) (bool, error) {
	in, err := os.Open(src)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	_ = in.Close()
	if err := copyFileToSnapshot(src, dst); err != nil {
		if os.IsNotExist(err) {
			return false, nil // rotated away between open and copy
		}
		return false, err
	}
	return true, nil
}

func copyPlainToDestination(src, dst string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return 0, fmt.Errorf("create plaintext dir: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return 0, fmt.Errorf("create temp plaintext: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.CopyBuffer(tmp, in, make([]byte, 256*1024))
	_ = in.Close()
	if copyErr != nil {
		return 0, copyErr
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return 0, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return 0, err
	}
	_ = os.Chmod(dst, 0o600)
	cleanup = false
	return n, nil
}

// cleanupSnapshotDir removes the snapshot database plus -wal/-shm sidecars and
// the temporary directory itself.
func cleanupSnapshotDir(dir string) {
	for _, name := range []string{"data.db", "data.db-wal", "data.db-shm"} {
		_ = os.Remove(filepath.Join(dir, name))
	}
	_ = os.RemoveAll(dir)
}

// walApplyResult describes non-fatal WAL merge statistics.
type walApplyResult struct {
	FramesSeen    int
	FramesApplied int
	CommitPages   uint32
	Applied       bool
	Reason        string
	// Truncated marks an incomplete WAL replay (e.g. a committed transaction
	// exceeding the bounded frame cap) so callers must not cache a clean
	// decrypt-state signature and the next sync retries.
	Truncated bool
}

type pendingWALFrame struct {
	pgno uint32
	data []byte
}

// applyWAL authenticates and applies committed encrypted WAL frames onto the
// freshly decrypted plaintext database. Uncommitted, truncated or invalid
// trailing frames are ignored (the snapshot may be taken mid-write).
func applyWAL(ctx context.Context, walPath, plainPath string, block cipher.Block, macKey []byte) (walApplyResult, error) {
	var res walApplyResult
	wal, err := os.Open(walPath)
	if err != nil {
		if os.IsNotExist(err) {
			return res, nil
		}
		return res, fmt.Errorf("open snapshot wal: %w", err)
	}
	defer wal.Close()

	header := make([]byte, 32)
	if _, err := io.ReadFull(wal, header); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			res.Reason = "empty or truncated WAL header"
			res.Truncated = true
			return res, nil
		}
		return res, fmt.Errorf("read wal header: %w", err)
	}
	magic := binary.BigEndian.Uint32(header[0:4])
	var littleEndian bool
	switch magic {
	case 0x377f0682:
		littleEndian = true
	case 0x377f0683:
		littleEndian = false
	default:
		res.Reason = "unrecognized WAL magic"
		return res, nil
	}
	version := binary.BigEndian.Uint32(header[4:8])
	pageSize := binary.BigEndian.Uint32(header[8:12])
	if version != 3007000 || int(pageSize) != PageSize {
		res.Reason = "unsupported WAL header parameters"
		return res, nil
	}
	salt1 := append([]byte(nil), header[16:20]...)
	salt2 := append([]byte(nil), header[20:24]...)
	// Validate SQLite's WAL checksums. A header with both checksum words zero is
	// accepted as an unchecksummed synthetic/legacy fixture; real WAL files
	// always carry checksums and are verified strictly.
	storedHeader0 := binary.BigEndian.Uint32(header[24:28])
	storedHeader1 := binary.BigEndian.Uint32(header[28:32])
	validateChecksums := storedHeader0 != 0 || storedHeader1 != 0
	cksum0, cksum1 := walChecksumBytes(header[:24], littleEndian, 0, 0)
	if validateChecksums && (cksum0 != storedHeader0 || cksum1 != storedHeader1) {
		res.Reason = "WAL header checksum mismatch"
		return res, nil
	}

	plain, err := os.OpenFile(plainPath, os.O_RDWR, 0o600)
	if err != nil {
		return res, fmt.Errorf("open plaintext for WAL merge: %w", err)
	}
	defer plain.Close()

	const maxPendingFrames = 65536 // bounded replay cap per transaction
	const frameHeaderSize = 24
	frameHeader := make([]byte, frameHeaderSize)
	frameData := make([]byte, PageSize)
	var pending []pendingWALFrame
	committedPages := uint32(0)
	if fi, err := plain.Stat(); err == nil {
		committedPages = uint32(fi.Size() / PageSize)
	}

	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if _, err := io.ReadFull(wal, frameHeader); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if errors.Is(err, io.ErrUnexpectedEOF) {
				if res.Reason == "" {
					res.Reason = "truncated WAL frame header"
				}
				res.Truncated = true
				break
			}
			return res, fmt.Errorf("read wal frame header: %w", err)
		}
		if !bytes.Equal(frameHeader[8:12], salt1) || !bytes.Equal(frameHeader[12:16], salt2) {
			if res.Reason == "" {
				res.Reason = "WAL salt mismatch"
			}
			break
		}
		if _, err := io.ReadFull(wal, frameData); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				if res.Reason == "" {
					res.Reason = "truncated WAL frame page"
				}
				res.Truncated = true
				break
			}
			return res, fmt.Errorf("read wal frame page: %w", err)
		}
		// SQLite WAL checksums chain over frame header bytes 0..7 + page data.
		frame0, frame1 := walChecksumBytes(frameHeader[:8], littleEndian, cksum0, cksum1)
		frame0, frame1 = walChecksumBytes(frameData, littleEndian, frame0, frame1)
		if validateChecksums && (frame0 != binary.BigEndian.Uint32(frameHeader[16:20]) || frame1 != binary.BigEndian.Uint32(frameHeader[20:24])) {
			if res.Reason == "" {
				res.Reason = "WAL frame checksum mismatch"
			}
			break
		}
		pgno := binary.BigEndian.Uint32(frameHeader[0:4])
		dbSize := binary.BigEndian.Uint32(frameHeader[4:8])
		if pgno == 0 || pgno > 1<<24 {
			if res.Reason == "" {
				res.Reason = "invalid WAL page number"
			}
			break
		}
		if dbSize > 1<<24 {
			if res.Reason == "" {
				res.Reason = "invalid WAL commit size"
			}
			break
		}
		cksum0, cksum1 = frame0, frame1
		decrypted, err := decryptPageWithBlock(block, macKey, frameData, pgno)
		if err != nil {
			if res.Reason == "" {
				res.Reason = "WAL frame authentication failed; kept committed prefix"
			}
			break
		}
		res.FramesSeen++
		pending = append(pending, pendingWALFrame{pgno: pgno, data: decrypted})
		if len(pending) > maxPendingFrames {
			if res.Reason == "" {
				res.Reason = "WAL transaction too large; kept committed prefix"
			}
			res.Truncated = true
			break
		}
		if dbSize != 0 {
			// Commit marker: validate pages then apply atomically-ish in order.
			valid := true
			for _, pf := range pending {
				if pf.pgno == 0 || pf.pgno > 1<<24 {
					valid = false
					break
				}
			}
			if !valid {
				res.Reason = "invalid pending WAL page number"
				break
			}
			for _, pf := range pending {
				if _, err := plain.WriteAt(pf.data, int64(pf.pgno-1)*PageSize); err != nil {
					return res, fmt.Errorf("apply WAL page %d: %w", pf.pgno, err)
				}
			}
			if dbSize > 0 {
				if err := plain.Truncate(int64(dbSize) * PageSize); err != nil {
					return res, fmt.Errorf("truncate plaintext to WAL commit size: %w", err)
				}
				committedPages = dbSize
			}
			if err := patchPlainHeader(plain, committedPages); err != nil {
				return res, err
			}
			res.FramesApplied += len(pending)
			res.CommitPages = committedPages
			res.Applied = true
			pending = pending[:0]
		}
	}
	return res, nil
}

// walChecksumBytes updates SQLite's WAL checksum pair (s0, s1) over data
// (a multiple of 8 bytes). Magic 0x377f0682 uses little-endian input words;
// 0x377f0683 uses big-endian input words. Stored checksums are always big-endian.
func walChecksumBytes(data []byte, littleEndian bool, s0, s1 uint32) (uint32, uint32) {
	for len(data) >= 8 {
		var x0, x1 uint32
		if littleEndian {
			x0 = binary.LittleEndian.Uint32(data[0:4])
			x1 = binary.LittleEndian.Uint32(data[4:8])
		} else {
			x0 = binary.BigEndian.Uint32(data[0:4])
			x1 = binary.BigEndian.Uint32(data[4:8])
		}
		s0 += x0 + s1
		s1 += x1 + s0
		data = data[8:]
	}
	return s0, s1
}

// patchPlainHeader normalizes a merged WAL-mode plaintext database into
// standalone rollback-journal format and updates the page count.
func patchPlainHeader(f *os.File, pages uint32) error {
	if pages == 0 {
		return nil
	}
	hdr := make([]byte, 100)
	if _, err := f.ReadAt(hdr, 0); err != nil {
		return fmt.Errorf("read plaintext header: %w", err)
	}
	if !bytes.Equal(hdr[:16], SQLiteMagic) {
		return ErrPage1Header
	}
	hdr[18] = 1 // file format write version
	hdr[19] = 1 // file format read version
	binary.BigEndian.PutUint32(hdr[28:32], pages)
	if _, err := f.WriteAt(hdr, 0); err != nil {
		return fmt.Errorf("write plaintext header: %w", err)
	}
	return nil
}

func randomSuffix() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}
