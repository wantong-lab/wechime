package main

import (
	"context"
	"encoding/json"
	"testing"
)

func v20FinalAssertionCase(fixture CaseFixture) EvalCase {
	return EvalCase{
		ID: "v20-final-explicit-assertion", Category: "feedback_test", Now: "2026-12-23T10:00:00+08:00",
		Sessions: []CaseSession{{Talker: "group_assert@chatroom", DisplayName: "测试群", IsGroup: true, LastTimestamp: "2026-12-23T09:50:00+08:00"}},
		Messages: []CaseMessage{{Talker: "group_assert@chatroom", Seq: 1, Time: "2026-12-23T09:50:00+08:00", Content: "提交项目周报给行政", IsSelf: true}},
		Fixtures: []CaseFixture{fixture},
		Expected: CaseExpected{Tasks: []ExpectedTask{}, NoNewTasks: true},
	}
}

func v20FinalHasTag(out evalOutcome, tag string) bool {
	for _, t := range out.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

func TestV20FinalExplicitRequireUnmatchedFailsWhenSelectorMatches(t *testing.T) {
	one := 1
	fixture := CaseFixture{
		Kind: "chat", Match: "测试群", ExpectMatches: &one,
		Require:  []string{"绝不可能出现的要求文本"},
		Response: json.RawMessage(`{"tasks":[],"updates":[]}`),
	}
	out := runCase(context.Background(), v20FinalAssertionCase(fixture), evalRunOptions{Live: false})
	if out.Passed {
		t.Fatalf("unmatched require assertion passed despite selector match: %+v", out)
	}
	if !v20FinalHasTag(out, "fixture_requirements_mismatch_0") {
		t.Fatalf("missing fixture_requirements_mismatch_0: %v", out.Tags)
	}
	if !v20FinalHasTag(out, "structured_fixture_unmatched_0") {
		t.Fatalf("missing structured_fixture_unmatched_0: %v", out.Tags)
	}
	if v20FinalHasTag(out, "fixture_match_count_mismatch_0") {
		t.Fatalf("selector count actually matched; unexpected count mismatch tag: %v", out.Tags)
	}

	// Matching explicit Require assertion with the same positive count passes.
	passFx := CaseFixture{
		Kind: "chat", Match: "测试群", ExpectMatches: &one,
		Require:  []string{"提交项目周报"},
		Response: json.RawMessage(`{"tasks":[],"updates":[]}`),
	}
	if out := runCase(context.Background(), v20FinalAssertionCase(passFx), evalRunOptions{Live: false}); !out.Passed {
		t.Fatalf("matched require assertion failed: %+v", out)
	}
}

func TestV20FinalExplicitForbidViolationFailsWhenSelectorMatches(t *testing.T) {
	one := 1
	fixture := CaseFixture{
		Kind: "chat", Match: "测试群", ExpectMatches: &one,
		Forbid:   []string{"提交项目周报"},
		Response: json.RawMessage(`{"tasks":[],"updates":[]}`),
	}
	out := runCase(context.Background(), v20FinalAssertionCase(fixture), evalRunOptions{Live: false})
	if out.Passed {
		t.Fatalf("forbidden text assertion passed despite selector match: %+v", out)
	}
	if !v20FinalHasTag(out, "fixture_requirements_mismatch_0") {
		t.Fatalf("missing fixture_requirements_mismatch_0: %v", out.Tags)
	}
	if !v20FinalHasTag(out, "structured_fixture_unmatched_0") {
		t.Fatalf("missing structured_fixture_unmatched_0: %v", out.Tags)
	}
}
