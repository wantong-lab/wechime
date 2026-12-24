// Package secrets provides secret storage abstractions for WeChat database
// keys and LLM API keys. Production uses the macOS Keychain; tests and
// headless CI may explicitly select an in-memory or 0600 file store.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"wx-todo-studio/core/internal/wechat"
)

// ErrInvalidKeyFormat indicates a malformed WeChat key (never echoes the key).
var ErrInvalidKeyFormat = errors.New("secrets: invalid WeChat key format (expected 64 hex characters)")

// Store is the secret storage abstraction.
type Store interface {
	GetWeChatKeys(ctx context.Context, wxid string) (map[string]string, error)
	SaveWeChatKeys(ctx context.Context, wxid string, keys map[string]string) error
	GetWeChatImageKey(ctx context.Context, wxid string) (string, error)
	SetWeChatImageKey(ctx context.Context, wxid, key string) error
	DeleteWeChatImageKey(ctx context.Context, wxid string) error
	GetLLMAPIKey(ctx context.Context) (string, error)
	SaveLLMAPIKey(ctx context.Context, key string) error
	MaskKey(key string) string
}

// Mask is an alias for MaskKey.
func Mask(key string) string { return MaskKey(key) }

func printableASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// MaskKey returns a redacted preview that never reveals the full secret.
func MaskKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if strings.HasPrefix(k, "sk-") && len(k) > 7 {
		return "sk-****" + k[len(k)-4:]
	}
	if len(k) < 16 {
		return "****"
	}
	head, tail := k[:4], k[len(k)-4:]
	if !printableASCII(head) || !printableASCII(tail) {
		return "****"
	}
	return head + "****" + tail
}

func normalizeWeChatKeys(keys map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for rel, raw := range keys {
		r := strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
		for strings.HasPrefix(r, "./") {
			r = r[2:]
		}
		if r == "" || !wechat.IsCoreDB(r) {
			continue
		}
		norm, err := wechat.NormalizeKeyHex(raw)
		if err != nil {
			return nil, fmt.Errorf("%w for %s", ErrInvalidKeyFormat, r)
		}
		out[r] = norm
	}
	return out, nil
}

func cloneKeys(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// MemoryStore is a concurrency-safe in-memory secret store for tests.
type MemoryStore struct {
	mu     sync.RWMutex
	wechat map[string]map[string]string
	images map[string]string
	llm    string
}

// NewMemoryStore creates an empty in-memory secret store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{wechat: map[string]map[string]string{}, images: map[string]string{}}
}

// NewMemory is an alias for NewMemoryStore.
func NewMemory() *MemoryStore { return NewMemoryStore() }

// GetWeChatKeys returns a copy of stored keys for wxid.
func (m *MemoryStore) GetWeChatKeys(ctx context.Context, wxid string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneKeys(m.wechat[wxid]), nil
}

// SaveWeChatKeys validates and merges keys for wxid.
func (m *MemoryStore) SaveWeChatKeys(ctx context.Context, wxid string, keys map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	norm, err := normalizeWeChatKeys(keys)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	existing := m.wechat[wxid]
	if existing == nil {
		existing = map[string]string{}
	}
	for k, v := range norm {
		existing[k] = v
	}
	m.wechat[wxid] = existing
	return nil
}

// GetWeChatImageKey returns the stored image AES key for wxid or "" when unset.
func (m *MemoryStore) GetWeChatImageKey(ctx context.Context, wxid string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.images[wxid], nil
}

// SetWeChatImageKey stores the image AES key for wxid.
func (m *MemoryStore) SetWeChatImageKey(ctx context.Context, wxid, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	if key == "" {
		return errors.New("secrets: image key must not be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.images == nil {
		m.images = map[string]string{}
	}
	m.images[wxid] = key
	return nil
}

// DeleteWeChatImageKey removes the stored image AES key for wxid.
func (m *MemoryStore) DeleteWeChatImageKey(ctx context.Context, wxid string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.images, wxid)
	return nil
}

// GetLLMAPIKey returns the stored LLM API key or "" when unset.
func (m *MemoryStore) GetLLMAPIKey(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.llm, nil
}

// SaveLLMAPIKey stores the LLM API key; an empty key clears it.
func (m *MemoryStore) SaveLLMAPIKey(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.llm = strings.TrimSpace(key)
	return nil
}

// MaskKey redacts a secret.
func (m *MemoryStore) MaskKey(key string) string { return MaskKey(key) }

// SortedKeyNames returns sorted key relative paths (helper for tests/tools).
func SortedKeyNames(keys map[string]string) []string {
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
