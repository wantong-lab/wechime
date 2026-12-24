package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestV16ConfigSelfAliasesAndMentionOnlyAPI(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	status, raw, body := env.request(http.MethodGet, "/v1/config", nil)
	if status != http.StatusOK {
		t.Fatalf("get config: %d %s", status, raw)
	}
	if list, ok := body["self_aliases"].([]any); !ok || len(list) != 0 {
		t.Fatalf("default self_aliases = %v", body["self_aliases"])
	}
	if list, ok := body["mention_only_sessions"].([]any); !ok || len(list) != 0 {
		t.Fatalf("default mention_only_sessions = %v", body["mention_only_sessions"])
	}

	// JSON arrays.
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"self_aliases":          []string{" 皖桐 ", "alice", "ALICE"},
		"mention_only_sessions": []string{" 53620460222@chatroom ", "123@chatroom"},
	})
	if status != http.StatusOK {
		t.Fatalf("put arrays: %d %s", status, raw)
	}
	if got := body["self_aliases"].([]any); len(got) != 2 || got[0] != "皖桐" || got[1] != "alice" {
		t.Fatalf("self_aliases = %v", body["self_aliases"])
	}
	if got := body["mention_only_sessions"].([]any); len(got) != 2 || got[0] != "53620460222@chatroom" || got[1] != "123@chatroom" {
		t.Fatalf("mention_only_sessions = %v", body["mention_only_sessions"])
	}

	// Delimited string (comma, Chinese comma, newline).
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"self_aliases":          " 皖桐 ， 我的备注\n别名",
		"mention_only_sessions": "53620460222@chatroom，123@chatroom\n456@chatroom",
	})
	if status != http.StatusOK {
		t.Fatalf("put delimited: %d %s", status, raw)
	}
	if got := body["self_aliases"].([]any); len(got) != 3 || got[0] != "皖桐" || got[1] != "我的备注" || got[2] != "别名" {
		t.Fatalf("delimited self_aliases = %v", body["self_aliases"])
	}
	if got := body["mention_only_sessions"].([]any); len(got) != 3 || got[0] != "53620460222@chatroom" || got[2] != "456@chatroom" {
		t.Fatalf("delimited mention_only_sessions = %v", body["mention_only_sessions"])
	}

	// GET persists the normalized values.
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if got := body["self_aliases"].([]any); len(got) != 3 || got[1] != "我的备注" {
		t.Fatalf("persisted self_aliases = %v", body["self_aliases"])
	}
	data, err := os.ReadFile(env.home.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	var disk map[string]any
	if err := json.Unmarshal(data, &disk); err != nil {
		t.Fatalf("config.json: %v", err)
	}
	if _, ok := disk["self_aliases"]; !ok {
		t.Fatalf("config.json missing self_aliases: %s", data)
	}
	if _, ok := disk["mention_only_sessions"]; !ok {
		t.Fatalf("config.json missing mention_only_sessions: %s", data)
	}

	// Invalid payloads are rejected with 400 without mutating state.
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = "别名" + string(rune('A'+i))
	}
	tooManyMention := make([]string, 201)
	for i := range tooManyMention {
		tooManyMention[i] = "talker-" + string(rune('a'+i%26)) + string(rune('A'+i/26))
	}
	for _, bad := range []map[string]any{
		{"self_aliases": 42},
		{"self_aliases": []any{1, 2}},
		{"self_aliases": strings.Repeat("长", 33)},
		{"self_aliases": tooMany},
		{"mention_only_sessions": true},
		{"mention_only_sessions": tooManyMention},
	} {
		status, raw, _ := env.request(http.MethodPut, "/v1/config", bad)
		if status != http.StatusBadRequest {
			t.Fatalf("invalid config %v: %d %s", bad, status, raw)
		}
	}
	_, _, body = env.request(http.MethodGet, "/v1/config", nil)
	if got := body["self_aliases"].([]any); len(got) != 3 || got[0] != "皖桐" {
		t.Fatalf("config mutated after rejected updates: %v", body["self_aliases"])
	}
}
