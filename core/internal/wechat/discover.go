package wechat

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ErrNoAccounts is returned when no WeChat 4.x account data directory is found.
var ErrNoAccounts = errors.New("wechat: no WeChat 4.x account data directory found")

// ErrAccountNotFound is returned when a requested account does not exist.
var ErrAccountNotFound = errors.New("wechat: requested WeChat account not found")

var (
	accountFolderSuffixRe = regexp.MustCompile(`^(.+)_[0-9a-fA-F]{4}$`)
	messageShardRe        = regexp.MustCompile(`^message_[0-9]+\.db$`)
)

// DefaultAccountsRoot returns the macOS WeChat 4.x xwechat_files root.
// WX_TODO_WECHAT_ROOT (or WX_WECHAT_FILES_ROOT) overrides for tests/CI.
func DefaultAccountsRoot() string {
	if v := strings.TrimSpace(os.Getenv("WX_TODO_WECHAT_ROOT")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("WX_WECHAT_FILES_ROOT")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Library", "Containers", "com.tencent.xinWeChat", "Data", "Documents", "xwechat_files")
}

// Account describes one discovered WeChat account data directory.
type Account struct {
	Wxid         string `json:"wxid"`
	FolderName   string `json:"folder_name,omitempty"`
	AccountDir   string `json:"account_dir"`
	DBStorageDir string `json:"db_storage_dir"`
	SizeBytes    int64  `json:"size_bytes"`
	CoreDBCount  int    `json:"core_db_count"`
	AllDBCount   int    `json:"all_db_count"`
}

// DBFile identifies one core encrypted database file.
type DBFile struct {
	Rel       string `json:"rel"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	ModTimeNS int64  `json:"mtime_ns"`
}

// StripWxidSuffix removes the trailing "_<4 hex>" folder suffix WeChat appends.
func StripWxidSuffix(folder string) string {
	folder = strings.TrimSpace(folder)
	if m := accountFolderSuffixRe.FindStringSubmatch(folder); len(m) == 2 {
		return m[1]
	}
	return folder
}

// IsCoreDB reports whether rel (db_storage-relative, slash or OS separators)
// is one of the core databases required by the todo pipeline:
// contact/contact.db, session/session.db, message/message_<N>.db.
func IsCoreDB(rel string) bool {
	norm := strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	norm = strings.TrimPrefix(norm, "./")
	norm = strings.TrimPrefix(norm, "/")
	if norm == "contact/contact.db" || norm == "session/session.db" {
		return true
	}
	parts := strings.Split(norm, "/")
	if len(parts) != 2 || parts[0] != "message" {
		return false
	}
	// Explicitly rejects message_fts.db, media_*.db, biz_message_*.db,
	// message_resource.db and any *.factory backup content.
	return messageShardRe.MatchString(parts[1])
}

func isSkippedPathPart(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".factory")
}

// DiscoverAccounts enumerates WeChat accounts under root (empty root uses
// DefaultAccountsRoot). A missing root yields an empty slice and nil error.
func DiscoverAccounts(root string) ([]Account, error) {
	if strings.TrimSpace(root) == "" {
		root = DefaultAccountsRoot()
	}
	if root == "" {
		return []Account{}, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return []Account{}, nil
		}
		return nil, fmt.Errorf("wechat: read accounts root: %w", err)
	}
	out := make([]Account, 0, len(entries))
	for _, ent := range entries {
		if !ent.IsDir() || isSkippedPathPart(ent.Name()) {
			continue
		}
		accDir := filepath.Join(root, ent.Name())
		dbStorage := filepath.Join(accDir, "db_storage")
		info, err := os.Stat(dbStorage)
		if err != nil || !info.IsDir() {
			continue
		}
		acc := Account{
			Wxid:         StripWxidSuffix(ent.Name()),
			FolderName:   ent.Name(),
			AccountDir:   accDir,
			DBStorageDir: dbStorage,
		}
		_ = filepath.WalkDir(dbStorage, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if path != dbStorage && isSkippedPathPart(d.Name()) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".db") {
				return nil
			}
			acc.AllDBCount++
			rel, err := filepath.Rel(dbStorage, path)
			if err != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if !IsCoreDB(relSlash) {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
				acc.CoreDBCount++
				acc.SizeBytes += fi.Size()
			}
			return nil
		})
		out = append(out, acc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SizeBytes != out[j].SizeBytes {
			return out[i].SizeBytes > out[j].SizeBytes
		}
		return out[i].Wxid < out[j].Wxid
	})
	return out, nil
}

// PickAccount returns the account with wxid, or the largest account when wxid is empty.
func PickAccount(root, wxid string) (*Account, error) {
	accounts, err := DiscoverAccounts(root)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, ErrNoAccounts
	}
	wxid = strings.TrimSpace(wxid)
	if wxid != "" {
		for i := range accounts {
			if accounts[i].Wxid == wxid || accounts[i].FolderName == wxid {
				return &accounts[i], nil
			}
		}
		return nil, ErrAccountNotFound
	}
	acc := accounts[0]
	return &acc, nil
}

// ListCoreDBs returns sorted core database metadata under dbStorageDir,
// skipping *.factory directories and non-core files.
func ListCoreDBs(dbStorageDir string) ([]DBFile, error) {
	info, err := os.Stat(dbStorageDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []DBFile{}, nil
		}
		return nil, fmt.Errorf("wechat: stat db_storage: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("wechat: db_storage is not a directory")
	}
	var out []DBFile
	err = filepath.WalkDir(dbStorageDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// Skip transient or unreadable entries rather than aborting all discovery.
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path != dbStorageDir && isSkippedPathPart(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".db") {
			return nil
		}
		rel, err := filepath.Rel(dbStorageDir, path)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if !IsCoreDB(relSlash) {
			return nil
		}
		fi, err := d.Info()
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		out = append(out, DBFile{
			Rel:       relSlash,
			Path:      path,
			Size:      fi.Size(),
			ModTimeNS: fi.ModTime().UnixNano(),
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("wechat: list core databases: %w", err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out, nil
}

// DBPath returns the encrypted file path for rel inside account db_storage.
func (a Account) DBPath(rel string) string {
	norm := strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(rel), "./"), "/", string(filepath.Separator))
	return filepath.Join(a.DBStorageDir, norm)
}
