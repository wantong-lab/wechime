package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestNormalizeImportKey(t *testing.T) {
	key := strings.Repeat("ab", 32)
	cases := []struct {
		in   string
		want string
	}{
		{key, key},
		{strings.ToUpper(key), key},
		{"0x" + key, key},
		{"  '" + key + "'  ", key},
		{key + strings.Repeat("cd", 16), key}, // 96-hex input truncated to raw 32-byte prefix
	}
	for _, tc := range cases {
		got, err := normalizeImportKey(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("normalizeImportKey(%q) = %q, %v", tc.in, got, err)
		}
	}
	for _, bad := range []string{"", "abc", strings.Repeat("zz", 32)} {
		if _, err := normalizeImportKey(bad); err == nil {
			t.Fatalf("normalizeImportKey(%q) expected error", bad)
		}
	}
}

func captureOutput(t *testing.T, fn func() int) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	defer func() {
		os.Stdout, os.Stderr = oldOut, oldErr
		_ = rOut.Close()
		_ = rErr.Close()
	}()
	code := fn()
	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, _ := io.ReadAll(rOut)
	errOut, _ := io.ReadAll(rErr)
	return code, string(out), string(errOut)
}

func TestKeyHelperCLIMasksSecrets(t *testing.T) {
	acc, err := testutil.BuildSyntheticAccount(t.TempDir(), testutil.SyntheticAccountOptions{
		Wxid:     "wxid_cmd_test",
		Contacts: []testutil.Contact{{Username: "wxid_friend_cmd", Remark: "朋友"}},
		Sessions: []testutil.SessionRow{{Username: "wxid_friend_cmd", LastTimestamp: 200}},
		Messages: []testutil.MessageRow{{Talker: "wxid_friend_cmd", Seq: 1, Time: 100, Content: "明天交报告"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp("", "wxcmd-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	secretFile := filepath.Join(home, "secrets.json")
	t.Setenv("WX_TODO_HOME", home)
	t.Setenv("WX_TODO_SECRET_BACKEND", "file")
	t.Setenv("WX_TODO_SECRET_FILE", secretFile)

	contactKey := acc.Keys["contact/contact.db"]
	code, stdout, stderr := captureOutput(t, func() int {
		return run([]string{"import", "--key", contactKey, "--wxid", acc.Wxid, "--wechat-root", acc.Root, "--json"})
	})
	if code != 0 {
		t.Fatalf("import exit=%d stderr=%s", code, stderr)
	}
	if strings.Contains(stdout, contactKey) || strings.Contains(stderr, contactKey) {
		t.Fatalf("import output leaked raw key")
	}
	var imported struct {
		OK     bool     `json:"ok"`
		Saved  []string `json:"saved"`
		Masked string   `json:"masked"`
	}
	if err := json.Unmarshal([]byte(stdout), &imported); err != nil || !imported.OK || len(imported.Saved) != 1 || imported.Masked == "" {
		t.Fatalf("import json: %s %v", stdout, err)
	}
	if fi, err := os.Stat(secretFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode: %v %v", fi, err)
	}

	// status output masks keys.
	code, stdout, stderr = captureOutput(t, func() int {
		return run([]string{"status", "--wxid", acc.Wxid, "--wechat-root", acc.Root, "--json"})
	})
	if code != 0 {
		t.Fatalf("status exit=%d stderr=%s", code, stderr)
	}
	if strings.Contains(stdout, contactKey) || !strings.Contains(stdout, "****") {
		t.Fatalf("status output masking failed")
	}

	// import-legacy verifies & saves all core keys without echoing them.
	legacy := map[string]any{
		acc.Wxid: map[string]any{
			"keys": map[string]any{
				"contact/contact.db":   map[string]any{"key_hex": acc.Keys["contact/contact.db"]},
				"session/session.db":   map[string]any{"key_hex": acc.Keys["session/session.db"]},
				"message/message_4.db": map[string]any{"key_hex": acc.Keys["message/message_4.db"]},
				"message/media_0.db":   map[string]any{"key_hex": strings.Repeat("11", 32)},
			},
		},
	}
	legacyRaw, _ := json.Marshal(legacy)
	legacyPath := filepath.Join(home, "legacy.json")
	if err := os.WriteFile(legacyPath, legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = captureOutput(t, func() int {
		return run([]string{"import-legacy", "--path", legacyPath, "--wechat-root", acc.Root, "--json"})
	})
	if code != 0 {
		t.Fatalf("import-legacy exit=%d stderr=%s", code, stderr)
	}
	if strings.Contains(stdout, acc.Keys["session/session.db"]) || strings.Contains(stdout, acc.Keys["message/message_4.db"]) {
		t.Fatalf("import-legacy output leaked key")
	}
	if !strings.Contains(stdout, `"imported": 3`) {
		t.Fatalf("import-legacy count wrong: %s", stdout)
	}

	// scan without root must fail cleanly without leaking keys.
	if os.Geteuid() != 0 {
		code, stdout, stderr = captureOutput(t, func() int {
			return run([]string{"scan", "--wechat-root", acc.Root})
		})
		if code == 0 {
			t.Fatal("scan should fail without root")
		}
		if strings.Contains(stdout, contactKey) || strings.Contains(stderr, contactKey) || !strings.Contains(stderr, "root") {
			t.Fatalf("scan output wrong")
		}
		// scan-image-key shares the same root guard and must not echo key material.
		code, stdout, stderr = captureOutput(t, func() int {
			return run([]string{"scan-image-key", "--wechat-root", acc.Root})
		})
		if code == 0 {
			t.Fatal("scan-image-key should fail without root")
		}
		if !strings.Contains(stderr, "root") {
			t.Fatalf("scan-image-key stderr missing root hint: %q", stderr)
		}
		for _, k := range acc.Keys {
			if strings.Contains(stdout, k) || strings.Contains(stderr, k) {
				t.Fatalf("scan-image-key output leaked database key")
			}
		}
	}
}

func TestImageKeyStoreString(t *testing.T) {
	printable := []byte("0123456789abcdef")
	if got := imageKeyStoreString(printable); got != string(printable) {
		t.Fatalf("printable key store = %q", got)
	}
	raw := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f}
	got := imageKeyStoreString(raw)
	if len(got) != 32 {
		t.Fatalf("non-printable key store len = %d, want 32 hex chars", len(got))
	}
	for _, k := range []byte{0x00, 0x01, 0x0f} {
		if strings.IndexByte(got, k) >= 0 {
			t.Fatalf("non-printable key store leaked raw byte %d", k)
		}
	}
}

func TestMaskImageKeyCLI(t *testing.T) {
	key := "0c1234567890ab91"
	got := maskImageKeyCLI(key)
	if got != "0c****91" {
		t.Fatalf("maskImageKeyCLI(16-char) = %q, want %q", got, "0c****91")
	}
	if len(got) != 8 || strings.Contains(got, key) || strings.Contains(got, key[2:len(key)-2]) {
		t.Fatalf("mask leaked key material: %q", got)
	}
	for _, tc := range []struct{ in, want string }{
		{"", "****"},
		{"short", "****"},
		{"abcdefg", "****"},
		{"abcdefgh", "ab****gh"},
		{"  ab123456  ", "ab****56"},
		{"ab\x00cdefgh", "****"},
	} {
		if got := maskImageKeyCLI(tc.in); got != tc.want {
			t.Fatalf("maskImageKeyCLI(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
