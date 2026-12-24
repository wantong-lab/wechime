package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/testutil"
)

func TestMaskKey(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"short", "****"},
		{"token12345", "****"},
		{"abcdefghijklmno", "****"},
		{"sk-1234567890abcdef", "sk-****cdef"},
		{"sk-test-1234", "sk-****1234"},
		{"abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890", "abcd****7890"},
	}
	for _, tc := range cases {
		got := MaskKey(tc.in)
		if got != tc.want {
			t.Errorf("MaskKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if tc.in != "" && len(tc.in) > 8 && strings.Contains(got, tc.in) {
			t.Errorf("mask leaked full key for %q", tc.in)
		}
	}
}

func testKey(seed string) string {
	s := strings.Repeat(seed, 64)
	return s[:64]
}

func TestMemoryStoreValidateAndMerge(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryStore()
	k1 := testKey("ab")
	k2 := testKey("cd")
	if err := m.SaveWeChatKeys(ctx, "wxid_demo", map[string]string{
		"contact/contact.db":     k1,
		"message/media_0.db":     k2,
		"message/message_fts.db": k2,
		"session/session.db":     strings.ToUpper(k2),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := m.GetWeChatKeys(ctx, "wxid_demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["contact/contact.db"] != k1 || got["session/session.db"] != k2 {
		t.Fatalf("unexpected keys: %v", got)
	}
	if err := m.SaveWeChatKeys(ctx, "wxid_demo", map[string]string{"message/message_4.db": k1}); err != nil {
		t.Fatal(err)
	}
	got, _ = m.GetWeChatKeys(ctx, "wxid_demo")
	if len(got) != 3 {
		t.Fatalf("merge failed: %v", got)
	}
	// Returned map is a copy.
	got["contact/contact.db"] = "tampered"
	again, _ := m.GetWeChatKeys(ctx, "wxid_demo")
	if again["contact/contact.db"] != k1 {
		t.Fatal("GetWeChatKeys leaked internal map")
	}
	bad := strings.Repeat("zz", 32)
	if err := m.SaveWeChatKeys(ctx, "wxid_demo", map[string]string{"contact/contact.db": bad}); err == nil {
		t.Fatal("expected invalid key error")
	} else if strings.Contains(err.Error(), bad) {
		t.Fatalf("error leaked invalid key: %v", err)
	}
	if err := m.SaveLLMAPIKey(ctx, "sk-secret-123456"); err != nil {
		t.Fatal(err)
	}
	k, _ := m.GetLLMAPIKey(ctx)
	if k != "sk-secret-123456" {
		t.Fatalf("llm key = %q", k)
	}
}

func TestFileStorePermissionsAndConcurrency(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "secrets.json")
	fs, err := NewFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	k1 := testKey("12")
	if err := fs.SaveWeChatKeys(ctx, "wxid_file", map[string]string{"contact/contact.db": k1}); err != nil {
		t.Fatal(err)
	}
	if err := fs.SaveLLMAPIKey(ctx, "sk-file-key-9999"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o", fi.Mode().Perm())
	}
	got, _ := fs.GetWeChatKeys(ctx, "wxid_file")
	if got["contact/contact.db"] != k1 {
		t.Fatalf("stored key mismatch: %v", got)
	}
	// Reload from disk.
	fs2, _ := NewFileStore(path)
	llm, _ := fs2.GetLLMAPIKey(ctx)
	if llm != "sk-file-key-9999" {
		t.Fatalf("llm key mismatch: %q", llm)
	}
	if err := fs2.SaveLLMAPIKey(ctx, ""); err != nil {
		t.Fatal(err)
	}
	llm, _ = fs2.GetLLMAPIKey(ctx)
	if llm != "" {
		t.Fatalf("clear llm key failed: %q", llm)
	}
	// A pre-existing world-readable secrets file is tightened to 0600 on read.
	if err := os.WriteFile(path, []byte(`{"llm_api_key":"sk-legacy-file-1234"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	llm, err = fs.GetLLMAPIKey(ctx)
	if err != nil || llm != "sk-legacy-file-1234" {
		t.Fatalf("read loose-permission file: %q %v", llm, err)
	}
	fi, _ = os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("loose file not tightened: %o", fi.Mode().Perm())
	}
	// Symlink secret files are refused.
	linkPath := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(path, linkPath); err != nil {
		t.Fatal(err)
	}
	fsLink, _ := NewFileStore(linkPath)
	if _, err := fsLink.GetLLMAPIKey(ctx); err == nil {
		t.Fatal("expected symlink secret file rejection")
	}
}

type fakeRunner struct {
	items                 map[string]string // account -> stored value (as sent to security)
	failAdd               bool
	lastSetArgs           []string
	lastSetStdin          []byte
	lastSetInvocationArgs []string
	seenArgs              [][]string
	seenStdin             [][]byte
}

func parseSecurityLine(line string) ([]string, error) {
	var fields []string
	var cur strings.Builder
	inToken := false
	inQuote := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inQuote {
			if ch == '\\' {
				if i+1 < len(line) && (line[i+1] == '"' || line[i+1] == '\\') {
					i++
					cur.WriteByte(line[i])
					continue
				}
				cur.WriteByte(ch)
				continue
			}
			if ch == '"' {
				inQuote = false
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		switch ch {
		case ' ', '\t':
			if inToken {
				fields = append(fields, cur.String())
				cur.Reset()
				inToken = false
			}
		case '"':
			inToken = true
			inQuote = true
		default:
			inToken = true
			cur.WriteByte(ch)
		}
	}
	if inQuote {
		return nil, os.ErrInvalid
	}
	if inToken {
		fields = append(fields, cur.String())
	}
	return fields, nil
}

func (f *fakeRunner) Run(ctx context.Context, name string, stdin []byte, args ...string) cliResult {
	if name != "security" {
		return cliResult{exitCode: 1, err: os.ErrInvalid}
	}
	f.seenArgs = append(f.seenArgs, append([]string(nil), args...))
	f.seenStdin = append(f.seenStdin, append([]byte(nil), stdin...))
	if len(args) == 1 && args[0] == "-i" {
		f.lastSetInvocationArgs = append([]string(nil), args...)
		f.lastSetStdin = append([]byte(nil), stdin...)
		lines := strings.Split(string(stdin), "\n")
		for _, line := range lines {
			if strings.TrimSpace(line) == "" {
				continue
			}
			fields, err := parseSecurityLine(line)
			if err != nil || len(fields) < 1 {
				return cliResult{exitCode: 2, err: os.ErrInvalid}
			}
			args = fields
			break
		}
	}
	if len(args) < 1 {
		return cliResult{exitCode: 1, err: os.ErrInvalid}
	}
	switch args[0] {
	case "find-generic-password":
		if len(args) < 6 || args[3] != "-a" {
			return cliResult{exitCode: 2, err: os.ErrInvalid}
		}
		account := args[4]
		if v, ok := f.items[account]; ok {
			return cliResult{stdout: []byte(v + "\n"), exitCode: 0}
		}
		return cliResult{exitCode: 44, err: os.ErrNotExist}
	case "add-generic-password":
		f.lastSetArgs = append([]string(nil), args...)
		if f.failAdd {
			return cliResult{exitCode: 1, err: os.ErrPermission}
		}
		account, val := "", ""
		for i := 0; i+1 < len(args); i++ {
			switch args[i] {
			case "-a":
				account = args[i+1]
			case "-w":
				val = args[i+1]
			}
		}
		if account == "" {
			return cliResult{exitCode: 2, err: os.ErrInvalid}
		}
		if f.items == nil {
			f.items = map[string]string{}
		}
		f.items[account] = val
		return cliResult{exitCode: 0}
	case "delete-generic-password":
		account := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-a" {
				account = args[i+1]
			}
		}
		if account == "" {
			return cliResult{exitCode: 2, err: os.ErrInvalid}
		}
		if _, ok := f.items[account]; !ok {
			return cliResult{exitCode: 44, err: os.ErrNotExist}
		}
		delete(f.items, account)
		return cliResult{exitCode: 0}
	}
	return cliResult{exitCode: 2, err: os.ErrInvalid}
}

func TestKeychainStoreWithFakeRunner(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	kc := newKeychainStoreWithRunner(runner)
	k1 := testKey("ef")
	if err := kc.SaveWeChatKeys(ctx, "wxid_kc", map[string]string{"contact/contact.db": k1}); err != nil {
		t.Fatal(err)
	}
	got, err := kc.GetWeChatKeys(ctx, "wxid_kc")
	if err != nil || got["contact/contact.db"] != k1 {
		t.Fatalf("get: %v %v", got, err)
	}
	assertSecretOnlyOnStdin(t, runner, "contact/contact.db", k1)
	k2 := testKey("aa")
	if err := kc.SaveWeChatKeys(ctx, "wxid_kc", map[string]string{"session/session.db": k2}); err != nil {
		t.Fatal(err)
	}
	got, _ = kc.GetWeChatKeys(ctx, "wxid_kc")
	if len(got) != 2 || got["contact/contact.db"] != k1 {
		t.Fatalf("keychain merge failed: %v", got)
	}
	if err := kc.SaveLLMAPIKey(ctx, "sk-kc-secret-1234"); err != nil {
		t.Fatal(err)
	}
	llm, err := kc.GetLLMAPIKey(ctx)
	if err != nil || llm != "sk-kc-secret-1234" {
		t.Fatalf("llm: %q %v", llm, err)
	}
	assertSecretOnlyOnStdin(t, runner, "sk-kc-secret-1234", "sk-kc-secret-1234")
	if err := kc.SaveLLMAPIKey(ctx, ""); err != nil {
		t.Fatal(err)
	}
	llm, _ = kc.GetLLMAPIKey(ctx)
	if llm != "" {
		t.Fatalf("delete failed: %q", llm)
	}
	// Errors must not leak secret material.
	runner.failAdd = true
	secret := "sk-super-secret-value-9999"
	err = kc.SaveLLMAPIKey(ctx, secret)
	if err == nil {
		t.Fatal("expected add error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("keychain error leaked secret: %v", err)
	}
	// Missing key is not an error.
	runner2 := &fakeRunner{}
	kc2 := newKeychainStoreWithRunner(runner2)
	keys, err := kc2.GetWeChatKeys(ctx, "missing")
	if err != nil || len(keys) != 0 {
		t.Fatalf("missing keys: %v %v", keys, err)
	}
}

func assertSecretOnlyOnStdin(t *testing.T, runner *fakeRunner, label, secret string) {
	t.Helper()
	if len(runner.seenArgs) == 0 || len(runner.lastSetStdin) == 0 {
		t.Fatalf("%s: expected security invocation", label)
	}
	for _, call := range runner.seenArgs {
		for _, arg := range call {
			if strings.Contains(arg, secret) {
				t.Fatalf("%s: secret leaked into security argv %q", label, arg)
			}
		}
	}
	if len(runner.lastSetStdin) == 0 {
		t.Fatalf("%s: secret not delivered via stdin", label)
	}
	if len(runner.lastSetInvocationArgs) != 1 || runner.lastSetInvocationArgs[0] != "-i" {
		t.Fatalf("%s: expected interactive security invocation, got args %q", label, runner.lastSetInvocationArgs)
	}
}

func TestKeychainSpecialValueRoundTripAndNoArgvLeak(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		value      string
		rawInStdin bool
	}{
		{"json-quotes", `sk-"quoted"-value-1234`, false},
		{"backslash", `sk-back\\slash\\value-5678`, false},
		{"shell-metachars", "sk-$HOME`id`'single'\"double\"-9999", false},
		{"json-object", `{"api_key":"sk-abc\\\"def","note":"x"}`, false},
		{"embedded-newline", "sk-line1\nline2\r\n\tline4", false},
		{"control-char", "sk-abc\x01\x02\x7fdef", false},
		{"invalid-utf8", string([]byte{'s', 'k', '-', 0xff, 0xfe, 'a', 'b'}), false},
		{"encoded-prefix", encodedSecretPrefix + "deadbeef", false},
		{"plain-key", "sk-plain-key-12345678", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{}
			kc := newKeychainStoreWithRunner(runner)
			if err := kc.SaveLLMAPIKey(ctx, tc.value); err != nil {
				t.Fatalf("save: %v", err)
			}
			assertSecretOnlyOnStdin(t, runner, tc.name, tc.value)
			if tc.rawInStdin && !bytes.Contains(runner.lastSetStdin, []byte(tc.value)) {
				t.Fatalf("plain secret should be sent verbatim on stdin")
			}
			if !tc.rawInStdin && bytes.Contains(runner.lastSetStdin, []byte(tc.value)) {
				t.Fatalf("value requiring encoding appeared raw on stdin")
			}
			got, err := kc.GetLLMAPIKey(ctx)
			if err != nil || got != tc.value {
				t.Fatalf("roundtrip = %q, %v; want %q", got, err, tc.value)
			}
		})
	}
}

func TestKeychainWeChatKeysJSONRoundTrip(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	kc := newKeychainStoreWithRunner(runner)
	k1 := testKey("a1")
	k2 := testKey("b2")
	keys := map[string]string{
		"contact/contact.db":   k1,
		"message/message_4.db": k2,
	}
	if err := kc.SaveWeChatKeys(ctx, "wxid_json", keys); err != nil {
		t.Fatal(err)
	}
	// The JSON map contains quoted keys/values; quoting must keep one valid
	// security -i command line while never exposing keys in argv.
	for _, call := range runner.seenArgs {
		for _, arg := range call {
			if strings.Contains(arg, k1) || strings.Contains(arg, k2) {
				t.Fatalf("wechat key leaked into argv: %q", arg)
			}
		}
	}
	if !bytes.Contains(runner.lastSetStdin, []byte(`\"contact/contact.db\"`)) {
		t.Fatalf("expected escaped JSON quoting on stdin")
	}
	got, err := kc.GetWeChatKeys(ctx, "wxid_json")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["contact/contact.db"] != k1 || got["message/message_4.db"] != k2 {
		t.Fatalf("roundtrip mismatch: %v", got)
	}
}

func TestKeychainRealSecurityInteractive(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS security CLI integration")
	}
	if _, err := os.Stat("/usr/bin/security"); err != nil {
		t.Skip("security CLI unavailable")
	}
	dir := t.TempDir()
	keychain := filepath.Join(dir, "wx-todo-test.keychain-db")
	password := "wxtodo-test-pass"
	if out, err := exec.Command("/usr/bin/security", "create-keychain", "-p", password, keychain).CombinedOutput(); err != nil {
		t.Fatalf("create-keychain: %v (%s)", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("/usr/bin/security", "delete-keychain", keychain).Run()
		_ = os.Remove(keychain)
	})
	if out, err := exec.Command("/usr/bin/security", "unlock-keychain", "-p", password, keychain).CombinedOutput(); err != nil {
		t.Fatalf("unlock-keychain: %v (%s)", err, out)
	}
	ctx := context.Background()
	kc := &KeychainStore{
		service:      "wx-todo-studio-test-" + strings.Repeat("s", 8),
		runner:       execRunner{},
		keychainPath: keychain,
	}
	values := []string{
		`sk-"quoted"-value-1234`,
		`sk-back\slash\value-5678`,
		"sk-$HOME`id`'single'\"double\"-9999",
		`{"api_key":"sk-abc\\\"def","note":"x"}`,
		"sk-line1\nline2\r\n\tline4",
		"sk-abc\x01\x02\x7fdef",
		string([]byte{'s', 'k', '-', 0xff, 0xfe, 'a', 'b'}),
		encodedSecretPrefix + "deadbeef",
		"sk-plain-key-12345678",
	}
	for i, value := range values {
		if err := kc.SaveLLMAPIKey(ctx, value); err != nil {
			t.Fatalf("case %d save: %v", i, err)
		}
		got, err := kc.GetLLMAPIKey(ctx)
		if err != nil || got != value {
			t.Fatalf("case %d roundtrip mismatch (err=%v)", i, err)
		}
	}
	k1 := testKey("c3")
	k2 := testKey("d4")
	if err := kc.SaveWeChatKeys(ctx, "wxid_real_kc", map[string]string{
		"contact/contact.db": k1, "message/message_4.db": k2,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := kc.GetWeChatKeys(ctx, "wxid_real_kc")
	if err != nil || got["contact/contact.db"] != k1 || got["message/message_4.db"] != k2 {
		t.Fatalf("wechat keys roundtrip failed: %v", err)
	}
	if err := kc.SaveLLMAPIKey(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if v, err := kc.GetLLMAPIKey(ctx); err != nil || v != "" {
		t.Fatalf("clear failed: %q %v", v, err)
	}
}

func TestKeychainRejectsControlCharactersInInteractiveAccount(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{}
	kc := newKeychainStoreWithRunner(runner)
	bad := "wechat-keys:wxid\nadd-generic-password -s evil"
	if err := kc.set(ctx, bad, "secret-value"); err == nil {
		t.Fatal("expected invalid account error")
	}
	if err := kc.delete(ctx, bad); err == nil {
		t.Fatal("expected invalid account delete error")
	}
	if len(runner.seenArgs) != 0 {
		t.Fatalf("invalid account should not invoke security, got %v", runner.seenArgs)
	}
}

func TestImportLegacyKeysFile(t *testing.T) {
	ctx := context.Background()
	acc, err := testutil.BuildSyntheticAccount(t.TempDir(), testutil.SyntheticAccountOptions{
		Wxid:     "wxid_legacy_acct",
		Contacts: []testutil.Contact{{Username: "wxid_a"}},
		Sessions: []testutil.SessionRow{{Username: "wxid_a", LastTimestamp: 100}},
		Messages: []testutil.MessageRow{{Talker: "wxid_a", Seq: 1, Time: 100, Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Legacy JSON format with per-DB keys including non-core entries.
	legacy := map[string]any{
		acc.Wxid: map[string]any{
			"key_hex": acc.Keys["contact/contact.db"],
			"keys": map[string]any{
				"contact/contact.db":   map[string]any{"key_hex": acc.Keys["contact/contact.db"]},
				"session/session.db":   map[string]any{"key_hex": acc.Keys["session/session.db"]},
				"message/message_4.db": map[string]any{"key_hex": acc.Keys["message/message_4.db"]},
				"message/media_0.db":   map[string]any{"key_hex": testKey("11")},
			},
		},
	}
	path := filepath.Join(t.TempDir(), "macos_wechat_keys.json")
	raw, _ := json.MarshalIndent(legacy, "", "  ")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	res, err := ImportLegacyKeysFile(ctx, path, store, WithWeChatRoot(acc.Root))
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Imported != 3 || res.Rejected != 0 || res.Missing != 0 {
		t.Fatalf("unexpected import result: %+v", res)
	}
	stored, _ := store.GetWeChatKeys(ctx, acc.Wxid)
	if len(stored) != 3 {
		t.Fatalf("stored keys = %d: %v", len(stored), stored)
	}
	resJSON, _ := json.Marshal(res)
	for _, k := range acc.Keys {
		if strings.Contains(string(resJSON), k) {
			t.Fatalf("import result leaked raw key: %s", resJSON)
		}
	}

	// Invalid key for one DB is rejected (not stored), valid ones accepted.
	badKey := strings.Repeat("ff", 32)
	legacyBad := map[string]any{
		acc.Wxid: map[string]any{
			"keys": map[string]any{
				"contact/contact.db":   map[string]any{"key_hex": acc.Keys["contact/contact.db"]},
				"session/session.db":   map[string]any{"key_hex": badKey},
				"message/message_9.db": map[string]any{"key_hex": testKey("22")},
			},
		},
	}
	raw2, _ := json.Marshal(legacyBad)
	path2 := filepath.Join(t.TempDir(), "legacy2.json")
	_ = os.WriteFile(path2, raw2, 0o600)
	store2 := NewMemoryStore()
	res2, err := ImportLegacyKeysFile(ctx, path2, store2, WithWeChatRoot(acc.Root))
	if err != nil {
		t.Fatal(err)
	}
	if res2.Imported != 1 || res2.Rejected != 1 || res2.Missing != 1 {
		t.Fatalf("partial import result: %+v", res2)
	}
	stored2, _ := store2.GetWeChatKeys(ctx, acc.Wxid)
	if len(stored2) != 1 || stored2["contact/contact.db"] != acc.Keys["contact/contact.db"] {
		t.Fatalf("partial stored: %v", stored2)
	}

	// Legacy single-key format: top-level key_hex verified against all core DBs.
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	singleRoot := t.TempDir()
	acc2, err := testutil.BuildSyntheticAccount(singleRoot, testutil.SyntheticAccountOptions{
		Wxid:     "wxid_legacy_single",
		KeyHex:   testKey("5a"),
		Contacts: []testutil.Contact{{Username: "wxid_b"}},
		Sessions: []testutil.SessionRow{{Username: "wxid_b", LastTimestamp: 120}},
		Messages: []testutil.MessageRow{{Talker: "wxid_b", Seq: 1, Time: 120, Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	single := map[string]any{acc2.Wxid: map[string]any{"key_hex": acc2.Keys["contact/contact.db"]}}
	raw3, _ := json.Marshal(single)
	path3 := filepath.Join(t.TempDir(), "legacy3.json")
	_ = os.WriteFile(path3, raw3, 0o600)
	store3 := NewMemoryStore()
	res3, err := ImportLegacyKeysFile(ctx, path3, store3, WithWeChatRoot(singleRoot))
	if err != nil {
		t.Fatal(err)
	}
	if res3.Imported != 3 {
		t.Fatalf("single key import = %+v", res3)
	}

	// Missing / malformed files.
	if _, err := ImportLegacyKeysFile(ctx, filepath.Join(t.TempDir(), "nope.json"), NewMemoryStore()); err == nil {
		t.Fatal("expected missing file error")
	}
	badPath := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badPath, []byte("{not-json"), 0o600)
	if _, err := ImportLegacyKeysFile(ctx, badPath, NewMemoryStore()); err == nil {
		t.Fatal("expected malformed JSON error")
	}
}
