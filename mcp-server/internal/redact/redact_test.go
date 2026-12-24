package redact

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestScrubPatterns(t *testing.T) {
	key64 := strings.Repeat("a1b2c3d4", 8)
	key32 := strings.Repeat("0f", 16)
	short31 := strings.Repeat("a", 31)
	ulid := "01J9Z6Y8V3QK4M5N6P7R8S9T0V"

	cases := []struct {
		name        string
		input       string
		mustNotHave []string
		mustHave    []string
	}{
		{
			name:        "64 hex",
			input:       "failed key=" + key64 + " rejected",
			mustNotHave: []string{key64},
			mustHave:    []string{"[REDACTED]", "failed key="},
		},
		{
			name:        "32 hex boundary",
			input:       "key " + key32,
			mustNotHave: []string{key32},
			mustHave:    []string{"[REDACTED]"},
		},
		{
			name:     "31 hex untouched",
			input:    "id " + short31,
			mustHave: []string{short31},
		},
		{
			name:        "0x prefix",
			input:       "0x" + key64,
			mustNotHave: []string{key64},
			mustHave:    []string{"[REDACTED]"},
		},
		{
			name:        "api key",
			input:       "Authorization sk-live-abcdef1234567890",
			mustNotHave: []string{"sk-live-abcdef1234567890"},
			mustHave:    []string{"sk-[REDACTED]"},
		},
		{
			name:     "ulid untouched",
			input:    "task " + ulid + " at /tmp/path with spaces",
			mustHave: []string{ulid, "/tmp/path with spaces"},
		},
		{
			name:     "masked preview untouched",
			input:    "a1b2****9f0e",
			mustHave: []string{"a1b2****9f0e"},
		},
		{
			name:        "bearer token",
			input:       "Authorization: Bearer abcdef1234567890",
			mustNotHave: []string{"abcdef1234567890"},
			mustHave:    []string{"Bearer [REDACTED]"},
		},
		{
			name:  "empty",
			input: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Scrub(tc.input)
			for _, bad := range tc.mustNotHave {
				if strings.Contains(got, bad) {
					t.Fatalf("Scrub(%q) = %q still contains %q", tc.input, got, bad)
				}
			}
			for _, want := range tc.mustHave {
				if !strings.Contains(got, want) {
					t.Fatalf("Scrub(%q) = %q missing %q", tc.input, got, want)
				}
			}
		})
	}
}

func TestWechatStatusRedactsSecretsAndPreservesMetadata(t *testing.T) {
	keyA := strings.Repeat("11aa22bb", 8)
	keyB := strings.Repeat("33cc44dd", 8)
	keyC := strings.Repeat("55ee66ff", 8)
	keyD := strings.Repeat("77aa88bb", 8)
	keyE := strings.Repeat("99cc00dd", 8)

	input := map[string]any{
		"ready":              true,
		"account_id":         "wxid_test123",
		"decrypted_db_count": 3,
		"key_count":          3,
		"key_set":            true,
		"key_masked":         "a1b2****9f0e",
		"key_preview":        "a1b2****9f0e",
		"api_key_set":        true,
		"api_key_masked":     "sk-****1234",
		"key_hex":            keyA,
		"raw_key":            keyA,
		"api_key":            "sk-live-supersecretvalue",
		"password":           "hunter2",
		"token":              "short-token",
		"secret":             "s3cr3t",
		"apiKey":             "sk-live-camelsecret",
		"apiKeyMasked":       "sk-****9999",
		"keys": map[string]any{
			"contact/contact.db": map[string]any{
				"key_hex":     keyB,
				"key_masked":  "bbbb****bbbb",
				"key_present": true,
				"key_count":   1,
			},
			"message/message_4.db": map[string]any{
				"key": keyC,
			},
		},
		"key_list": []any{keyC, "opaque-short-secret"},
		"databases": []any{
			map[string]any{
				"path":      "session/session.db",
				"key_hex":   keyD,
				"key_count": 1,
			},
			"rawarrayvalue",
		},
		"last_sync": map[string]any{
			"run_id": "run-1",
			"status": "ok",
		},
		"note": "leaked " + keyE + " and sk-live-insidetext123",
	}

	original, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}

	redacted := WechatStatus(input)
	out, err := json.Marshal(redacted)
	if err != nil {
		t.Fatalf("marshal redacted: %v", err)
	}
	outText := string(out)

	for _, raw := range []string{keyA, keyB, keyC, keyD, keyE, "sk-live-supersecretvalue", "sk-live-camelsecret", "sk-live-insidetext123", "hunter2", "short-token", "s3cr3t"} {
		if strings.Contains(outText, raw) {
			t.Fatalf("redacted payload still contains secret %q: %s", raw, outText)
		}
	}
	if !strings.Contains(outText, "[REDACTED]") {
		t.Fatalf("redacted payload missing [REDACTED]: %s", outText)
	}

	obj, ok := redacted.(map[string]any)
	if !ok {
		t.Fatalf("redacted result is not a map: %T", redacted)
	}
	if obj["key_hex"] != "[REDACTED]" {
		t.Fatalf("key_hex = %v, want [REDACTED]", obj["key_hex"])
	}
	if obj["raw_key"] != "[REDACTED]" || obj["api_key"] != "[REDACTED]" {
		t.Fatalf("sensitive scalar fields not redacted: %v", obj)
	}
	if obj["password"] != "[REDACTED]" || obj["token"] != "[REDACTED]" || obj["secret"] != "[REDACTED]" {
		t.Fatalf("password/token/secret not redacted: %v", obj)
	}
	if obj["apiKey"] != "[REDACTED]" {
		t.Fatalf("camelCase apiKey not redacted: %v", obj["apiKey"])
	}

	// Metadata that must survive untouched.
	if obj["key_count"] != 3 || obj["key_set"] != true || obj["api_key_set"] != true {
		t.Fatalf("metadata altered: %v", obj)
	}
	for _, field := range []string{"key_masked", "key_preview", "api_key_masked", "apiKeyMasked", "account_id"} {
		if obj[field] == nil || strings.Contains(obj[field].(string), "[REDACTED]") {
			t.Fatalf("safe metadata field %s was altered: %v", field, obj[field])
		}
	}

	keysObj := obj["keys"].(map[string]any)
	contact := keysObj["contact/contact.db"].(map[string]any)
	if contact["key_hex"] != "[REDACTED]" {
		t.Fatalf("nested key_hex = %v", contact["key_hex"])
	}
	if contact["key_masked"] != "bbbb****bbbb" || contact["key_present"] != true || contact["key_count"] != 1 {
		t.Fatalf("nested safe metadata altered: %v", contact)
	}
	msg := keysObj["message/message_4.db"].(map[string]any)
	if msg["key"] != "[REDACTED]" {
		t.Fatalf("nested key = %v", msg["key"])
	}

	keyList := obj["key_list"].([]any)
	if keyList[0] != "[REDACTED]" || keyList[1] != "[REDACTED]" {
		t.Fatalf("key_list not fully redacted: %v", keyList)
	}

	dbs := obj["databases"].([]any)
	db0 := dbs[0].(map[string]any)
	if db0["key_hex"] != "[REDACTED]" || db0["key_count"] != 1 || db0["path"] != "session/session.db" {
		t.Fatalf("database entry altered incorrectly: %v", db0)
	}
	if dbs[1] != "rawarrayvalue" {
		t.Fatalf("innocuous array item altered: %v", dbs[1])
	}

	note := obj["note"].(string)
	if !strings.Contains(note, "[REDACTED]") || strings.Contains(note, keyE) {
		t.Fatalf("note not scrubbed: %q", note)
	}

	// Input must not be mutated.
	after, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal input after redaction: %v", err)
	}
	if string(after) != string(original) {
		t.Fatalf("WechatStatus mutated its input")
	}
}

func TestWechatStatusHandlesPrimitivesAndNil(t *testing.T) {
	if got := WechatStatus(nil); got != nil {
		t.Fatalf("WechatStatus(nil) = %v", got)
	}
	if got := WechatStatus("plain"); got != "plain" {
		t.Fatalf("WechatStatus(string) = %v", got)
	}
	if got := WechatStatus(json.Number("42")); got != json.Number("42") {
		t.Fatalf("WechatStatus(number) = %v", got)
	}
}

func TestSanitizeArbitraryValues(t *testing.T) {
	hex64 := strings.Repeat("ab12cd34", 8)  // 64 chars
	hex96 := strings.Repeat("cd34ef56", 12) // 96 chars
	hex63 := strings.Repeat("7", 63)        // below 64-char threshold
	hex40 := strings.Repeat("9f", 20)       // ordinary 40-char hash
	ulid := "01J9Z6Y8V3QK4M5N6P7R8S9T0V"
	skToken := "sk-live-abc123def4567890"
	skShort := "sk-test1"
	bearer := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJl"

	input := map[string]any{
		"id":    ulid,
		"title": "正常中文标题",
		"detail": "联系 " + skToken + " / 密钥 " + hex64 + " / 二次 " + hex96 +
			" / Authorization: Bearer " + bearer + " / short " + skShort,
		"nested": map[string]any{
			"list": []any{
				"Bearer abcdef123456",
				"Authorization: bearer " + bearer,
				"normal text with task-force and disk-space and 中文",
				hex63,
				hex40,
				map[string]any{"deep": "key=" + hex64},
			},
			"apiKey":     "sk-nestedkey12345",
			"token":      "plain-short-token",
			"password":   "hunter2",
			"key_masked": "a1b2****9f0e",
			"key_count":  2,
		},
		"keys": []any{hex64, "short-opaque"},
	}
	original, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}

	out := Sanitize(input)
	outBytes, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal output: %v", err)
	}
	outText := string(outBytes)

	for _, secret := range []string{
		hex64, hex96, skToken, skShort, bearer, "abcdef123456",
		"sk-nestedkey12345", "plain-short-token", "hunter2", "short-opaque",
	} {
		if strings.Contains(outText, secret) {
			t.Fatalf("Sanitize output leaked %q: %s", secret, outText)
		}
	}
	for _, want := range []string{
		"[REDACTED]", "sk-[REDACTED]", "Bearer [REDACTED]", "bearer [REDACTED]",
		ulid, "正常中文标题", "task-force", "disk-space", hex63, hex40,
		"a1b2****9f0e",
	} {
		if !strings.Contains(outText, want) {
			t.Fatalf("Sanitize output missing %q: %s", want, outText)
		}
	}

	obj, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("Sanitize returned %T, want map", out)
	}
	if obj["id"] != ulid || obj["title"] != "正常中文标题" {
		t.Fatalf("benign fields altered: %v", obj)
	}
	detail := obj["detail"].(string)
	for _, want := range []string{"sk-[REDACTED]", "Bearer [REDACTED]", "[REDACTED]"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q missing %q", detail, want)
		}
	}
	nested := obj["nested"].(map[string]any)
	if nested["apiKey"] != "[REDACTED]" || nested["token"] != "[REDACTED]" || nested["password"] != "[REDACTED]" {
		t.Fatalf("sensitive keys not redacted: %v", nested)
	}
	if nested["key_masked"] != "a1b2****9f0e" || nested["key_count"] != 2 {
		t.Fatalf("safe metadata fields altered: %v", nested)
	}
	list := nested["list"].([]any)
	if list[3] != hex63 || list[4] != hex40 {
		t.Fatalf("short/ordinary hex altered: %v / %v", list[3], list[4])
	}
	if list[5].(map[string]any)["deep"] != "key=[REDACTED]" {
		t.Fatalf("nested map string not scrubbed: %v", list[5])
	}
	if keys := obj["keys"].([]any); keys[0] != "[REDACTED]" || keys[1] != "[REDACTED]" {
		t.Fatalf("sensitive key list not redacted: %v", keys)
	}

	// Input must not be mutated.
	after, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal input after sanitize: %v", err)
	}
	if string(after) != string(original) {
		t.Fatal("Sanitize mutated its input")
	}

	// Sanitizing an already-sanitized payload is a no-op.
	if !reflect.DeepEqual(Sanitize(out), out) {
		t.Fatalf("Sanitize is not idempotent:\nbefore=%v\nafter=%v", out, Sanitize(out))
	}
}
