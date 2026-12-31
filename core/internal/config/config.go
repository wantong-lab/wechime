// Package config manages non-secret application settings and runtime paths.
// Secrets (WeChat DB keys, LLM API keys) are never stored here.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrInvalidConfig marks validation failures in configuration.
var ErrInvalidConfig = errors.New("config: invalid settings")

// ErrDismissConfigOpsBusy indicates all 64 config-journal slots are occupied
// by unfinished (<24h) operations without SQLite receipts; no entry may be
// evicted to make room.
var ErrDismissConfigOpsBusy = errors.New("config: dismiss config journal is full")

// ErrDismissConfigOpConflict indicates a request_id was reused with a
// different account or request fingerprint.
var ErrDismissConfigOpConflict = errors.New("config: dismiss config request conflict")

// AppliedDismissConfigOp is the internal config.json journal entry that makes
// mute/keyword side effects idempotent across partial dismiss failures.
type AppliedDismissConfigOp struct {
	RequestID          string `json:"request_id"`
	SourceAccount      string `json:"source_account"`
	RequestFingerprint string `json:"request_fingerprint"`
	MutedChat          string `json:"muted_chat"`
	AddedKeyword       string `json:"added_keyword"`
	AppliedAt          int64  `json:"applied_at"`
}

const (
	// MaxAppliedDismissConfigOps bounds the internal config journal.
	MaxAppliedDismissConfigOps = 64
	// AppliedDismissConfigOpTTLSeconds is the 24h unfinished-op protection window.
	AppliedDismissConfigOpTTLSeconds = int64(24 * 3600)
)

const (
	AppDirName      = "wx-todo-studio"
	DefaultTheme    = "qq-2007"
	ConfigFile      = "config.json"
	AppDBFile       = "app.db"
	SocketFile      = "core.sock"
	DecryptedDir    = "decrypted"
	SnapshotDir     = "snapshots"
	LogsDir         = "logs"
	CoreLogFile     = "core.log"
	DefaultOllama   = "http://127.0.0.1:11434"
	DefaultDeepSeek = "https://api.deepseek.com"

	// DefaultRemindersListName is the Apple Reminders list used when opt-in
	// one-way local sync is enabled without an explicit list name.
	DefaultRemindersListName = "微信待办"
	// MaxRemindersListNameRunes bounds the Reminders list name length.
	MaxRemindersListNameRunes = 64

	// MaxSelfAliases bounds user-configured self alias entries.
	MaxSelfAliases = 16
	// MaxSelfAliasRunes bounds each user-configured self alias.
	MaxSelfAliasRunes = 32
	// MaxMentionOnlySessions bounds exact talker IDs that require a self signal.
	MaxMentionOnlySessions = 200
	// MaxSelfRoleProfileRunes bounds the free-form user role/background profile.
	MaxSelfRoleProfileRunes = 300
)

// Config is the non-secret persisted settings document.
type Config struct {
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
	// AppliedDismissConfigOps is an internal crash-recovery journal for
	// dismiss-with-feedback config side effects. It is persisted in config.json
	// but never exposed through the config API view.
	AppliedDismissConfigOps []AppliedDismissConfigOp `json:"applied_dismiss_config_ops,omitempty"`
}

// Default returns the built-in defaults.
func Default() Config {
	return Config{
		LLMBackend:               "ollama",
		LLMModel:                 "qwen2.5:7b",
		LLMBaseURL:               "",
		LLMKeepAlive:             "30s",
		LLMTimeoutSec:            90,
		LLMMaxConcurrency:        0,
		LLMRetries:               2,
		VisionEnabled:            false,
		VisionModel:              "",
		VisionMaxImagesPerSync:   6,
		AttachmentExtractEnabled: true,
		SyncEnabled:              true,
		SyncIntervalMin:          60,
		QuietHoursStart:          23,
		QuietHoursEnd:            6,
		LookbackHours:            3,
		WatchSessions:            []string{},
		IgnoreSessions:           []string{},
		SelfAliases:              []string{},
		MentionOnlySessions:      []string{},
		ExtractStrictness:        "balanced",
		NoiseKeywords:            []string{},
		MaxSessions:              25,
		NotificationsEnabled:     true,
		ThemeID:                  DefaultTheme,
		RemindersEnabled:         false,
		RemindersListName:        DefaultRemindersListName,
	}
}

// NormalizeReminderListName trims a Reminders list name, replaces control
// characters/newlines with single spaces, and falls back to the default when
// blank. The result is always single-line; length validation happens in
// Config.Validate.
func NormalizeReminderListName(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return DefaultRemindersListName
	}
	return cleaned
}

// NormalizeSelfRoleProfile collapses control characters/whitespace to single
// spaces and trims the free-form role profile.
func NormalizeSelfRoleProfile(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	return strings.Join(strings.Fields(cleaned), " ")
}

// Normalize canonicalizes field values and aliases.
func (c *Config) Normalize() {
	c.LLMBackend = strings.ToLower(strings.TrimSpace(c.LLMBackend))
	switch c.LLMBackend {
	case "", "local_ollama":
		c.LLMBackend = "ollama"
	case "local_openai":
		c.LLMBackend = "openai_compatible"
	case "openai":
		c.LLMBackend = "openai_compatible"
	}
	c.LLMModel = strings.TrimSpace(c.LLMModel)
	c.LLMBaseURL = strings.TrimRight(strings.TrimSpace(c.LLMBaseURL), "/")
	c.LLMKeepAlive = strings.TrimSpace(c.LLMKeepAlive)
	c.VisionModel = strings.TrimSpace(c.VisionModel)
	c.ThemeID = strings.TrimSpace(c.ThemeID)
	c.RemindersListName = NormalizeReminderListName(c.RemindersListName)
	c.WeChatAccount = strings.TrimSpace(c.WeChatAccount)
	c.WeChatRoot = strings.TrimSpace(c.WeChatRoot)
	c.SelfRoleProfile = NormalizeSelfRoleProfile(c.SelfRoleProfile)

	seen := make(map[string]struct{}, len(c.WatchSessions))
	cleaned := make([]string, 0, len(c.WatchSessions))
	for _, raw := range c.WatchSessions {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		cleaned = append(cleaned, s)
	}
	c.WatchSessions = cleaned

	seenIgnore := make(map[string]struct{}, len(c.IgnoreSessions))
	cleanedIgnore := make([]string, 0, len(c.IgnoreSessions))
	for _, raw := range c.IgnoreSessions {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, ok := seenIgnore[s]; ok {
			continue
		}
		seenIgnore[s] = struct{}{}
		cleanedIgnore = append(cleanedIgnore, s)
	}
	c.IgnoreSessions = cleanedIgnore

	// Self aliases: control characters stripped, trimmed, deduplicated
	// case-insensitively preserving first occurrence.
	seenAliases := make(map[string]struct{}, len(c.SelfAliases))
	cleanedAliases := make([]string, 0, len(c.SelfAliases))
	for _, raw := range c.SelfAliases {
		s := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, raw)
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if _, ok := seenAliases[key]; ok {
			continue
		}
		seenAliases[key] = struct{}{}
		cleanedAliases = append(cleanedAliases, s)
	}
	c.SelfAliases = cleanedAliases

	// Mention-only sessions: trimmed, deduplicated, exact talker IDs.
	seenMention := make(map[string]struct{}, len(c.MentionOnlySessions))
	cleanedMention := make([]string, 0, len(c.MentionOnlySessions))
	for _, raw := range c.MentionOnlySessions {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, ok := seenMention[s]; ok {
			continue
		}
		seenMention[s] = struct{}{}
		cleanedMention = append(cleanedMention, s)
	}
	c.MentionOnlySessions = cleanedMention

	c.ExtractStrictness = strings.ToLower(strings.TrimSpace(c.ExtractStrictness))
	if c.ExtractStrictness == "" {
		c.ExtractStrictness = "balanced"
	}

	seenNoise := make(map[string]struct{}, len(c.NoiseKeywords))
	cleanedNoise := make([]string, 0, len(c.NoiseKeywords))
	for _, raw := range c.NoiseKeywords {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if _, ok := seenNoise[key]; ok {
			continue
		}
		seenNoise[key] = struct{}{}
		cleanedNoise = append(cleanedNoise, s)
	}
	c.NoiseKeywords = cleanedNoise
}

// Validate checks field ranges after Normalize.
func (c Config) Validate() error {
	switch c.LLMBackend {
	case "ollama", "deepseek", "openai_compatible":
	default:
		return fmt.Errorf("%w: unsupported llm_backend %q (want ollama, deepseek or openai_compatible)", ErrInvalidConfig, c.LLMBackend)
	}
	if c.LLMModel == "" {
		return fmt.Errorf("%w: llm_model must not be empty", ErrInvalidConfig)
	}
	if c.LLMBaseURL != "" {
		if !strings.HasPrefix(c.LLMBaseURL, "http://") && !strings.HasPrefix(c.LLMBaseURL, "https://") {
			return fmt.Errorf("%w: llm_base_url must start with http:// or https://", ErrInvalidConfig)
		}
	}
	if c.LLMTimeoutSec < 1 || c.LLMTimeoutSec > 600 {
		return fmt.Errorf("%w: llm_timeout_sec must be between 1 and 600", ErrInvalidConfig)
	}
	if c.LLMMaxConcurrency < 0 || c.LLMMaxConcurrency > 32 {
		return fmt.Errorf("%w: llm_max_concurrency must be between 0 and 32", ErrInvalidConfig)
	}
	if c.LLMRetries < 0 || c.LLMRetries > 5 {
		return fmt.Errorf("%w: llm_retries must be between 0 and 5", ErrInvalidConfig)
	}
	if utf8.RuneCountInString(c.VisionModel) > 128 {
		return fmt.Errorf("%w: vision_model must be at most 128 characters", ErrInvalidConfig)
	}
	if c.VisionMaxImagesPerSync < 1 || c.VisionMaxImagesPerSync > 20 {
		return fmt.Errorf("%w: vision_max_images_per_sync must be between 1 and 20", ErrInvalidConfig)
	}
	if c.SyncIntervalMin < 1 || c.SyncIntervalMin > 1440 {
		return fmt.Errorf("%w: sync_interval_minutes must be between 1 and 1440", ErrInvalidConfig)
	}
	if c.QuietHoursStart < 0 || c.QuietHoursStart > 23 || c.QuietHoursEnd < 0 || c.QuietHoursEnd > 23 {
		return fmt.Errorf("%w: quiet_hours_start/end must be between 0 and 23", ErrInvalidConfig)
	}
	if c.LookbackHours < 1 || c.LookbackHours > 720 {
		return fmt.Errorf("%w: lookback_hours must be between 1 and 720", ErrInvalidConfig)
	}
	if c.MaxSessions < 1 || c.MaxSessions > 1000 {
		return fmt.Errorf("%w: max_sessions must be between 1 and 1000", ErrInvalidConfig)
	}
	if c.ThemeID == "" {
		return fmt.Errorf("%w: theme_id must not be empty", ErrInvalidConfig)
	}
	if utf8.RuneCountInString(c.RemindersListName) > MaxRemindersListNameRunes {
		return fmt.Errorf("%w: reminders_list_name must be at most %d characters", ErrInvalidConfig, MaxRemindersListNameRunes)
	}
	for _, r := range c.RemindersListName {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: reminders_list_name must be single-line without control characters", ErrInvalidConfig)
		}
	}
	switch c.ExtractStrictness {
	case "strict", "balanced", "relaxed":
	default:
		return fmt.Errorf("%w: unsupported extract_strictness %q (want strict, balanced or relaxed)", ErrInvalidConfig, c.ExtractStrictness)
	}
	if len(c.NoiseKeywords) > 100 {
		return fmt.Errorf("%w: noise_keywords must contain at most 100 entries", ErrInvalidConfig)
	}
	for _, kw := range c.NoiseKeywords {
		if utf8.RuneCountInString(kw) > 64 {
			return fmt.Errorf("%w: each noise keyword must be at most 64 characters", ErrInvalidConfig)
		}
	}
	if len(c.SelfAliases) > MaxSelfAliases {
		return fmt.Errorf("%w: self_aliases must contain at most %d entries", ErrInvalidConfig, MaxSelfAliases)
	}
	for _, alias := range c.SelfAliases {
		if utf8.RuneCountInString(alias) > MaxSelfAliasRunes {
			return fmt.Errorf("%w: each self alias must be at most %d characters", ErrInvalidConfig, MaxSelfAliasRunes)
		}
		for _, r := range alias {
			if unicode.IsControl(r) {
				return fmt.Errorf("%w: self aliases must not contain control characters", ErrInvalidConfig)
			}
		}
	}
	if len(c.MentionOnlySessions) > MaxMentionOnlySessions {
		return fmt.Errorf("%w: mention_only_sessions must contain at most %d entries", ErrInvalidConfig, MaxMentionOnlySessions)
	}
	if utf8.RuneCountInString(c.SelfRoleProfile) > MaxSelfRoleProfileRunes {
		return fmt.Errorf("%w: self_role_profile must be at most %d characters", ErrInvalidConfig, MaxSelfRoleProfileRunes)
	}
	return nil
}

// EffectiveTimeout returns the configured LLM request timeout.
func (c Config) EffectiveTimeout() time.Duration {
	if c.LLMTimeoutSec <= 0 {
		return 90 * time.Second
	}
	return time.Duration(c.LLMTimeoutSec) * time.Second
}

// EffectiveConcurrency returns the effective LLM concurrency cap:
// configuration override if set, otherwise 1 for local Ollama and 4 for cloud APIs.
func (c Config) EffectiveConcurrency() int {
	if c.LLMMaxConcurrency > 0 {
		return c.LLMMaxConcurrency
	}
	if c.LLMBackend == "ollama" {
		return 1
	}
	return 4
}

// InQuietHours reports whether now falls inside the configured quiet window.
// Windows crossing midnight (e.g. 23..6) are supported; start==end disables quiet hours.
func (c Config) InQuietHours(now time.Time) bool {
	start, end := c.QuietHoursStart, c.QuietHoursEnd
	if start < 0 || end < 0 || start > 23 || end > 23 || start == end {
		return false
	}
	h := now.Hour()
	if start > end {
		return h >= start || h < end
	}
	return h >= start && h < end
}

// Home describes resolved runtime paths under WX_TODO_HOME (or the default
// ~/Library/Application Support/wx-todo-studio directory).
type Home struct {
	Root         string
	SocketPath   string
	LockPath     string
	AppDBPath    string
	ConfigPath   string
	DecryptedDir string
	SnapshotRoot string
	LogsDir      string
	LogFile      string
}

// ResolveHome computes runtime paths without creating them.
// override takes precedence over the WX_TODO_HOME environment variable.
func ResolveHome(override string) (Home, error) {
	root := strings.TrimSpace(override)
	if root == "" {
		root = strings.TrimSpace(os.Getenv("WX_TODO_HOME"))
	}
	if root == "" {
		uh, err := os.UserHomeDir()
		if err != nil {
			return Home{}, fmt.Errorf("resolve user home: %w", err)
		}
		root = filepath.Join(uh, "Library", "Application Support", AppDirName)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return Home{}, fmt.Errorf("resolve home path: %w", err)
	}
	h := Home{
		Root:         abs,
		SocketPath:   filepath.Join(abs, SocketFile),
		LockPath:     filepath.Join(abs, SocketFile+".lock"),
		AppDBPath:    filepath.Join(abs, AppDBFile),
		ConfigPath:   filepath.Join(abs, ConfigFile),
		DecryptedDir: filepath.Join(abs, DecryptedDir),
		SnapshotRoot: filepath.Join(abs, SnapshotDir),
		LogsDir:      filepath.Join(abs, LogsDir),
		LogFile:      filepath.Join(abs, LogsDir, CoreLogFile),
	}
	return h, nil
}

// Ensure creates the runtime directories with user-only permissions.
func (h Home) Ensure() error {
	dirs := []string{h.Root, h.DecryptedDir, h.SnapshotRoot, h.LogsDir}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("create runtime dir: %w", err)
		}
		_ = os.Chmod(d, 0o700)
	}
	return nil
}

// Manager provides race-safe access to the persisted configuration.
type Manager struct {
	path string
	mu   sync.RWMutex
	cfg  Config
}

// NewManager loads configPath if present, applying defaults for missing fields.
func NewManager(path string) (*Manager, error) {
	cfg := Default()
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return nil, fmt.Errorf("parse config.json: %w", err)
			}
		}
	case os.IsNotExist(err):
		// defaults
	default:
		return nil, fmt.Errorf("read config.json: %w", err)
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config.json: %w", err)
	}
	return &Manager{path: path, cfg: cfg}, nil
}

// FindAppliedDismissConfigOp returns the live (<24h) journal entry for
// requestID. Expired entries are treated as absent.
func (c Config) FindAppliedDismissConfigOp(requestID string, nowUnix int64) (AppliedDismissConfigOp, bool) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return AppliedDismissConfigOp{}, false
	}
	for _, op := range c.AppliedDismissConfigOps {
		if strings.TrimSpace(op.RequestID) != requestID {
			continue
		}
		if op.AppliedAt <= 0 || nowUnix-op.AppliedAt >= AppliedDismissConfigOpTTLSeconds {
			continue
		}
		return op, true
	}
	return AppliedDismissConfigOp{}, false
}

// RecordAppliedDismissConfigOp prunes expired or receipt-completed entries and
// appends op in a single config update. It never evicts an uncompleted entry
// younger than 24h: if all 64 slots remain protected it returns
// ErrDismissConfigOpsBusy.
func (c *Config) RecordAppliedDismissConfigOp(op AppliedDismissConfigOp, nowUnix int64, completed map[string]struct{}) error {
	op.RequestID = strings.TrimSpace(op.RequestID)
	op.SourceAccount = strings.TrimSpace(op.SourceAccount)
	op.RequestFingerprint = strings.TrimSpace(op.RequestFingerprint)
	if op.RequestID == "" {
		return fmt.Errorf("%w: dismiss config op requires request_id", ErrInvalidConfig)
	}
	if op.AppliedAt <= 0 {
		op.AppliedAt = nowUnix
	}
	kept := make([]AppliedDismissConfigOp, 0, len(c.AppliedDismissConfigOps)+1)
	foundDuplicate := false
	for _, existing := range c.AppliedDismissConfigOps {
		id := strings.TrimSpace(existing.RequestID)
		if id == "" {
			continue
		}
		live := existing.AppliedAt > 0 && nowUnix-existing.AppliedAt < AppliedDismissConfigOpTTLSeconds
		_, hasReceipt := completed[id]
		if !live || hasReceipt {
			continue
		}
		if id == op.RequestID {
			if existing.SourceAccount != op.SourceAccount || existing.RequestFingerprint != op.RequestFingerprint {
				return ErrDismissConfigOpConflict
			}
			// Already recorded: keep the original entry unchanged but keep
			// scanning so trailing live entries are never swallowed.
			kept = append(kept, existing)
			foundDuplicate = true
			continue
		}
		kept = append(kept, existing)
	}
	if foundDuplicate {
		c.AppliedDismissConfigOps = kept
		return nil
	}
	if len(kept) >= MaxAppliedDismissConfigOps {
		c.AppliedDismissConfigOps = kept
		return ErrDismissConfigOpsBusy
	}
	kept = append(kept, op)
	c.AppliedDismissConfigOps = kept
	return nil
}

// Current returns a deep copy of the current configuration.
func (m *Manager) Current() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneConfig(m.cfg)
}

// Update mutates a copy of the current config, validates it, persists it
// atomically and only then makes it visible.
func (m *Manager) Update(fn func(*Config) error) (Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneConfig(m.cfg)
	if fn != nil {
		if err := fn(&next); err != nil {
			return Config{}, err
		}
	}
	next.Normalize()
	if err := next.Validate(); err != nil {
		return Config{}, err
	}
	if err := saveAtomic(m.path, next); err != nil {
		return Config{}, err
	}
	m.cfg = next
	return cloneConfig(next), nil
}

func cloneConfig(c Config) Config {
	out := c
	if c.WatchSessions != nil {
		out.WatchSessions = append([]string(nil), c.WatchSessions...)
	} else {
		out.WatchSessions = []string{}
	}
	if c.IgnoreSessions != nil {
		out.IgnoreSessions = append([]string(nil), c.IgnoreSessions...)
	} else {
		out.IgnoreSessions = []string{}
	}
	if c.NoiseKeywords != nil {
		out.NoiseKeywords = append([]string(nil), c.NoiseKeywords...)
	} else {
		out.NoiseKeywords = []string{}
	}
	if c.SelfAliases != nil {
		out.SelfAliases = append([]string(nil), c.SelfAliases...)
	} else {
		out.SelfAliases = []string{}
	}
	if c.MentionOnlySessions != nil {
		out.MentionOnlySessions = append([]string(nil), c.MentionOnlySessions...)
	} else {
		out.MentionOnlySessions = []string{}
	}
	if c.AppliedDismissConfigOps != nil {
		out.AppliedDismissConfigOps = append([]AppliedDismissConfigOp(nil), c.AppliedDismissConfigOps...)
	} else {
		out.AppliedDismissConfigOps = nil
	}
	return out
}

func saveAtomic(path string, cfg Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace config: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	return nil
}
