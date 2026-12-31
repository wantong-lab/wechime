package wechat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// AccountStatus is the sanitized per-account status exposed by the HTTP API.
// It contains key counts and masked previews only, never raw keys.
type AccountStatus struct {
	Wxid           string            `json:"wxid"`
	CoreDBCount    int               `json:"core_db_count"`
	AllDBCount     int               `json:"all_db_count"`
	SizeBytes      int64             `json:"size_bytes"`
	HasKeys        bool              `json:"has_keys"`
	KeyCount       int               `json:"key_count"`
	KeysMasked     map[string]string `json:"keys_masked,omitempty"`
	DecryptedDBs   []string          `json:"decrypted_dbs"`
	DecryptedBytes int64             `json:"decrypted_bytes"`
	DecryptedReady bool              `json:"decrypted_ready"`
}

// StatusReport is the sanitized WeChat readiness summary for GET /v1/wechat/status.
type StatusReport struct {
	OK               bool            `json:"ok"`
	Available        bool            `json:"available"`
	Account          string          `json:"account,omitempty"`
	Accounts         []AccountStatus `json:"accounts"`
	KeysImported     bool            `json:"keys_imported"`
	DecryptedReady   bool            `json:"decrypted_ready"`
	ImageKeySet      bool            `json:"image_key_set"`
	ImageKeyMasked   string          `json:"image_key_masked"`
	AttachDirPresent bool            `json:"attach_dir_present"`
	Message          string          `json:"message"`
}

// maskKeyPreview returns a non-reversible edge preview (first4****last4) for
// long keys, and "****" for short values. It never returns the full key.
func maskKeyPreview(key string) string {
	k := strings.TrimSpace(key)
	if len(k) < 16 {
		if k == "" {
			return ""
		}
		return "****"
	}
	return k[:4] + "****" + k[len(k)-4:]
}

// Status reports discovered accounts, key presence (masked only) and
// decrypted copy readiness. When wxid is empty, the primary account is selected.
func (s *Service) Status(ctx context.Context, wxid string) (*StatusReport, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	accounts, err := s.AccountsContext(ctx)
	if err != nil {
		return nil, err
	}
	report := &StatusReport{
		OK:       true,
		Accounts: []AccountStatus{},
	}
	wxid = strings.TrimSpace(wxid)
	if wxid != "" {
		found := false
		for _, acc := range accounts {
			if acc.Wxid == wxid || acc.FolderName == wxid {
				found = true
				break
			}
		}
		if !found {
			return nil, ErrAccountNotFound
		}
	}
	primaryIdx := -1
	for i, acc := range accounts {
		if wxid != "" && (acc.Wxid == wxid || acc.FolderName == wxid) {
			primaryIdx = i
		}
		var st AccountStatus
		st.Wxid = acc.Wxid
		st.CoreDBCount = acc.CoreDBCount
		st.AllDBCount = acc.AllDBCount
		st.SizeBytes = acc.SizeBytes
		st.DecryptedDBs = []string{}
		st.KeysMasked = map[string]string{}

		if s.keys != nil {
			if keys, kerr := s.keys.GetWeChatKeys(ctx, acc.Wxid); kerr == nil {
				for rel, kh := range keys {
					st.KeyCount++
					if prev := maskKeyPreview(kh); prev != "" {
						st.KeysMasked[normalizeRel(rel)] = prev
					}
				}
			}
		}
		st.HasKeys = st.KeyCount > 0

		root := filepath.Join(s.decryptedRoot, acc.Wxid)
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d == nil || d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if !IsCoreDB(relSlash) {
				return nil
			}
			if fi, ferr := d.Info(); ferr == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
				st.DecryptedDBs = append(st.DecryptedDBs, relSlash)
				st.DecryptedBytes += fi.Size()
			}
			return nil
		})
		if len(st.DecryptedDBs) > 1 {
			// deterministic ordering
			sortStrings(st.DecryptedDBs)
		}
		st.DecryptedReady = len(st.DecryptedDBs) > 0
		report.Accounts = append(report.Accounts, st)
	}
	if len(accounts) == 0 {
		report.Available = false
		report.Message = "no WeChat 4.x account data directory found"
		return report, nil
	}
	if primaryIdx < 0 {
		primaryIdx = 0
	}
	primary := report.Accounts[primaryIdx]
	report.Available = true
	report.Account = primary.Wxid
	report.KeysImported = primary.HasKeys
	report.DecryptedReady = primary.DecryptedReady
	switch {
	case !primary.HasKeys:
		report.Message = "WeChat databases discovered, database keys not imported yet"
	case !primary.DecryptedReady:
		report.Message = "database keys imported, decrypted copies not ready yet"
	default:
		report.Message = "WeChat decrypted read-only copies ready"
	}
	return report, nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
