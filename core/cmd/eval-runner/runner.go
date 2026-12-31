package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
)

type evalRunOptions struct {
	Live       bool
	BaseURL    string
	Model      string
	APIKey     string
	Backend    string
	CaseFilter string
}

type evalSink struct{}

func (evalSink) Publish(event string, data any) {}

type evalOutcome struct {
	CaseID     string   `json:"case_id"`
	Category   string   `json:"category"`
	Passed     bool     `json:"passed"`
	DurationMS float64  `json:"duration_ms"`
	Tags       []string `json:"tags,omitempty"`

	Expected         int `json:"expected_items"`
	Matched          int `json:"matched_items"`
	Produced         int `json:"produced_items"`
	FalseAttribution int `json:"false_attribution_items"`
	BadDeadline      int `json:"bad_deadline_items"`
	DeadlineChecks   int `json:"deadline_checks"`
	Duplicates       int `json:"duplicate_items"`
	SessionsTotal    int `json:"sessions_total"`
	SessionsFailed   int `json:"sessions_failed"`
	TasksCreated     int `json:"tasks_created"`
	SeedsChanged     int `json:"seeds_changed"`
}

func addTag(tags *[]string, tag string) {
	for _, existing := range *tags {
		if existing == tag {
			return
		}
	}
	*tags = append(*tags, tag)
}

func defaultCaseNow() time.Time {
	return time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
}

func runCase(parent context.Context, c EvalCase, opts evalRunOptions) evalOutcome {
	out := evalOutcome{CaseID: c.ID, Category: c.Category, SessionsTotal: len(c.Sessions)}
	now, err := parseCaseTime(c.Now, defaultCaseNow())
	if err != nil {
		addTag(&out.Tags, "invalid_case_time")
		return out
	}
	now = now.In(time.FixedZone("CST", 8*3600))
	if strings.TrimSpace(c.Now) == "" {
		now = defaultCaseNow()
	}
	tmpDir, err := os.MkdirTemp("", "wecom-eval-")
	if err != nil {
		addTag(&out.Tags, "tempdir_error")
		return out
	}
	defer os.RemoveAll(tmpDir)
	accountDir := filepath.Join(tmpDir, "account")
	if err := os.MkdirAll(accountDir, 0o700); err != nil {
		addTag(&out.Tags, "tempdir_error")
		return out
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	st, err := store.Open(ctx, filepath.Join(tmpDir, "app.db"))
	if err != nil {
		addTag(&out.Tags, "store_error")
		return out
	}
	defer st.Close()

	backend, err := buildSyntheticBackend(c, now, accountDir)
	if err != nil {
		addTag(&out.Tags, "synthetic_store_error")
		return out
	}
	seeds, err := seedCaseState(ctx, st, c, now)
	if err != nil {
		addTag(&out.Tags, "seed_error")
		return out
	}
	if err := seedCaseFeedback(ctx, st, c, now); err != nil {
		addTag(&out.Tags, "seed_feedback_error")
		return out
	}
	seedIDs := make([]string, len(seeds))
	for i, sd := range seeds {
		seedIDs[i] = sd.ID
	}
	beforeWMs := map[string]*store.Watermark{}
	for _, talker := range c.Expected.WatermarksUnchanged {
		wm, werr := st.GetWatermark(ctx, evalAccount, talker)
		if werr == nil && wm != nil {
			cp := *wm
			beforeWMs[talker] = &cp
		} else {
			beforeWMs[talker] = nil
		}
	}

	cfg := config.Default()
	cfg.SyncEnabled = false
	cfg.WeChatAccount = evalAccount
	cfg.LLMMaxConcurrency = 1
	cfg.LLMRetries = 0
	cfg.LLMTimeoutSec = 5
	cfg.VisionEnabled = c.VisionEnabled
	cfg.VisionModel = strings.TrimSpace(c.VisionModel)
	cfg.AttachmentExtractEnabled = c.AttachmentExtractEnabled
	if len(c.SelfAliases) > 0 {
		cfg.SelfAliases = append([]string(nil), c.SelfAliases...)
	}
	if len(c.MentionOnlySessions) > 0 {
		cfg.MentionOnlySessions = append([]string(nil), c.MentionOnlySessions...)
	}
	cfg.LookbackHours = 3
	if c.LookbackHours > 0 {
		cfg.LookbackHours = c.LookbackHours
	}
	if c.MaxSessions > 0 {
		cfg.MaxSessions = c.MaxSessions
	}
	if c.LLMRetries != nil {
		cfg.LLMRetries = *c.LLMRetries
	}
	var fixtureSrv *fixtureServer
	apiKey := "sk-eval-fixture-key"
	if opts.Live {
		cfg.LLMBackend = opts.Backend
		cfg.LLMBaseURL = opts.BaseURL
		cfg.LLMModel = opts.Model
		cfg.LLMTimeoutSec = 90
		apiKey = opts.APIKey
	} else {
		// Offline golden cases default to the canonical wide cloud backend
		// unless a case explicitly pins another backend (e.g. ollama).
		cfg.LLMBackend = "openai_compatible"
		if c.LLMBackend != "" {
			cfg.LLMBackend = strings.ToLower(strings.TrimSpace(c.LLMBackend))
		}
		cfg.LLMModel = "eval-fixture-model"
		fixtureSrv = newFixtureServer(prepareFixtures(c.Fixtures, seedIDs))
		defer fixtureSrv.Close()
		cfg.LLMBaseURL = fixtureSrv.URL()
	}

	mem := secrets.NewMemoryStore()
	if err := mem.SaveLLMAPIKey(ctx, apiKey); err != nil {
		addTag(&out.Tags, "secret_error")
		return out
	}
	var profileOverride *llm.ContextProfile
	if c.MaxContextTokens != nil || c.MaxFeedbackExamples != nil {
		p := llm.ContextProfileForModel(cfg.LLMBackend, cfg.LLMModel)
		if p.Backend == llm.BackendOllama {
			p = llm.ConservativeContextProfile()
		} else {
			if c.MaxContextTokens != nil {
				p.MaxContextTokens = *c.MaxContextTokens
			}
			if c.MaxFeedbackExamples != nil {
				p.MaxFeedbackExamples = *c.MaxFeedbackExamples
			}
		}
		profileOverride = &p
	}
	orch, err := pipeline.NewOrchestrator(pipeline.OrchestratorOptions{
		Store:                  st,
		WeChat:                 backend,
		Config:                 pipeline.ConfigFunc(func() config.Config { return cfg }),
		Secrets:                mem,
		Events:                 evalSink{},
		Now:                    func() time.Time { return now },
		ContextProfileOverride: profileOverride,
	})
	if err != nil {
		addTag(&out.Tags, "orchestrator_error")
		return out
	}
	defer func() { _ = orch.Close() }()

	mode := strings.TrimSpace(c.Mode)
	if mode == "" {
		mode = "incremental"
	}
	started := time.Now()
	res, runErr := orch.RunSync(ctx, pipeline.SyncRequest{
		Mode: mode, Trigger: "manual", Now: now, LookbackHours: c.LookbackHours,
	})
	out.DurationMS = float64(time.Since(started).Microseconds()) / 1000.0
	if runErr != nil || res == nil {
		addTag(&out.Tags, "sync_error")
		out.SessionsFailed = len(c.Sessions)
		return out
	}
	out.SessionsFailed = res.SessionsFailed
	// Native multimodal fixtures that never matched (e.g. wrong img_k ordering)
	// must fail the case even when the default empty response happens to pass.
	if fixtureSrv != nil {
		for i, fx := range c.Fixtures {
			selectorCount := fixtureSrv.fixtureSelectorCount(i)
			matchedCount := fixtureSrv.fixtureRequirementMatchCount(i)
			expectPositive := fx.ExpectMatches == nil || *fx.ExpectMatches > 0
			if hasFixtureImageConstraints(fx) && matchedCount == 0 && expectPositive {
				addTag(&out.Tags, fmt.Sprintf("native_image_fixture_unmatched_%d", i))
			}
			if hasFeedbackFixtureConstraints(fx) && matchedCount == 0 && expectPositive && !hasFixtureImageConstraints(fx) {
				addTag(&out.Tags, fmt.Sprintf("feedback_fixture_unmatched_%d", i))
			}
			if hasStructuredFixtureConstraints(fx) && !hasFeedbackFixtureConstraints(fx) && matchedCount == 0 && expectPositive {
				addTag(&out.Tags, fmt.Sprintf("structured_fixture_unmatched_%d", i))
			}
			if fx.ExpectMatches != nil && selectorCount != *fx.ExpectMatches {
				addTag(&out.Tags, fmt.Sprintf("fixture_match_count_mismatch_%d", i))
			}
			hasAssertions := hasStructuredFixtureConstraints(fx) || hasFixtureImageConstraints(fx)
			if hasAssertions && fx.ExpectMatches != nil &&
				(matchedCount != *fx.ExpectMatches ||
					(*fx.ExpectMatches > 0 && selectorCount > 0 && matchedCount < selectorCount)) {
				addTag(&out.Tags, fmt.Sprintf("fixture_requirements_mismatch_%d", i))
			}
		}
	}

	tasks, _, listErr := st.ListTasks(context.Background(), store.TaskFilter{})
	if listErr != nil {
		addTag(&out.Tags, "list_tasks_error")
		return out
	}
	seedSet := map[string]bool{}
	for _, id := range seedIDs {
		seedSet[id] = true
	}
	created := make([]store.Task, 0)
	finalByID := map[string]store.Task{}
	for _, task := range tasks {
		finalByID[task.ID] = task
		if !seedSet[task.ID] {
			created = append(created, task)
		}
	}
	out.TasksCreated = len(created)

	// One-to-one matching of expected created tasks against actual new tasks.
	usedCreated := make([]bool, len(created))
	matchedTasks := 0
	for _, exp := range c.Expected.Tasks {
		found := -1
		for i := range created {
			if usedCreated[i] {
				continue
			}
			if taskMatchesExpected(created[i], exp, now) {
				found = i
				break
			}
		}
		deadlineChecked := hasTaskDeadlineConstraint(exp)
		if deadlineChecked {
			out.DeadlineChecks++
		}
		if found >= 0 {
			usedCreated[found] = true
			matchedTasks++
			if deadlineChecked {
				final := created[found]
				if _, ok := deadlineConstraintOnTask(final, exp.DeadlineDate, exp.DeadlineTime, exp.DeadlineTimeEmpty, exp.NoDeadline); !ok {
					out.BadDeadline++
				}
			}
		} else {
			addTag(&out.Tags, "expected_task_miss")
			if deadlineChecked {
				out.BadDeadline++
			}
		}
	}
	out.Matched += matchedTasks
	out.Expected += len(c.Expected.Tasks)
	out.Produced += len(created)
	seenKeys := map[string]int{}
	for _, task := range created {
		key := strings.ToLower(strings.TrimSpace(task.Title)) + "|" + task.SourceTalker + "|" + task.DeadlineDate
		if seenKeys[key] > 0 {
			out.Duplicates++
		}
		seenKeys[key]++
	}
	for i := range created {
		if usedCreated[i] {
			continue
		}
		addTag(&out.Tags, "unexpected_task")
		if c.Expected.ForbidAttribution || strings.Contains(c.Category, "group") || strings.Contains(c.Category, "ocr") {
			out.FalseAttribution++
		}
	}

	// Seed/update evaluation.
	finalSeeds := make([]store.Task, len(seeds))
	for i, sd := range seeds {
		if final, ok := finalByID[sd.ID]; ok {
			finalSeeds[i] = final
		} else {
			finalSeeds[i] = sd
		}
	}
	matchedSeed := make([]bool, len(seeds))
	matchedUpdates := 0
	for _, eu := range c.Expected.Updates {
		out.Expected++
		if eu.Seed < 0 || eu.Seed >= len(seeds) {
			addTag(&out.Tags, "invalid_update_expectation")
			continue
		}
		init := seeds[eu.Seed]
		final := finalSeeds[eu.Seed]
		if hasUpdateDeadlineConstraint(eu) {
			out.DeadlineChecks++
		}
		deadlineOK := true
		if hasUpdateDeadlineConstraint(eu) {
			_, deadlineOK = updateDeadlineOK(init, final, eu)
			if !deadlineOK {
				out.BadDeadline++
			}
		}
		otherOK := seedUpdateMatches(init, final, eu, now)
		changed := !taskContentEqual(init, final)
		if changed && otherOK && deadlineOK {
			matchedUpdates++
			matchedSeed[eu.Seed] = true
		} else {
			addTag(&out.Tags, "expected_update_miss")
		}
	}
	out.Matched += matchedUpdates

	changedSeeds := 0
	for i := range seeds {
		if taskContentEqual(seeds[i], finalSeeds[i]) {
			continue
		}
		changedSeeds++
		if !matchedSeed[i] {
			addTag(&out.Tags, "unexpected_update")
		}
	}
	out.SeedsChanged = changedSeeds
	out.Produced += changedSeeds
	if changedSeeds > 0 && c.Expected.ForbidAttribution {
		out.FalseAttribution++
	}
	for _, idx := range c.Expected.UnchangedSeeds {
		if idx < 0 || idx >= len(seeds) {
			addTag(&out.Tags, "invalid_unchanged_seed")
			continue
		}
		if !taskContentEqual(seeds[idx], finalSeeds[idx]) {
			addTag(&out.Tags, "unchanged_seed_mutated")
		}
	}

	// Run-stat and watermark invariants.
	checkIntStat := func(label string, got int, want *int) {
		if want != nil && got != *want {
			addTag(&out.Tags, "stat_mismatch_"+label)
		}
	}
	checkIntStat("sessions_scanned", res.SessionsScanned, c.Expected.SessionsScanned)
	checkIntStat("sessions_deferred", res.SessionsDeferred, c.Expected.SessionsDeferred)
	checkIntStat("sessions_failed", res.SessionsFailed, c.Expected.SessionsFailed)
	checkIntStat("watermarks_advanced", res.WatermarksAdvanced, c.Expected.WatermarksAdvanced)
	checkIntStat("skipped_voice_messages", res.SkippedVoiceMessages, c.Expected.SkippedVoiceMessages)
	checkIntStat("llm_calls", res.LLMCalls, c.Expected.LLMCalls)
	if c.Expected.NoNewTasks && len(created) > 0 {
		addTag(&out.Tags, "unexpected_task")
	}
	for _, talker := range c.Expected.WatermarksUnchanged {
		before := beforeWMs[talker]
		after, werr := st.GetWatermark(context.Background(), evalAccount, talker)
		same := false
		if werr == nil {
			if before == nil && after == nil {
				same = true
			} else if before != nil && after != nil && before.LastSeq == after.LastSeq && before.LastTS == after.LastTS {
				same = true
			}
		}
		if !same {
			addTag(&out.Tags, "watermark_mutated")
		}
	}

	// Final SQLite watermark / session_sync_state / total task assertions.
	if c.Expected.TotalTasks != nil && len(tasks) != *c.Expected.TotalTasks {
		addTag(&out.Tags, "total_tasks_mismatch")
	}
	for _, expWM := range c.Expected.WatermarksFinal {
		talker := strings.TrimSpace(expWM.Talker)
		wantTS, ok := parseExpectedTime(expWM.Time, now)
		if talker == "" || (!ok && strings.TrimSpace(expWM.Time) != "") {
			addTag(&out.Tags, "invalid_expected_watermark")
			continue
		}
		got, werr := st.GetWatermark(context.Background(), evalAccount, talker)
		if werr != nil || got == nil || got.LastSeq != expWM.Seq || got.LastTS != wantTS {
			addTag(&out.Tags, "final_watermark_mismatch_"+talker)
		}
	}
	for _, expState := range c.Expected.SessionSyncStates {
		talker := strings.TrimSpace(expState.Talker)
		if talker == "" {
			addTag(&out.Tags, "invalid_expected_sync_state")
			continue
		}
		got, serr := st.GetSessionSyncState(context.Background(), evalAccount, talker)
		if serr != nil || got == nil {
			addTag(&out.Tags, "final_sync_state_missing_"+talker)
			continue
		}
		if got.PendingFloorTS != expState.PendingFloorTS || got.LastStatus != expState.LastStatus {
			addTag(&out.Tags, "final_sync_state_mismatch_"+talker)
		}
		if expState.LastErrorCode != "" && got.LastErrorCode != expState.LastErrorCode {
			addTag(&out.Tags, "final_sync_state_error_code_mismatch_"+talker)
		}
		if expState.ConsecutiveFailures != nil && got.ConsecutiveFailures != *expState.ConsecutiveFailures {
			addTag(&out.Tags, "final_sync_state_failures_mismatch_"+talker)
		}
	}
	out.Passed = len(out.Tags) == 0 && matchedTasks == len(c.Expected.Tasks) && matchedUpdates == len(c.Expected.Updates)
	return out
}

func hasTaskDeadlineConstraint(e ExpectedTask) bool {
	return e.NoDeadline || e.DeadlineDate != "" || e.DeadlineTime != "" || e.DeadlineTimeEmpty
}

func deadlineConstraintOnTask(task store.Task, date, timeStr string, timeEmpty, noDeadline bool) (bool, bool) {
	checked := false
	if noDeadline {
		checked = true
		if strings.TrimSpace(task.Deadline) != "" || strings.TrimSpace(task.DeadlineDate) != "" || strings.TrimSpace(task.DeadlineTime) != "" {
			return checked, false
		}
	}
	if date != "" {
		checked = true
		if task.DeadlineDate != date {
			return checked, false
		}
	}
	if timeStr != "" {
		checked = true
		if task.DeadlineTime != timeStr {
			return checked, false
		}
	}
	if timeEmpty {
		checked = true
		if task.DeadlineTime != "" {
			return checked, false
		}
	}
	if !checked {
		return false, true
	}
	return checked, true
}

func hasUpdateDeadlineConstraint(e ExpectedUpdate) bool {
	return e.DeadlineUnchanged || e.DeadlineDate != "" || e.DeadlineTime != "" || e.DeadlineTimeEmpty
}

func updateDeadlineOK(init, final store.Task, e ExpectedUpdate) (bool, bool) {
	if e.DeadlineUnchanged {
		if init.Deadline != final.Deadline || init.DeadlineDate != final.DeadlineDate || init.DeadlineTime != final.DeadlineTime || init.DeadlineAt != final.DeadlineAt {
			return true, false
		}
	}
	checked := e.DeadlineUnchanged
	if e.DeadlineDate != "" {
		checked = true
		if final.DeadlineDate != e.DeadlineDate {
			return checked, false
		}
	}
	if e.DeadlineTime != "" {
		checked = true
		if final.DeadlineTime != e.DeadlineTime {
			return checked, false
		}
	}
	if e.DeadlineTimeEmpty {
		checked = true
		if final.DeadlineTime != "" {
			return checked, false
		}
	}
	return checked, true
}

func containsAll(hay string, needles []string) bool {
	for _, n := range needles {
		if n != "" && !strings.Contains(hay, n) {
			return false
		}
	}
	return true
}

func containsNone(hay string, needles []string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(hay, n) {
			return false
		}
	}
	return true
}

func parseExpectedTime(raw string, fallback time.Time) (int64, bool) {
	if strings.TrimSpace(raw) == "" {
		return 0, false
	}
	t, err := parseCaseTime(raw, fallback)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

func taskMatchesExpected(task store.Task, e ExpectedTask, now time.Time) bool {
	if !containsAll(task.Title, e.TitleContains) || !containsNone(task.Title, e.TitleNotContains) {
		return false
	}
	if !containsAll(task.Detail, e.DetailContains) || !containsNone(task.Detail, e.DetailNotContains) {
		return false
	}
	if _, ok := deadlineConstraintOnTask(task, e.DeadlineDate, e.DeadlineTime, e.DeadlineTimeEmpty, e.NoDeadline); !ok {
		return false
	}
	if e.Priority != "" && task.Priority != e.Priority {
		return false
	}
	if e.SourceTalker != "" && task.SourceTalker != e.SourceTalker {
		return false
	}
	if e.SourceSeq > 0 && task.SourceSeq != e.SourceSeq {
		return false
	}
	if strings.TrimSpace(e.SourceTime) != "" {
		want, ok := parseExpectedTime(e.SourceTime, now)
		if !ok || task.SourceTime != want {
			return false
		}
	}
	return true
}

func seedUpdateMatches(init, final store.Task, e ExpectedUpdate, now time.Time) bool {
	if !containsAll(final.Detail, e.AppendContains) || !containsNone(final.Detail, e.AppendNotContains) {
		return false
	}
	if e.Priority != "" && final.Priority != e.Priority {
		return false
	}
	if e.SourceSeq > 0 && final.SourceSeq != e.SourceSeq {
		return false
	}
	if strings.TrimSpace(e.SourceTime) != "" {
		want, ok := parseExpectedTime(e.SourceTime, now)
		if !ok || final.SourceTime != want {
			return false
		}
	}
	return true
}

func taskContentEqual(a, b store.Task) bool {
	return a.Title == b.Title &&
		a.Detail == b.Detail &&
		a.Status == b.Status &&
		a.Priority == b.Priority &&
		a.Deadline == b.Deadline &&
		a.DeadlineAt == b.DeadlineAt &&
		a.DeadlineDate == b.DeadlineDate &&
		a.DeadlineTime == b.DeadlineTime &&
		a.LeadDays == b.LeadDays &&
		a.LeadCategory == b.LeadCategory &&
		a.EarlyStartDate == b.EarlyStartDate &&
		a.SourceSeq == b.SourceSeq &&
		a.SourceTime == b.SourceTime
}

type evalMetrics struct {
	Cases                int     `json:"cases"`
	CasesPassed          int     `json:"cases_passed"`
	ExpectedItems        int     `json:"expected_items"`
	MatchedItems         int     `json:"matched_items"`
	ProducedItems        int     `json:"produced_items"`
	Recall               float64 `json:"recall"`
	Precision            float64 `json:"precision"`
	FalseAttributionRate float64 `json:"false_attribution_rate"`
	BadDeadlineRate      float64 `json:"bad_deadline_rate"`
	DupRate              float64 `json:"dup_rate"`
	FailureRate          float64 `json:"failure_rate"`
	P95LatencyMS         float64 `json:"p95_latency_ms"`
	SessionsTotal        int     `json:"sessions_total"`
	SessionsFailed       int     `json:"sessions_failed"`
}

type evalThresholds struct {
	MinRecall           float64 `json:"recall_min"`
	MinPrecision        float64 `json:"precision_min"`
	MaxFalseAttribution float64 `json:"false_attribution_rate_max"`
	MaxBadDeadline      float64 `json:"bad_deadline_rate_max"`
	MaxDup              float64 `json:"dup_rate_max"`
	MaxFailure          float64 `json:"failure_rate_max"`
	MaxP95LatencyMS     float64 `json:"p95_latency_ms_max"`
}

func defaultThresholds() evalThresholds {
	return evalThresholds{
		MinRecall: 0.99, MinPrecision: 0.99,
		MaxFalseAttribution: 0.01, MaxBadDeadline: 0.01,
		MaxDup: 0.01, MaxFailure: 0.05, MaxP95LatencyMS: 2000,
	}
}

func computeMetrics(outcomes []evalOutcome) evalMetrics {
	m := evalMetrics{Cases: len(outcomes)}
	var falseAttr, badDeadline, deadlineChecks, dups int
	var latencies []float64
	for _, o := range outcomes {
		if o.Passed {
			m.CasesPassed++
		}
		m.ExpectedItems += o.Expected
		m.MatchedItems += o.Matched
		m.ProducedItems += o.Produced
		falseAttr += o.FalseAttribution
		badDeadline += o.BadDeadline
		deadlineChecks += o.DeadlineChecks
		dups += o.Duplicates
		m.SessionsTotal += o.SessionsTotal
		m.SessionsFailed += o.SessionsFailed
		latencies = append(latencies, o.DurationMS)
	}
	ratio := func(num, den int) float64 {
		if den <= 0 {
			if num == 0 {
				return 0
			}
			return 1
		}
		return float64(num) / float64(den)
	}
	if m.ExpectedItems == 0 {
		m.Recall = 1
	} else {
		m.Recall = ratio(m.MatchedItems, m.ExpectedItems)
	}
	if m.ProducedItems == 0 {
		m.Precision = 1
	} else {
		m.Precision = ratio(m.MatchedItems, m.ProducedItems)
	}
	m.FalseAttributionRate = ratio(falseAttr, m.ProducedItems)
	m.BadDeadlineRate = ratio(badDeadline, deadlineChecks)
	m.DupRate = ratio(dups, m.ProducedItems)
	m.FailureRate = ratio(m.SessionsFailed, m.SessionsTotal)
	if len(latencies) > 0 {
		sort.Float64s(latencies)
		idx := int(float64(len(latencies))*0.95+0.999999) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(latencies) {
			idx = len(latencies) - 1
		}
		m.P95LatencyMS = latencies[idx]
	}
	return m
}

func thresholdsPass(m evalMetrics, t evalThresholds) bool {
	return m.Recall >= t.MinRecall &&
		m.Precision >= t.MinPrecision &&
		m.FalseAttributionRate <= t.MaxFalseAttribution &&
		m.BadDeadlineRate <= t.MaxBadDeadline &&
		m.DupRate <= t.MaxDup &&
		m.FailureRate <= t.MaxFailure &&
		m.P95LatencyMS <= t.MaxP95LatencyMS
}
