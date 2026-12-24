package secrets

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryStoreImageKey(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryStore()
	if got, err := m.GetWeChatImageKey(ctx, "wxid_img"); err != nil || got != "" {
		t.Fatalf("absent image key = %q %v", got, err)
	}
	key := "0123456789abcdef"
	if err := m.SetWeChatImageKey(ctx, "wxid_img", key); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got, err := m.GetWeChatImageKey(ctx, "wxid_img"); err != nil || got != key {
		t.Fatalf("get = %q %v", got, err)
	}
	if err := m.DeleteWeChatImageKey(ctx, "wxid_img"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got, _ := m.GetWeChatImageKey(ctx, "wxid_img"); got != "" {
		t.Fatalf("after delete = %q", got)
	}
	if err := m.SetWeChatImageKey(ctx, "", key); err == nil {
		t.Fatal("expected empty wxid error")
	}
	if err := m.SetWeChatImageKey(ctx, "wxid_img", ""); err == nil {
		t.Fatal("expected empty key error")
	}
	if err := m.DeleteWeChatImageKey(ctx, ""); err == nil {
		t.Fatal("expected empty wxid delete error")
	}
}

func TestFileStoreImageKeyRoundTripAndPermissions(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "secrets.json")
	fs, err := NewFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	// Include binary bytes to prove JSON encoding preserves the key.
	binaryKey := string([]byte{0x00, 0xff, 0x10, 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 0x7f})
	if err := fs.SetWeChatImageKey(ctx, "wxid_bin", binaryKey); err != nil {
		t.Fatalf("set binary image key: %v", err)
	}
	asciiKey := "0123456789abcdef"
	if err := fs.SetWeChatImageKey(ctx, "wxid_ascii", asciiKey); err != nil {
		t.Fatalf("set ascii image key: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("image key file mode = %o", fi.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("secrets file JSON invalid: %v", err)
	}

	reloaded, err := NewFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reloaded.GetWeChatImageKey(ctx, "wxid_bin"); err != nil || got != binaryKey {
		t.Fatalf("binary image key roundtrip = %q %v", got, err)
	}
	if got, err := reloaded.GetWeChatImageKey(ctx, "wxid_ascii"); err != nil || got != asciiKey {
		t.Fatalf("ascii image key roundtrip = %q %v", got, err)
	}
	if err := reloaded.DeleteWeChatImageKey(ctx, "wxid_ascii"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got, _ := reloaded.GetWeChatImageKey(ctx, "wxid_ascii"); got != "" {
		t.Fatalf("deleted image key still present: %q", got)
	}
	// Deleting absent key is idempotent.
	if err := reloaded.DeleteWeChatImageKey(ctx, "wxid_missing"); err != nil {
		t.Fatalf("delete absent: %v", err)
	}
	if err := reloaded.SetWeChatImageKey(ctx, "wxid_bad", ""); err == nil {
		t.Fatal("expected empty key error")
	}
}

func TestKeychainImageKeyStdinOnlyAndDelete(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	kc := newKeychainStoreWithRunner(runner)
	if got, err := kc.GetWeChatImageKey(ctx, "wxid_kc"); err != nil || got != "" {
		t.Fatalf("absent image key = %q %v", got, err)
	}
	key := "ab12cd34ef56gh78"
	if err := kc.SetWeChatImageKey(ctx, "wxid_kc", key); err != nil {
		t.Fatalf("set image key: %v", err)
	}
	if _, ok := runner.items["wechat-image-key:wxid_kc"]; !ok {
		t.Fatalf("expected keychain account wechat-image-key:<wxid>, got %v", runner.items)
	}
	got, err := kc.GetWeChatImageKey(ctx, "wxid_kc")
	if err != nil || got != key {
		t.Fatalf("get image key = %q %v", got, err)
	}
	assertSecretOnlyOnStdin(t, runner, "image-key", key)
	if err := kc.DeleteWeChatImageKey(ctx, "wxid_kc"); err != nil {
		t.Fatalf("delete image key: %v", err)
	}
	if got, err := kc.GetWeChatImageKey(ctx, "wxid_kc"); err != nil || got != "" {
		t.Fatalf("image key after delete = %q %v", got, err)
	}
	if err := kc.SetWeChatImageKey(ctx, "wxid\x00bad", key); err == nil {
		t.Fatal("expected control-character wxid rejection")
	}
	if err := kc.SetWeChatImageKey(ctx, "wxid_kc", ""); err == nil {
		t.Fatal("expected empty image key rejection")
	}
	// Add failures must not echo the secret.
	runner.failAdd = true
	secret := "zzzz-secret-image-key-9999"
	err = kc.SetWeChatImageKey(ctx, "wxid_kc", secret)
	if err == nil {
		t.Fatal("expected add failure")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("keychain error leaked image key: %v", err)
	}
}
