package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wx-todo-studio/core/internal/wechat"
)

// DefaultLegacyKeysPath returns the legacy wechat-agent-bridge keys JSON path.
func DefaultLegacyKeysPath() string {
	if v := strings.TrimSpace(os.Getenv("WX_TODO_LEGACY_KEYS")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".wechat-agent-bridge", "macos_wechat_keys.json")
}

// LegacyImportOptions configures ImportLegacyKeysFile.
type LegacyImportOptions struct {
	WeChatRoot string
	// DBResolver optionally maps (wxid, rel) to an encrypted DB path, enabling
	// verification without a full WeChat account directory (used in tests).
	DBResolver func(wxid, rel string) (string, bool)
}

// LegacyImportOption mutates LegacyImportOptions.
type LegacyImportOption func(*LegacyImportOptions)

// WithWeChatRoot overrides the xwechat_files root used for page-1 verification.
func WithWeChatRoot(root string) LegacyImportOption {
	return func(o *LegacyImportOptions) { o.WeChatRoot = root }
}

// WithDBResolver injects a custom database path resolver.
func WithDBResolver(fn func(wxid, rel string) (string, bool)) LegacyImportOption {
	return func(o *LegacyImportOptions) { o.DBResolver = fn }
}

// LegacyAccountResult reports verification outcome for one legacy account.
// It contains DB relative names only, never key material.
type LegacyAccountResult struct {
	Account     string   `json:"account"`
	Imported    int      `json:"imported"`
	VerifiedDBs []string `json:"verified_dbs,omitempty"`
	RejectedDBs []string `json:"rejected_dbs,omitempty"`
	MissingDBs  []string `json:"missing_dbs,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// LegacyImportResult summarizes ImportLegacyKeysFile without exposing keys.
type LegacyImportResult struct {
	OK       bool                  `json:"ok"`
	Accounts []LegacyAccountResult `json:"accounts"`
	Imported int                   `json:"imported"`
	Rejected int                   `json:"rejected"`
	Missing  int                   `json:"missing"`
	Message  string                `json:"message"`
}

type legacyAccountEntry struct {
	KeyHex string                     `json:"key_hex"`
	Keys   map[string]json.RawMessage `json:"keys"`
}

func parseLegacyKey(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		KeyHex string `json:"key_hex"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		return strings.TrimSpace(obj.KeyHex)
	}
	return ""
}

// ImportLegacyKeysFile reads a legacy macos_wechat_keys.json document, verifies
// every core DB key against the real page 1 of the corresponding encrypted DB,
// and saves only verified keys into store. Raw keys are never returned or logged.
func ImportLegacyKeysFile(ctx context.Context, path string, store Store, opts ...LegacyImportOption) (LegacyImportResult, error) {
	var o LegacyImportOptions
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	if strings.TrimSpace(o.WeChatRoot) == "" {
		o.WeChatRoot = wechat.DefaultAccountsRoot()
	}
	result := LegacyImportResult{Accounts: []LegacyAccountResult{}}
	if strings.TrimSpace(path) == "" {
		return result, errors.New("secrets: legacy keys path is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return result, fmt.Errorf("secrets: read legacy keys file: %w", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return result, errors.New("secrets: legacy keys file is not valid JSON")
	}
	if len(doc) == 0 {
		result.Message = "legacy keys file contains no accounts"
		return result, nil
	}
	wxids := make([]string, 0, len(doc))
	for wxid := range doc {
		wxids = append(wxids, wxid)
	}
	sort.Strings(wxids)

	for _, wxid := range wxids {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		wxid = strings.TrimSpace(wxid)
		if wxid == "" {
			continue
		}
		var entry legacyAccountEntry
		if err := json.Unmarshal(doc[wxid], &entry); err != nil {
			result.Accounts = append(result.Accounts, LegacyAccountResult{
				Account: wxid,
				Error:   "malformed legacy account entry",
			})
			continue
		}
		accRes := LegacyAccountResult{Account: wxid}
		verified := map[string]string{}

		resolver := o.DBResolver
		if resolver == nil {
			acc, accErr := wechat.PickAccount(o.WeChatRoot, wxid)
			if accErr != nil {
				accRes.Error = "account data directory not found"
				result.Accounts = append(result.Accounts, accRes)
				continue
			}
			resolver = func(_ string, rel string) (string, bool) {
				p := acc.DBPath(rel)
				if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
					return p, true
				}
				return "", false
			}
		}

		rels := make([]string, 0, len(entry.Keys))
		for rel := range entry.Keys {
			rels = append(rels, rel)
		}
		sort.Strings(rels)

		for _, rawRel := range rels {
			rel := strings.ReplaceAll(strings.TrimSpace(rawRel), "\\", "/")
			for strings.HasPrefix(rel, "./") {
				rel = rel[2:]
			}
			if !wechat.IsCoreDB(rel) {
				continue // legacy files also carry non-core media/FTS keys
			}
			keyRaw := parseLegacyKey(entry.Keys[rawRel])
			keyNorm, err := wechat.NormalizeKeyHex(keyRaw)
			if err != nil {
				accRes.RejectedDBs = append(accRes.RejectedDBs, rel)
				continue
			}
			dbPath, ok := resolver(wxid, rel)
			if !ok {
				accRes.MissingDBs = append(accRes.MissingDBs, rel)
				continue
			}
			okKey, verifyErr := wechat.VerifyKeyFile(keyNorm, dbPath)
			if verifyErr != nil && !os.IsNotExist(verifyErr) {
				accRes.RejectedDBs = append(accRes.RejectedDBs, rel)
				continue
			}
			if !okKey {
				accRes.RejectedDBs = append(accRes.RejectedDBs, rel)
				continue
			}
			verified[rel] = keyNorm
			accRes.VerifiedDBs = append(accRes.VerifiedDBs, rel)
		}

		// Legacy single-key fallback (no per-DB map): try the top-level key
		// against every core DB.
		if len(entry.Keys) == 0 && strings.TrimSpace(entry.KeyHex) != "" {
			keyNorm, err := wechat.NormalizeKeyHex(entry.KeyHex)
			if err == nil {
				if acc, accErr := wechat.PickAccount(o.WeChatRoot, wxid); accErr == nil && o.DBResolver == nil {
					if dbs, listErr := wechat.ListCoreDBs(acc.DBStorageDir); listErr == nil {
						for _, db := range dbs {
							okKey, verifyErr := wechat.VerifyKeyFile(keyNorm, db.Path)
							if verifyErr != nil || !okKey {
								accRes.RejectedDBs = append(accRes.RejectedDBs, db.Rel)
								continue
							}
							verified[db.Rel] = keyNorm
							accRes.VerifiedDBs = append(accRes.VerifiedDBs, db.Rel)
						}
					}
				}
			}
		}

		if len(verified) > 0 {
			if err := store.SaveWeChatKeys(ctx, wxid, verified); err != nil {
				accRes.Error = "failed to store verified keys"
			} else {
				accRes.Imported = len(verified)
				result.Imported += len(verified)
			}
		}
		accRes.RejectedDBs = uniqueSorted(accRes.RejectedDBs)
		accRes.VerifiedDBs = uniqueSorted(accRes.VerifiedDBs)
		accRes.MissingDBs = uniqueSorted(accRes.MissingDBs)
		result.Rejected += len(accRes.RejectedDBs)
		result.Missing += len(accRes.MissingDBs)
		result.Accounts = append(result.Accounts, accRes)
	}
	result.OK = result.Imported > 0
	result.Message = fmt.Sprintf("verified and imported %d key(s), rejected %d, missing %d",
		result.Imported, result.Rejected, result.Missing)
	return result, nil
}

func uniqueSorted(in []string) []string {
	if len(in) == 0 {
		return in
	}
	sort.Strings(in)
	out := in[:0]
	for _, s := range in {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}
