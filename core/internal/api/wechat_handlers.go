package api

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/wechat"
)

func (s *Server) handleWeChatStatus(w http.ResponseWriter, r *http.Request) {
	if s.opts.WeChat == nil {
		writeError(w, http.StatusServiceUnavailable, "wechat service unavailable")
		return
	}
	wxid := strings.TrimSpace(r.URL.Query().Get("wxid"))
	report, err := s.opts.WeChat.Status(r.Context(), wxid)
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrAccountNotFound):
			writeError(w, http.StatusNotFound, "wechat account not found")
		default:
			writeError(w, http.StatusInternalServerError, "failed to read wechat status")
		}
		return
	}
	if report != nil {
		primary := strings.TrimSpace(report.Account)
		if primary == "" && len(report.Accounts) > 0 {
			primary = strings.TrimSpace(report.Accounts[0].Wxid)
		}
		report.ImageKeySet = false
		report.ImageKeyMasked = ""
		report.AttachDirPresent = false
		if primary != "" {
			if key, kerr := s.opts.Secrets.GetWeChatImageKey(r.Context(), primary); kerr == nil && key != "" {
				report.ImageKeySet = true
				report.ImageKeyMasked = secrets.MaskKey(key)
			}
			if acc, aerr := s.opts.WeChat.ResolveAccount(primary); aerr == nil {
				if fi, serr := os.Stat(filepath.Join(acc.AccountDir, "msg", "attach")); serr == nil && fi.IsDir() {
					report.AttachDirPresent = true
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, report)
}

type decryptRequest struct {
	Wxid    string   `json:"wxid"`
	Force   bool     `json:"force"`
	Only    []string `json:"only"`
	Workers int      `json:"workers"`
}

func (s *Server) handleWeChatDecrypt(w http.ResponseWriter, r *http.Request) {
	if s.opts.WeChat == nil {
		writeError(w, http.StatusServiceUnavailable, "wechat service unavailable")
		return
	}
	var req decryptRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	report, err := s.opts.WeChat.DecryptAccount(r.Context(), req.Wxid, wechat.DecryptOptions{
		Force:   req.Force,
		Only:    req.Only,
		Workers: req.Workers,
	})
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrNoAccounts), errors.Is(err, wechat.ErrAccountNotFound):
			writeError(w, http.StatusNotFound, "wechat account not found")
		default:
			writeError(w, http.StatusInternalServerError, "wechat decrypt failed")
		}
		return
	}
	writeJSON(w, http.StatusOK, report)
}

type importLegacyRequest struct {
	Path string `json:"path"`
}

func (s *Server) handleImportLegacyKeys(w http.ResponseWriter, r *http.Request) {
	var req importLegacyRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	path := strings.TrimSpace(req.Path)
	if path == "" {
		path = s.opts.LegacyKeysPath
	}
	if path == "" {
		writeError(w, http.StatusBadRequest, "legacy keys path unavailable")
		return
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "legacy keys file not found")
			return
		}
		writeError(w, http.StatusBadRequest, "legacy keys file unreadable")
		return
	}
	root := wechat.DefaultAccountsRoot()
	if s.opts.WeChat != nil {
		root = s.opts.WeChat.WeChatRoot()
	}
	result, err := secrets.ImportLegacyKeysFile(r.Context(), path, s.opts.Secrets, secrets.WithWeChatRoot(root))
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			writeError(w, http.StatusNotFound, "legacy keys file not found")
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusRequestTimeout, "request canceled")
		default:
			writeError(w, http.StatusBadRequest, "failed to import legacy keys")
		}
		return
	}
	writeJSON(w, http.StatusOK, result)
}

type saveKeysRequest struct {
	Wxid   string            `json:"wxid"`
	Keys   map[string]string `json:"keys"`
	Key    string            `json:"key"`
	KeyHex string            `json:"key_hex"`
	DB     string            `json:"db"`
}

func sortedStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

type wechatSessionItem struct {
	Talker          string `json:"talker"`
	Name            string `json:"name"`
	NameSynthesized bool   `json:"name_synthesized,omitempty"`
	IsGroup         bool   `json:"is_group"`
	Unread          int    `json:"unread"`
	LastTime        int64  `json:"last_time"`
	LastTimeISO     string `json:"last_time_iso"`
}

type wechatSessionsResponse struct {
	OK        bool                `json:"ok"`
	Available bool                `json:"available"`
	Sessions  []wechatSessionItem `json:"sessions"`
}

// isSystemNoiseSession reports whether talker is a system/official/service
// account excluded from the UI session picker by default.
func isSystemNoiseSession(talker string) bool {
	t := strings.ToLower(strings.TrimSpace(talker))
	if t == "" {
		return true
	}
	if strings.HasPrefix(t, "gh_") || strings.HasSuffix(t, "@openim") {
		return true
	}
	switch t {
	case "weixin", "filehelper", "floatbottle", "medianote", "newsapp",
		"notifymessage", "qmessage", "officialaccounts", "mphelper", "fmessage":
		return true
	}
	return false
}

func (s *Server) handleWeChatSessions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		if n > 300 {
			n = 300
		}
		if n > 0 {
			limit = n
		}
	}
	groupsOnly := false
	if raw := strings.TrimSpace(q.Get("groups_only")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid groups_only")
			return
		}
		groupsOnly = b
	}
	query := strings.ToLower(strings.TrimSpace(q.Get("q")))

	unavailable := func() {
		writeJSON(w, http.StatusOK, wechatSessionsResponse{
			OK:        true,
			Available: false,
			Sessions:  []wechatSessionItem{},
		})
	}
	if s.opts.WeChat == nil {
		unavailable()
		return
	}
	wxid := strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
	sessions, err := s.opts.WeChat.ListSessions(r.Context(), wxid)
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrNotDecrypted),
			errors.Is(err, wechat.ErrNoAccounts),
			errors.Is(err, wechat.ErrAccountNotFound):
			unavailable()
		default:
			writeError(w, http.StatusInternalServerError, "failed to read wechat sessions")
		}
		return
	}

	out := make([]wechatSessionItem, 0, min(len(sessions), limit))
	for _, sess := range sessions {
		talker := strings.TrimSpace(sess.Username)
		if talker == "" || isSystemNoiseSession(talker) {
			continue
		}
		if groupsOnly && !sess.IsGroup {
			continue
		}
		name := strings.TrimSpace(sess.DisplayName)
		if name == "" {
			name = talker
		}
		nameSynthesized := false
		if syn := strings.TrimSpace(sess.SynthesizedDisplayName); syn != "" {
			name = syn
			nameSynthesized = true
		}
		if query != "" {
			rawName := strings.TrimSpace(sess.DisplayName)
			if !strings.Contains(strings.ToLower(name), query) &&
				!strings.Contains(strings.ToLower(rawName), query) &&
				!strings.Contains(strings.ToLower(talker), query) {
				continue
			}
		}
		iso := sess.LastTime
		if iso == "" && sess.LastTimestamp > 0 {
			iso = time.Unix(sess.LastTimestamp, 0).Format(time.RFC3339)
		}
		out = append(out, wechatSessionItem{
			Talker:          talker,
			Name:            name,
			NameSynthesized: nameSynthesized,
			IsGroup:         sess.IsGroup,
			Unread:          sess.UnreadCount,
			LastTime:        sess.LastTimestamp,
			LastTimeISO:     iso,
		})
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, wechatSessionsResponse{
		OK:        true,
		Available: true,
		Sessions:  out,
	})
}

func (s *Server) handleSaveWeChatKeys(w http.ResponseWriter, r *http.Request) {
	if s.opts.WeChat == nil {
		writeError(w, http.StatusServiceUnavailable, "wechat service unavailable")
		return
	}
	var req saveKeysRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.Keys) == 0 && strings.TrimSpace(req.Key) == "" && strings.TrimSpace(req.KeyHex) == "" {
		writeError(w, http.StatusBadRequest, "no keys provided")
		return
	}
	wxid := strings.TrimSpace(req.Wxid)
	if wxid == "" {
		wxid = strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
	}
	acc, err := s.opts.WeChat.ResolveAccount(wxid)
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrNoAccounts), errors.Is(err, wechat.ErrAccountNotFound):
			writeError(w, http.StatusNotFound, "wechat account not found")
		default:
			writeError(w, http.StatusInternalServerError, "failed to resolve wechat account")
		}
		return
	}
	verified := map[string]string{}
	methods := map[string]string{}
	rejected := []string{}

	resolveAndRecord := func(rel, normKey, dbPath string) bool {
		rawKey, method, rerr := wechat.ResolveKeyFile(normKey, dbPath)
		if rerr != nil || len(rawKey) == 0 {
			return false
		}
		verified[rel] = hex.EncodeToString(rawKey)
		methods[rel] = method
		return true
	}

	if len(req.Keys) > 0 {
		rels := make([]string, 0, len(req.Keys))
		for rel := range req.Keys {
			rels = append(rels, rel)
		}
		sort.Strings(rels)
		for _, rawRel := range rels {
			rel := strings.ReplaceAll(strings.TrimSpace(rawRel), "\\", "/")
			for strings.HasPrefix(rel, "./") {
				rel = rel[2:]
			}
			if !wechat.IsCoreDB(rel) {
				rejected = append(rejected, rel)
				continue
			}
			normKey, kerr := wechat.NormalizeKeyHex(req.Keys[rawRel])
			if kerr != nil {
				rejected = append(rejected, rel)
				continue
			}
			dbPath := acc.DBPath(rel)
			fi, serr := os.Stat(dbPath)
			if serr != nil || !fi.Mode().IsRegular() {
				rejected = append(rejected, rel)
				continue
			}
			if !resolveAndRecord(rel, normKey, dbPath) {
				rejected = append(rejected, rel)
			}
		}
	} else {
		rawKey := strings.TrimSpace(req.Key)
		if rawKey == "" {
			rawKey = strings.TrimSpace(req.KeyHex)
		}
		normKey, kerr := wechat.NormalizeKeyHex(rawKey)
		if kerr != nil {
			writeError(w, http.StatusBadRequest, "invalid key format")
			return
		}
		if rel := strings.TrimSpace(req.DB); rel != "" {
			rel = strings.ReplaceAll(rel, "\\", "/")
			for strings.HasPrefix(rel, "./") {
				rel = rel[2:]
			}
			if !wechat.IsCoreDB(rel) {
				writeError(w, http.StatusBadRequest, "db must be a core WeChat database path")
				return
			}
			dbPath := acc.DBPath(rel)
			fi, serr := os.Stat(dbPath)
			if serr != nil || !fi.Mode().IsRegular() {
				writeError(w, http.StatusNotFound, "wechat database not found")
				return
			}
			if !resolveAndRecord(rel, normKey, dbPath) {
				rejected = append(rejected, rel)
			}
		} else {
			dbs, lerr := wechat.ListCoreDBs(acc.DBStorageDir)
			if lerr != nil {
				writeError(w, http.StatusInternalServerError, "failed to list wechat databases")
				return
			}
			for _, db := range dbs {
				resolveAndRecord(db.Rel, normKey, db.Path)
			}
		}
	}

	if len(verified) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":                false,
			"error":             "key did not pass database page 1 verification",
			"saved":             []string{},
			"rejected":          sortedStrings(rejected),
			"derivation_method": "",
		})
		return
	}
	if err := s.opts.Secrets.SaveWeChatKeys(r.Context(), acc.Wxid, verified); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save wechat keys")
		return
	}
	saved := make([]string, 0, len(verified))
	for rel := range verified {
		saved = append(saved, rel)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"account":           acc.Wxid,
		"saved":             sortedStrings(saved),
		"rejected":          sortedStrings(rejected),
		"derivation_method": selectDerivationMethod(methods),
	})
}

// selectDerivationMethod picks a deterministic single method label from the
// per-database resolution outcomes ("raw", "pbkdf2_256000", "pbkdf2_64000").
func selectDerivationMethod(methods map[string]string) string {
	if len(methods) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, m := range methods {
		counts[m]++
	}
	best, bestCount := "", 0
	for _, m := range []string{"raw", "pbkdf2_256000", "pbkdf2_64000"} {
		if counts[m] > bestCount {
			best, bestCount = m, counts[m]
		}
	}
	return best
}

const maxImageResponseBytes = 4 * 1024 * 1024

type imageKeyRequest struct {
	AESKey string `json:"aes_key"`
	Wxid   string `json:"wxid"`
}

// normalizeImageKeyInput validates an image key request value: non-empty,
// at least 16 printable ASCII bytes and no control characters.
func normalizeImageKeyInput(raw string) (string, bool) {
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] > 0x7e {
			return "", false
		}
	}
	k := strings.TrimSpace(raw)
	if len(k) < 16 {
		return "", false
	}
	return k, true
}

func (s *Server) handleSetWeChatImageKey(w http.ResponseWriter, r *http.Request) {
	if s.opts.WeChat == nil {
		writeError(w, http.StatusServiceUnavailable, "wechat service unavailable")
		return
	}
	var req imageKeyRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	key, ok := normalizeImageKeyInput(req.AESKey)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid aes_key (need at least 16 printable ASCII characters)")
		return
	}
	wxid := strings.TrimSpace(req.Wxid)
	if wxid == "" {
		wxid = strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
	}
	acc, err := s.opts.WeChat.ResolveAccount(wxid)
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrNoAccounts), errors.Is(err, wechat.ErrAccountNotFound):
			writeError(w, http.StatusNotFound, "wechat account not found")
		default:
			writeError(w, http.StatusInternalServerError, "failed to resolve wechat account")
		}
		return
	}
	attachDir := filepath.Join(acc.AccountDir, "msg", "attach")
	key16, verified, sampleCount, verr := wechat.VerifyImageAESKey(attachDir, key)
	if verr != nil {
		if errors.Is(verr, wechat.ErrInvalidImageKey) {
			writeError(w, http.StatusBadRequest, "image key did not verify against existing image samples")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid image key")
		return
	}
	if err := s.opts.Secrets.SetWeChatImageKey(r.Context(), acc.Wxid, string(key16)); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save image key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"wxid":             acc.Wxid,
		"verified":         verified,
		"sample_count":     sampleCount,
		"image_key_masked": secrets.MaskKey(string(key16)),
	})
}

type autoImageKeyRequest struct {
	Wxid string `json:"wxid"`
}

func (s *Server) handleAutoWeChatImageKey(w http.ResponseWriter, r *http.Request) {
	if s.opts.WeChat == nil {
		writeError(w, http.StatusServiceUnavailable, "wechat service unavailable")
		return
	}
	var req autoImageKeyRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	wxid := strings.TrimSpace(req.Wxid)
	if wxid == "" {
		wxid = strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
	}
	res, err := s.opts.WeChat.AutoDeriveV2ImageKey(r.Context(), wxid)
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrNoAccounts), errors.Is(err, wechat.ErrAccountNotFound):
			writeError(w, http.StatusNotFound, "wechat account not found")
		case errors.Is(err, wechat.ErrImageNotFound):
			writeError(w, http.StatusNotFound, "no V2 .dat image samples found under WeChat attach directory")
		case errors.Is(err, wechat.ErrImageKeyRequired), errors.Is(err, wechat.ErrInvalidImageKey):
			writeError(w, http.StatusUnprocessableEntity, "could not derive a matching V2 image key offline; please enter key manually")
		default:
			writeError(w, http.StatusInternalServerError, "auto image key derivation failed")
		}
		return
	}
	if err := s.opts.Secrets.SetWeChatImageKey(r.Context(), res.Wxid, string(res.Key16)); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save image key")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"wxid":             res.Wxid,
		"verified":         true,
		"sample_count":     res.TemplatesVerified,
		"method":           res.Method,
		"image_key_masked": secrets.MaskKey(string(res.Key16)),
	})
}

func (s *Server) handleGetWeChatImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !wechat.IsValidImageID(id) {
		writeError(w, http.StatusBadRequest, "invalid image id")
		return
	}
	if s.opts.WeChat == nil {
		writeError(w, http.StatusServiceUnavailable, "wechat service unavailable")
		return
	}
	q := r.URL.Query()
	talker := strings.TrimSpace(q.Get("talker"))
	wxid := strings.TrimSpace(q.Get("wxid"))
	var ts int64
	if raw := strings.TrimSpace(q.Get("ts")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid ts")
			return
		}
		ts = n
	}
	img, err := s.opts.WeChat.ReadDecryptedImage(r.Context(), wxid, id, talker, ts)
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrInvalidImageID):
			writeError(w, http.StatusBadRequest, "invalid image id")
		case errors.Is(err, wechat.ErrImageNotFound):
			writeError(w, http.StatusNotFound, "image not found")
		case errors.Is(err, wechat.ErrNoAccounts), errors.Is(err, wechat.ErrAccountNotFound):
			writeError(w, http.StatusNotFound, "wechat account not found")
		case errors.Is(err, wechat.ErrImageKeyRequired):
			writeError(w, http.StatusUnprocessableEntity, "image key required for V2 image")
		case errors.Is(err, wechat.ErrInvalidImageKey):
			writeError(w, http.StatusUnprocessableEntity, "image key invalid")
		case errors.Is(err, wechat.ErrImageDecryptFailed):
			writeError(w, http.StatusUnprocessableEntity, "image could not be decrypted")
		case errors.Is(err, wechat.ErrImageUnsupportedFormat):
			writeError(w, http.StatusUnsupportedMediaType, "unsupported image format (wxgf)")
		case errors.Is(err, wechat.ErrImageTooLarge):
			writeError(w, http.StatusRequestEntityTooLarge, "image too large")
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusRequestTimeout, "request canceled")
		default:
			writeError(w, http.StatusInternalServerError, "failed to read wechat image")
		}
		return
	}
	if img == nil || len(img.Data) == 0 {
		writeError(w, http.StatusNotFound, "image not found")
		return
	}
	if len(img.Data) > maxImageResponseBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "image too large")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"id":          id,
		"format":      img.Format,
		"mime":        img.MIME,
		"size":        len(img.Data),
		"encryption":  img.Encryption,
		"data_base64": base64.StdEncoding.EncodeToString(img.Data),
	})
}
