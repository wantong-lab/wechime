// Package testutil builds realistic synthetic SQLCipher 4 WeChat 4.x
// databases for end-to-end tests. It is imported only by tests and never
// touches real user data.
package testutil

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"
)

const (
	PageSize    = 4096
	SaltSize    = 16
	IVSize      = 16
	HMACSize    = 64
	ReserveSize = IVSize + HMACSize
	UsableSize  = PageSize - ReserveSize
	RawKeySize  = 32
)

// Contact is a synthetic contact row.
type Contact struct {
	Username string
	Remark   string
	NickName string
}

// ChatRoomRow is a synthetic chat_room row with a raw ext_buffer payload.
type ChatRoomRow struct {
	Username  string
	Owner     string
	ExtBuffer []byte
}

// StrangerRow is a synthetic stranger row.
type StrangerRow struct {
	Username string
	Remark   string
	NickName string
}

// SessionRow is a synthetic SessionTable row.
type SessionRow struct {
	Username      string
	Unread        int
	Hidden        bool
	LastTimestamp int64
	SortTimestamp int64
}

// MessageRow is a synthetic message row in a per-talker Msg table.
type MessageRow struct {
	Talker            string
	Seq               int64
	Time              int64
	Type              int
	Content           string
	CompressContent   string // zstd-compressed into compress_content (message_content NULL)
	RawMessageContent []byte
	RawCompress       []byte
	IsSelf            bool
	StatusOverride    *int
	Source            string
	RawSource         []byte // raw source BLOB (e.g. zstd-compressed <msgsource> XML)
	CompressSource    string // zstd-compressed into the source column
	PackedInfoData    string // optional packed_info_data payload (e.g. image id)
	// RealSenderID optionally populates the WeChat 4.x real_sender_id column
	// when IncludeRealSenderID is enabled.
	RealSenderID *int64
}

// SyntheticAccountOptions configures BuildSyntheticAccount.
type SyntheticAccountOptions struct {
	Wxid               string
	FolderSuffix       string
	KeyHex             string // optional fixed key for all DBs
	Contacts           []Contact
	ChatRooms          []ChatRoomRow
	Strangers          []StrangerRow
	Sessions           []SessionRow
	Messages           []MessageRow
	Shard              int // message shard for Messages (default 4)
	ExtraMessageShards map[int][]MessageRow
	// ShardTimestamps optionally populates each message shard's TimeStamp table
	// with one row. Shards absent from the map keep no TimeStamp table.
	ShardTimestamps map[int]int64
	ContactVariant  string // default | user_name | username_nickname
	SkipContactDB   bool
	SkipSessionDB   bool
	IncludeNoiseDBs bool // default true if using zero value? set explicitly true in helper

	// WeChat 4.x/4.2.x attribution and key-derivation fixtures.
	Name2IdWithSession   bool     // create Name2Id(user_name, is_session) with implicit rowid
	Name2IdExtraUsers    []string // extra Name2Id users appended after talkers (e.g. self wxid)
	SkipName2Id          bool     // omit Name2Id table entirely
	IncludeRealSenderID  bool     // add real_sender_id column to Msg_<md5> tables
	IncludePackedInfo    bool     // add packed_info_data column to Msg_<md5> tables
	MasterPassphraseHex  string   // optional 64-hex master passphrase; per-DB keys are PBKDF2-derived
	MasterPassphraseIter int      // PBKDF2 iterations for MasterPassphraseHex (default 256000)
}

// SyntheticAccount describes generated synthetic WeChat files.
type SyntheticAccount struct {
	Root         string
	Wxid         string
	FolderName   string
	AccountDir   string
	DBStorageDir string
	Keys         map[string]string
	RawKeys      map[string][]byte
}

// BuildSyntheticAccount creates an encrypted synthetic WeChat 4.x account
// under root (the xwechat_files directory).
func BuildSyntheticAccount(root string, opts SyntheticAccountOptions) (*SyntheticAccount, error) {
	if strings.TrimSpace(opts.Wxid) == "" {
		opts.Wxid = "wxid_synthetic_test"
	}
	if strings.TrimSpace(opts.FolderSuffix) == "" {
		opts.FolderSuffix = "a1b2"
	}
	shard := opts.Shard
	if shard <= 0 {
		shard = 4
	}
	folder := opts.Wxid + "_" + opts.FolderSuffix
	accountDir := filepath.Join(root, folder)
	dbStorage := filepath.Join(accountDir, "db_storage")
	if err := os.MkdirAll(dbStorage, 0o700); err != nil {
		return nil, err
	}
	workDir, err := os.MkdirTemp("", "wxsynth-plain-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workDir)

	acct := &SyntheticAccount{
		Root:         root,
		Wxid:         opts.Wxid,
		FolderName:   folder,
		AccountDir:   accountDir,
		DBStorageDir: dbStorage,
		Keys:         map[string]string{},
		RawKeys:      map[string][]byte{},
	}

	newKey := func(rel string) ([]byte, error) {
		if strings.TrimSpace(opts.KeyHex) != "" {
			k, err := hex.DecodeString(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(opts.KeyHex), "0x"), "0X"))
			if err != nil || len(k) != RawKeySize {
				return nil, errors.New("invalid KeyHex")
			}
			return k, nil
		}
		k := make([]byte, RawKeySize)
		if _, err := rand.Read(k); err != nil {
			return nil, err
		}
		return k, nil
	}
	var masterPass []byte
	if strings.TrimSpace(opts.MasterPassphraseHex) != "" {
		mpHex := strings.TrimSpace(opts.MasterPassphraseHex)
		mpHex = strings.TrimPrefix(strings.TrimPrefix(mpHex, "0x"), "0X")
		k, err := hex.DecodeString(mpHex)
		if err != nil || len(k) != RawKeySize {
			return nil, errors.New("invalid MasterPassphraseHex")
		}
		masterPass = k
	}
	emit := func(rel, plainPath string) error {
		salt := make([]byte, SaltSize)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		var key []byte
		if masterPass != nil {
			iter := opts.MasterPassphraseIter
			if iter <= 0 {
				iter = 256000
			}
			derived, derr := pbkdf2.Key(sha512.New, string(masterPass), salt, iter, RawKeySize)
			if derr != nil {
				return fmt.Errorf("derive master key for %s: %w", rel, derr)
			}
			key = derived
		} else {
			var err error
			key, err = newKey(rel)
			if err != nil {
				return err
			}
		}
		if err := TransformReserve80File(plainPath); err != nil {
			return fmt.Errorf("transform %s: %w", rel, err)
		}
		if err := verifyPlainReadable(plainPath); err != nil {
			return fmt.Errorf("verify transformed %s: %w", rel, err)
		}
		out := filepath.Join(dbStorage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return err
		}
		if err := EncryptSQLCipher4(plainPath, out, key, salt); err != nil {
			return fmt.Errorf("encrypt %s: %w", rel, err)
		}
		acct.Keys[rel] = hex.EncodeToString(key)
		acct.RawKeys[rel] = key
		return nil
	}

	// Auto-derive contacts/sessions when nil.
	allMsgsByShard := map[int][]MessageRow{}
	if len(opts.Messages) > 0 {
		allMsgsByShard[shard] = append(allMsgsByShard[shard], opts.Messages...)
	}
	for sh, rows := range opts.ExtraMessageShards {
		allMsgsByShard[sh] = append(allMsgsByShard[sh], rows...)
	}
	talkers := map[string]struct{}{}
	maxTime := map[string]int64{}
	for _, rows := range allMsgsByShard {
		for _, m := range rows {
			if m.Talker != "" {
				talkers[m.Talker] = struct{}{}
				if m.Time > maxTime[m.Talker] {
					maxTime[m.Talker] = m.Time
				}
			}
		}
	}
	contacts := opts.Contacts
	if contacts == nil {
		names := make([]string, 0, len(talkers))
		for t := range talkers {
			names = append(names, t)
		}
		sort.Strings(names)
		for _, t := range names {
			contacts = append(contacts, Contact{Username: t, Remark: "测试联系人", NickName: "联系人"})
		}
	}
	sessions := opts.Sessions
	if sessions == nil {
		names := make([]string, 0, len(talkers))
		for t := range talkers {
			names = append(names, t)
		}
		sort.Strings(names)
		for _, t := range names {
			sessions = append(sessions, SessionRow{
				Username:      t,
				LastTimestamp: maxTime[t],
				SortTimestamp: maxTime[t],
			})
		}
	}

	// contact/contact.db
	if !opts.SkipContactDB {
		plain := filepath.Join(workDir, "contact.db")
		if err := createContactDB(plain, opts.ContactVariant, contacts, opts.ChatRooms, opts.Strangers); err != nil {
			return nil, err
		}
		if err := emit("contact/contact.db", plain); err != nil {
			return nil, err
		}
	}
	// session/session.db
	if !opts.SkipSessionDB {
		plain := filepath.Join(workDir, "session.db")
		if err := createSessionDB(plain, sessions); err != nil {
			return nil, err
		}
		if err := emit("session/session.db", plain); err != nil {
			return nil, err
		}
	}
	// message/message_<N>.db
	shards := make([]int, 0, len(allMsgsByShard))
	for sh := range allMsgsByShard {
		shards = append(shards, sh)
	}
	sort.Ints(shards)
	for _, sh := range shards {
		rows := allMsgsByShard[sh]
		if len(rows) == 0 {
			continue
		}
		plain := filepath.Join(workDir, fmt.Sprintf("message_%d.db", sh))
		var shardTS int64
		hasShardTS := false
		if opts.ShardTimestamps != nil {
			shardTS, hasShardTS = opts.ShardTimestamps[sh]
		}
		if err := createMessageDB(plain, rows, opts, shardTS, hasShardTS); err != nil {
			return nil, err
		}
		if err := emit(fmt.Sprintf("message/message_%d.db", sh), plain); err != nil {
			return nil, err
		}
	}

	if opts.IncludeNoiseDBs {
		noise := map[string][]byte{
			"contact/contact_fts.db":            make([]byte, PageSize),
			"message/message_fts.db":            make([]byte, PageSize),
			"message/media_0.db":                make([]byte, PageSize),
			"message/biz_message_0.db":          make([]byte, PageSize),
			"message/message_resource.db":       make([]byte, PageSize),
			"contact/contact.db.factory/old.db": make([]byte, PageSize),
		}
		for rel, data := range noise {
			if _, err := rand.Read(data); err != nil {
				return nil, err
			}
			p := filepath.Join(dbStorage, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(p, data, 0o600); err != nil {
				return nil, err
			}
		}
	}
	return acct, nil
}

func openPlainDB(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	q := u.Query()
	q.Add("_pragma", "page_size(4096)")
	q.Add("_pragma", "journal_mode(DELETE)")
	q.Add("_pragma", "synchronous(OFF)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA page_size=4096"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec("PRAGMA journal_mode=DELETE"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func vacuumAndClose(db *sql.DB, path string) error {
	if _, err := db.Exec("VACUUM"); err != nil {
		db.Close()
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	for _, side := range []string{"-journal", "-wal", "-shm"} {
		_ = os.Remove(path + side)
	}
	return nil
}

func createContactDB(path, variant string, contacts []Contact, rooms []ChatRoomRow, strangers []StrangerRow) error {
	db, err := openPlainDB(path)
	if err != nil {
		return err
	}
	var schema, insert string
	switch variant {
	case "user_name":
		schema = `CREATE TABLE contact (user_name TEXT, remark TEXT, nick_name TEXT)`
		insert = `INSERT INTO contact(user_name, remark, nick_name) VALUES (?,?,?)`
	case "username_nickname":
		schema = `CREATE TABLE contact (username TEXT, remark TEXT, nickname TEXT)`
		insert = `INSERT INTO contact(username, remark, nickname) VALUES (?,?,?)`
	default:
		schema = `CREATE TABLE contact (username TEXT, remark TEXT, nick_name TEXT)`
		insert = `INSERT INTO contact(username, remark, nick_name) VALUES (?,?,?)`
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return err
	}
	for _, c := range contacts {
		if _, err := db.Exec(insert, c.Username, c.Remark, c.NickName); err != nil {
			db.Close()
			return err
		}
	}
	if rooms != nil {
		if _, err := db.Exec(`CREATE TABLE chat_room (username TEXT, owner TEXT, ext_buffer BLOB)`); err != nil {
			db.Close()
			return err
		}
		for _, r := range rooms {
			if _, err := db.Exec(`INSERT INTO chat_room(username, owner, ext_buffer) VALUES (?,?,?)`,
				r.Username, r.Owner, r.ExtBuffer); err != nil {
				db.Close()
				return err
			}
		}
	}
	if strangers != nil {
		if _, err := db.Exec(`CREATE TABLE stranger (username TEXT, remark TEXT, nick_name TEXT)`); err != nil {
			db.Close()
			return err
		}
		for _, st := range strangers {
			if _, err := db.Exec(`INSERT INTO stranger(username, remark, nick_name) VALUES (?,?,?)`,
				st.Username, st.Remark, st.NickName); err != nil {
				db.Close()
				return err
			}
		}
	}
	return vacuumAndClose(db, path)
}

func createSessionDB(path string, sessions []SessionRow) error {
	db, err := openPlainDB(path)
	if err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE TABLE SessionTable (
		username TEXT, unread_count INTEGER, is_hidden INTEGER, last_timestamp INTEGER, sort_timestamp INTEGER
	)`); err != nil {
		db.Close()
		return err
	}
	for _, s := range sessions {
		hidden := 0
		if s.Hidden {
			hidden = 1
		}
		if _, err := db.Exec(`INSERT INTO SessionTable(username, unread_count, is_hidden, last_timestamp, sort_timestamp) VALUES (?,?,?,?,?)`,
			s.Username, s.Unread, hidden, s.LastTimestamp, s.SortTimestamp); err != nil {
			db.Close()
			return err
		}
	}
	return vacuumAndClose(db, path)
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func zstdCompress(s string) ([]byte, error) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		return nil, err
	}
	defer enc.Close()
	return enc.EncodeAll([]byte(s), nil), nil
}

func createMessageDB(path string, rows []MessageRow, opts SyntheticAccountOptions, shardTS int64, hasShardTS bool) error {
	db, err := openPlainDB(path)
	if err != nil {
		return err
	}
	if hasShardTS {
		if _, err := db.Exec(`CREATE TABLE TimeStamp (timestamp INTEGER)`); err != nil {
			db.Close()
			return err
		}
		if _, err := db.Exec(`INSERT INTO TimeStamp(timestamp) VALUES (?)`, shardTS); err != nil {
			db.Close()
			return err
		}
	}
	if !opts.SkipName2Id {
		name2idSchema := `CREATE TABLE Name2Id (user_name TEXT)`
		if opts.Name2IdWithSession {
			name2idSchema = `CREATE TABLE Name2Id (user_name TEXT, is_session INTEGER)`
		}
		if _, err := db.Exec(name2idSchema); err != nil {
			db.Close()
			return err
		}
	}
	talkers := map[string]struct{}{}
	byTalker := map[string][]MessageRow{}
	for _, r := range rows {
		if r.Talker == "" {
			continue
		}
		talkers[r.Talker] = struct{}{}
		byTalker[r.Talker] = append(byTalker[r.Talker], r)
	}
	names := make([]string, 0, len(talkers))
	for t := range talkers {
		names = append(names, t)
	}
	sort.Strings(names)
	if !opts.SkipName2Id {
		insertName := func(name string) error {
			if opts.Name2IdWithSession {
				_, e := db.Exec(`INSERT INTO Name2Id(user_name, is_session) VALUES (?,?)`, name, 0)
				return e
			}
			_, e := db.Exec(`INSERT INTO Name2Id(user_name) VALUES (?)`, name)
			return e
		}
		for _, t := range names {
			if err := insertName(t); err != nil {
				db.Close()
				return err
			}
		}
		for _, extra := range opts.Name2IdExtraUsers {
			extra = strings.TrimSpace(extra)
			if extra == "" {
				continue
			}
			if err := insertName(extra); err != nil {
				db.Close()
				return err
			}
		}
	}
	for _, t := range names {
		table := `Msg_` + md5Hex(t)
		msgSchema := `sort_seq INTEGER, create_time INTEGER, local_type INTEGER,
			message_content BLOB, compress_content BLOB, status INTEGER, source TEXT`
		if opts.IncludeRealSenderID {
			msgSchema += `, real_sender_id INTEGER`
		}
		if opts.IncludePackedInfo {
			msgSchema += `, packed_info_data BLOB`
		}
		if _, err := db.Exec(fmt.Sprintf(`CREATE TABLE "%s" (%s)`, table, msgSchema)); err != nil {
			db.Close()
			return err
		}
		for _, r := range byTalker[t] {
			var mc, cc any
			if r.RawMessageContent != nil {
				mc = r.RawMessageContent
			} else if r.RawCompress != nil {
				cc = r.RawCompress
			} else if r.CompressContent != "" {
				z, err := zstdCompress(r.CompressContent)
				if err != nil {
					db.Close()
					return err
				}
				cc = z
			} else if r.Content != "" {
				mc = r.Content
			}
			status := 0
			if r.IsSelf {
				status = 2
			}
			if r.StatusOverride != nil {
				status = *r.StatusOverride
			}
			typ := r.Type
			if typ == 0 {
				typ = 1
			}
			cols := `sort_seq, create_time, local_type, message_content, compress_content, status, source`
			placeholders := `?,?,?,?,?,?,?`
			var sourceVal any = r.Source
			if r.RawSource != nil {
				sourceVal = r.RawSource
			} else if r.CompressSource != "" {
				z, err := zstdCompress(r.CompressSource)
				if err != nil {
					db.Close()
					return err
				}
				sourceVal = z
			}
			args := []any{r.Seq, r.Time, typ, mc, cc, status, sourceVal}
			if opts.IncludeRealSenderID {
				cols += `, real_sender_id`
				placeholders += `,?`
				var rs any
				if r.RealSenderID != nil {
					rs = *r.RealSenderID
				}
				args = append(args, rs)
			}
			if opts.IncludePackedInfo {
				cols += `, packed_info_data`
				placeholders += `,?`
				var packed any
				if r.PackedInfoData != "" {
					packed = r.PackedInfoData
				}
				args = append(args, packed)
			}
			if _, err := db.Exec(fmt.Sprintf(`INSERT INTO "%s"(%s) VALUES (%s)`, table, cols, placeholders), args...); err != nil {
				db.Close()
				return err
			}
		}
	}
	return vacuumAndClose(db, path)
}

// TransformReserve80File rewrites a standard 4096-byte-page SQLite database
// into SQLCipher's 80-byte-reserved page layout (plaintext equivalent).
func TransformReserve80File(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(data) < PageSize || len(data)%PageSize != 0 {
		return fmt.Errorf("database size %d not page aligned", len(data))
	}
	if !bytes.Equal(data[:16], []byte("SQLite format 3\x00")) {
		return errors.New("not a SQLite database")
	}
	if binary.BigEndian.Uint16(data[16:18]) != PageSize {
		return fmt.Errorf("unexpected page size %d", binary.BigEndian.Uint16(data[16:18]))
	}
	if data[20] == ReserveSize {
		return nil
	}
	if data[20] != 0 {
		return fmt.Errorf("unexpected pre-existing reserved space %d", data[20])
	}
	data[20] = ReserveSize
	for pno := 1; pno <= len(data)/PageSize; pno++ {
		off := (pno - 1) * PageSize
		page := data[off : off+PageSize]
		hdr := 0
		if pno == 1 {
			hdr = 100
		}
		ptype := page[hdr]
		var headerSize int
		switch ptype {
		case 0x0a, 0x0d: // leaf index / table
			headerSize = 8
		case 0x02, 0x05: // interior index / table
			headerSize = 12
		default:
			return fmt.Errorf("page %d has unsupported or overflow type 0x%02x", pno, ptype)
		}
		ncell := int(binary.BigEndian.Uint16(page[hdr+3 : hdr+5]))
		content := int(binary.BigEndian.Uint16(page[hdr+5 : hdr+7]))
		freeblock := binary.BigEndian.Uint16(page[hdr+1 : hdr+3])
		frag := page[hdr+7]
		if freeblock != 0 || frag != 0 {
			return fmt.Errorf("page %d has freeblocks/fragments", pno)
		}
		if ncell == 0 {
			// Empty page: preserve content offset 0 or shift if set.
			if content >= ReserveSize {
				binary.BigEndian.PutUint16(page[hdr+5:hdr+7], uint16(content-ReserveSize))
			}
			clear(page[UsableSize:PageSize])
			continue
		}
		if content < ReserveSize || content > PageSize {
			return fmt.Errorf("page %d content offset %d cannot be shifted", pno, content)
		}
		if content-ReserveSize < hdr+headerSize+ncell*2 {
			return fmt.Errorf("page %d content offset %d would overlap its header after reserve shift", pno, content)
		}
		tail := append([]byte(nil), page[content:PageSize]...)
		copy(page[content-ReserveSize:UsableSize], tail)
		clear(page[UsableSize:PageSize])
		for i := 0; i < ncell; i++ {
			po := hdr + headerSize + i*2
			ptr := int(binary.BigEndian.Uint16(page[po : po+2]))
			if ptr < content {
				return fmt.Errorf("page %d cell pointer %d below content offset %d", pno, ptr, content)
			}
			binary.BigEndian.PutUint16(page[po:po+2], uint16(ptr-ReserveSize))
		}
		binary.BigEndian.PutUint16(page[hdr+5:hdr+7], uint16(content-ReserveSize))
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func verifyPlainReadable(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	q := u.Query()
	q.Set("mode", "ro")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	var check string
	if err := db.QueryRow("PRAGMA quick_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return fmt.Errorf("quick_check: %s", check)
	}
	return nil
}

// DeriveMacKey duplicates SQLCipher 4's raw-key MAC key derivation.
func DeriveMacKey(rawKey, salt []byte) []byte {
	var macSalt [SaltSize]byte
	for i := 0; i < SaltSize; i++ {
		macSalt[i] = salt[i] ^ 0x3a
	}
	key, _ := pbkdf2.Key(sha512.New, string(rawKey), macSalt[:], 2, 32)
	return key
}

// EncryptPage encrypts one 4096-byte plaintext page with SQLCipher 4 layout.
func EncryptPage(rawKey, macKey, plainPage []byte, pgno uint32, iv []byte) ([]byte, error) {
	if len(plainPage) != PageSize || len(iv) != IVSize || len(rawKey) != RawKeySize {
		return nil, errors.New("invalid encryption inputs")
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		return nil, err
	}
	out := make([]byte, PageSize)
	if pgno == 1 {
		copy(out[:SaltSize], plainPage[:SaltSize])
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out[SaltSize:UsableSize], plainPage[SaltSize:UsableSize])
		copy(out[UsableSize:UsableSize+IVSize], iv)
	} else {
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out[:UsableSize], plainPage[:UsableSize])
		copy(out[UsableSize:UsableSize+IVSize], iv)
	}
	mac := hmac.New(sha512.New, macKey)
	var pg [4]byte
	binary.LittleEndian.PutUint32(pg[:], pgno)
	if pgno == 1 {
		// Salt bytes occupy out[0:16] and are not authenticated.
		mac.Write(out[SaltSize : UsableSize+IVSize])
		mac.Write(pg[:])
	} else {
		mac.Write(out[:UsableSize+IVSize])
		mac.Write(pg[:])
	}
	copy(out[UsableSize+IVSize:PageSize], mac.Sum(nil))
	return out, nil
}

// EncryptSQLCipher4 encrypts a reserve-80 plaintext SQLite database file.
func EncryptSQLCipher4(plainPath, outPath string, rawKey, salt []byte) error {
	if len(rawKey) != RawKeySize || len(salt) != SaltSize {
		return errors.New("invalid key or salt length")
	}
	plain, err := os.ReadFile(plainPath)
	if err != nil {
		return err
	}
	if len(plain) < PageSize || len(plain)%PageSize != 0 {
		return errors.New("plaintext size not page aligned")
	}
	macKey := DeriveMacKey(rawKey, salt)
	out := make([]byte, len(plain))
	pages := len(plain) / PageSize
	for i := 0; i < pages; i++ {
		pgno := uint32(i + 1)
		iv := make([]byte, IVSize)
		if _, err := rand.Read(iv); err != nil {
			return err
		}
		page := make([]byte, PageSize)
		copy(page, plain[i*PageSize:(i+1)*PageSize])
		if pgno == 1 {
			copy(page[:SaltSize], salt)
		}
		enc, err := EncryptPage(rawKey, macKey, page, pgno, iv)
		if err != nil {
			return err
		}
		copy(out[i*PageSize:(i+1)*PageSize], enc)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(outPath, out, 0o600); err != nil {
		return err
	}
	return os.Chmod(outPath, 0o600)
}

// BuildEncryptedWAL constructs an encrypted SQLCipher WAL file from plaintext
// pages to test WAL frame merging. frames maps pgno -> plaintext 4096-byte page;
// commitPages is the database size in pages at the final commit frame.
func BuildEncryptedWAL(basePlainPath string, rawKey, salt []byte, frames map[uint32][]byte, commitPages uint32) ([]byte, error) {
	if len(rawKey) != RawKeySize || len(salt) != SaltSize {
		return nil, errors.New("invalid key or salt")
	}
	macKey := DeriveMacKey(rawKey, salt)
	// WAL header: magic, version, page size, checkpoint seq, salt1, salt2, checksum.
	header := make([]byte, 32)
	binary.BigEndian.PutUint32(header[0:4], 0x377f0682)
	binary.BigEndian.PutUint32(header[4:8], 3007000)
	binary.BigEndian.PutUint32(header[8:12], PageSize)
	binary.BigEndian.PutUint32(header[12:16], 0)
	salt1 := make([]byte, 4)
	salt2 := make([]byte, 4)
	if _, err := rand.Read(salt1); err != nil {
		return nil, err
	}
	if _, err := rand.Read(salt2); err != nil {
		return nil, err
	}
	copy(header[16:20], salt1)
	copy(header[20:24], salt2)
	cksum0, cksum1 := testWALChecksum(header[:24], 0, 0)
	binary.BigEndian.PutUint32(header[24:28], cksum0)
	binary.BigEndian.PutUint32(header[28:32], cksum1)
	out := append([]byte(nil), header...)
	pgnos := make([]uint32, 0, len(frames))
	for pg := range frames {
		pgnos = append(pgnos, pg)
	}
	sort.Slice(pgnos, func(i, j int) bool { return pgnos[i] < pgnos[j] })
	for i, pg := range pgnos {
		plain := frames[pg]
		if len(plain) != PageSize {
			return nil, fmt.Errorf("frame page %d must be %d bytes", pg, PageSize)
		}
		iv := make([]byte, IVSize)
		if _, err := rand.Read(iv); err != nil {
			return nil, err
		}
		page := append([]byte(nil), plain...)
		if pg == 1 {
			copy(page[:SaltSize], salt)
		}
		enc, err := EncryptPage(rawKey, macKey, page, pg, iv)
		if err != nil {
			return nil, err
		}
		fh := make([]byte, 24)
		binary.BigEndian.PutUint32(fh[0:4], pg)
		if i == len(pgnos)-1 {
			binary.BigEndian.PutUint32(fh[4:8], commitPages)
		} else {
			binary.BigEndian.PutUint32(fh[4:8], 0)
		}
		copy(fh[8:12], salt1)
		copy(fh[12:16], salt2)
		cksum0, cksum1 = testWALChecksum(fh[:8], cksum0, cksum1)
		cksum0, cksum1 = testWALChecksum(enc, cksum0, cksum1)
		binary.BigEndian.PutUint32(fh[16:20], cksum0)
		binary.BigEndian.PutUint32(fh[20:24], cksum1)
		out = append(out, fh...)
		out = append(out, enc...)
	}
	return out, nil
}

// testWALChecksum mirrors SQLite's little-endian-word WAL checksum for magic
// 0x377f0682 so synthetic WAL fixtures carry authentic checksums.
func testWALChecksum(data []byte, s0, s1 uint32) (uint32, uint32) {
	for len(data) >= 8 {
		x0 := binary.LittleEndian.Uint32(data[0:4])
		x1 := binary.LittleEndian.Uint32(data[4:8])
		s0 += x0 + s1
		s1 += x1 + s0
		data = data[8:]
	}
	return s0, s1
}
