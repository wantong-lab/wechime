package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestV20PublishConfigChangedBroadcastsSanitizedView(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatalf("missing hello event: %+v", sse.snapshot())
	}

	if !env.srv.PublishConfigChanged(context.Background()) {
		t.Fatal("PublishConfigChanged returned false")
	}
	ev, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" })
	if !ok {
		t.Fatalf("missing config.changed event: %+v", sse.snapshot())
	}
	if !strings.Contains(ev.data, `"wechat_account":"wxid_e2e_acct"`) {
		t.Fatalf("config.changed missing bound account: %s", ev.data)
	}
	if strings.Contains(ev.data, "sk-secret-e2e-key-4321") {
		t.Fatalf("config.changed leaked raw API key: %s", ev.data)
	}
}
