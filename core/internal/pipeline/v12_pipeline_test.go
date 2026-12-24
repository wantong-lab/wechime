package pipeline

import (
	"context"
	"math/rand"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func TestFuzzyPruningMatchesBruteForce(t *testing.T) {
	cases := []struct{ a, b string }{
		// CJK.
		{"提交实验报告", "提交实验报告了"},
		{"提交实验报告", "提交项目报告"},
		{"明天下午三点开会", "明天下午四点开会"},
		{"完全不同的内容", "毫无关系的文字"},
		// ASCII.
		{"abcdef", "abcxef"},
		{"abcdef", "abc"},
		{"hello world", "hello worlds"},
		// Interleaved.
		{"abcdef", "badcfe"},
		{"abcabc", "cbacba"},
		// Duplicates.
		{"aaabbb", "ababab"},
		{"aaaaaaaaaa", "aaaaabbbbb"},
		{"aabbcc", "aabbcd"},
		// Boundary lengths around 0.68.
		{strings.Repeat("x", 25), strings.Repeat("x", 17)},
		{strings.Repeat("x", 25), strings.Repeat("x", 16)},
		{strings.Repeat("x", 100), strings.Repeat("x", 68)},
		{strings.Repeat("x", 100), strings.Repeat("x", 67)},
		{"", ""},
		{"a", ""},
	}
	alphabet := []rune("ab提交报")
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 600; i++ {
		la := rng.Intn(24) + 1
		lb := rng.Intn(24) + 1
		ra := make([]rune, la)
		rb := make([]rune, lb)
		for j := range ra {
			ra[j] = alphabet[rng.Intn(len(alphabet))]
		}
		for j := range rb {
			rb[j] = alphabet[rng.Intn(len(alphabet))]
		}
		cases = append(cases, struct{ a, b string }{string(ra), string(rb)})
	}
	for _, tc := range cases {
		want := Similarity(tc.a, tc.b) >= fuzzySimilarityThreshold
		got := withinFuzzyThreshold([]rune(tc.a), []rune(tc.b))
		if got != want {
			t.Fatalf("prune mismatch for %q vs %q: got %v want %v (sim=%v)", tc.a, tc.b, got, want, Similarity(tc.a, tc.b))
		}
	}
}

func TestOrchestratorNoiseKeywordsAndStrictness(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{
		{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 3},
		{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: base + 1},
	}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: base, Content: "明天提交项目报告"},
			{Seq: 2, Time: base + 1, Content: "拼多多砍价 AD 优惠券"},
			{Seq: 3, Time: base + 3, Content: "周五考试报名截止"},
		},
		"talkerB": {
			{Seq: 1, Time: base + 1, Content: "拼多多帮我砍一刀"},
		},
	}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{
			{Title: "提交项目报告", Detail: "明天", Deadline: "2026-12-24", Priority: "high", Ownership: "self", Anchor: 1},
			{Title: "拼多多砍价 AD 优惠券", Detail: "", Deadline: "", Priority: "normal", Ownership: "self", Anchor: 1},
			{Title: "ad 推广任务", Detail: "", Deadline: "", Priority: "low", Ownership: "self", Anchor: 1},
			{Title: "考试报名", Detail: "周五", Deadline: "2026-12-25", Priority: "normal", Ownership: "self", Anchor: 2},
		}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.ExtractStrictness = "strict"
	cfg.NoiseKeywords = []string{"拼多多", "AD"}

	orch, st := newTestOrchestrator(t, newFakeBackend(sessions, messages), ext, cfg, now, &recordingSink{})
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	// Only talkerA needs an LLM call: talkerB's sole message was keyword-filtered.
	if ext.callCount() != 1 {
		t.Fatalf("extractor calls = %d, want 1", ext.callCount())
	}
	ext.mu.Lock()
	call := ext.calls[0]
	ext.mu.Unlock()
	if call.Strictness != "strict" {
		t.Fatalf("ExtractRequest.Strictness = %q, want strict", call.Strictness)
	}
	if strings.Contains(call.Digest, "拼多多") || strings.Contains(call.Digest, "砍价") || strings.Contains(call.Digest, "AD") {
		t.Fatalf("noise keyword message leaked into LLM digest: %s", call.Digest)
	}
	if !strings.Contains(call.Digest, "提交项目报告") || !strings.Contains(call.Digest, "考试报名") {
		t.Fatalf("actionable messages missing from digest: %s", call.Digest)
	}
	if res.TasksCreated != 2 || res.SessionsFailed != 0 {
		t.Fatalf("sync result = %+v", res)
	}
	tasks, _, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d: %+v", len(tasks), tasks)
	}
	for _, task := range tasks {
		if ContainsNoiseKeyword(task.Title, NormalizeNoiseKeywords(cfg.NoiseKeywords)) {
			t.Fatalf("keyword-matched suggestion created task: %+v", task)
		}
	}
	// Both sessions advance: A after successful extraction, B because its
	// messages were all filtered as keyword noise.
	wmA, _ := st.GetWatermark(context.Background(), "acct1", "talkerA")
	wmB, _ := st.GetWatermark(context.Background(), "acct1", "talkerB")
	if wmA == nil || wmA.LastSeq != 3 || wmB == nil || wmB.LastSeq != 1 {
		t.Fatalf("watermarks A=%+v B=%+v", wmA, wmB)
	}
}
