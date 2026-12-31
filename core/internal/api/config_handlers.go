package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/secrets"
)

// configView is the sanitized GET /v1/config response. Raw secrets are never included.
type configView struct {
	OK                       bool     `json:"ok"`
	LLMBackend               string   `json:"llm_backend"`
	LLMModel                 string   `json:"llm_model"`
	LLMBaseURL               string   `json:"llm_base_url"`
	LLMKeepAlive             string   `json:"llm_keep_alive"`
	LLMTimeoutSec            int      `json:"llm_timeout_sec"`
	LLMMaxConcurrency        int      `json:"llm_max_concurrency"`
	LLMRetries               int      `json:"llm_retries"`
	VisionEnabled            bool     `json:"vision_enabled"`
	VisionModel              string   `json:"vision_model"`
	VisionMaxImagesPerSync   int      `json:"vision_max_images_per_sync"`
	AttachmentExtractEnabled bool     `json:"attachment_extract_enabled"`
	SyncEnabled              bool     `json:"sync_enabled"`
	SyncIntervalMin          int      `json:"sync_interval_minutes"`
	QuietHoursStart          int      `json:"quiet_hours_start"`
	QuietHoursEnd            int      `json:"quiet_hours_end"`
	LookbackHours            int      `json:"lookback_hours"`
	WatchSessions            []string `json:"watch_sessions"`
	IgnoreSessions           []string `json:"ignore_sessions"`
	SelfAliases              []string `json:"self_aliases"`
	SelfRoleProfile          string   `json:"self_role_profile"`
	MentionOnlySessions      []string `json:"mention_only_sessions"`
	ExtractStrictness        string   `json:"extract_strictness"`
	NoiseKeywords            []string `json:"noise_keywords"`
	MaxSessions              int      `json:"max_sessions"`
	NotificationsEnabled     bool     `json:"notifications_enabled"`
	ThemeID                  string   `json:"theme_id"`
	RemindersEnabled         bool     `json:"reminders_enabled"`
	RemindersListName        string   `json:"reminders_list_name"`
	WeChatAccount            string   `json:"wechat_account,omitempty"`
	WeChatRoot               string   `json:"wechat_root,omitempty"`
	APIKeySet                bool     `json:"api_key_set"`
	APIKeyMasked             string   `json:"api_key_masked"`
}

func buildConfigView(cfg config.Config, apiKey string) configView {
	if cfg.WatchSessions == nil {
		cfg.WatchSessions = []string{}
	}
	if cfg.IgnoreSessions == nil {
		cfg.IgnoreSessions = []string{}
	}
	if cfg.NoiseKeywords == nil {
		cfg.NoiseKeywords = []string{}
	}
	if cfg.SelfAliases == nil {
		cfg.SelfAliases = []string{}
	}
	if cfg.MentionOnlySessions == nil {
		cfg.MentionOnlySessions = []string{}
	}
	return configView{
		OK:                       true,
		LLMBackend:               cfg.LLMBackend,
		LLMModel:                 cfg.LLMModel,
		LLMBaseURL:               cfg.LLMBaseURL,
		LLMKeepAlive:             cfg.LLMKeepAlive,
		LLMTimeoutSec:            cfg.LLMTimeoutSec,
		LLMMaxConcurrency:        cfg.LLMMaxConcurrency,
		LLMRetries:               cfg.LLMRetries,
		VisionEnabled:            cfg.VisionEnabled,
		VisionModel:              cfg.VisionModel,
		VisionMaxImagesPerSync:   cfg.VisionMaxImagesPerSync,
		AttachmentExtractEnabled: cfg.AttachmentExtractEnabled,
		SyncEnabled:              cfg.SyncEnabled,
		SyncIntervalMin:          cfg.SyncIntervalMin,
		QuietHoursStart:          cfg.QuietHoursStart,
		QuietHoursEnd:            cfg.QuietHoursEnd,
		LookbackHours:            cfg.LookbackHours,
		WatchSessions:            cfg.WatchSessions,
		IgnoreSessions:           cfg.IgnoreSessions,
		SelfAliases:              cfg.SelfAliases,
		SelfRoleProfile:          cfg.SelfRoleProfile,
		MentionOnlySessions:      cfg.MentionOnlySessions,
		ExtractStrictness:        cfg.ExtractStrictness,
		NoiseKeywords:            cfg.NoiseKeywords,
		MaxSessions:              cfg.MaxSessions,
		NotificationsEnabled:     cfg.NotificationsEnabled,
		ThemeID:                  cfg.ThemeID,
		RemindersEnabled:         cfg.RemindersEnabled,
		RemindersListName:        cfg.RemindersListName,
		WeChatAccount:            cfg.WeChatAccount,
		WeChatRoot:               cfg.WeChatRoot,
		APIKeySet:                strings.TrimSpace(apiKey) != "",
		APIKeyMasked:             secrets.MaskKey(apiKey),
	}
}

func (s *Server) configViewFor(ctx context.Context) (configView, error) {
	cfg := s.opts.Config.Current()
	key, err := s.opts.Secrets.GetLLMAPIKey(ctx)
	if err != nil {
		return configView{}, errors.New("load API key failed")
	}
	return buildConfigView(cfg, key), nil
}

// rlockAccountMuContext acquires the read side of accountMu while honoring
// ctx cancellation so a held writer lock can never block shutdown waits.
func rlockAccountMuContext(ctx context.Context, mu *sync.RWMutex) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if mu.TryRLock() {
			if ctx.Err() != nil {
				mu.RUnlock()
				return false
			}
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// PublishConfigChanged broadcasts the sanitized config view to connected SSE
// clients and reports whether the event was published. The snapshot and
// publish are serialized with account-switch config writes via accountMu so a
// late publisher can never emit an old-account snapshot after a switch, and
// lock acquisition is cancelable through ctx.
func (s *Server) PublishConfigChanged(ctx context.Context) bool {
	if s == nil || s.hub == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !rlockAccountMuContext(ctx, &s.accountMu) {
		return false
	}
	defer s.accountMu.RUnlock()
	view, err := s.configViewFor(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		activeAccount := strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
		s.hub.Publish("config.changed", map[string]string{"wechat_account": activeAccount})
		return true
	}
	s.hub.Publish("config.changed", view)
	return true
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	view, err := s.configViewFor(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func rawIsNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func decodeField(raw map[string]json.RawMessage, names []string, dst any) (matched string, present bool, err error) {
	for _, name := range names {
		rv, ok := raw[name]
		if !ok || rawIsNull(rv) {
			continue
		}
		if jerr := json.Unmarshal(rv, dst); jerr != nil {
			return name, true, errors.New("invalid value for " + name)
		}
		return name, true, nil
	}
	return "", false, nil
}

func decodeHourField(raw map[string]json.RawMessage, names []string) (hour int, present bool, err error) {
	for _, name := range names {
		rv, ok := raw[name]
		if !ok || rawIsNull(rv) {
			continue
		}
		var n int
		if jerr := json.Unmarshal(rv, &n); jerr == nil {
			return n, true, nil
		}
		var s string
		if jerr := json.Unmarshal(rv, &s); jerr == nil {
			trimmed := strings.TrimSpace(s)
			if trimmed == "" {
				return 0, true, errors.New("invalid value for " + name)
			}
			head := trimmed
			if idx := strings.IndexByte(trimmed, ':'); idx >= 0 {
				head = trimmed[:idx]
				rest := strings.TrimSpace(trimmed[idx+1:])
				if rest != "" {
					minPart := rest
					if j := strings.IndexByte(rest, ':'); j >= 0 {
						minPart = rest[:j]
					}
					minPart = strings.TrimSpace(minPart)
					if minPart == "" {
						return 0, true, errors.New("invalid value for " + name)
					}
					minutes, merr := strconv.Atoi(minPart)
					if merr != nil {
						return 0, true, errors.New("invalid value for " + name)
					}
					if minutes != 0 {
						return 0, true, errors.New(name + " must be a whole hour between 0 and 23")
					}
				}
			}
			parsed, perr := strconv.Atoi(strings.TrimSpace(head))
			if perr != nil {
				return 0, true, errors.New("invalid value for " + name)
			}
			return parsed, true, nil
		}
		return 0, true, errors.New("invalid value for " + name)
	}
	return 0, false, nil
}

func decodeSessionList(rv json.RawMessage, field string) ([]string, error) {
	var list []string
	if err := json.Unmarshal(rv, &list); err == nil {
		return list, nil
	}
	var single string
	if err := json.Unmarshal(rv, &single); err == nil {
		var out []string
		for _, part := range strings.FieldsFunc(single, func(r rune) bool {
			return r == ',' || r == '，' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
		}) {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	}
	return nil, errors.New("invalid value for " + field)
}

func decodeWatchSessions(rv json.RawMessage) ([]string, error) {
	return decodeSessionList(rv, "watch_sessions")
}

// decodeDelimitedList accepts either a JSON []string or a comma / Chinese-comma
// / newline delimited string.
func decodeDelimitedList(rv json.RawMessage, field string) ([]string, error) {
	var list []string
	if err := json.Unmarshal(rv, &list); err == nil {
		return list, nil
	}
	var single string
	if err := json.Unmarshal(rv, &single); err == nil {
		var out []string
		for _, part := range strings.FieldsFunc(single, func(r rune) bool {
			return r == ',' || r == '，' || r == '\n' || r == '\r'
		}) {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	}
	return nil, errors.New("invalid value for " + field)
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	var raw map[string]json.RawMessage
	if err := decodeOptionalJSON(w, r, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	var mutators []func(*config.Config)
	addMutator := func(fn func(*config.Config)) { mutators = append(mutators, fn) }

	// Decode each field with concrete typed variables.
	var strVal string
	wechatAccountPresent := false
	if _, present, err := decodeField(raw, []string{"llm_backend", "backend"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.LLMBackend = v })
	}
	if _, present, err := decodeField(raw, []string{"llm_model", "model"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.LLMModel = v })
	}
	if _, present, err := decodeField(raw, []string{"llm_base_url", "base_url", "api_base_url", "api_url"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.LLMBaseURL = v })
	}
	if _, present, err := decodeField(raw, []string{"llm_keep_alive", "keep_alive"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.LLMKeepAlive = v })
	}
	if _, present, err := decodeField(raw, []string{"theme_id", "theme"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.ThemeID = v })
	}
	if _, present, err := decodeField(raw, []string{"vision_model"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.VisionModel = v })
	}
	if _, present, err := decodeField(raw, []string{"extract_strictness"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.ExtractStrictness = v })
	}
	if _, present, err := decodeField(raw, []string{"self_role_profile"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.SelfRoleProfile = v })
	}
	if _, present, err := decodeField(raw, []string{"wechat_account", "macos_wechat_wxid"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		wechatAccountPresent = true
		v := strVal
		addMutator(func(c *config.Config) { c.WeChatAccount = v })
	}
	if _, present, err := decodeField(raw, []string{"wechat_root"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.WeChatRoot = v })
	}
	if _, present, err := decodeField(raw, []string{"reminders_list_name"}, &strVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := strVal
		addMutator(func(c *config.Config) { c.RemindersListName = v })
	}

	var intVal int
	if _, present, err := decodeField(raw, []string{"llm_timeout_sec", "timeout_sec"}, &intVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := intVal
		addMutator(func(c *config.Config) { c.LLMTimeoutSec = v })
	}
	if _, present, err := decodeField(raw, []string{"llm_max_concurrency", "max_concurrency"}, &intVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := intVal
		addMutator(func(c *config.Config) { c.LLMMaxConcurrency = v })
	}
	if _, present, err := decodeField(raw, []string{"llm_retries", "retries"}, &intVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := intVal
		addMutator(func(c *config.Config) { c.LLMRetries = v })
	}
	if _, present, err := decodeField(raw, []string{"sync_interval_minutes", "interval_minutes"}, &intVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := intVal
		addMutator(func(c *config.Config) { c.SyncIntervalMin = v })
	}
	if h, present, err := decodeHourField(raw, []string{"quiet_hours_start"}); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := h
		addMutator(func(c *config.Config) { c.QuietHoursStart = v })
	}
	if h, present, err := decodeHourField(raw, []string{"quiet_hours_end"}); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := h
		addMutator(func(c *config.Config) { c.QuietHoursEnd = v })
	}
	if _, present, err := decodeField(raw, []string{"lookback_hours"}, &intVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := intVal
		addMutator(func(c *config.Config) { c.LookbackHours = v })
	}
	if _, present, err := decodeField(raw, []string{"max_sessions"}, &intVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := intVal
		addMutator(func(c *config.Config) { c.MaxSessions = v })
	}
	if _, present, err := decodeField(raw, []string{"vision_max_images_per_sync"}, &intVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := intVal
		addMutator(func(c *config.Config) { c.VisionMaxImagesPerSync = v })
	}

	var boolVal bool
	if _, present, err := decodeField(raw, []string{"sync_enabled", "enabled"}, &boolVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := boolVal
		addMutator(func(c *config.Config) { c.SyncEnabled = v })
	}
	if _, present, err := decodeField(raw, []string{"vision_enabled"}, &boolVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := boolVal
		addMutator(func(c *config.Config) { c.VisionEnabled = v })
	}
	if _, present, err := decodeField(raw, []string{"attachment_extract_enabled"}, &boolVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := boolVal
		addMutator(func(c *config.Config) { c.AttachmentExtractEnabled = v })
	}
	if _, present, err := decodeField(raw, []string{"notifications_enabled"}, &boolVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := boolVal
		addMutator(func(c *config.Config) { c.NotificationsEnabled = v })
	}
	if _, present, err := decodeField(raw, []string{"reminders_enabled"}, &boolVal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if present {
		v := boolVal
		addMutator(func(c *config.Config) { c.RemindersEnabled = v })
	}

	for _, name := range []string{"watch_sessions", "watch_allowlist", "wechat_db_watch_sessions"} {
		if rv, ok := raw[name]; ok && !rawIsNull(rv) {
			list, err := decodeSessionList(rv, "watch_sessions")
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			v := list
			addMutator(func(c *config.Config) { c.WatchSessions = v })
			break
		}
	}
	for _, name := range []string{"ignore_sessions"} {
		if rv, ok := raw[name]; ok && !rawIsNull(rv) {
			list, err := decodeSessionList(rv, "ignore_sessions")
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			v := list
			addMutator(func(c *config.Config) { c.IgnoreSessions = v })
			break
		}
	}
	for _, name := range []string{"noise_keywords"} {
		if rv, ok := raw[name]; ok && !rawIsNull(rv) {
			list, err := decodeSessionList(rv, "noise_keywords")
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			v := list
			addMutator(func(c *config.Config) { c.NoiseKeywords = v })
			break
		}
	}
	for _, name := range []string{"self_aliases"} {
		if rv, ok := raw[name]; ok && !rawIsNull(rv) {
			list, err := decodeDelimitedList(rv, "self_aliases")
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			v := list
			addMutator(func(c *config.Config) { c.SelfAliases = v })
			break
		}
	}
	for _, name := range []string{"mention_only_sessions"} {
		if rv, ok := raw[name]; ok && !rawIsNull(rv) {
			list, err := decodeDelimitedList(rv, "mention_only_sessions")
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			v := list
			addMutator(func(c *config.Config) { c.MentionOnlySessions = v })
			break
		}
	}

	// Extract optional API key update (never persisted to config.json).
	keyPresent := false
	keyValue := ""
	for _, name := range []string{"llm_api_key", "api_key", "deepseek_api_key"} {
		if rv, ok := raw[name]; ok && !rawIsNull(rv) {
			var k string
			if err := json.Unmarshal(rv, &k); err != nil {
				writeError(w, http.StatusBadRequest, "invalid value for "+name)
				return
			}
			keyPresent = true
			keyValue = strings.TrimSpace(k)
		}
	}
	clearKey := false
	if rv, ok := raw["clear_api_key"]; ok && !rawIsNull(rv) {
		if err := json.Unmarshal(rv, &clearKey); err != nil {
			writeError(w, http.StatusBadRequest, "invalid value for clear_api_key")
			return
		}
	}

	if clearKey {
		keyPresent = true
		keyValue = ""
	}
	// Validate the candidate config BEFORE touching Keychain/config.json so an
	// invalid payload never changes the stored key.
	candidate := s.opts.Config.Current()
	for _, fn := range mutators {
		fn(&candidate)
	}
	candidate.Normalize()
	if err := candidate.Validate(); err != nil {
		if errors.Is(err, config.ErrInvalidConfig) {
			writeError(w, http.StatusBadRequest, err.Error())
		} else {
			writeError(w, http.StatusInternalServerError, "save config failed")
		}
		return
	}
	// Persist the Keychain API key BEFORE config.json so a Keychain failure
	// never leaves a mismatched provider + key pair on disk.
	previousKey := ""
	hadPreviousKey := false
	if keyPresent {
		if prev, perr := s.opts.Secrets.GetLLMAPIKey(r.Context()); perr == nil {
			previousKey = prev
			hadPreviousKey = true
		}
		if err := s.opts.Secrets.SaveLLMAPIKey(r.Context(), keyValue); err != nil {
			writeError(w, http.StatusInternalServerError, "save API key failed")
			return
		}
	}
	// Serialize an account-switch config write with every dismiss/feedback
	// critical section holding the read side of accountMu. The lock covers only
	// the config update, view snapshot and config.changed publish; it is always
	// released before HTTP response I/O.
	accountLocked := false
	if wechatAccountPresent {
		s.accountMu.Lock()
		accountLocked = true
	}
	unlockAccount := func() {
		if accountLocked {
			s.accountMu.Unlock()
			accountLocked = false
		}
	}
	defer unlockAccount()
	if _, err := s.opts.Config.Update(func(c *config.Config) error {
		for _, fn := range mutators {
			fn(c)
		}
		return nil
	}); err != nil {
		if keyPresent {
			if hadPreviousKey {
				_ = s.opts.Secrets.SaveLLMAPIKey(context.Background(), previousKey)
			} else {
				// Roll back a newly-written key if there was no prior key.
				_ = s.opts.Secrets.SaveLLMAPIKey(context.Background(), "")
			}
		}
		unlockAccount()
		if errors.Is(err, config.ErrInvalidConfig) {
			writeError(w, http.StatusBadRequest, err.Error())
		} else {
			writeError(w, http.StatusInternalServerError, "save config failed")
		}
		return
	}
	view, err := s.configViewFor(r.Context())
	if err != nil {
		unlockAccount()
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.Publish("config.changed", view)
	unlockAccount()
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleLLMTest(w http.ResponseWriter, r *http.Request) {
	cfg := s.opts.Config.Current()
	key, err := s.opts.Secrets.GetLLMAPIKey(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "load API key failed")
		return
	}
	client, err := llm.NewClient(pipeline.BuildLLMSettings(cfg, key))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	defer client.Close()
	timeout := cfg.EffectiveTimeout()
	if timeout > 20*time.Second {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	t0 := time.Now()
	if err := client.TestConnection(ctx); err != nil {
		msg := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			msg = "connection timed out"
		}
		if len(msg) > 240 {
			msg = msg[:240]
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":      false,
			"error":   "LLM connection test failed: " + msg,
			"backend": cfg.LLMBackend,
			"model":   cfg.LLMModel,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"backend":    cfg.LLMBackend,
		"model":      cfg.LLMModel,
		"latency_ms": time.Since(t0).Milliseconds(),
	})
}
