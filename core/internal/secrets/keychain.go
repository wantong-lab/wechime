package secrets

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// KeychainService is the generic-password service used for all app secrets.
	KeychainService = "com.wxtodostudio.core"
	llmKeyAccount   = "llm-api-key"

	// keychainPositiveTTL bounds how long a found Keychain value is served from
	// the process-local read cache.
	keychainPositiveTTL = 60 * time.Second
	// keychainNegativeTTL bounds how long a not-found result is cached so an
	// external CLI tool (key-helper) saving a key is picked up within 5s.
	keychainNegativeTTL = 5 * time.Second
)

type cliResult struct {
	stdout   []byte
	stderr   []byte
	exitCode int
	err      error
}

type commandRunner interface {
	Run(ctx context.Context, name string, stdin []byte, args ...string) cliResult
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, stdin []byte, args ...string) cliResult {
	cmdName := name
	if name == "security" {
		// Resolve from an absolute system path to avoid PATH hijacking.
		cmdName = "/usr/bin/security"
	}
	cmd := exec.CommandContext(ctx, cmdName, args...)
	var out, errBuf bytes.Buffer
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	return cliResult{stdout: out.Bytes(), stderr: errBuf.Bytes(), exitCode: code, err: err}
}

// keychainCacheEntry is one process-local Keychain read cache entry. found
// distinguishes a cached value from a negative (not-found) lookup.
type keychainCacheEntry struct {
	value     string
	found     bool
	expiresAt time.Time
}

// KeychainStore stores secrets in the macOS login Keychain via the `security`
// CLI (find-generic-password / add-generic-password / delete-generic-password).
// Errors never include command arguments, which may contain secret values.
// A bounded process-local read cache (positive 60s / negative 5s TTL) avoids
// spawning `security` on every read; all writes refresh or invalidate it.
type KeychainStore struct {
	service      string
	runner       commandRunner
	mu           sync.Mutex
	keychainPath string // test-only override; production uses the default Keychain
	now          func() time.Time
	cache        map[string]keychainCacheEntry
}

// NewKeychainStore creates a macOS Keychain-backed secret store.
func NewKeychainStore() *KeychainStore {
	return &KeychainStore{
		service: KeychainService,
		runner:  execRunner{},
		now:     time.Now,
		cache:   make(map[string]keychainCacheEntry),
	}
}

func newKeychainStoreWithRunner(r commandRunner) *KeychainStore {
	return &KeychainStore{
		service: KeychainService,
		runner:  r,
		now:     time.Now,
		cache:   make(map[string]keychainCacheEntry),
	}
}

func (k *KeychainStore) currentTime() time.Time {
	if k.now != nil {
		return k.now()
	}
	return time.Now()
}

// cacheLookup and friends require k.mu to be held.
func (k *KeychainStore) cacheLookup(account string) (keychainCacheEntry, bool) {
	if k.cache == nil {
		return keychainCacheEntry{}, false
	}
	entry, ok := k.cache[account]
	if !ok {
		return keychainCacheEntry{}, false
	}
	if !k.currentTime().Before(entry.expiresAt) {
		delete(k.cache, account)
		return keychainCacheEntry{}, false
	}
	return entry, true
}

func (k *KeychainStore) cacheStore(account, value string, found bool, ttl time.Duration) {
	if k.cache == nil {
		k.cache = make(map[string]keychainCacheEntry)
	}
	k.cache[account] = keychainCacheEntry{
		value:     value,
		found:     found,
		expiresAt: k.currentTime().Add(ttl),
	}
}

func (k *KeychainStore) cacheInvalidate(account string) {
	if k.cache != nil {
		delete(k.cache, account)
	}
}

func wechatAccountName(wxid string) string {
	return "wechat-keys:" + wxid
}

func wechatImageKeyAccountName(wxid string) string {
	return "wechat-image-key:" + wxid
}

const encodedSecretPrefix = "wxtodo-hex-v1:"

// encodeStoredSecret makes arbitrary secret strings safe for a single
// double-quoted argument on `security -i`'s line-oriented parser. Strings with
// control characters/newlines (which cannot be quoted on one command line) or
// invalid UTF-8 are stored as a printable prefixed hex encoding and decoded on
// read. Normal JSON/API-key strings stay human-readable in the Keychain.
func encodeStoredSecret(value string) string {
	if strings.HasPrefix(value, encodedSecretPrefix) || !utf8.ValidString(value) {
		return encodedSecretPrefix + hex.EncodeToString([]byte(value))
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return encodedSecretPrefix + hex.EncodeToString([]byte(value))
		}
	}
	return value
}

func decodeStoredSecret(stored string) string {
	rest, ok := strings.CutPrefix(stored, encodedSecretPrefix)
	if !ok {
		return stored
	}
	decoded, err := hex.DecodeString(rest)
	if err != nil {
		return stored
	}
	return string(decoded)
}

// quoteSecurityArg double-quotes an argument for the interactive `security -i`
// command parser, escaping backslash and double quote (the only special
// characters recognized inside double quotes).
func validSecurityAccount(account string) bool {
	if account == "" {
		return false
	}
	for i := 0; i < len(account); i++ {
		if account[i] < 0x20 || account[i] == 0x7f {
			return false
		}
	}
	return true
}

func quoteSecurityArg(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\\' || ch == '"' {
			b.WriteByte('\\')
		}
		b.WriteByte(ch)
	}
	b.WriteByte('"')
	return b.String()
}

func (k *KeychainStore) addCommand(account, value string) string {
	cmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s",
		quoteSecurityArg(k.service), quoteSecurityArg(account), quoteSecurityArg(encodeStoredSecret(value)))
	if k.keychainPath != "" {
		cmd += " " + quoteSecurityArg(k.keychainPath)
	}
	return cmd + "\n"
}

func (k *KeychainStore) deleteCommand(account string) string {
	cmd := fmt.Sprintf("delete-generic-password -s %s -a %s",
		quoteSecurityArg(k.service), quoteSecurityArg(account))
	if k.keychainPath != "" {
		cmd += " " + quoteSecurityArg(k.keychainPath)
	}
	return cmd + "\n"
}

func (k *KeychainStore) find(ctx context.Context, account string) (string, bool, error) {
	args := []string{"find-generic-password", "-s", k.service, "-a", account, "-w"}
	if k.keychainPath != "" {
		args = append(args, k.keychainPath)
	}
	res := k.runner.Run(ctx, "security", nil, args...)
	if res.err != nil {
		if res.exitCode == 44 {
			return "", false, nil
		}
		return "", false, fmt.Errorf("secrets: keychain lookup failed for %s (exit %d)", sanitizeAccount(account), res.exitCode)
	}
	return decodeStoredSecret(strings.TrimRight(string(res.stdout), "\r\n")), true, nil
}

func (k *KeychainStore) set(ctx context.Context, account, value string) error {
	if !validSecurityAccount(account) {
		return errors.New("secrets: invalid keychain account")
	}
	// The secret travels only over stdin (`security -i`), never in argv.
	res := k.runner.Run(ctx, "security", []byte(k.addCommand(account, value)), "-i")
	if res.err != nil {
		return fmt.Errorf("secrets: keychain save failed for %s (exit %d)", sanitizeAccount(account), res.exitCode)
	}
	return nil
}

func (k *KeychainStore) delete(ctx context.Context, account string) error {
	if !validSecurityAccount(account) {
		return errors.New("secrets: invalid keychain account")
	}
	res := k.runner.Run(ctx, "security", []byte(k.deleteCommand(account)), "-i")
	if res.err != nil && res.exitCode != 44 {
		return fmt.Errorf("secrets: keychain delete failed for %s (exit %d)", sanitizeAccount(account), res.exitCode)
	}
	return nil
}

func sanitizeAccount(account string) string {
	if strings.HasPrefix(account, "wechat-keys:") {
		return "wechat-keys:<account>"
	}
	if strings.HasPrefix(account, "wechat-image-key:") {
		return "wechat-image-key:<account>"
	}
	return account
}

func decodeWeChatKeysJSON(raw string) (map[string]string, error) {
	var keys map[string]string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		return nil, errors.New("secrets: keychain WeChat key entry is malformed")
	}
	if keys == nil {
		keys = map[string]string{}
	}
	return keys, nil
}

// getWeChatKeysLocked returns a fresh map copy (never shared cache state).
func (k *KeychainStore) getWeChatKeysLocked(ctx context.Context, wxid string) (map[string]string, error) {
	account := wechatAccountName(wxid)
	if entry, ok := k.cacheLookup(account); ok {
		if !entry.found || strings.TrimSpace(entry.value) == "" {
			return map[string]string{}, nil
		}
		keys, err := decodeWeChatKeysJSON(entry.value)
		if err != nil {
			k.cacheInvalidate(account)
			return nil, err
		}
		return keys, nil
	}
	raw, found, err := k.find(ctx, account)
	if err != nil {
		return nil, err
	}
	if !found || strings.TrimSpace(raw) == "" {
		k.cacheStore(account, "", false, keychainNegativeTTL)
		return map[string]string{}, nil
	}
	keys, err := decodeWeChatKeysJSON(raw)
	if err != nil {
		k.cacheInvalidate(account)
		return nil, err
	}
	k.cacheStore(account, raw, true, keychainPositiveTTL)
	return keys, nil
}

// GetWeChatKeys returns stored per-database keys for wxid.
func (k *KeychainStore) GetWeChatKeys(ctx context.Context, wxid string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.getWeChatKeysLocked(ctx, wxid)
}

// SaveWeChatKeys validates and merges keys for wxid into Keychain.
func (k *KeychainStore) SaveWeChatKeys(ctx context.Context, wxid string, keys map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	if !validSecurityAccount(wechatAccountName(wxid)) {
		return errors.New("secrets: wxid contains invalid control characters")
	}
	norm, err := normalizeWeChatKeys(keys)
	if err != nil {
		return err
	}
	if len(norm) == 0 {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	account := wechatAccountName(wxid)
	existing, err := k.getWeChatKeysLocked(ctx, wxid)
	if err != nil {
		return err
	}
	for rel, key := range norm {
		existing[rel] = key
	}
	data, err := json.Marshal(existing)
	if err != nil {
		return errors.New("secrets: encode WeChat keys failed")
	}
	if err := k.set(ctx, account, string(data)); err != nil {
		k.cacheInvalidate(account)
		return err
	}
	k.cacheStore(account, string(data), true, keychainPositiveTTL)
	return nil
}

// GetWeChatImageKey returns the stored WeChat image AES key for wxid or ""
// when unset.
func (k *KeychainStore) GetWeChatImageKey(ctx context.Context, wxid string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	account := wechatImageKeyAccountName(wxid)
	if !validSecurityAccount(account) {
		return "", errors.New("secrets: wxid contains invalid control characters")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if entry, ok := k.cacheLookup(account); ok {
		if !entry.found {
			return "", nil
		}
		return entry.value, nil
	}
	raw, found, err := k.find(ctx, account)
	if err != nil {
		return "", err
	}
	if !found {
		k.cacheStore(account, "", false, keychainNegativeTTL)
		return "", nil
	}
	k.cacheStore(account, raw, true, keychainPositiveTTL)
	return raw, nil
}

// SetWeChatImageKey stores the WeChat image AES key for wxid in Keychain
// (secret delivered over `security -i` stdin only).
func (k *KeychainStore) SetWeChatImageKey(ctx context.Context, wxid, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	account := wechatImageKeyAccountName(wxid)
	if !validSecurityAccount(account) {
		return errors.New("secrets: wxid contains invalid control characters")
	}
	if key == "" {
		return errors.New("secrets: image key must not be empty")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.set(ctx, account, key); err != nil {
		k.cacheInvalidate(account)
		return err
	}
	k.cacheStore(account, key, true, keychainPositiveTTL)
	return nil
}

// DeleteWeChatImageKey removes the WeChat image AES key for wxid.
func (k *KeychainStore) DeleteWeChatImageKey(ctx context.Context, wxid string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	account := wechatImageKeyAccountName(wxid)
	if !validSecurityAccount(account) {
		return errors.New("secrets: wxid contains invalid control characters")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.delete(ctx, account); err != nil {
		k.cacheInvalidate(account)
		return err
	}
	k.cacheStore(account, "", false, keychainNegativeTTL)
	return nil
}

// GetLLMAPIKey returns the stored LLM API key or "" when unset.
func (k *KeychainStore) GetLLMAPIKey(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if entry, ok := k.cacheLookup(llmKeyAccount); ok {
		if !entry.found {
			return "", nil
		}
		return entry.value, nil
	}
	raw, found, err := k.find(ctx, llmKeyAccount)
	if err != nil {
		return "", err
	}
	if !found {
		k.cacheStore(llmKeyAccount, "", false, keychainNegativeTTL)
		return "", nil
	}
	val := strings.TrimSpace(raw)
	k.cacheStore(llmKeyAccount, val, true, keychainPositiveTTL)
	return val, nil
}

// SaveLLMAPIKey stores the API key, or deletes the Keychain item when empty.
func (k *KeychainStore) SaveLLMAPIKey(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	key = strings.TrimSpace(key)
	if key == "" {
		if err := k.delete(ctx, llmKeyAccount); err != nil {
			k.cacheInvalidate(llmKeyAccount)
			return err
		}
		k.cacheStore(llmKeyAccount, "", false, keychainNegativeTTL)
		return nil
	}
	if err := k.set(ctx, llmKeyAccount, key); err != nil {
		k.cacheInvalidate(llmKeyAccount)
		return err
	}
	k.cacheStore(llmKeyAccount, key, true, keychainPositiveTTL)
	return nil
}

// MaskKey redacts a secret.
func (k *KeychainStore) MaskKey(key string) string { return MaskKey(key) }
