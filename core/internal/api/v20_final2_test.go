package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/config"
)

func TestV20Final2UserFacingErrorCopyOmitsInternalFieldNames(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	task := v20CreateGroupTask(t, env, 1, v20GroupAnchorTime(env))
	rev := v20TaskRevFromAPIRaw(t, env, task.ID)

	if _, err := env.cfgMgr.Update(func(c *config.Config) error {
		c.NoiseKeywords = make([]string, 0, 100)
		for i := 0; i < 100; i++ {
			c.NoiseKeywords = append(c.NoiseKeywords, fmt.Sprintf("已有词%03d", i))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status, raw, body := env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-final-copy-kw", "expected_task_revision": rev,
		"reason": "文案检查", "context_mode": "fresh", "noise_keyword": "第101词",
	})
	if status != http.StatusBadRequest || body["code"] != "BAD_REQUEST" {
		t.Fatalf("keyword cap: %d %s", status, raw)
	}
	msg, _ := body["error"].(string)
	if msg != "降噪关键词已达上限，请先清理部分关键词" || strings.Contains(msg, "noise_keywords") {
		t.Fatalf("keyword cap error copy leaked internal field: %q (%s)", msg, raw)
	}

	// Missing expected_context_digest must also use user-facing copy.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/"+task.ID+"/dismiss-with-feedback", map[string]any{
		"request_id": "req-final-copy-digest", "expected_task_revision": rev,
		"reason": "文案检查", "context_mode": "preview_matched",
	})
	if status != http.StatusBadRequest || body["code"] != "INVALID_CONTEXT_MODE" {
		t.Fatalf("missing digest: %d %s", status, raw)
	}
	msg, _ = body["error"].(string)
	if strings.Contains(msg, "expected_context_digest") || strings.Contains(msg, "preview_matched") {
		t.Fatalf("missing digest error copy leaked internal field: %q (%s)", msg, raw)
	}

	// Recapture missing digest uses the same clean copy.
	status, raw, body = env.request(http.MethodPost, "/v1/dismiss-feedback/some-id/recapture", map[string]any{
		"revision": 1,
	})
	if status != http.StatusBadRequest || body["code"] != "EXPECTED_CONTEXT_DIGEST_REQUIRED" {
		t.Fatalf("recapture missing digest: %d %s", status, raw)
	}
	msg, _ = body["error"].(string)
	if strings.Contains(msg, "expected_context_digest") {
		t.Fatalf("recapture error copy leaked internal field: %q (%s)", msg, raw)
	}
}
