package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FileStore is an explicitly configured 0600 JSON file fallback for headless
// CI or tests. It is NOT the default store: core-daemon uses KeychainStore.
type FileStore struct {
	mu   sync.RWMutex
	path string
}

type fileSecretDoc struct {
	WeChat      map[string]map[string]string `json:"wechat,omitempty"`
	WeChatImage map[string]string            `json:"wechat_image,omitempty"`
	LLM         string                       `json:"llm_api_key,omitempty"`
}

// NewFileStore creates a file-backed secret store rooted at path.
func NewFileStore(path string) (*FileStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("secrets: file store path must not be empty")
	}
	return &FileStore{path: path}, nil
}

func (f *FileStore) loadLocked() (fileSecretDoc, error) {
	var doc fileSecretDoc
	fi, statErr := os.Lstat(f.path)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return doc, nil
		}
		return doc, fmt.Errorf("secrets: stat file store: %w", statErr)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return doc, errors.New("secrets: file store must be a regular file")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(f.path, 0o600); err != nil {
			return doc, errors.New("secrets: file store has insecure permissions")
		}
	}
	raw, err := os.ReadFile(f.path)
	if err != nil {
		return doc, fmt.Errorf("secrets: read file store: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, errors.New("secrets: file store is corrupted")
	}
	if doc.WeChat == nil {
		doc.WeChat = map[string]map[string]string{}
	}
	return doc, nil
}

func (f *FileStore) saveLocked(doc fileSecretDoc) error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("secrets: create file store dir: %w", err)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return errors.New("secrets: encode file store")
	}
	tmp, err := os.CreateTemp(dir, ".secrets-*.tmp")
	if err != nil {
		return fmt.Errorf("secrets: create temp file store: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("secrets: chmod temp file store: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("secrets: write temp file store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("secrets: sync temp file store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("secrets: close temp file store: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("secrets: chmod temp file store: %w", err)
	}
	if err := os.Rename(tmpName, f.path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("secrets: replace file store: %w", err)
	}
	_ = os.Chmod(f.path, 0o600)
	return nil
}

// GetWeChatKeys returns stored keys for wxid.
func (f *FileStore) GetWeChatKeys(ctx context.Context, wxid string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	doc, err := f.loadLocked()
	if err != nil {
		return nil, err
	}
	return cloneKeys(doc.WeChat[wxid]), nil
}

// SaveWeChatKeys validates and merges keys for wxid.
func (f *FileStore) SaveWeChatKeys(ctx context.Context, wxid string, keys map[string]string) error {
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
	f.mu.Lock()
	defer f.mu.Unlock()
	doc, err := f.loadLocked()
	if err != nil {
		return err
	}
	if doc.WeChat == nil {
		doc.WeChat = map[string]map[string]string{}
	}
	if doc.WeChat[wxid] == nil {
		doc.WeChat[wxid] = map[string]string{}
	}
	for k, v := range norm {
		doc.WeChat[wxid][k] = v
	}
	return f.saveLocked(doc)
}

// GetWeChatImageKey returns the stored image AES key for wxid or "" when unset.
func (f *FileStore) GetWeChatImageKey(ctx context.Context, wxid string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	doc, err := f.loadLocked()
	if err != nil {
		return "", err
	}
	stored, ok := doc.WeChatImage[wxid]
	if !ok || stored == "" {
		return "", nil
	}
	return decodeStoredSecret(stored), nil
}

// SetWeChatImageKey stores the image AES key for wxid (encoded safely for JSON).
func (f *FileStore) SetWeChatImageKey(ctx context.Context, wxid, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	if key == "" {
		return errors.New("secrets: image key must not be empty")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	doc, err := f.loadLocked()
	if err != nil {
		return err
	}
	if doc.WeChatImage == nil {
		doc.WeChatImage = map[string]string{}
	}
	doc.WeChatImage[wxid] = encodeStoredSecret(key)
	return f.saveLocked(doc)
}

// DeleteWeChatImageKey removes the stored image AES key for wxid.
func (f *FileStore) DeleteWeChatImageKey(ctx context.Context, wxid string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(wxid) == "" {
		return errors.New("secrets: wxid must not be empty")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	doc, err := f.loadLocked()
	if err != nil {
		return err
	}
	if _, ok := doc.WeChatImage[wxid]; !ok {
		return nil
	}
	delete(doc.WeChatImage, wxid)
	return f.saveLocked(doc)
}

// GetLLMAPIKey returns the stored LLM API key or "".
func (f *FileStore) GetLLMAPIKey(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	doc, err := f.loadLocked()
	if err != nil {
		return "", err
	}
	return doc.LLM, nil
}

// SaveLLMAPIKey stores or clears the LLM API key.
func (f *FileStore) SaveLLMAPIKey(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	doc, err := f.loadLocked()
	if err != nil {
		return err
	}
	doc.LLM = strings.TrimSpace(key)
	return f.saveLocked(doc)
}

// MaskKey redacts a secret.
func (f *FileStore) MaskKey(key string) string { return MaskKey(key) }
