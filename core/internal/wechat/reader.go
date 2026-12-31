package wechat

import (
	"bytes"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"

	"wx-todo-studio/core/internal/redact"
)

// ErrNotDecrypted indicates decrypted plaintext databases are not present yet.
var ErrNotDecrypted = errors.New("wechat: decrypted databases not found (run decrypt first)")

// ErrInvalidTalker indicates an empty or invalid talker ID.
var ErrInvalidTalker = errors.New("wechat: talker id must not be empty")

// zstdMagic is the standard zstd frame magic number used by WeChat compress_content.
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

var zstdDecoderPool = sync.Pool{
	New: func() any {
		dec, err := zstd.NewReader(nil,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxMemory(64<<20),
			zstd.WithDecoderMaxWindow(16<<20),
		)
		if err != nil {
			return nil
		}
		return dec
	},
}

// Session is a WeChat session row with contact display metadata.
//
// DisplayName is always the raw persisted/contact name so routing, ignore and
// watch matching, noise filtering, persistence and LLM prompts remain stable.
// SynthesizedDisplayName is an output-only projection for unnamed @chatroom
// sessions and must never participate in matching or persistence.
type Session struct {
	Username               string `json:"username"`
	DisplayName            string `json:"display_name"`
	Remark                 string `json:"remark,omitempty"`
	Nickname               string `json:"nickname,omitempty"`
	LastTimestamp          int64  `json:"last_timestamp"`
	LastTime               string `json:"last_time,omitempty"`
	UnreadCount            int    `json:"unread_count"`
	IsHidden               bool   `json:"is_hidden"`
	IsGroup                bool   `json:"is_group"`
	SynthesizedDisplayName string `json:"-"`
}

// Message is one decoded WeChat message.
type Message struct {
	Talker     string `json:"talker"`
	Seq        int64  `json:"seq"`
	Time       int64  `json:"time"`
	TimeISO    string `json:"time_iso,omitempty"`
	Type       int    `json:"type"`
	Content    string `json:"content"`
	IsSelf     bool   `json:"is_self"`
	Sender     string `json:"sender"`
	SenderName string `json:"sender_name,omitempty"`
	Source     string `json:"source,omitempty"`
	DB         string `json:"db,omitempty"`
	// ImageID is the 32-hex WeChat image file ID for local_type == 3 messages.
	ImageID string `json:"image_id,omitempty"`
	// Compressed is true when Content was decoded from the zstd compress_content column.
	Compressed bool `json:"compressed,omitempty"`
	// Structured local_type=49 appmsg metadata. AppMsgNoise marks pure noise
	// subtypes (transfers, red packets, channels, activity cards) dropped before LLM.
	AppMsgType  int                `json:"app_msg_type,omitempty"`
	AppMsgNoise bool               `json:"app_msg_noise,omitempty"`
	Quote       *MessageQuote      `json:"quote,omitempty"`
	Attachment  *MessageAttachment `json:"attachment,omitempty"`
	Card        *MessageCard       `json:"card,omitempty"`
	// Deterministic mention attribution decoded from <msgsource><atuserlist>.
	// HasOtherMention/AtSelf/AtAllMeta/AtAllText are scalar evidence facts;
	// AtOthers is only the bounded display string (max 6 names / 120 runes).
	AtSelf          bool   `json:"at_self,omitempty"`
	AtAll           bool   `json:"at_all,omitempty"`
	AtAllMeta       bool   `json:"at_all_meta,omitempty"`
	AtAllText       bool   `json:"at_all_text,omitempty"`
	HasOtherMention bool   `json:"has_other_mention,omitempty"`
	AtOthers        string `json:"at_others,omitempty"`
}

// MessageQuery filters GetMessages. StartTime/EndTime are inclusive create_time
// unix-second bounds; AfterSeq is an exclusive sort_seq lower bound; Limit
// bounds the number of matching messages returned per call.
// WatermarkTS/WatermarkSeq optionally express the exact per-session watermark
// predicate (create_time > ts OR (create_time = ts AND sort_seq > seq)).
// Latest selects the newest Limit matches (returned in ascending chronological
// order) instead of the earliest Limit matches.
type MessageQuery struct {
	StartTime    int64
	EndTime      int64
	AfterSeq     int64
	WatermarkTS  int64
	WatermarkSeq int64
	Limit        int
	Latest       bool
}

// Reader reads decrypted plaintext databases under one account root.
type Reader struct {
	Root     string
	SelfWxid string

	cacheMu         sync.RWMutex
	cacheLoaded     bool
	contacts        map[string]contactEntry
	strangers       map[string]contactEntry
	roomMembers     map[string]map[string]string
	roomMemberOrder map[string][]string

	// shardCache is the Service-level read-only message shard cache. It is nil
	// for standalone NewReader roots, which open temporary handles per borrow.
	shardCache *shardCache
}

// NewReader creates a reader for a decrypted account directory.
func NewReader(accountRoot string) *Reader {
	return &Reader{Root: accountRoot}
}

var messageDBNameRe = regexp.MustCompile(`^message_(\d+)\.db$`)

type messageDB struct {
	rel       string
	path      string
	shard     int
	startTime int64
	endTime   int64
}

func (r *Reader) messageDBs() []messageDB {
	out, _ := r.messageDBsContext(context.Background())
	return out
}

// messageDBsContext scans message_<N>.db shard names with cancellation support.
func (r *Reader) messageDBsContext(ctx context.Context) ([]messageDB, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Join(r.Root, "message")
	entries, err := readDirContext(ctx, dir)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		// Preserve legacy behavior: a missing/unreadable message directory is
		// reported by callers as ErrNotDecrypted rather than a raw path error.
		return nil, nil
	}
	var out []messageDB
	for _, ent := range entries {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		if ent.IsDir() {
			continue
		}
		m := messageDBNameRe.FindStringSubmatch(ent.Name())
		if len(m) != 2 {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		out = append(out, messageDB{
			rel:   "message/" + ent.Name(),
			path:  filepath.Join(dir, ent.Name()),
			shard: n,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].shard != out[j].shard {
			return out[i].shard < out[j].shard
		}
		return out[i].rel < out[j].rel
	})
	return out, nil
}

func openReadOnly(path string) (*sql.DB, error) {
	if fi, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotDecrypted
		}
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", filepath.Base(path))
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	q := u.Query()
	q.Set("mode", "ro")
	q.Set("immutable", "1")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

type contactEntry struct {
	display  string
	remark   string
	nickname string
}

func asString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []byte:
		return string(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "1"
		}
		return "0"
	default:
		return fmt.Sprint(t)
	}
}

func asBytes(v any) []byte {
	switch t := v.(type) {
	case nil:
		return nil
	case []byte:
		return t
	case string:
		return []byte(t)
	default:
		return []byte(fmt.Sprint(t))
	}
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case nil:
		return 0
	case int64:
		return t
	case float64:
		return int64(t)
	case bool:
		if t {
			return 1
		}
		return 0
	case []byte:
		n, _ := strconv.ParseInt(strings.TrimSpace(string(t)), 10, 64)
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	default:
		return 0
	}
}

// FirstNonEmpty returns the first trimmed non-empty value.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// contactCache holds the contact/stranger/chat-room maps loaded from one
// contact.db. Snapshots are immutable once stored on Service.contactCache and
// may be shared read-only by many Readers.
type contactCache struct {
	contacts        map[string]contactEntry
	strangers       map[string]contactEntry
	roomMembers     map[string]map[string]string
	roomMemberOrder map[string][]string
}

// contactCacheSnapshot is an immutable Service-level cache entry keyed by the
// decrypted account root and validated by contact.db size and mtime.
type contactCacheSnapshot struct {
	root            string
	size            int64
	mtimeNS         int64
	contacts        map[string]contactEntry
	strangers       map[string]contactEntry
	roomMembers     map[string]map[string]string
	roomMemberOrder map[string][]string
}

// contactLoadCall tracks one in-flight contact.db load so concurrent readers
// of the same root share a single SQLite load instead of blocking each other.
type contactLoadCall struct {
	done chan struct{}
	snap *contactCacheSnapshot
}

func loadContactCache(ctx context.Context, root string) (contactCache, bool) {
	cache := contactCache{
		contacts:        map[string]contactEntry{},
		strangers:       map[string]contactEntry{},
		roomMembers:     map[string]map[string]string{},
		roomMemberOrder: map[string][]string{},
	}
	path := filepath.Join(root, "contact", "contact.db")
	db, err := openReadOnly(path)
	if err != nil {
		// Missing/unreadable contact.db degrades to empty maps. Callers decide
		// whether the empty result may be cached.
		return cache, false
	}
	defer db.Close()
	cache.contacts = loadContactTable(ctx, db)
	cache.strangers = loadStrangerTable(ctx, db)
	cache.roomMembers, cache.roomMemberOrder = loadChatRoomTable(ctx, db)
	return cache, true
}

// attachContactCache attaches a matching (or freshly reloaded) Service-level
// contact snapshot to a new Reader.
func (s *Service) attachContactCache(r *Reader) {
	if s == nil || r == nil {
		return
	}
	snap := s.cachedContactSnapshot(r.Root)
	if snap == nil {
		return
	}
	r.contacts = snap.contacts
	r.strangers = snap.strangers
	r.roomMembers = snap.roomMembers
	r.roomMemberOrder = snap.roomMemberOrder
	r.cacheLoaded = true
}

// cachedContactSnapshot validates contact.db (size, mtimeNS) and returns the
// cached immutable snapshot, loading and storing a new one once when the file
// appeared or changed. Missing contact.db never caches stale data.
//
// SQLite I/O always runs outside contactCacheMu with an independent bounded
// timeout: the lock is held only to check/register the per-root singleflight
// entry and to publish the snapshot. Goroutines reading hot entries or other
// roots never wait on a cold load, and a cancelled caller returns early without
// poisoning healthy waiters sharing the same load.
func (s *Service) cachedContactSnapshot(root string) *contactCacheSnapshot {
	return s.cachedContactSnapshotContext(context.Background(), root)
}

func (s *Service) cachedContactSnapshotContext(ctx context.Context, root string) *contactCacheSnapshot {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil
	}
	path := filepath.Join(root, "contact", "contact.db")
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		s.contactCacheMu.Lock()
		delete(s.contactCache, root)
		s.contactCacheMu.Unlock()
		return nil
	}
	size := fi.Size()
	mtimeNS := fi.ModTime().UnixNano()

	s.contactCacheMu.Lock()
	if snap := s.contactCache[root]; snap != nil && snap.size == size && snap.mtimeNS == mtimeNS {
		s.contactCacheMu.Unlock()
		return snap
	}
	call, inflight := s.contactInflight[root]
	if !inflight {
		call = &contactLoadCall{done: make(chan struct{})}
		if s.contactInflight == nil {
			s.contactInflight = make(map[string]*contactLoadCall)
		}
		s.contactInflight[root] = call
	}
	s.contactCacheMu.Unlock()

	if !inflight {
		go s.runContactLoad(root, call, size, mtimeNS)
	}

	select {
	case <-call.done:
		return call.snap
	case <-ctx.Done():
		return nil
	}
}

// runContactLoad performs one singleflight contact.db load using an independent
// bounded background timeout so a cancelled leader caller never poisons waiters
// sharing call.done. It publishes the snapshot and closes call.done on finish.
func (s *Service) runContactLoad(root string, call *contactLoadCall, size, mtimeNS int64) {
	loadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	loader := s.contactLoader
	if loader == nil {
		loader = loadContactCache
	}
	cache, ok := loader(loadCtx, root)
	if ok && loadCtx.Err() != nil {
		// Do not publish a partially loaded snapshot after a genuine timeout.
		ok = false
	}

	s.contactCacheMu.Lock()
	var snap *contactCacheSnapshot
	if ok {
		snap = &contactCacheSnapshot{
			root:            root,
			size:            size,
			mtimeNS:         mtimeNS,
			contacts:        cache.contacts,
			strangers:       cache.strangers,
			roomMembers:     cache.roomMembers,
			roomMemberOrder: cache.roomMemberOrder,
		}
		if s.contactCache == nil {
			s.contactCache = make(map[string]*contactCacheSnapshot)
		}
		s.contactCache[root] = snap
	} else {
		delete(s.contactCache, root)
	}
	call.snap = snap
	delete(s.contactInflight, root)
	close(call.done)
	s.contactCacheMu.Unlock()
}

// validAccountSegment reports whether wxid is a safe single path segment for
// locating a decrypted account root. Empty/dot segments, path separators, NUL
// bytes and ".." traversal fragments are rejected.
func validAccountSegment(wxid string) bool {
	if wxid == "" || wxid == "." || wxid == ".." {
		return false
	}
	if strings.ContainsAny(wxid, `/\`+"\x00") || strings.Contains(wxid, "..") {
		return false
	}
	return true
}

func (s *Service) accountContactRoot(accountWxid string) (string, bool) {
	if s == nil || strings.TrimSpace(s.decryptedRoot) == "" {
		return "", false
	}
	account := strings.TrimSpace(accountWxid)
	if !validAccountSegment(account) {
		return "", false
	}
	return filepath.Join(s.decryptedRoot, account), true
}

// triggerContactWarm starts at most one coalesced background contact snapshot
// warm per decrypted root. It never blocks the caller and holds no cache lock
// during SQLite I/O.
func (s *Service) triggerContactWarm(root string) {
	if s == nil || strings.TrimSpace(root) == "" {
		return
	}
	s.contactCacheMu.Lock()
	if s.contactWarming == nil {
		s.contactWarming = make(map[string]struct{})
	}
	if _, busy := s.contactWarming[root]; busy {
		s.contactCacheMu.Unlock()
		return
	}
	s.contactWarming[root] = struct{}{}
	s.contactCacheMu.Unlock()

	go func() {
		defer func() {
			s.contactCacheMu.Lock()
			delete(s.contactWarming, root)
			s.contactCacheMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.warmContactCache(ctx, root)
	}()
}

func (s *Service) warmContactCache(ctx context.Context, root string) bool {
	if s == nil || strings.TrimSpace(root) == "" {
		return false
	}
	return s.cachedContactSnapshotContext(ctx, root) != nil
}

// TriggerContactWarm validates accountWxid as a single path segment and starts
// a coalesced background contact cache warm for that account's decrypted root.
func (s *Service) TriggerContactWarm(accountWxid string) {
	root, ok := s.accountContactRoot(accountWxid)
	if !ok {
		return
	}
	s.triggerContactWarm(root)
}

// WarmContactCache synchronously warms the immutable contact snapshot for one
// account, singleflight-coalesced with any in-flight load. It returns true
// when a snapshot is available.
func (s *Service) WarmContactCache(ctx context.Context, accountWxid string) bool {
	root, ok := s.accountContactRoot(accountWxid)
	if !ok {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.warmContactCache(ctx, root)
}

// hotContactSnapshotNonBlocking resolves deduplicated @chatroom IDs against a
// hot immutable contact snapshot without blocking on SQLite I/O. A nil snapshot
// with missing=false means invalid input or a cold/stale cache (for which one
// coalesced background warm has been triggered). missing=true means contact.db
// is absent/non-regular: any stale cache entry has been cleared and no warm was
// started.
func (s *Service) hotContactSnapshotNonBlocking(accountWxid string, chatroomIDs []string) (snap *contactCacheSnapshot, ids []string, self string, missing bool) {
	root, ok := s.accountContactRoot(accountWxid)
	if !ok {
		return nil, nil, "", false
	}
	ids = make([]string, 0, len(chatroomIDs))
	seen := make(map[string]struct{}, len(chatroomIDs))
	for _, raw := range chatroomIDs {
		id := strings.TrimSpace(raw)
		if id == "" || !strings.HasSuffix(id, "@chatroom") {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil, "", false
	}

	path := filepath.Join(root, "contact", "contact.db")
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		s.contactCacheMu.Lock()
		delete(s.contactCache, root)
		s.contactCacheMu.Unlock()
		return nil, ids, "", true
	}
	size := fi.Size()
	mtimeNS := fi.ModTime().UnixNano()

	s.contactCacheMu.RLock()
	snap = s.contactCache[root]
	hot := snap != nil && snap.size == size && snap.mtimeNS == mtimeNS
	s.contactCacheMu.RUnlock()
	if !hot {
		s.triggerContactWarm(root)
		return nil, ids, "", false
	}
	return snap, ids, strings.TrimSpace(accountWxid), false
}

// ResolveUnnamedRoomNamesNonBlocking synthesizes friendly display names for
// unnamed @chatroom IDs strictly from an already-hot immutable contact
// snapshot. It validates accountWxid as a single path segment (never scanning
// discovered accounts) and never blocks on SQLite I/O: on a cold or stale cache
// it schedules one coalesced background warm and returns an empty map
// immediately. A missing/unreadable contact.db clears any stale entry and
// returns nil without starting a warm.
func (s *Service) ResolveUnnamedRoomNamesNonBlocking(accountWxid string, chatroomIDs []string) map[string]string {
	out := map[string]string{}
	snap, ids, self, missing := s.hotContactSnapshotNonBlocking(accountWxid, chatroomIDs)
	if missing {
		return nil
	}
	if snap == nil {
		return out
	}
	for _, id := range ids {
		if syn := synthesizeUnnamedRoomNameFromSnapshot(
			snap.contacts, snap.strangers, snap.roomMembers, snap.roomMemberOrder, self, id,
		); syn != "" {
			out[id] = syn
		}
	}
	return out
}

// ResolveRoomDisplayNamesNonBlocking resolves @chatroom display names strictly
// from an already-hot immutable contact snapshot without blocking on SQLite
// I/O. A real contact.db room name (remark, then nickname, then display) wins
// over member synthesis; truly unnamed rooms fall back to the synthesized
// member list. It shares the same account/path validation, stale-cache and
// coalesced background warm semantics as ResolveUnnamedRoomNamesNonBlocking.
func (s *Service) ResolveRoomDisplayNamesNonBlocking(accountWxid string, chatroomIDs []string) map[string]string {
	out := map[string]string{}
	snap, ids, self, missing := s.hotContactSnapshotNonBlocking(accountWxid, chatroomIDs)
	if missing {
		return nil
	}
	if snap == nil {
		return out
	}
	for _, id := range ids {
		if ce, ok := snap.contacts[id]; ok {
			d := FirstNonEmpty(ce.remark, ce.nickname, ce.display)
			if d != "" && d != id {
				cleaned := strings.Join(strings.Fields(redact.Scrub(d)), " ")
				if cleaned != "" && cleaned != id {
					out[id] = cleaned
					continue
				}
			}
		}
		if syn := synthesizeUnnamedRoomNameFromSnapshot(
			snap.contacts, snap.strangers, snap.roomMembers, snap.roomMemberOrder, self, id,
		); syn != "" {
			out[id] = syn
		}
	}
	return out
}

// ensureCaches lazily loads contact.db metadata (contacts, strangers and
// chat_room.ext_buffer member display names) once per Reader instance. Missing
// tables, columns or the database itself degrade to empty caches. Reader maps
// are never mutated after load; Service-attached snapshots are shared
// read-only across Readers.
func (r *Reader) ensureCaches(ctx context.Context) {
	r.cacheMu.RLock()
	if r.cacheLoaded {
		r.cacheMu.RUnlock()
		return
	}
	r.cacheMu.RUnlock()

	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()
	if r.cacheLoaded {
		return
	}
	cache, _ := loadContactCache(ctx, r.Root)
	r.contacts = cache.contacts
	r.strangers = cache.strangers
	r.roomMembers = cache.roomMembers
	r.roomMemberOrder = cache.roomMemberOrder
	r.cacheLoaded = true
}

func loadContactTable(ctx context.Context, db *sql.DB) map[string]contactEntry {
	out := map[string]contactEntry{}
	queries := []string{
		"SELECT username, remark, nick_name FROM contact",
		"SELECT user_name, remark, nick_name FROM contact",
		"SELECT username, remark, nickname FROM contact",
	}
	for _, q := range queries {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			continue
		}
		for rows.Next() {
			var uname, remark, nick any
			if err := rows.Scan(&uname, &remark, &nick); err != nil {
				continue
			}
			u := strings.TrimSpace(asString(uname))
			if u == "" {
				continue
			}
			rem := strings.TrimSpace(asString(remark))
			nk := strings.TrimSpace(asString(nick))
			out[u] = contactEntry{
				display:  FirstNonEmpty(rem, nk, u),
				remark:   rem,
				nickname: nk,
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			continue
		}
		if len(out) > 0 {
			break
		}
	}
	return out
}

func loadStrangerTable(ctx context.Context, db *sql.DB) map[string]contactEntry {
	out := map[string]contactEntry{}
	queries := []string{
		"SELECT username, remark, nick_name FROM stranger",
		"SELECT user_name, remark, nick_name FROM stranger",
		"SELECT username, remark, nickname FROM stranger",
	}
	for _, q := range queries {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			continue
		}
		for rows.Next() {
			var uname, remark, nick any
			if err := rows.Scan(&uname, &remark, &nick); err != nil {
				continue
			}
			u := strings.TrimSpace(asString(uname))
			if u == "" {
				continue
			}
			rem := strings.TrimSpace(asString(remark))
			nk := strings.TrimSpace(asString(nick))
			out[u] = contactEntry{
				display:  FirstNonEmpty(rem, nk, u),
				remark:   rem,
				nickname: nk,
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			continue
		}
		if len(out) > 0 {
			break
		}
	}
	return out
}

func loadChatRoomTable(ctx context.Context, db *sql.DB) (map[string]map[string]string, map[string][]string) {
	out := map[string]map[string]string{}
	order := map[string][]string{}
	queries := []string{
		"SELECT username, owner, ext_buffer FROM chat_room",
		"SELECT user_name, owner, ext_buffer FROM chat_room",
		"SELECT username, ext_buffer FROM chat_room",
	}
	for _, q := range queries {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			continue
		}
		hasOwner := strings.Contains(q, "owner")
		for rows.Next() {
			var uname, ext any
			if hasOwner {
				var owner any
				if err := rows.Scan(&uname, &owner, &ext); err != nil {
					continue
				}
			} else if err := rows.Scan(&uname, &ext); err != nil {
				continue
			}
			u := strings.TrimSpace(asString(uname))
			if u == "" {
				continue
			}
			members, memberOrder := ParseRoomMembers(asBytes(ext))
			if len(members) > 0 {
				out[u] = members
				order[u] = memberOrder
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			continue
		}
		if len(out) > 0 {
			break
		}
	}
	return out, order
}

func (r *Reader) loadContacts(ctx context.Context) map[string]contactEntry {
	r.ensureCaches(ctx)
	r.cacheMu.RLock()
	defer r.cacheMu.RUnlock()
	return r.contacts
}

// ResolveGroupMemberName resolves the display name of a group participant in
// deterministic priority order:
//  1. contact.remark
//  2. chat_room member displayName from ext_buffer
//  3. contact.nick_name
//  4. stranger.remark -> stranger.nick_name
//  5. raw wxid
//
// Metadata is cached per Reader instance.
func (r *Reader) ResolveGroupMemberName(ctx context.Context, chatroomID, memberWxid string) string {
	member := strings.TrimSpace(memberWxid)
	if member == "" {
		return ""
	}
	room := strings.TrimSpace(chatroomID)
	r.ensureCaches(ctx)
	r.cacheMu.RLock()
	defer r.cacheMu.RUnlock()
	if ce, ok := r.contacts[member]; ok && ce.remark != "" {
		return redact.Scrub(ce.remark)
	}
	if room != "" {
		if members, ok := r.roomMembers[room]; ok {
			if name := strings.TrimSpace(members[member]); name != "" {
				return redact.Scrub(name)
			}
		}
	}
	if ce, ok := r.contacts[member]; ok && ce.nickname != "" {
		return redact.Scrub(ce.nickname)
	}
	if st, ok := r.strangers[member]; ok {
		if st.remark != "" {
			return redact.Scrub(st.remark)
		}
		if st.nickname != "" {
			return redact.Scrub(st.nickname)
		}
	}
	return redact.Scrub(member)
}

// ResolveSenderDisplayName maps a raw sender id (or already-resolved display
// name) to a human-readable name using group member priority in chatrooms and
// contact remark/nickname in private chats.
func (r *Reader) ResolveSenderDisplayName(ctx context.Context, talkerID, sender string) string {
	sender = strings.TrimSpace(sender)
	if sender == "" || sender == "我" {
		return sender
	}
	if strings.HasSuffix(strings.TrimSpace(talkerID), "@chatroom") {
		return r.ResolveGroupMemberName(ctx, talkerID, sender)
	}
	r.ensureCaches(ctx)
	r.cacheMu.RLock()
	defer r.cacheMu.RUnlock()
	if ce, ok := r.contacts[sender]; ok {
		if ce.display != "" {
			return redact.Scrub(ce.display)
		}
		if ce.remark != "" {
			return redact.Scrub(ce.remark)
		}
		if ce.nickname != "" {
			return redact.Scrub(ce.nickname)
		}
	}
	if st, ok := r.strangers[sender]; ok {
		if st.remark != "" {
			return redact.Scrub(st.remark)
		}
		if st.nickname != "" {
			return redact.Scrub(st.nickname)
		}
	}
	return redact.Scrub(sender)
}

type talkerDirEntry struct {
	username string
	display  string
	remark   string
	nickname string
	isGroup  bool
}

func (r *Reader) talkerDirectory(ctx context.Context) []talkerDirEntry {
	contacts := r.loadContacts(ctx)
	byName := make(map[string]*talkerDirEntry, len(contacts))
	for u, ce := range contacts {
		byName[u] = &talkerDirEntry{
			username: u,
			display:  FirstNonEmpty(ce.display, u),
			remark:   ce.remark,
			nickname: ce.nickname,
			isGroup:  strings.HasSuffix(u, "@chatroom"),
		}
	}
	if sessions, err := r.ListSessions(ctx); err == nil {
		for _, s := range sessions {
			u := strings.TrimSpace(s.Username)
			if u == "" {
				continue
			}
			e := byName[u]
			if e == nil {
				e = &talkerDirEntry{username: u, display: u, isGroup: s.IsGroup}
				byName[u] = e
			}
			if d := strings.TrimSpace(s.DisplayName); d != "" {
				e.display = d
			}
			if e.remark == "" {
				e.remark = strings.TrimSpace(s.Remark)
			}
			if e.nickname == "" {
				e.nickname = strings.TrimSpace(s.Nickname)
			}
			if e.display == "" {
				e.display = u
			}
			e.isGroup = e.isGroup || s.IsGroup
		}
	}
	out := make([]talkerDirEntry, 0, len(byName))
	for _, e := range byName {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].username < out[j].username })
	return out
}

func resolveTalkerFromDir(dir []talkerDirEntry, token string) (id, name string, isGroup bool, matched bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "", false, false
	}
	for _, e := range dir {
		if e.username == token {
			return e.username, e.display, e.isGroup, true
		}
	}
	for _, e := range dir {
		if strings.EqualFold(e.username, token) {
			return e.username, e.display, e.isGroup, true
		}
	}
	lower := strings.ToLower(token)
	for _, e := range dir {
		if strings.ToLower(e.display) == lower ||
			strings.ToLower(e.remark) == lower ||
			strings.ToLower(e.nickname) == lower {
			return e.username, e.display, e.isGroup, true
		}
	}
	return "", "", false, false
}

// unnamedRoomNameFromContacts synthesizes a friendly display name for an
// unnamed @chatroom using the reader's immutable contact snapshot maps.
func (r *Reader) unnamedRoomNameFromContacts(contacts map[string]contactEntry, chatroomID string) string {
	r.cacheMu.RLock()
	strangers := r.strangers
	roomMembers := r.roomMembers
	roomMemberOrder := r.roomMemberOrder
	r.cacheMu.RUnlock()
	return synthesizeUnnamedRoomNameFromSnapshot(
		contacts, strangers, roomMembers, roomMemberOrder, r.SelfWxid, chatroomID,
	)
}

// DisplayNameForTalker returns a synthesized friendly name for an unnamed
// @chatroom talker, or (rawName, false) when the talker is not an unnamed
// chatroom or has no readable members. Matching callers must resolve IDs
// against raw names first and only use this for output decoration.
func (r *Reader) DisplayNameForTalker(ctx context.Context, talkerID, rawName string) (string, bool) {
	if r == nil {
		return rawName, false
	}
	talkerID = strings.TrimSpace(talkerID)
	trimmedName := strings.TrimSpace(rawName)
	if talkerID == "" || !strings.HasSuffix(talkerID, "@chatroom") {
		return rawName, false
	}
	if trimmedName != "" && trimmedName != talkerID {
		return rawName, false
	}
	r.ensureCaches(ctx)
	r.cacheMu.RLock()
	contacts := r.contacts
	r.cacheMu.RUnlock()
	if syn := r.unnamedRoomNameFromContacts(contacts, talkerID); syn != "" {
		return syn, true
	}
	return rawName, false
}

// ResolveTalker resolves an exact wxid or a display/remark/nickname to the
// canonical talker wxid and display name. Unresolved tokens are returned
// unchanged so direct wxid queries still work. Matching is always performed
// against raw names; unnamed @chatroom display names are decorated only on the
// returned projection after the raw ID lookup succeeds.
func (r *Reader) ResolveTalker(ctx context.Context, token string) (id, name string, isGroup bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "", false
	}
	dir := r.talkerDirectory(ctx)
	if rid, rname, rg, ok := resolveTalkerFromDir(dir, token); ok {
		id, name, isGroup = rid, rname, rg
	} else {
		id = token
		name = token
		if ce, ok := r.loadContacts(ctx)[token]; ok && ce.display != "" {
			name = ce.display
		}
		isGroup = strings.HasSuffix(token, "@chatroom")
	}
	if isGroup && (name == "" || name == id) {
		if syn, ok := r.DisplayNameForTalker(ctx, id, name); ok {
			name = syn
		}
	}
	return id, redact.Scrub(name), isGroup
}

// ListSessions lists sessions ordered by most recent activity. It primarily
// reads session/session.db SessionTable with batch-loaded contact.db display
// names and falls back to Name2Id across all message_<N>.db shards.
func (r *Reader) ListSessions(ctx context.Context) ([]Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(r.Root); err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotDecrypted
		}
		return nil, err
	} else if !fi.IsDir() {
		return nil, ErrNotDecrypted
	}
	contacts := r.loadContacts(ctx)
	sessions, hadSessionDB, err := r.sessionsFromSessionDB(ctx, contacts)
	if err != nil {
		return nil, err
	}
	if len(sessions) == 0 {
		if !hadSessionDB {
			dbs, derr := r.messageDBsContext(ctx)
			if derr != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if len(dbs) == 0 {
				return nil, ErrNotDecrypted
			}
		}
		fallback, err := r.sessionsFromName2Id(ctx, contacts)
		if err != nil {
			return nil, err
		}
		sessions = fallback
	}
	sort.SliceStable(sessions, func(i, j int) bool {
		if sessions[i].LastTimestamp != sessions[j].LastTimestamp {
			return sessions[i].LastTimestamp > sessions[j].LastTimestamp
		}
		return sessions[i].Username < sessions[j].Username
	})
	return sessions, nil
}

func (r *Reader) sessionsFromSessionDB(ctx context.Context, contacts map[string]contactEntry) ([]Session, bool, error) {
	path := filepath.Join(r.Root, "session", "session.db")
	db, err := openReadOnly(path)
	if err != nil {
		if errors.Is(err, ErrNotDecrypted) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer db.Close()

	const q = "SELECT username, unread_count, is_hidden, last_timestamp, sort_timestamp " +
		"FROM SessionTable ORDER BY COALESCE(NULLIF(last_timestamp, 0), sort_timestamp, 0) DESC"
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		// Session DB exists but schema/query failed: allow Name2Id fallback.
		return nil, true, nil
	}
	defer rows.Close()
	out := []Session{}
	seen := map[string]struct{}{}
	for rows.Next() {
		var uname, unread, hidden, lastTS, sortTS any
		if err := rows.Scan(&uname, &unread, &hidden, &lastTS, &sortTS); err != nil {
			return nil, true, fmt.Errorf("scan session row: %w", err)
		}
		talker := strings.TrimSpace(asString(uname))
		if talker == "" {
			continue
		}
		if _, dup := seen[talker]; dup {
			continue
		}
		seen[talker] = struct{}{}
		ts := asInt64(lastTS)
		if ts == 0 {
			ts = asInt64(sortTS)
		}
		ce, ok := contacts[talker]
		display := talker
		remark, nick := "", ""
		if ok && ce.display != "" {
			display = ce.display
			remark, nick = ce.remark, ce.nickname
		}
		isGroup := strings.HasSuffix(talker, "@chatroom")
		sess := Session{
			Username:      talker,
			DisplayName:   display,
			Remark:        remark,
			Nickname:      nick,
			LastTimestamp: ts,
			LastTime:      epochISO(ts),
			UnreadCount:   int(asInt64(unread)),
			IsHidden:      asInt64(hidden) != 0,
			IsGroup:       isGroup,
		}
		if isGroup && (display == "" || display == talker) {
			sess.SynthesizedDisplayName = r.unnamedRoomNameFromContacts(contacts, talker)
		}
		out = append(out, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, true, fmt.Errorf("iterate sessions: %w", err)
	}
	return out, true, nil
}

func (r *Reader) sessionsFromName2Id(ctx context.Context, contacts map[string]contactEntry) ([]Session, error) {
	dbs, derr := r.messageDBsContext(ctx)
	if derr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return []Session{}, nil
	}
	if len(dbs) == 0 {
		return []Session{}, nil
	}
	talkers := map[string]struct{}{}
	for _, mdb := range dbs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		db, err := openReadOnly(mdb.path)
		if err != nil {
			continue
		}
		rows, err := db.QueryContext(ctx, "SELECT user_name FROM Name2Id")
		if err == nil {
			for rows.Next() {
				var uname any
				if err := rows.Scan(&uname); err == nil {
					if t := strings.TrimSpace(asString(uname)); t != "" {
						talkers[t] = struct{}{}
					}
				}
			}
			_ = rows.Err()
			_ = rows.Close()
		}
		_ = db.Close()
	}
	out := make([]Session, 0, len(talkers))
	for talker := range talkers {
		ce := contacts[talker]
		display := talker
		remark, nick := "", ""
		if ce.display != "" {
			display = ce.display
			remark, nick = ce.remark, ce.nickname
		}
		lastTS := r.maxMessageTime(ctx, talker)
		isGroup := strings.HasSuffix(talker, "@chatroom")
		sess := Session{
			Username:      talker,
			DisplayName:   display,
			Remark:        remark,
			Nickname:      nick,
			LastTimestamp: lastTS,
			LastTime:      epochISO(lastTS),
			IsGroup:       isGroup,
		}
		if isGroup && (display == "" || display == talker) {
			sess.SynthesizedDisplayName = r.unnamedRoomNameFromContacts(contacts, talker)
		}
		out = append(out, sess)
	}
	return out, nil
}

func (r *Reader) maxMessageTime(ctx context.Context, talker string) int64 {
	table := "Msg_" + md5Hex(talker)
	var maxTS int64
	dbs, derr := r.messageDBsContext(ctx)
	if derr != nil {
		return 0
	}
	for _, mdb := range dbs {
		if ctx.Err() != nil {
			return maxTS
		}
		db, err := openReadOnly(mdb.path)
		if err != nil {
			continue
		}
		var exists int
		err = db.QueryRowContext(ctx, "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists)
		if err == nil {
			var ts any
			q := fmt.Sprintf(`SELECT MAX(create_time) FROM "%s"`, table)
			if err2 := db.QueryRowContext(ctx, q).Scan(&ts); err2 == nil {
				if n := asInt64(ts); n > maxTS {
					maxTS = n
				}
			}
		}
		_ = db.Close()
	}
	return maxTS
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func epochISO(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).Format(time.RFC3339)
}

// decodeContent decodes raw message_content/compress_content bytes, including
// zstd frames (magic 28 b5 2f fd). Invalid compressed payloads decode to "".
func decodeContent(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	data := raw
	if len(data) >= 4 && bytes.Equal(data[:4], zstdMagic) {
		dec, _ := zstdDecoderPool.Get().(*zstd.Decoder)
		if dec == nil {
			return ""
		}
		out, err := dec.DecodeAll(data, nil)
		zstdDecoderPool.Put(dec)
		if err != nil {
			return ""
		}
		data = out
	}
	if !utf8.Valid(data) {
		return strings.ToValidUTF8(string(data), "\uFFFD")
	}
	return string(data)
}

// GetMessages returns messages for talkerID across all message_<N>.db shards,
// filtered by create_time/after_seq and ordered chronologically.
func (r *Reader) GetMessages(ctx context.Context, talkerID string, q MessageQuery) ([]Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	talkerID = strings.TrimSpace(talkerID)
	if talkerID == "" {
		return nil, ErrInvalidTalker
	}
	allDBs, dbErr := r.messageDBsContext(ctx)
	if dbErr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, dbErr
	}
	if len(allDBs) == 0 {
		return nil, ErrNotDecrypted
	}
	msgDBs := r.filterMessageDBsByTimeRange(ctx, allDBs, q)
	table := "Msg_" + md5Hex(talkerID)
	isChatroom := strings.HasSuffix(talkerID, "@chatroom")
	out := []Message{}

	for _, mdb := range msgDBs {
		lease, err := r.borrowShard(ctx, mdb.path)
		if err != nil {
			if errors.Is(err, ErrNotDecrypted) {
				continue
			}
			return nil, err
		}
		if !lease.shard.msgTables[table] {
			lease.release()
			continue
		}
		msgs, err := r.queryMessages(ctx, lease.shard, table, talkerID, isChatroom, mdb.rel, q)
		lease.release()
		if err != nil {
			return nil, err
		}
		out = append(out, msgs...)
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time < out[j].Time
		}
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].DB < out[j].DB
	})
	if q.Limit > 0 && len(out) > q.Limit {
		if q.Latest {
			// Keep the globally newest Limit messages, still ascending.
			out = out[len(out)-q.Limit:]
		} else {
			out = out[:q.Limit]
		}
	}
	return out, nil
}

// HasMessages reports whether talkerID has at least one message matching q
// across the filtered message shards, without decoding message payloads.
// Shards are probed newest-first so active chats short-circuit on the first
// matching shard. Epoch-ms sort_seq (WeChat 4.x) tables hit the SORTSEQ index
// leaf in O(1) when q.EndTime is unset; other layouts fall back to an exact
// indexed WHERE probe matching GetMessages predicates.
func (r *Reader) HasMessages(ctx context.Context, talkerID string, q MessageQuery) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	talkerID = strings.TrimSpace(talkerID)
	if talkerID == "" {
		return false, ErrInvalidTalker
	}
	allDBs, dbErr := r.messageDBsContext(ctx)
	if dbErr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return false, cerr
		}
		return false, dbErr
	}
	if len(allDBs) == 0 {
		return false, ErrNotDecrypted
	}
	msgDBs := r.filterMessageDBsByTimeRange(ctx, allDBs, q)
	table := "Msg_" + md5Hex(talkerID)
	if !msgTableNameRe.MatchString(table) {
		return false, fmt.Errorf("invalid message table: %q", table)
	}
	for i := len(msgDBs) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		mdb := msgDBs[i]
		lease, err := r.borrowShard(ctx, mdb.path)
		if err != nil {
			if errors.Is(err, ErrNotDecrypted) {
				continue
			}
			return false, err
		}
		if !lease.shard.msgTables[table] {
			lease.release()
			continue
		}
		tm := lease.shard.tableMetaFor(ctx, table)
		var found bool
		var qerr error
		if tm.epochSort && q.EndTime <= 0 {
			found, qerr = shardHasMessageEpochSort(ctx, lease.shard.db, table, q)
		} else {
			found, qerr = shardHasMessageExact(ctx, lease.shard.db, table, q)
		}
		lease.release()
		if qerr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return false, ctxErr
			}
			return false, fmt.Errorf("probe messages in %s: %w", mdb.rel, qerr)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// shardHasMessageEpochSort probes the newest row via the sort_seq index. With
// epoch-ms sort_seq monotonic in create_time, a newest row that fails any
// monotone predicate proves no older row matches either. All provided
// monotone predicates must hold on that row. The caller must only use this
// path when q.EndTime <= 0.
func shardHasMessageEpochSort(ctx context.Context, db *sql.DB, table string, q MessageQuery) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !msgTableNameRe.MatchString(table) {
		return false, fmt.Errorf("invalid message table: %q", table)
	}
	var createTimeRaw, sortSeqRaw any
	err := db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT create_time, sort_seq FROM "%s" ORDER BY sort_seq DESC LIMIT 1`, table),
	).Scan(&createTimeRaw, &sortSeqRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	ct := asInt64(createTimeRaw)
	ss := asInt64(sortSeqRaw)
	if q.WatermarkTS > 0 && !(ct > q.WatermarkTS || (ct == q.WatermarkTS && ss > q.WatermarkSeq)) {
		return false, nil
	}
	if q.StartTime > 0 && ct < q.StartTime {
		return false, nil
	}
	if q.AfterSeq > 0 && ss <= q.AfterSeq {
		return false, nil
	}
	return true, nil
}

// shardHasMessageExact probes existence using the exact GetMessages predicate
// set, relying on the caller-selected create_time/sort_seq indexes.
func shardHasMessageExact(ctx context.Context, db *sql.DB, table string, q MessageQuery) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !msgTableNameRe.MatchString(table) {
		return false, fmt.Errorf("invalid message table: %q", table)
	}
	where := make([]string, 0, 4)
	args := make([]any, 0, 5)
	if q.WatermarkTS > 0 {
		where = append(where, "(create_time > ? OR (create_time = ? AND sort_seq > ?))")
		args = append(args, q.WatermarkTS, q.WatermarkTS, q.WatermarkSeq)
	}
	if q.StartTime > 0 {
		where = append(where, "create_time >= ?")
		args = append(args, q.StartTime)
	}
	if q.EndTime > 0 {
		where = append(where, "create_time <= ?")
		args = append(args, q.EndTime)
	}
	if q.AfterSeq > 0 {
		where = append(where, "sort_seq > ?")
		args = append(args, q.AfterSeq)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	var one int
	err := db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT 1 FROM "%s"%s LIMIT 1`, table, clause), args...,
	).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// GetMessagesBeforeWatermark returns up to limit messages whose exact compound
// position is at or before (wmTS, wmSeq), restricted to create_time >= minTS.
// The compound upper bound is pushed into SQL before LIMIT for both epoch-ms
// sort_seq and small sort_seq tables; results are merged and sorted globally
// ascending by (Time, Seq) before taking the trailing limit messages.
func (r *Reader) GetMessagesBeforeWatermark(ctx context.Context, talkerID string, wmTS, wmSeq, minTS int64, limit int) ([]Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	talkerID = strings.TrimSpace(talkerID)
	if talkerID == "" {
		return nil, ErrInvalidTalker
	}
	if wmTS <= 0 || limit <= 0 {
		return []Message{}, nil
	}
	if minTS <= 0 {
		minTS = wmTS - 72*3600
	}
	allDBs, dbErr := r.messageDBsContext(ctx)
	if dbErr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, dbErr
	}
	if len(allDBs) == 0 {
		return nil, ErrNotDecrypted
	}
	msgDBs := r.filterMessageDBsByTimeRange(ctx, allDBs, MessageQuery{StartTime: minTS, EndTime: wmTS})
	table := "Msg_" + md5Hex(talkerID)
	isChatroom := strings.HasSuffix(talkerID, "@chatroom")
	out := []Message{}
	for _, mdb := range msgDBs {
		lease, err := r.borrowShard(ctx, mdb.path)
		if err != nil {
			if errors.Is(err, ErrNotDecrypted) {
				continue
			}
			return nil, err
		}
		if !lease.shard.msgTables[table] {
			lease.release()
			continue
		}
		tm := lease.shard.tableMetaFor(ctx, table)
		var clause string
		var args []any
		if tm.epochSort {
			parts := make([]string, 0, 2)
			if minTS > 0 {
				parts = append(parts, "sort_seq >= ?")
				args = append(args, minTS*1000)
			}
			parts = append(parts, "(create_time < ? OR (create_time = ? AND sort_seq <= ?))")
			args = append(args, wmTS, wmTS, wmSeq)
			clause = " WHERE " + strings.Join(parts, " AND ")
		} else {
			parts := make([]string, 0, 2)
			if minTS > 0 {
				parts = append(parts, "create_time >= ?")
				args = append(args, minTS)
			}
			parts = append(parts, "(create_time < ? OR (create_time = ? AND sort_seq <= ?))")
			args = append(args, wmTS, wmTS, wmSeq)
			clause = " WHERE " + strings.Join(parts, " AND ")
		}
		msgs, qerr := r.queryMessagesSQLWithMeta(ctx, lease.shard.db, table, talkerID, isChatroom, mdb.rel,
			clause, args, "DESC", limit, shardSQLMeta(lease.shard, tm, tm.epochSort))
		lease.release()
		if qerr != nil {
			return nil, qerr
		}
		out = append(out, msgs...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time < out[j].Time
		}
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].DB < out[j].DB
	})
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// shardStartTime returns the shard's TimeStamp start time through the cached
// shard handle so the TimeStamp query runs once per file version instead of
// re-opening every message_*.db on every GetMessages call.
func (r *Reader) shardStartTime(ctx context.Context, path string) int64 {
	lease, err := r.borrowShard(ctx, path)
	if err != nil {
		return 0
	}
	ts := lease.shard.startTime
	lease.release()
	return ts
}

// filterMessageDBsByTimeRange prunes message shards whose TimeStamp-derived
// [StartTime, EndTime) window cannot overlap the requested create_time range.
// Shards with an unknown StartTime (0) are always included for safety.
func (r *Reader) filterMessageDBsByTimeRange(ctx context.Context, dbs []messageDB, q MessageQuery) []messageDB {
	if len(dbs) == 0 {
		return dbs
	}
	if q.StartTime <= 0 && q.WatermarkTS <= 0 && q.EndTime <= 0 {
		return dbs
	}
	for i := range dbs {
		dbs[i].startTime = r.shardStartTime(ctx, dbs[i].path)
	}
	sort.SliceStable(dbs, func(i, j int) bool {
		if dbs[i].startTime != dbs[j].startTime {
			return dbs[i].startTime < dbs[j].startTime
		}
		return dbs[i].shard < dbs[j].shard
	})
	for i := range dbs {
		if i == len(dbs)-1 {
			dbs[i].endTime = math.MaxInt64
		} else if dbs[i+1].startTime > 0 {
			dbs[i].endTime = dbs[i+1].startTime
		} else {
			dbs[i].endTime = math.MaxInt64
		}
	}
	lower := int64(0)
	if q.StartTime > lower {
		lower = q.StartTime
	}
	if q.WatermarkTS > lower {
		lower = q.WatermarkTS
	}
	upper := q.EndTime
	out := make([]messageDB, 0, len(dbs))
	for _, mdb := range dbs {
		if mdb.startTime == 0 {
			out = append(out, mdb)
			continue
		}
		if upper > 0 && mdb.startTime > upper {
			continue
		}
		if lower > 0 && mdb.endTime < lower {
			continue
		}
		out = append(out, mdb)
	}
	return out
}

// shardsForRange resolves the message shards whose TimeStamp-derived window
// can overlap [startTime, endTime] once, ordered newest shard first so search
// can stop early on recent matches.
func (r *Reader) shardsForRange(ctx context.Context, startTime, endTime int64) []messageDB {
	all, derr := r.messageDBsContext(ctx)
	if derr != nil || len(all) == 0 {
		return nil
	}
	pruned := r.filterMessageDBsByTimeRange(ctx, all, MessageQuery{
		StartTime: startTime,
		EndTime:   endTime,
	})
	for i, j := 0, len(pruned)-1; i < j; i, j = i+1, j-1 {
		pruned[i], pruned[j] = pruned[j], pruned[i]
	}
	return pruned
}

// loadMessageTableNames returns the set of Msg_<md5> message tables present in
// one shard database.
func loadMessageTableNames(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'Msg_%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name any
		if err := rows.Scan(&name); err != nil {
			continue
		}
		if t := strings.TrimSpace(asString(name)); t != "" {
			out[t] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Reader) queryMessages(ctx context.Context, sh *cachedShard, table, talkerID string, isChatroom bool, rel string, q MessageQuery) ([]Message, error) {
	where := make([]string, 0, 4)
	args := make([]any, 0, 6)
	if q.WatermarkTS > 0 {
		where = append(where, "(create_time > ? OR (create_time = ? AND sort_seq > ?))")
		args = append(args, q.WatermarkTS, q.WatermarkTS, q.WatermarkSeq)
	}
	if q.StartTime > 0 {
		where = append(where, "create_time >= ?")
		args = append(args, q.StartTime)
	}
	if q.EndTime > 0 {
		where = append(where, "create_time <= ?")
		args = append(args, q.EndTime)
	}
	if q.AfterSeq > 0 {
		where = append(where, "sort_seq > ?")
		args = append(args, q.AfterSeq)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}
	order := "ASC"
	if q.Latest {
		order = "DESC"
	}
	limit := 0
	if q.Limit > 0 {
		limit = q.Limit
	}
	tm := sh.tableMetaFor(ctx, table)
	return r.queryMessagesSQLWithMeta(ctx, sh.db, table, talkerID, isChatroom, rel, clause, args, order, limit,
		shardSQLMeta(sh, tm, false))
}

var msgTableNameRe = regexp.MustCompile(`^Msg_[0-9a-f]{32}$`)

const epochMillisSortSeqMin int64 = 1_000_000_000_000

// usesEpochMillisSortSeq reports whether table stores WeChat 4.x epoch-ms
// sort_seq values (create_time*1000 + subsecond, >= 1e12). MAX(sort_seq) is a
// single leaf lookup on the SORTSEQ index, so this check is O(1).
func usesEpochMillisSortSeq(ctx context.Context, db *sql.DB, table string) bool {
	if db == nil || !msgTableNameRe.MatchString(table) {
		return false
	}
	var maxSeq any
	if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT MAX(sort_seq) FROM "%s"`, table)).Scan(&maxSeq); err != nil {
		return false
	}
	return asInt64(maxSeq) >= epochMillisSortSeqMin
}

// hasColumn reports whether table contains col, using PRAGMA table_info.
// table must be a validated Msg_<32hex> table name. Any inspection error
// degrades safely to false.
func hasColumn(ctx context.Context, db *sql.DB, table, col string) bool {
	if !msgTableNameRe.MatchString(table) || strings.TrimSpace(col) == "" {
		return false
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info("%s")`, table))
	if err != nil {
		return false
	}
	defer rows.Close()
	want := strings.ToLower(strings.TrimSpace(col))
	for rows.Next() {
		var cid any
		var name, typ, notnull, dflt, pk any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return false
		}
		if strings.ToLower(strings.TrimSpace(asString(name))) == want {
			return true
		}
	}
	return false
}

// loadName2Id maps Name2Id integer IDs to user names. WeChat 4.x stores
// (user_name TEXT, is_session INTEGER) with an implicit rowid; some schema
// variants expose an explicit id column. Missing tables or columns degrade to
// an empty map so callers fall back to status-based attribution.
func loadName2Id(ctx context.Context, db *sql.DB) map[int64]string {
	out := map[int64]string{}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info("Name2Id")`)
	if err != nil {
		return out
	}
	hasUserName := false
	hasID := false
	for rows.Next() {
		var cid any
		var name, typ, notnull, dflt, pk any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return out
		}
		switch strings.ToLower(strings.TrimSpace(asString(name))) {
		case "user_name":
			hasUserName = true
		case "id":
			hasID = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out
	}
	_ = rows.Close()
	if !hasUserName {
		return out
	}
	idCol := "rowid"
	if hasID {
		idCol = "id"
	}
	q := fmt.Sprintf(`SELECT %s, user_name FROM "Name2Id"`, idCol)
	nameRows, err := db.QueryContext(ctx, q)
	if err != nil {
		return out
	}
	defer nameRows.Close()
	for nameRows.Next() {
		var idVal, uname any
		if err := nameRows.Scan(&idVal, &uname); err != nil {
			continue
		}
		name := strings.TrimSpace(asString(uname))
		if name == "" {
			continue
		}
		out[asInt64(idVal)] = name
	}
	return out
}

// resolveSenderAttribution deterministically resolves self/other identity for
// one WeChat 4.x message from real_sender_id + Name2Id, chatroom ":\n" prefix
// and SelfWxid, falling back to the legacy status == 2 convention.
func resolveSenderAttribution(status int64, talkerID string, localType int, realSenderID *int64, idMap map[int64]string, selfWxid, parsedChatroomSender string) (isSelf bool, mappedSender string) {
	isChatroom := strings.HasSuffix(talkerID, "@chatroom")
	mapped := ""
	if realSenderID != nil && idMap != nil {
		mapped = strings.TrimSpace(idMap[*realSenderID])
	}
	if mapped != "" {
		if selfWxid != "" {
			return mapped == selfWxid, mapped
		}
		if !isChatroom && localType != 10000 {
			return mapped != talkerID, mapped
		}
	}
	if isChatroom && parsedChatroomSender != "" && selfWxid != "" {
		return parsedChatroomSender == selfWxid, parsedChatroomSender
	}
	return status == 2, mapped
}

// isWeChatImageXML reports whether s is a raw WeChat image XML payload such as
// `<?xml version="1.0"?><msg><img aeskey="..." md5="..."/></msg>`. These
// payloads carry CDN metadata and aeskey attributes that must never be exposed
// as message content.
func isWeChatImageXML(s string) bool {
	trimmed := strings.TrimSpace(s)
	trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "\ufeff"))
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "<?xml") ||
		strings.HasPrefix(lower, "<msg") ||
		strings.HasPrefix(lower, "<img") {
		return true
	}
	return strings.Contains(lower, "<msg") && strings.Contains(lower, "<img")
}

// messageSQLMeta carries per-shard state preloaded by batch callers so
// queryMessagesSQLWithMeta does not re-inspect sqlite_master or reload Name2Id
// for every talker.
type messageSQLMeta struct {
	skipTableCheck bool
	idMap          map[int64]string
	idMapLoaded    bool
	orderBySortSeq bool
	hasRealSender  bool
	hasPackedInfo  bool
	columnsLoaded  bool
}

// queryMessagesSQL executes one bounded message query against an already-open
// shard database. clause must be empty or start with " WHERE ".
func (r *Reader) queryMessagesSQL(ctx context.Context, db *sql.DB, table, talkerID string, isChatroom bool, rel, clause string, args []any, order string, limit int) ([]Message, error) {
	return r.queryMessagesSQLWithMeta(ctx, db, table, talkerID, isChatroom, rel, clause, args, order, limit, messageSQLMeta{})
}

func (r *Reader) queryMessagesSQLWithMeta(ctx context.Context, db *sql.DB, table, talkerID string, isChatroom bool, rel, clause string, args []any, order string, limit int, meta messageSQLMeta) ([]Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !msgTableNameRe.MatchString(table) {
		return nil, fmt.Errorf("invalid message table: %q", table)
	}
	if !meta.skipTableCheck {
		var exists int
		err := db.QueryRowContext(ctx, "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, fmt.Errorf("inspect message table in %s: %w", rel, err)
		}
	}
	if order != "DESC" {
		order = "ASC"
	}
	hasRealSender := meta.hasRealSender
	hasPackedInfo := meta.hasPackedInfo
	if !meta.columnsLoaded {
		hasRealSender = hasColumn(ctx, db, table, "real_sender_id")
		hasPackedInfo = hasColumn(ctx, db, table, "packed_info_data")
	}
	cols := "sort_seq, create_time, local_type, message_content, compress_content, status, source"
	if hasRealSender {
		cols += ", real_sender_id"
	}
	if hasPackedInfo {
		cols += ", packed_info_data"
	}
	orderClause := fmt.Sprintf("ORDER BY create_time %s, sort_seq %s", order, order)
	if meta.orderBySortSeq {
		orderClause = fmt.Sprintf("ORDER BY sort_seq %s", order)
	}
	sqlStr := fmt.Sprintf(
		`SELECT %s FROM "%s"%s %s`,
		cols, table, clause, orderClause,
	)
	queryArgs := append([]any(nil), args...)
	if limit > 0 {
		sqlStr += " LIMIT ?"
		queryArgs = append(queryArgs, limit)
	}
	// Load Name2Id before opening the message cursor: the read-only connection
	// pool is capped at one connection.
	var idMap map[int64]string
	if hasRealSender {
		if meta.idMapLoaded {
			idMap = meta.idMap
		} else {
			idMap = loadName2Id(ctx, db)
		}
	}
	rows, err := db.QueryContext(ctx, sqlStr, queryArgs...)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("query messages in %s: %w", rel, err)
	}
	defer rows.Close()
	selfWxid := strings.TrimSpace(r.SelfWxid)

	var out []Message
	for rows.Next() {
		var seq, createTime, localType, status any
		var mc, cc, src any
		var realSenderRaw any
		var packedRaw any
		dest := []any{&seq, &createTime, &localType, &mc, &cc, &status, &src}
		if hasRealSender {
			dest = append(dest, &realSenderRaw)
		}
		if hasPackedInfo {
			dest = append(dest, &packedRaw)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan message in %s: %w", rel, err)
		}
		var realSenderID *int64
		if hasRealSender && realSenderRaw != nil {
			v := asInt64(realSenderRaw)
			realSenderID = &v
		}
		text := decodeContent(asBytes(mc))
		compressed := false
		if text == "" {
			text = decodeContent(asBytes(cc))
			compressed = text != ""
		}
		source := asString(src)
		sourceXML := decodeContent(asBytes(src))
		content := text
		sender := ""
		if isChatroom && text != "" {
			if idx := strings.Index(text, ":\n"); idx > 0 && idx < 60 {
				sender = text[:idx]
				content = text[idx+2:]
			} else if strings.HasPrefix(source, "wxid_") {
				sender = source
			}
		}
		parsedChatroomSender := ""
		if isChatroom {
			parsedChatroomSender = sender
		}
		localTypeVal := asInt64(localType)
		msgType := int(localTypeVal & 0xFFFF)
		highSubtype := int(uint64(localTypeVal) >> 32)
		imageID := ""
		if msgType == 3 {
			// Extract the image ID before scrubbing raw image XML content.
			imageID = ExtractImageID(asBytes(packedRaw), text)
			trimmed := strings.TrimSpace(content)
			if trimmed == "" || isWeChatImageXML(content) {
				content = "[图片]"
			}
		}
		var appMsgType int
		var appMsgNoise bool
		var quote *MessageQuote
		var attachment *MessageAttachment
		var card *MessageCard
		if msgType == 49 {
			parsed := ParseAppMsg(content, highSubtype)
			content = parsed.DisplayText
			appMsgType = parsed.Subtype
			appMsgNoise = parsed.IsNoise
			quote = parsed.Quote
			attachment = parsed.Attachment
			card = parsed.Card
		}
		if msgType != 3 && msgType != 49 && needsContentFormatting(msgType, content) {
			content = FormatWeChatMessageContent(msgType, content, func(member string) string {
				member = strings.TrimSpace(member)
				if member == "" {
					return ""
				}
				return r.ResolveSenderDisplayName(ctx, talkerID, member)
			})
		}
		isSystemNotice := msgType == 10000 || msgType == 10002
		atSelf, atAllMeta, hasOtherMention, atOthers := parseAtUserList(sourceXML, selfWxid, func(member string) string {
			return r.ResolveSenderDisplayName(ctx, talkerID, member)
		})
		// AtAllText only honors the sender's own authored text (never quoted
		// ReferContent, forwarded cards or attachment display text).
		atAllText := false
		if isChatroom && !isSystemNotice {
			authored := Message{Type: msgType, Content: content, Quote: quote, Card: card, Attachment: attachment}.AuthoredText()
			atAllText = containsAtAllText(authored)
		}
		atAll := atAllMeta || atAllText
		isSelf, mappedSender := resolveSenderAttribution(
			asInt64(status), talkerID, msgType, realSenderID, idMap, selfWxid, parsedChatroomSender,
		)
		if isSystemNotice {
			isSelf = false
			sender = ""
			mappedSender = ""
		}
		if isSelf {
			sender = "我"
		} else if !isSystemNotice && sender == "" && mappedSender != "" && (!isChatroom || mappedSender != talkerID) {
			sender = mappedSender
		}
		senderName := ""
		if isSystemNotice {
			senderName = "系统消息"
		} else if isSelf {
			senderName = "我"
		} else if sender != "" {
			senderName = r.ResolveSenderDisplayName(ctx, talkerID, sender)
		} else if !isChatroom {
			senderName = r.ResolveSenderDisplayName(ctx, talkerID, talkerID)
		}
		ct := asInt64(createTime)
		out = append(out, Message{
			Talker:          talkerID,
			Seq:             asInt64(seq),
			Time:            ct,
			TimeISO:         epochISO(ct),
			Type:            msgType,
			Content:         content,
			IsSelf:          isSelf,
			Sender:          sender,
			SenderName:      senderName,
			Source:          source,
			DB:              rel,
			ImageID:         imageID,
			Compressed:      compressed,
			AppMsgType:      appMsgType,
			AppMsgNoise:     appMsgNoise,
			Quote:           quote,
			Attachment:      attachment,
			Card:            card,
			AtSelf:          atSelf,
			AtAll:           atAll,
			AtAllMeta:       atAllMeta,
			AtAllText:       atAllText,
			HasOtherMention: hasOtherMention,
			AtOthers:        atOthers,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate messages in %s: %w", rel, err)
	}
	return out, nil
}
