package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/llm"
)

func v20CaseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func v20BuildPromptRequest(feedbackCount int, titles []string, extraUser string) fixtureRequest {
	feedback := ""
	if feedbackCount > 0 {
		items := make([]map[string]any, feedbackCount)
		for i := range items {
			title := "提交项目周报"
			if i < len(titles) && titles[i] != "" {
				title = titles[i]
			}
			item := map[string]any{"task_title": title, "reason": "例行通知无需建待办", "anchor": "other_1: 项目周报通知"}
			if i == feedbackCount-1 && feedbackCount > 1 {
				item["anchor"] = ""
			}
			items[i] = item
		}
		data, _ := json.Marshal(items)
		feedback = "\n\n" + llm.FeedbackPromptHeader + string(data)
	}
	user := "当前时间：2026-12-23 10:00\n\n已有未完成待办（请勿重复输出）：\n（无）\n\n" +
		"会话名称：项目群甲（群聊）\n最新消息（已按真实发件人标明 [我] 与 [对方: 名称]）：\n#1 [12-23 09:50] [我]: 提交项目周报给行政" +
		feedback + "\n\n请只输出严格 JSON：{\"tasks\":[],\"updates\":[]}" + extraUser
	system := "base-system"
	if feedbackCount > 0 {
		system += "\n\n" + llm.FeedbackGuardPrompt
	}
	return fixtureRequest{
		Kind:             "chat",
		UserText:         user,
		SystemTxt:        system,
		DigestLines:      []int{1},
		DigestLinesValid: true,
		PayloadLen:       len(user) + len(system),
	}
}

func TestV20FixtureStructuredFeedbackAssertions(t *testing.T) {
	count1 := 1
	two := "提交项目周报"
	req := v20BuildPromptRequest(1, []string{two}, "")
	okFx := CaseFixture{
		RequireFeedbackCount:    &count1,
		RequireFeedbackTitles:   []string{"提交项目周报"},
		RequireFeedbackFields:   []string{"task_title", "reason", "anchor"},
		RequireFeedbackContains: []string{"例行通知无需建待办", "other_1"},
		ForbidFeedbackTitles:    []string{"其他标题"},
		ForbidFeedbackContains:  []string{"不应出现"},
		RequireSystem:           []string{"非待办反例护栏"},
		ForbidSystem:            []string{"禁止文本"},
		ForbidUser:              []string{"禁止用户文本"},
		RequireDigestLines:      []int{1},
		ExpectMatches:           &count1,
	}
	if !fixtureRequirementsMet(okFx, req) {
		t.Fatal("valid structured feedback fixture did not match")
	}
	// Zero-count assertion requires no feedback header and no guard.
	zero := 0
	reqZero := v20BuildPromptRequest(0, nil, "")
	zeroFx := CaseFixture{RequireFeedbackCount: &zero, RequireDigestLines: []int{1}}
	if !fixtureRequirementsMet(zeroFx, reqZero) {
		t.Fatal("zero feedback fixture did not match clean prompt")
	}
	if fixtureRequirementsMet(zeroFx, req) {
		t.Fatal("zero feedback fixture matched injected prompt")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, RequireDigestLines: []int{1}}, reqZero) {
		t.Fatal("count=1 matched zero-feedback prompt")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, RequireFeedbackTitles: []string{"错误标题"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("wrong title matched")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, ForbidFeedbackTitles: []string{"提交项目周报"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("forbidden title matched")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, RequireFeedbackFields: []string{"missing_field"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("missing JSON field matched")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, RequireFeedbackContains: []string{"missing-text"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("missing feedback content matched")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, ForbidFeedbackContains: []string{"other_1"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("forbidden feedback content matched")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, RequireSystem: []string{"缺失系统要求"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("missing system requirement matched")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, ForbidSystem: []string{"非待办反例护栏"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("forbidden system content matched")
	}
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, ForbidUser: []string{"提交项目周报"}, RequireDigestLines: []int{1}}, req) {
		t.Fatal("forbidden user content matched")
	}
	// Digest line assertion and integrity checks.
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, RequireDigestLines: []int{2}}, req) {
		t.Fatal("digest line mismatch matched")
	}
	bad := req
	bad.UserText = strings.Replace(bad.UserText, "#1 [12-23", "#2 [12-23", 1)
	bad.DigestLines = []int{2}
	bad.DigestLinesValid = false
	if fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count1, RequireDigestLines: []int{2}}, bad) {
		t.Fatal("non-contiguous digest lines matched")
	}
	// Two examples and multi-field requirement.
	count2 := 2
	req2 := v20BuildPromptRequest(2, []string{"项目周报", "周报材料"}, "")
	if !fixtureRequirementsMet(CaseFixture{RequireFeedbackCount: &count2, RequireFeedbackTitles: []string{"项目周报", "周报材料"}, RequireDigestLines: []int{1}}, req2) {
		t.Fatal("two-example fixture did not match")
	}
}

func TestV20DigestLineNumberIntegrity(t *testing.T) {
	nums, ok := extractDigestLineNumbers("header\n#1 a\n#2 b\n#3 c")
	if !ok || len(nums) != 3 || nums[0] != 1 || nums[2] != 3 {
		t.Fatalf("contiguous digest lines = %v ok=%v", nums, ok)
	}
	for _, bad := range []string{"#2 a", "#1 a\n#1 b", "#1 a\n#3 b", "#1 a\n#2 b\n#4 c"} {
		if _, ok := extractDigestLineNumbers(bad); ok {
			t.Fatalf("bad digest lines accepted: %q", bad)
		}
	}
}

func TestV20FeedbackFixtureUnmatchedFailsCase(t *testing.T) {
	count1 := 1
	// Seed feedback + similar message, but no explicit MaxContextTokens on the
	// default openai_compatible backend => injection skipped, so a fixture
	// requiring injected feedback can never match and must fail the case.
	c := EvalCase{
		ID: "v20-unmatched", Category: "feedback_test", Now: "2026-12-23T10:00:00+08:00",
		Sessions: []CaseSession{{Talker: "group_t@chatroom", DisplayName: "测试群", IsGroup: true, LastTimestamp: "2026-12-23T09:50:00+08:00"}},
		Messages: []CaseMessage{{Talker: "group_t@chatroom", Seq: 1, Time: "2026-12-23T09:50:00+08:00", Content: "提交项目周报给行政", IsSelf: true}},
		SeedFeedback: []CaseSeedFeedback{{
			ID: "fb-t", SourceTalker: "group_t@chatroom", SourceTalkerName: "测试群", SourceSeq: 1,
			TaskTitle: "提交项目周报", Reason: "例行通知无需建待办",
			Context: []CaseFeedbackMessage{{Role: "other_1", IsAnchor: true, Content: "请大家提交项目周报给行政"}},
		}},
		Fixtures: []CaseFixture{{
			Kind: "chat", Match: "测试群",
			RequireFeedbackCount: &count1, RequireFeedbackTitles: []string{"提交项目周报"},
			RequireDigestLines: []int{1},
			Response:           json.RawMessage(`{"tasks":[],"updates":[]}`),
		}},
		Expected: CaseExpected{Tasks: []ExpectedTask{}, NoNewTasks: true},
	}
	out := runCase(context.Background(), c, evalRunOptions{Live: false})
	if out.Passed {
		t.Fatalf("unmatched feedback fixture case passed: %+v", out)
	}
	found := false
	for _, tag := range out.Tags {
		if tag == "feedback_fixture_unmatched_0" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing feedback_fixture_unmatched_0 tag: %v", out.Tags)
	}
	// Matching the same case with explicit context budget turns the fixture
	// into a real request assertion and passes.
	budget := 20000
	c.MaxContextTokens = &budget
	out2 := runCase(context.Background(), c, evalRunOptions{Live: false})
	if !out2.Passed {
		t.Fatalf("matched feedback fixture case failed: tags=%v", out2.Tags)
	}
}

func TestV20FixtureExpectMatchesExactCount(t *testing.T) {
	zero := 0
	one := 1
	c := EvalCase{
		ID: "v20-expect-zero", Category: "feedback_test", Now: "2026-12-23T10:00:00+08:00",
		Sessions: []CaseSession{{Talker: "group_e@chatroom", DisplayName: "测试群", IsGroup: true, LastTimestamp: "2026-12-23T09:50:00+08:00"}},
		Messages: []CaseMessage{{Talker: "group_e@chatroom", Seq: 1, Time: "2026-12-23T09:50:00+08:00", Content: "提交项目周报给行政", IsSelf: true}},
		Fixtures: []CaseFixture{
			{Kind: "chat", Match: "测试群", ExpectMatches: &zero, Response: json.RawMessage(`{"tasks":[],"updates":[]}`)},
			{Kind: "chat", Match: "测试群", ExpectMatches: &one, RequireDigestLines: []int{1}, Response: json.RawMessage(`{"tasks":[],"updates":[]}`)},
		},
		Expected: CaseExpected{Tasks: []ExpectedTask{}, NoNewTasks: true},
	}
	out := runCase(context.Background(), c, evalRunOptions{Live: false})
	if out.Passed {
		t.Fatalf("expect_matches mismatch case passed: %+v", out)
	}
	hasTag := false
	for _, tag := range out.Tags {
		if tag == "fixture_match_count_mismatch_0" {
			hasTag = true
		}
	}
	if !hasTag {
		t.Fatalf("missing fixture_match_count_mismatch_0: %v", out.Tags)
	}
}

func TestV20RunCaseFinalSQLiteAssertions(t *testing.T) {
	// Correct final SQLite state passes.
	good := EvalCase{
		ID: "v20-final-state-ok", Category: "feedback_test", Now: "2026-12-23T10:00:00+08:00",
		Sessions: []CaseSession{{Talker: "group_s@chatroom", DisplayName: "测试群", IsGroup: true, LastTimestamp: "2026-12-23T09:50:00+08:00"}},
		Messages: []CaseMessage{{Talker: "group_s@chatroom", Seq: 1, Time: "2026-12-23T09:50:00+08:00", Content: "提交项目周报给行政", IsSelf: true}},
		Fixtures: []CaseFixture{{Kind: "chat", Match: "测试群", Response: json.RawMessage(`{"tasks":[{"title":"提交项目周报","ownership":"self","anchor":1}],"updates":[]}`)}},
		Expected: CaseExpected{
			Tasks:      []ExpectedTask{{TitleContains: []string{"提交项目周报"}, SourceTalker: "group_s@chatroom", SourceSeq: 1, SourceTime: "2026-12-23T09:50:00+08:00"}},
			TotalTasks: intPtr(1), LLMCalls: intPtr(1), WatermarksAdvanced: intPtr(1),
			WatermarksFinal:   []CaseWatermark{{Talker: "group_s@chatroom", Seq: 1, Time: "2026-12-23T09:50:00+08:00"}},
			SessionSyncStates: []ExpectedSessionSyncState{{Talker: "group_s@chatroom", PendingFloorTS: 0, LastStatus: "ok"}},
		},
	}
	if out := runCase(context.Background(), good, evalRunOptions{Live: false}); !out.Passed {
		t.Fatalf("good final state case failed: %v", out.Tags)
	}
	// Wrong watermark, sync state, and total count each produce explicit tags.
	bad := good
	bad.ID = "v20-final-state-bad"
	bad.Expected.WatermarksFinal = []CaseWatermark{{Talker: "group_s@chatroom", Seq: 9, Time: "2026-12-23T09:49:00+08:00"}}
	bad.Expected.SessionSyncStates = []ExpectedSessionSyncState{{Talker: "group_s@chatroom", PendingFloorTS: 123, LastStatus: "failed"}}
	bad.Expected.TotalTasks = intPtr(2)
	out := runCase(context.Background(), bad, evalRunOptions{Live: false})
	if out.Passed {
		t.Fatal("bad final state case passed")
	}
	joined := strings.Join(out.Tags, ",")
	for _, want := range []string{"final_watermark_mismatch_group_s@chatroom", "final_sync_state_mismatch_group_s@chatroom", "total_tasks_mismatch"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing tag %q in %v", want, out.Tags)
		}
	}
}

func intPtr(v int) *int { return &v }

func TestV20ReviewRequestLogCatchesZeroCountUnmatchedDefaultResponse(t *testing.T) {
	zero := 0
	c := EvalCase{
		ID: "v20-review-zero-bypass", Category: "feedback_test", Now: "2026-12-23T10:00:00+08:00",
		MaxContextTokens: intPtr(20000),
		Sessions:         []CaseSession{{Talker: "group_z@chatroom", DisplayName: "测试群", IsGroup: true, LastTimestamp: "2026-12-23T09:50:00+08:00"}},
		Messages:         []CaseMessage{{Talker: "group_z@chatroom", Seq: 1, Time: "2026-12-23T09:50:00+08:00", Content: "提交项目周报给行政", IsSelf: true}},
		SeedFeedback: []CaseSeedFeedback{{
			ID: "fb-zero-bypass", SourceTalker: "group_z@chatroom", SourceTalkerName: "测试群", SourceSeq: 1,
			TaskTitle: "提交项目周报", Reason: "例行通知无需建待办",
			Context: []CaseFeedbackMessage{{Role: "other_1", IsAnchor: true, Content: "请大家提交项目周报给行政"}},
		}},
		Fixtures: []CaseFixture{{
			Kind: "chat", Match: "测试群",
			RequireFeedbackCount: &zero, RequireDigestLines: []int{1},
			ExpectMatches: &zero,
		}},
		Expected: CaseExpected{Tasks: []ExpectedTask{}, NoNewTasks: true},
	}
	out := runCase(context.Background(), c, evalRunOptions{Live: false})
	if out.Passed {
		t.Fatalf("negative zero-count fixture was bypassed by unmatched default response: %+v", out)
	}
	found := false
	for _, tag := range out.Tags {
		if tag == "fixture_match_count_mismatch_0" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing fixture_match_count_mismatch_0: %v", out.Tags)
	}
}

func TestV20ReviewRequestLogCatchesShadowedExactCount(t *testing.T) {
	one := 1
	zero := 0
	// Catch-all fixture shadows the second exact-count assertion because it is
	// first in order; request-log evaluation must still see both.
	c := EvalCase{
		ID: "v20-review-shadow", Category: "feedback_test", Now: "2026-12-23T10:00:00+08:00",
		Sessions: []CaseSession{{Talker: "group_s@chatroom", DisplayName: "测试群", IsGroup: true, LastTimestamp: "2026-12-23T09:50:00+08:00"}},
		Messages: []CaseMessage{{Talker: "group_s@chatroom", Seq: 1, Time: "2026-12-23T09:50:00+08:00", Content: "提交项目周报给行政", IsSelf: true}},
		Fixtures: []CaseFixture{
			{Kind: "chat", Match: "测试群", ExpectMatches: &one, Response: json.RawMessage(`{"tasks":[],"updates":[]}`)},
			{Kind: "chat", Match: "测试群", ExpectMatches: &zero, RequireDigestLines: []int{1}, Response: json.RawMessage(`{"tasks":[],"updates":[]}`)},
		},
		Expected: CaseExpected{Tasks: []ExpectedTask{}, NoNewTasks: true},
	}
	out := runCase(context.Background(), c, evalRunOptions{Live: false})
	if out.Passed {
		t.Fatalf("shadowed exact-count fixture was bypassed: %+v", out)
	}
	found := false
	for _, tag := range out.Tags {
		if tag == "fixture_match_count_mismatch_1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing fixture_match_count_mismatch_1: %v", out.Tags)
	}
}
