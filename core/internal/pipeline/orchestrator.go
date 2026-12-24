package pipeline

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/reminders"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

// ErrSyncInProgress indicates another sync run currently holds the single-flight lock.
var ErrSyncInProgress = errors.New("pipeline: sync already in progress")

// ErrShuttingDown indicates the orchestrator no longer accepts runs.
var ErrShuttingDown = errors.New("pipeline: orchestrator shutting down")

// SyncInProgressError reports the currently running sync run ID.
type SyncInProgressError struct {
	RunID string
}

func (e *SyncInProgressError) Error() string {
	if e.RunID != "" {
		return "pipeline: sync already in progress (" + e.RunID + ")"
	}
	return ErrSyncInProgress.Error()
}

func (e *SyncInProgressError) Unwrap() error { return ErrSyncInProgress }

// WeChatBackend abstracts decrypted WeChat reads for the orchestrator.
type WeChatBackend interface {
	ResolveAccount(wxid string) (*wechat.Account, error)
	DecryptAccount(ctx context.Context, wxid string, opts wechat.DecryptOptions) (*wechat.DecryptReport, error)
	ListSessions(ctx context.Context, wxid string) ([]wechat.Session, error)
	GetMessages(ctx context.Context, wxid, talker string, q wechat.MessageQuery) ([]wechat.Message, error)
}

// SelfAliasProvider optionally resolves human-readable aliases for the
// signed-in account so group prompts can identify the user by name. Optional
// so existing WeChatBackend test doubles require no changes.
type SelfAliasProvider interface {
	SelfAliases(ctx context.Context, wxid, talkerID string) []string
}

// TaskExtractor extracts structured task suggestions from one conversation digest.
type TaskExtractor interface {
	ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error)
}

// ImageReader optionally decrypts WeChat image messages for vision extraction.
type ImageReader interface {
	ReadDecryptedImage(ctx context.Context, wxid, imageID, talkerID string, ts int64) (*wechat.DecodedImage, error)
}

// ImageExtractor optionally extracts task suggestions from image payloads.
type ImageExtractor interface {
	ExtractFromImage(ctx context.Context, req llm.ImageExtractRequest) ([]llm.TaskSuggestion, error)
}

const maxVisionImageBytes = 2 * 1024 * 1024

// ExtractorFactory builds an extractor for a sync run.
type ExtractorFactory func(ctx context.Context, cfg config.Config, apiKey string) (TaskExtractor, error)

// EventSink publishes SSE events (task.changed, sync.progress, sync.completed, ...).
type EventSink interface {
	Publish(event string, data any)
}

// ConfigProvider supplies the current non-secret configuration snapshot.
type ConfigProvider interface {
	Current() config.Config
}

// ConfigFunc adapts a function to ConfigProvider.
type ConfigFunc func() config.Config

// Current implements ConfigProvider.
func (f ConfigFunc) Current() config.Config { return f() }

// APIKeyProvider resolves the configured LLM API key.
type APIKeyProvider interface {
	GetLLMAPIKey(ctx context.Context) (string, error)
}

// SyncRequest controls one sync run.
type SyncRequest struct {
	Mode          string // incremental (default) | rescan
	LookbackHours int
	Trigger       string // manual | schedule
	ForceDecrypt  bool
	Wxid          string
	Now           time.Time
}

// SyncResult summarizes a completed sync run. It never includes chat contents or keys.
type SyncResult struct {
	RunID              string   `json:"run_id"`
	Status             string   `json:"status"`
	Mode               string   `json:"mode"`
	Account            string   `json:"account,omitempty"`
	LookbackHours      int      `json:"lookback_hours,omitempty"`
	SessionsScanned    int      `json:"sessions_scanned"`
	SessionsWithNew    int      `json:"sessions_with_new"`
	SessionsFailed     int      `json:"sessions_failed"`
	TotalNewMessages   int      `json:"total_new_messages"`
	TasksCreated       int      `json:"tasks_created"`
	TasksDeduplicated  int      `json:"tasks_deduplicated"`
	LLMCalls           int      `json:"llm_calls"`
	WatermarksAdvanced int      `json:"watermarks_advanced"`
	ImagesSkipped      int      `json:"images_skipped,omitempty"`
	DurationMS         int64    `json:"duration_ms"`
	Errors             []string `json:"errors,omitempty"`
	Summary            string   `json:"summary,omitempty"`
}

// OrchestratorOptions configures NewOrchestrator.
type OrchestratorOptions struct {
	Store                 *store.Store
	WeChat                WeChatBackend
	Config                ConfigProvider
	Secrets               APIKeyProvider
	Events                EventSink
	Logger                *slog.Logger
	Now                   func() time.Time
	NewExtractor          ExtractorFactory
	Noise                 *NoiseFilter
	MaxMessagesPerSession int
	// SessionWorkers bounds concurrent per-session processing (default 3).
	SessionWorkers int
	// Reminders optionally mirrors newly created tasks to Apple Reminders in a
	// best-effort background pass when cfg.RemindersEnabled is true.
	Reminders reminders.SyncEngine
}

// Orchestrator executes single-flight incremental/rescan sync runs and
// maintains per-session watermarks.
type Orchestrator struct {
	store          *store.Store
	wechat         WeChatBackend
	config         ConfigProvider
	secrets        APIKeyProvider
	events         EventSink
	logger         *slog.Logger
	now            func() time.Time
	newExtractor   ExtractorFactory
	noise          *NoiseFilter
	maxPerSess     int
	sessionWorkers int
	reminders      reminders.SyncEngine

	mu           sync.Mutex
	running      bool
	runningRunID string
	closed       bool
	rootCtx      context.Context
	rootCancel   context.CancelFunc
	wg           sync.WaitGroup
	bgWG         sync.WaitGroup
}

// NewOrchestrator validates dependencies and creates an Orchestrator.
func NewOrchestrator(opts OrchestratorOptions) (*Orchestrator, error) {
	if opts.Store == nil {
		return nil, errors.New("pipeline: store is required")
	}
	if opts.WeChat == nil {
		return nil, errors.New("pipeline: wechat backend is required")
	}
	if opts.Config == nil {
		return nil, errors.New("pipeline: config provider is required")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	factory := opts.NewExtractor
	if factory == nil {
		factory = func(ctx context.Context, cfg config.Config, apiKey string) (TaskExtractor, error) {
			return DefaultExtractorFactory(cfg, apiKey)
		}
	}
	noise := opts.Noise
	if noise == nil {
		noise = NewNoiseFilter()
	}
	maxPerSess := opts.MaxMessagesPerSession
	if maxPerSess <= 0 {
		maxPerSess = 200
	}
	sessionWorkers := opts.SessionWorkers
	if sessionWorkers <= 0 {
		sessionWorkers = 3
	}
	if sessionWorkers > 16 {
		sessionWorkers = 16
	}
	rootCtx, rootCancel := context.WithCancel(context.Background())
	return &Orchestrator{
		store:          opts.Store,
		wechat:         opts.WeChat,
		config:         opts.Config,
		secrets:        opts.Secrets,
		events:         opts.Events,
		logger:         logger,
		now:            nowFn,
		newExtractor:   factory,
		noise:          noise,
		maxPerSess:     maxPerSess,
		sessionWorkers: sessionWorkers,
		reminders:      opts.Reminders,
		rootCtx:        rootCtx,
		rootCancel:     rootCancel,
	}, nil
}

// DefaultExtractorFactory builds the unified HTTP LLM client from config.
func DefaultExtractorFactory(cfg config.Config, apiKey string) (TaskExtractor, error) {
	return llm.NewClient(BuildLLMSettings(cfg, apiKey))
}

// BuildLLMSettings maps app config to llm.Settings.
func BuildLLMSettings(cfg config.Config, apiKey string) llm.Settings {
	attempts := cfg.LLMRetries + 1
	if attempts < 1 {
		attempts = 1
	}
	return llm.Settings{
		Backend:        cfg.LLMBackend,
		BaseURL:        cfg.LLMBaseURL,
		Model:          cfg.LLMModel,
		VisionModel:    cfg.VisionModel,
		APIKey:         apiKey,
		KeepAlive:      cfg.LLMKeepAlive,
		Timeout:        cfg.EffectiveTimeout(),
		MaxConcurrency: cfg.EffectiveConcurrency(),
		MaxAttempts:    attempts,
	}
}

// Running reports whether a sync run is currently active.
func (o *Orchestrator) Running() (bool, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.running, o.runningRunID
}

// Shutdown cancels in-flight background runs and waits for them to finish.
func (o *Orchestrator) Shutdown(ctx context.Context) error {
	o.mu.Lock()
	if !o.closed {
		o.closed = true
		o.rootCancel()
	}
	o.mu.Unlock()
	done := make(chan struct{})
	go func() {
		o.wg.Wait()
		o.bgWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close is an alias for Shutdown with a background timeout context.
func (o *Orchestrator) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return o.Shutdown(ctx)
}

func validateRequest(req *SyncRequest) error {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "incremental"
	}
	if mode != "incremental" && mode != "rescan" {
		return fmt.Errorf("%w: mode must be incremental or rescan", store.ErrInvalidInput)
	}
	req.Mode = mode
	trigger := strings.ToLower(strings.TrimSpace(req.Trigger))
	if trigger == "" {
		trigger = "manual"
	}
	req.Trigger = trigger
	if req.LookbackHours < 0 || req.LookbackHours > 720 {
		return fmt.Errorf("%w: lookback_hours must be between 0 and 720", store.ErrInvalidInput)
	}
	return nil
}

// captureRuntime snapshots the non-secret config and LLM API key together so
// one sync run never pairs a new config with a stale key or vice versa.
func (o *Orchestrator) captureRuntime() (config.Config, string, error) {
	cfg := o.config.Current()
	if o.secrets == nil {
		return cfg, "", nil
	}
	key, err := o.secrets.GetLLMAPIKey(context.Background())
	if err != nil {
		return cfg, "", errors.New("load LLM API key failed")
	}
	return cfg, key, nil
}

// StartSync acquires the single-flight lock, records a running sync_run and
// executes the sync asynchronously. The returned run has status "running".
func (o *Orchestrator) StartSync(req SyncRequest) (*store.SyncRun, error) {
	if err := validateRequest(&req); err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return nil, ErrShuttingDown
	}
	if o.running {
		return nil, &SyncInProgressError{RunID: o.runningRunID}
	}
	cfg, apiKey, keyErr := o.captureRuntime()
	started := o.now()
	run, err := o.store.CreateSyncRun(context.Background(), store.SyncRun{
		Mode:          req.Mode,
		Trigger:       req.Trigger,
		Status:        "running",
		LookbackHours: req.LookbackHours,
		StartedAt:     started.Unix(),
	})
	if err != nil {
		return nil, err
	}
	o.running = true
	o.runningRunID = run.ID
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		defer o.clearRunning()
		_, _ = o.execute(o.rootCtx, req, run, cfg, apiKey, keyErr)
	}()
	return &run, nil
}

func (o *Orchestrator) clearRunning() {
	o.mu.Lock()
	o.running = false
	o.runningRunID = ""
	o.mu.Unlock()
}

// RunSync executes one sync synchronously using the same single-flight lock.
func (o *Orchestrator) RunSync(ctx context.Context, req SyncRequest) (*SyncResult, error) {
	if err := validateRequest(&req); err != nil {
		return nil, err
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, ErrShuttingDown
	}
	if o.running {
		rid := o.runningRunID
		o.mu.Unlock()
		return nil, &SyncInProgressError{RunID: rid}
	}
	cfg, apiKey, keyErr := o.captureRuntime()
	started := o.now()
	run, err := o.store.CreateSyncRun(ctx, store.SyncRun{
		Mode:          req.Mode,
		Trigger:       req.Trigger,
		Status:        "running",
		LookbackHours: req.LookbackHours,
		StartedAt:     started.Unix(),
	})
	if err != nil {
		o.mu.Unlock()
		return nil, err
	}
	o.running = true
	o.runningRunID = run.ID
	o.wg.Add(1)
	o.mu.Unlock()
	defer o.clearRunning()
	defer o.wg.Done()

	runCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(o.rootCtx, cancel)
	defer stop()
	defer cancel()
	return o.execute(runCtx, req, run, cfg, apiKey, keyErr)
}

type sessionOutcome struct {
	scanned       bool
	withNew       bool
	failed        bool
	newMessages   int
	tasks         int
	deduped       int
	llmCalls      int
	advanced      bool
	created       []store.Task
	updated       int
	imagesSkipped int
	errMsg        string
}

func (o *Orchestrator) execute(ctx context.Context, req SyncRequest, run store.SyncRun, cfg config.Config, apiKey string, keyErr error) (res *SyncResult, retErr error) {
	start := o.now()
	now := req.Now
	if now.IsZero() {
		now = o.now()
	}
	res = &SyncResult{
		RunID:  run.ID,
		Mode:   req.Mode,
		Status: "completed",
	}
	finished := false
	var extractor TaskExtractor
	var extractorMu sync.Mutex
	var resMu sync.Mutex
	var createdTasks []store.Task
	var existingTasks []store.Task
	tasksUpdated := 0

	finish := func(fatal error) {
		if finished {
			return
		}
		finished = true
		extractorMu.Lock()
		if extractor != nil {
			if c, ok := extractor.(interface{ Close() }); ok {
				c.Close()
			}
			extractor = nil
		}
		extractorMu.Unlock()

		resMu.Lock()
		createdSnapshot := append([]store.Task(nil), createdTasks...)
		existingSnapshot := append([]store.Task(nil), existingTasks...)
		resMu.Unlock()
		alertTasks := buildAlertTasks(createdSnapshot, existingSnapshot, now)

		elapsed := o.now().Sub(start)
		res.DurationMS = elapsed.Milliseconds()
		if fatal != nil {
			res.Status = "failed"
			msg := sanitizeSyncError(fatal)
			res.Errors = append(res.Errors, msg)
			run.Error = msg
		} else if res.SessionsFailed > 0 {
			run.Error = fmt.Sprintf("%d session(s) failed; their watermarks were preserved for retry", res.SessionsFailed)
		}
		res.Summary = fmt.Sprintf(
			"sessions=%d with_new=%d failed=%d messages=%d tasks_created=%d duplicates=%d watermarks_advanced=%d",
			res.SessionsScanned, res.SessionsWithNew, res.SessionsFailed, res.TotalNewMessages,
			res.TasksCreated, res.TasksDeduplicated, res.WatermarksAdvanced,
		)
		run.Mode = req.Mode
		run.Trigger = req.Trigger
		run.Status = res.Status
		run.Account = res.Account
		run.LookbackHours = res.LookbackHours
		run.FinishedAt = o.now().Unix()
		run.DurationMS = elapsed.Milliseconds()
		run.SessionsScanned = res.SessionsScanned
		run.SessionsWithNew = res.SessionsWithNew
		run.SessionsFailed = res.SessionsFailed
		run.TotalNewMessages = res.TotalNewMessages
		run.TasksCreated = res.TasksCreated
		run.TasksDeduplicated = res.TasksDeduplicated
		run.LLMCalls = res.LLMCalls
		run.WatermarksAdvanced = res.WatermarksAdvanced
		run.Summary = res.Summary
		if err := o.store.FinishSyncRun(context.Background(), run); err != nil {
			o.logger.Error("finish sync run failed", "run_id", run.ID, "error", sanitizeSyncError(err))
		}
		o.publish("sync.completed", map[string]any{
			"run_id":              res.RunID,
			"status":              res.Status,
			"mode":                res.Mode,
			"account":             res.Account,
			"sessions_scanned":    res.SessionsScanned,
			"sessions_with_new":   res.SessionsWithNew,
			"sessions_failed":     res.SessionsFailed,
			"total_new_messages":  res.TotalNewMessages,
			"tasks_created":       res.TasksCreated,
			"tasks_deduplicated":  res.TasksDeduplicated,
			"llm_calls":           res.LLMCalls,
			"watermarks_advanced": res.WatermarksAdvanced,
			"duration_ms":         res.DurationMS,
			"error":               run.Error,
			"alert_tasks":         alertTasks,
		})
	}
	defer func() {
		if r := recover(); r != nil {
			o.logger.Error("sync panic recovered", "run_id", run.ID)
			retErr = errors.New("pipeline: internal sync error")
			finish(retErr)
		}
	}()

	// progress accepts pre-snapshotted counters so it never reads res fields
	// concurrently with worker updates.
	progressCounts := func(phase string, total, done, failed, tasks, newMsgs int) {
		o.publish("sync.progress", map[string]any{
			"run_id":             res.RunID,
			"phase":              phase,
			"sessions_total":     total,
			"sessions_done":      done,
			"sessions_failed":    failed,
			"tasks_created":      tasks,
			"total_new_messages": newMsgs,
		})
	}
	progress := func(phase string, total, done int) {
		progressCounts(phase, total, done, 0, 0, 0)
	}

	lookback := req.LookbackHours
	if lookback <= 0 {
		lookback = cfg.LookbackHours
	}
	if lookback <= 0 {
		lookback = 3
	}
	res.LookbackHours = lookback

	o.logger.Info("sync start", "run_id", run.ID, "mode", req.Mode, "trigger", req.Trigger)

	// 1. Resolve account.
	wxid := strings.TrimSpace(req.Wxid)
	if wxid == "" {
		wxid = strings.TrimSpace(cfg.WeChatAccount)
	}
	acc, err := o.wechat.ResolveAccount(wxid)
	if err != nil {
		retErr = err
		finish(err)
		return res, err
	}
	res.Account = acc.Wxid
	run.Account = acc.Wxid
	progress("decrypt", 0, 0)

	// 2. Incremental decrypt of core DBs (snapshot state cache).
	report, err := o.wechat.DecryptAccount(ctx, acc.Wxid, wechat.DecryptOptions{Force: req.ForceDecrypt})
	if err != nil {
		retErr = fmt.Errorf("decrypt account: %w", err)
		finish(retErr)
		return res, retErr
	}
	if report == nil || !report.OK {
		msg := "decrypt failed"
		if report != nil {
			msg = report.Message
			if len(report.Failed) > 0 {
				msg = fmt.Sprintf("decrypt failed for %d database(s)", len(report.Failed))
			}
		}
		retErr = errors.New(msg)
		finish(retErr)
		return res, retErr
	}
	progress("sessions", 0, 0)

	// 3. List and filter sessions.
	sessions, err := o.wechat.ListSessions(ctx, acc.Wxid)
	if err != nil {
		retErr = fmt.Errorf("list sessions: %w", err)
		finish(retErr)
		return res, retErr
	}
	sessions = o.filterSessions(sessions, cfg)

	// 4. Load existing tasks for prompt context and dedup.
	allTasks, _, err := o.store.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		retErr = fmt.Errorf("load tasks: %w", err)
		finish(retErr)
		return res, retErr
	}
	resMu.Lock()
	existingTasks = append(existingTasks[:0], allTasks...)
	resMu.Unlock()
	// Scope prompt context and dedup candidates to the synced account; manual
	// tasks (empty SourceAccount) remain visible because they are user-global.
	accountTasks := make([]store.Task, 0, len(allTasks))
	existingCandidates := map[dedupScopeKey][]DedupCandidate{}
	type openRefEntry struct {
		ref     llm.OpenTaskRef
		updated int64
	}
	openEntriesByScope := map[dedupScopeKey][]openRefEntry{}
	for _, t := range allTasks {
		if strings.TrimSpace(t.Title) == "" {
			continue
		}
		if sa := strings.TrimSpace(t.SourceAccount); sa != "" && sa != strings.TrimSpace(acc.Wxid) {
			continue
		}
		accountTasks = append(accountTasks, t)
		if t.SourceTalker != "" {
			scope := dedupScopeKey{account: strings.TrimSpace(t.SourceAccount), talker: strings.TrimSpace(t.SourceTalker)}
			existingCandidates[scope] = append(existingCandidates[scope], DedupCandidate{
				Title:        t.Title,
				DeadlineDate: t.DeadlineDate,
				Status:       t.Status,
				CompletedAt:  t.CompletedAt,
				UpdatedAt:    t.UpdatedAt,
			})
			if t.Status != "done" {
				openEntriesByScope[scope] = append(openEntriesByScope[scope], openRefEntry{
					ref: openTaskRefFromTask(t), updated: t.UpdatedAt,
				})
			}
		}
	}
	openTasksByScope := make(map[dedupScopeKey][]llm.OpenTaskRef, len(openEntriesByScope))
	for scope, entries := range openEntriesByScope {
		// Recently updated same-session open tasks first (stable for ties).
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].updated > entries[j].updated })
		if len(entries) > 8 {
			entries = entries[:8]
		}
		refs := make([]llm.OpenTaskRef, 0, len(entries))
		for _, e := range entries {
			refs = append(refs, e.ref)
		}
		openTasksByScope[scope] = refs
	}

	// Worker pool bounded by effective LLM concurrency.
	workers := cfg.EffectiveConcurrency()
	if workers < 1 {
		workers = 1
	}
	if workers > o.sessionWorkers {
		workers = o.sessionWorkers
	}
	if workers > len(sessions) && len(sessions) > 0 {
		workers = len(sessions)
	}
	if workers > 16 {
		workers = 16
	}

	// Sync-wide image budget: shared across all session workers when vision is
	// enabled, zero-cost when disabled.
	var imageBudget atomic.Int64
	if cfg.VisionEnabled {
		limit := cfg.VisionMaxImagesPerSync
		if limit < 1 {
			limit = 1
		}
		if limit > 20 {
			limit = 20
		}
		imageBudget.Store(int64(limit))
	}

	// Lazy extractor shared by workers.
	getExtractor := func() (TaskExtractor, error) {
		extractorMu.Lock()
		defer extractorMu.Unlock()
		if extractor != nil {
			return extractor, nil
		}
		if keyErr != nil {
			return nil, keyErr
		}
		ex, ferr := o.newExtractor(ctx, cfg, apiKey)
		if ferr != nil {
			return nil, ferr
		}
		if ex == nil {
			return nil, errors.New("LLM extractor unavailable")
		}
		extractor = ex
		return extractor, nil
	}

	doneSessions := 0
	totalSessions := len(sessions)
	floorTS := now.Unix() - int64(lookback)*3600
	if floorTS < 0 {
		floorTS = 0
	}

	updateProgress := func() {
		resMu.Lock()
		snapshotTotal := totalSessions
		done := doneSessions
		failed := res.SessionsFailed
		tasks := res.TasksCreated
		newMsgs := res.TotalNewMessages
		resMu.Unlock()
		progressCounts("analyzing", snapshotTotal, done, failed, tasks, newMsgs)
	}

	jobs := make(chan wechat.Session)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for sess := range jobs {
				talkerKey := strings.TrimSpace(sess.Username)
				scopeKey := dedupScopeKey{account: strings.TrimSpace(acc.Wxid), talker: talkerKey}
				sessionOpenTasks := append([]llm.OpenTaskRef(nil), openTasksByScope[scopeKey]...)
				out := o.processSession(
					ctx, acc.Wxid, acc.AccountDir, sess, req.Mode, floorTS, now, cfg,
					accountTasks, existingCandidates, sessionOpenTasks,
					getExtractor, o.maxPerSess, &imageBudget,
				)
				resMu.Lock()
				res.SessionsScanned++
				if out.withNew {
					res.SessionsWithNew++
				}
				if out.failed {
					res.SessionsFailed++
					if out.errMsg != "" && len(res.Errors) < 10 {
						res.Errors = append(res.Errors, out.errMsg)
					}
				}
				res.TotalNewMessages += out.newMessages
				res.TasksCreated += out.tasks
				res.TasksDeduplicated += out.deduped
				res.LLMCalls += out.llmCalls
				res.ImagesSkipped += out.imagesSkipped
				tasksUpdated += out.updated
				if len(out.created) > 0 {
					createdTasks = append(createdTasks, out.created...)
				}
				if out.advanced {
					res.WatermarksAdvanced++
				}
				doneSessions++
				resMu.Unlock()
				updateProgress()
			}
		}()
	}
	for _, sess := range sessions {
		select {
		case <-ctx.Done():
			break
		case jobs <- sess:
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()

	if err := ctx.Err(); err != nil {
		retErr = err
		if res.Errors == nil || len(res.Errors) == 0 {
			res.Errors = append(res.Errors, "sync canceled")
		}
		finish(err)
		return res, err
	}

	o.logger.Info("sync finish", "run_id", run.ID, "status", res.Status, "tasks_created", res.TasksCreated, "sessions_failed", res.SessionsFailed)
	finish(nil)
	if res.TasksCreated > 0 || tasksUpdated > 0 {
		o.startReminderSync()
	}
	return res, nil
}

// startReminderSync runs an opt-in best-effort background Apple Reminders
// mirror after a sync creates tasks. It never affects sync status, watermarks
// or API responses; errors are logged sanitized.
func (o *Orchestrator) startReminderSync() {
	if o.reminders == nil {
		return
	}
	cfg := o.config.Current()
	if !cfg.RemindersEnabled {
		return
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return
	}
	o.bgWG.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.bgWG.Done()
		ctx := o.rootCtx
		if ctx == nil {
			ctx = context.Background()
		}
		tasks, _, err := o.store.ListTasks(ctx, store.TaskFilter{})
		if err != nil {
			o.logger.Warn("reminders sync skipped", "error", sanitizeSyncError(err))
			return
		}
		report, err := o.reminders.Sync(ctx, cfg.RemindersListName, tasks)
		if err != nil {
			o.logger.Warn("reminders sync failed", "error", reminders.SanitizeError(err))
			return
		}
		if report != nil && len(report.Errors) > 0 {
			o.logger.Warn("reminders sync finished with errors",
				"errors", len(report.Errors), "created", report.Created, "updated", report.Updated, "completed", report.Completed)
		}
	}()
}

func normalizeSessionPatterns(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, raw := range list {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func sessionMatchesAny(patterns []string, s wechat.Session) bool {
	if len(patterns) == 0 {
		return false
	}
	talker := strings.ToLower(strings.TrimSpace(s.Username))
	name := strings.ToLower(strings.TrimSpace(s.DisplayName))
	for _, p := range patterns {
		if p == talker || (name != "" && p == name) ||
			strings.Contains(talker, p) || (name != "" && strings.Contains(name, p)) {
			return true
		}
	}
	return false
}

func (o *Orchestrator) filterSessions(sessions []wechat.Session, cfg config.Config) []wechat.Session {
	ignore := normalizeSessionPatterns(cfg.IgnoreSessions)
	watch := make(map[string]struct{}, len(cfg.WatchSessions))
	for _, w := range cfg.WatchSessions {
		if s := strings.TrimSpace(w); s != "" {
			watch[s] = struct{}{}
		}
	}
	seen := map[string]struct{}{}
	out := make([]wechat.Session, 0, len(sessions))
	for _, s := range sessions {
		talker := strings.TrimSpace(s.Username)
		if talker == "" {
			continue
		}
		if _, dup := seen[talker]; dup {
			continue
		}
		seen[talker] = struct{}{}
		// ignore_sessions takes precedence over watch_sessions and default rules.
		if sessionMatchesAny(ignore, s) {
			continue
		}
		if len(watch) > 0 {
			if _, ok := watch[talker]; !ok {
				// Legacy saved watch_sessions may hold exact display names; keep
				// an exact fallback (never substring matching).
				name := strings.TrimSpace(s.DisplayName)
				if name == "" {
					continue
				}
				if _, ok := watch[name]; !ok {
					continue
				}
			}
			out = append(out, s)
			continue
		}
		if s.IsHidden {
			continue
		}
		if o.noise != nil && o.noise.IgnoreTalker(talker, s.DisplayName) {
			continue
		}
		out = append(out, s)
	}
	if len(watch) == 0 && cfg.MaxSessions > 0 && len(out) > cfg.MaxSessions {
		out = out[:cfg.MaxSessions]
	}
	if len(out) > 500 {
		out = out[:500]
	}
	return out
}

type dedupScopeKey struct {
	account string
	talker  string
}

// messagePosition returns the lexicographically greatest (Time, Seq) pair so
// watermarks never mix a newer timestamp with an older sort_seq (or vice versa).
func messagePosition(msgs []wechat.Message) (maxSeq, maxTS int64) {
	for _, m := range msgs {
		if m.Time > maxTS || (m.Time == maxTS && m.Seq > maxSeq) {
			maxTS = m.Time
			maxSeq = m.Seq
		}
	}
	return maxSeq, maxTS
}

func positionAfter(ts, seq, wmTS, wmSeq int64) bool {
	if wmTS > 0 {
		return ts > wmTS || (ts == wmTS && seq > wmSeq)
	}
	return wmSeq > 0 && seq > wmSeq
}

func (o *Orchestrator) processSession(
	ctx context.Context,
	account string,
	accountDir string,
	sess wechat.Session,
	mode string,
	floorTS int64,
	now time.Time,
	cfg config.Config,
	accountTasks []store.Task,
	existing map[dedupScopeKey][]DedupCandidate,
	sessionOpenTasks []llm.OpenTaskRef,
	getExtractor func() (TaskExtractor, error),
	maxMessages int,
	imageBudget *atomic.Int64,
) sessionOutcome {
	var out sessionOutcome
	out.scanned = true
	talker := sess.Username
	if strings.TrimSpace(talker) == "" {
		return out
	}
	sessionName := sess.DisplayName
	if strings.TrimSpace(sessionName) == "" {
		sessionName = talker
	}
	isGroup := sess.IsGroup || strings.HasSuffix(talker, "@chatroom")

	wm, err := o.store.GetWatermark(ctx, account, talker)
	if err != nil {
		out.failed = true
		out.errMsg = "load watermark failed"
		return out
	}
	// Watermark pre-skip: in incremental mode a session whose newest known
	// message is strictly older than its saved watermark cannot have fresh
	// messages. Strict '<' preserves same-second higher-seq messages.
	if mode != "rescan" && wm != nil && wm.LastTS > 0 && sess.LastTimestamp > 0 && sess.LastTimestamp < wm.LastTS {
		return out
	}

	// Rescan and first-sync (no watermark) take the newest maxMessages window
	// so recent messages are never skipped when a busy chat exceeds the cap.
	// Incremental syncs with a watermark advance ascending from that watermark.
	q := wechat.MessageQuery{Limit: maxMessages, Latest: true}
	if mode == "rescan" {
		q.StartTime = floorTS
	} else if wm != nil && (wm.LastTS > 0 || wm.LastSeq > 0) {
		q.Latest = false
		if wm.LastTS > 0 {
			q.WatermarkTS = wm.LastTS
			q.WatermarkSeq = wm.LastSeq
		} else {
			q.AfterSeq = wm.LastSeq
		}
	} else {
		q.StartTime = floorTS
	}

	msgs, err := o.wechat.GetMessages(ctx, account, talker, q)
	if err != nil {
		out.failed = true
		out.errMsg = "read messages failed"
		return out
	}
	// Client-side watermark filtering (supports same-second boundary and seq resets).
	fresh := make([]wechat.Message, 0, len(msgs))
	for _, m := range msgs {
		if mode != "rescan" && wm != nil {
			if wm.LastTS > 0 {
				if m.Time < wm.LastTS || (m.Time == wm.LastTS && m.Seq <= wm.LastSeq) {
					continue
				}
			} else if wm.LastSeq > 0 && m.Seq <= wm.LastSeq {
				continue
			}
		}
		fresh = append(fresh, m)
	}
	if len(fresh) == 0 {
		return out
	}
	out.withNew = true
	out.newMessages = len(fresh)

	maxSeq, maxTS := messagePosition(fresh)

	// Rescan guard: a capped Latest window (len == maxMessages) may have skipped
	// older backlog. Only advance the incremental watermark when the window is
	// contiguous from the prior watermark (or when no prior watermark exists).
	advanceAllowed := true
	if q.Latest && maxMessages > 0 && len(msgs) >= maxMessages && len(msgs) > 0 &&
		wm != nil && (wm.LastTS > 0 || wm.LastSeq > 0) {
		oldest := msgs[0]
		if positionAfter(oldest.Time, oldest.Seq, wm.LastTS, wm.LastSeq) {
			// Window starts after the prior watermark; only allow advancing when
			// no unprocessed message exists between the watermark and the window.
			advanceAllowed = false
			probe := wechat.MessageQuery{Limit: 1, Latest: false}
			if wm.LastTS > 0 {
				probe.WatermarkTS = wm.LastTS
				probe.WatermarkSeq = wm.LastSeq
			} else {
				probe.AfterSeq = wm.LastSeq
			}
			if prev, perr := o.wechat.GetMessages(ctx, account, talker, probe); perr == nil {
				if len(prev) == 0 {
					// No message exists after the watermark before the window: the
					// window is contiguous from the prior watermark.
					advanceAllowed = true
				} else if prev[0].Time == oldest.Time && prev[0].Seq == oldest.Seq {
					// The very next unprocessed message after the watermark IS the
					// window's oldest message -> contiguous.
					advanceAllowed = true
				}
			}
		}
	}
	advanceTo := func(seq, ts int64) bool {
		if !advanceAllowed {
			return true
		}
		changed, aerr := o.store.AdvanceWatermark(ctx, account, talker, seq, ts)
		if aerr != nil {
			out.failed = true
			out.errMsg = "advance watermark failed"
			return false
		}
		if changed {
			out.advanced = true
		}
		return true
	}

	noiseKeywords := NormalizeNoiseKeywords(cfg.NoiseKeywords)
	scope := dedupScopeKey{account: strings.TrimSpace(account), talker: strings.TrimSpace(talker)}
	localCandidates := make([]DedupCandidate, 0)

	// Resolve merged self aliases once per group session: all configured
	// aliases (up to 16) participate in local matching; prompt display caps at 8.
	var selfNames []string
	if isGroup {
		if provider, ok := o.wechat.(SelfAliasProvider); ok {
			selfNames = provider.SelfAliases(ctx, account, talker)
		}
		selfNames = wechat.MergeSelfAliasesForMatching(cfg.SelfAliases, selfNames)
	}

	// Exact per-group mention_only_sessions gate runs BEFORE vision and
	// attachment extraction. Without any self-relevance signal, skip vision and
	// attachments; skip LLM entirely when no open personal tasks exist, or run
	// strictly in updates-only mode when they do.
	updatesOnly := false
	if isGroup && exactTalkerInList(cfg.MentionOnlySessions, talker) && !messagesHaveSelfSignal(fresh, selfNames) {
		if len(sessionOpenTasks) == 0 {
			advanceTo(maxSeq, maxTS)
			return out
		}
		updatesOnly = true
	}

	// processSuggestions validates, gates, filters, deduplicates and persists
	// model suggestions. resolve returns the exact evidence message position
	// (or ok=false to veto the suggestion). It returns false when persistence
	// failed and the caller must preserve the session watermark for retry.
	processSuggestions := func(suggestions []llm.TaskSuggestion, resolve func(llm.TaskSuggestion) (int64, int64, bool)) bool {
		for _, sug := range suggestions {
			sourceSeq, sourceTime, ok := resolve(sug)
			if !ok {
				continue
			}
			rawTitle := strings.Join(strings.Fields(redact.Scrub(strings.TrimSpace(sug.Title))), " ")
			if rawTitle == "" {
				continue
			}
			if ContainsNoiseKeyword(rawTitle, noiseKeywords) {
				continue
			}
			title := rawTitle
			if r := []rune(title); len(r) > 120 {
				title = string(r[:120])
			}
			detail := strings.Join(strings.Fields(redact.Scrub(strings.TrimSpace(sug.Detail))), " ")
			if r := []rune(detail); len(r) > 600 {
				detail = string(r[:600])
			}
			deadlineRaw := strings.TrimSpace(redact.Scrub(sug.Deadline))
			if r := []rune(deadlineRaw); len(r) > 80 {
				deadlineRaw = string(r[:80])
			}
			priority := normalizeSuggestionPriority(sug.Priority)
			if strings.HasPrefix(title, "[活动通知/可选]") {
				priority = "low"
			}
			task := store.Task{
				Title:            title,
				Detail:           detail,
				Status:           "todo",
				Priority:         priority,
				Platform:         "macos",
				SourceType:       "wechat",
				SourceAccount:    account,
				SourceTalker:     talker,
				SourceTalkerName: sessionName,
				SourceSeq:        sourceSeq,
				SourceTime:       sourceTime,
				Deadline:         deadlineRaw,
				CreatedAt:        now.Unix(),
				UpdatedAt:        now.Unix(),
			}
			// WeChat-extracted relative deadlines (明天/本周五) anchor on the
			// evidence message's sourceTime when available.
			createdRef := time.Time{}
			if sourceTime > 0 {
				createdRef = time.Unix(sourceTime, 0).In(now.Location())
			}
			ApplyLeadTimeWithReference(&task, createdRef, now)
			task.DedupHash = DedupHash(account, talker, task.Title, task.DeadlineDate)

			cands := existing[scope]
			if len(localCandidates) > 0 {
				combined := make([]DedupCandidate, 0, len(cands)+len(localCandidates))
				combined = append(combined, cands...)
				combined = append(combined, localCandidates...)
				cands = combined
			}
			if IsFuzzyDuplicateAt(task.Title, task.DeadlineDate, cands, now) {
				out.deduped++
				continue
			}
			created, err := o.store.CreateTask(ctx, task)
			if err != nil {
				if errors.Is(err, store.ErrDuplicateTask) {
					out.deduped++
					continue
				}
				// Task persistence failed: preserve this batch's watermark for clean retry.
				out.failed = true
				out.errMsg = "save task failed"
				return false
			}
			localCandidates = append(localCandidates, DedupCandidate{
				Title: created.Title, DeadlineDate: created.DeadlineDate,
				Status: created.Status, CompletedAt: created.CompletedAt, UpdatedAt: created.UpdatedAt,
			})
			if len(sessionOpenTasks) < 8 {
				sessionOpenTasks = append(sessionOpenTasks, openTaskRefFromTask(created))
			}
			out.tasks++
			EnrichTask(&created, now)
			out.created = append(out.created, created)
			o.publish("task.changed", map[string]any{"action": "created", "task": created})
		}
		return true
	}

	// Opt-in objective screenshot summarization (vision_enabled defaults false).
	// Captions live in a side table keyed by the original fresh slice index and
	// are NEVER written into Message.Content, so OCR text cannot spoof sender
	// authorship or group ownership evidence.
	imageSummaries := map[int]string{}
	if cfg.VisionEnabled && !updatesOnly {
		reader, _ := o.wechat.(ImageReader)
		if reader != nil {
			for idx, m := range fresh {
				if m.Type != 3 || strings.TrimSpace(m.ImageID) == "" {
					continue
				}
				if isIsolatedOthersMention(m) && !m.IsSelf {
					continue
				}
				if isGroup && !groupImageSelfRelevant(fresh, idx, m, selfNames) {
					continue
				}
				if ctx.Err() != nil {
					out.failed = true
					out.errMsg = "sync canceled"
					return out
				}
				if imageBudget != nil && imageBudget.Load() <= 0 {
					out.imagesSkipped++
					continue
				}
				img, rerr := reader.ReadDecryptedImage(ctx, account, m.ImageID, talker, m.Time)
				if rerr != nil {
					if ctx.Err() != nil {
						out.failed = true
						out.errMsg = "sync canceled"
						return out
					}
					// Missing/undecryptable/oversized images skip cleanly.
					continue
				}
				if img == nil || len(img.Data) == 0 || len(img.Data) > maxVisionImageBytes {
					continue
				}
				ex, gerr := getExtractor()
				if gerr != nil {
					out.failed = true
					out.errMsg = "LLM extractor unavailable: " + sanitizeSyncError(gerr)
					return out
				}
				summarizer, ok := ex.(llm.ImageSummarizer)
				if !ok {
					break
				}
				if imageBudget != nil {
					if imageBudget.Add(-1) < 0 {
						imageBudget.Add(1)
						out.imagesSkipped++
						continue
					}
				}
				mime := strings.TrimSpace(img.MIME)
				if mime == "" {
					mime = "image/jpeg"
				}
				senderName := strings.TrimSpace(m.Sender)
				if m.IsSelf {
					senderName = "我"
				} else if senderName == "" {
					senderName = sessionName
				}
				timeISO := strings.TrimSpace(m.TimeISO)
				if timeISO == "" && m.Time > 0 {
					timeISO = time.Unix(m.Time, 0).Format(time.RFC3339)
				}
				out.llmCalls++
				summaryRaw, serr := summarizer.SummarizeImage(ctx, llm.ImageSummaryRequest{
					SessionName:     sessionName,
					SenderName:      senderName,
					TimeISO:         timeISO,
					MIMEType:        mime,
					ImageBase64:     base64.StdEncoding.EncodeToString(img.Data),
					Strictness:      cfg.ExtractStrictness,
					Now:             now,
					IsGroup:         isGroup,
					SelfNames:       groupSelfNamesForPrompt(isGroup, selfNames),
					IsSelf:          m.IsSelf,
					AtSelf:          m.AtSelf,
					AtAll:           m.AtAll || m.AtAllMeta || m.AtAllText,
					HasOtherMention: m.HasOtherMention,
				})
				if serr != nil {
					if ctx.Err() != nil {
						out.failed = true
						out.errMsg = "sync canceled"
						return out
					}
					// Model timeout/network/parse errors fail the session and
					// preserve the watermark for retry.
					out.failed = true
					out.errMsg = "image summary failed: " + sanitizeSyncError(serr)
					return out
				}
				if summary := sanitizeImageSummary(summaryRaw); summary != "" {
					imageSummaries[idx] = summary
				}
			}
		}
	}

	// Deterministic 3-way noise filtering (actionable / context_only / noise),
	// configured keyword noise filtering, and side-table image summaries.
	// A type=3 image with a non-empty summary is actionable (bypassing
	// placeholderOnlyRe) so pure-image 1-on-1 notifications are never dropped.
	type keptEntry struct {
		origIdx int
		msg     wechat.Message
		cls     MessageClass
		summary string
	}
	kept := make([]keptEntry, 0, len(fresh))
	actionableCount := 0
	substantiveActionable := 0
	for i, m := range fresh {
		if m.Type == 10000 || m.Type == 10002 || m.Type == 47 {
			continue
		}
		summary := ""
		if m.Type == 3 {
			summary = imageSummaries[i]
		}
		cls := ClassifyMessage(m)
		if m.Type == 3 && summary != "" {
			cls = ClassActionable
		}
		if cls == ClassNoise {
			continue
		}
		if len(noiseKeywords) > 0 {
			if m.Type == 3 && summary != "" {
				if ContainsNoiseKeyword(summary, noiseKeywords) {
					continue
				}
			} else if ContainsNoiseKeyword(m.Content, noiseKeywords) {
				continue
			}
		}
		kept = append(kept, keptEntry{origIdx: i, msg: m, cls: cls, summary: summary})
		if cls == ClassActionable {
			actionableCount++
			if !(m.Type == 3 && summary != "" && isPureImageNoiseSummary(summary)) {
				substantiveActionable++
			}
		}
	}
	// Zero actionable messages, or only pure-error/bare-code images with no
	// actionable text/notification, drop everything and advance with zero LLM.
	if actionableCount == 0 || substantiveActionable == 0 {
		advanceTo(maxSeq, maxTS)
		return out
	}

	// Bounded read-only attachment text extraction (DOCX/XLSX/text PDF):
	// at most 3 attachments per session sync; errors are non-fatal and keep the
	// original "[文件] <name>" line intact. Skipped in mention-only updates-only
	// mode (no self-relevance signal).
	if !updatesOnly && cfg.AttachmentExtractEnabled && strings.TrimSpace(accountDir) != "" {
		used := 0
		for i := range kept {
			if used >= maxAttachmentsPerSession {
				break
			}
			m := &kept[i].msg
			if m.Type != 49 || m.AppMsgType != 6 || m.Attachment == nil {
				continue
			}
			fileName := strings.TrimSpace(m.Attachment.FileName)
			if fileName == "" {
				continue
			}
			used++
			// Match recorded FileSize to prevent cross-group same-filename mixups.
			path, lerr := wechat.LocateAttachmentFileWithSize(accountDir, fileName, m.Time, m.Attachment.FileSize)
			if lerr != nil {
				o.logger.Debug("attachment locate skipped", "error", sanitizeSyncError(lerr))
				continue
			}
			snippet, eerr := wechat.ExtractAttachmentTextContext(ctx, path, attachmentDigestMaxRunes)
			if eerr != nil {
				o.logger.Debug("attachment extract skipped", "error", sanitizeSyncError(eerr))
				continue
			}
			snippet = strings.TrimSpace(snippet)
			if snippet == "" {
				continue
			}
			safeName := redact.Scrub(fileName)
			m.Content = strings.TrimSpace(m.Content) + " [附件正文摘要（" + safeName + "）：" + snippet + "]"
		}
	}

	entries := make([]DigestEntry, len(kept))
	for i := range kept {
		entries[i] = DigestEntry{
			Msg:           kept[i].msg,
			ImageSummary:  kept[i].summary,
			OriginalIndex: kept[i].origIdx,
		}
	}
	batches := chunkDigestEntryBatches(sessionName, isGroup, entries)
	if len(batches) == 0 {
		advanceTo(maxSeq, maxTS)
		return out
	}
	openTitles, doneTitles := scopedPromptTitles(accountTasks, account, talker, now, 30, 25)

	for bi, batch := range batches {
		freshEnd := len(fresh) - 1
		if len(batch.OwnEntries) > 0 {
			freshEnd = batch.OwnEntries[len(batch.OwnEntries)-1].OriginalIndex
			if bi < len(batches)-1 && len(batches[bi+1].OwnEntries) > 0 {
				nextFirst := batches[bi+1].OwnEntries[0].OriginalIndex
				if nextFirst-1 >= freshEnd {
					// Include any noise between this batch and the next kept message.
					freshEnd = nextFirst - 1
				}
			}
		}
		if freshEnd < 0 {
			freshEnd = 0
		}
		if freshEnd >= len(fresh) {
			freshEnd = len(fresh) - 1
		}
		batchMaxSeq, batchMaxTS := messagePosition(fresh[:freshEnd+1])
		digest, metas := BuildDigestEntries(sessionName, isGroup, batch.Entries)
		if digest == "" {
			continue
		}
		lineIndex := make(map[int]DigestLineMeta, len(metas))
		for _, meta := range metas {
			lineIndex[meta.LineNum] = meta
		}
		selfMsgCount, atSelfCount, atAllCount := 0, 0, 0
		for _, ent := range batch.OwnEntries {
			m := ent.Msg
			if m.IsSelf {
				selfMsgCount++
			}
			if m.AtSelf {
				atSelfCount++
			}
			if m.AtAll || m.AtAllMeta || m.AtAllText {
				atAllCount++
			}
		}

		ex, err := getExtractor()
		if err != nil {
			out.failed = true
			out.errMsg = "LLM extractor unavailable: " + sanitizeSyncError(err)
			return out
		}
		out.llmCalls++
		openSnapshot := append([]llm.OpenTaskRef(nil), sessionOpenTasks...)
		if len(openSnapshot) > 8 {
			openSnapshot = openSnapshot[:8]
		}
		allowedUpdateIDs := make(map[string]struct{}, len(openSnapshot))
		for _, ref := range openSnapshot {
			if id := strings.TrimSpace(ref.ID); id != "" {
				allowedUpdateIDs[id] = struct{}{}
			}
		}
		resp, err := extractWithUpdates(ctx, ex, llm.ExtractRequest{
			Digest:             digest,
			ExistingOpenTitles: openTitles,
			DoneTitles:         doneTitles,
			SessionOpenTasks:   openSnapshot,
			Now:                now,
			Strictness:         cfg.ExtractStrictness,
			IsGroup:            isGroup,
			SelfNames:          append([]string(nil), selfNames...),
			SelfMsgCount:       selfMsgCount,
			AtSelfCount:        atSelfCount,
			AtAllCount:         atAllCount,
			UpdatesOnly:        updatesOnly,
			SelfRoleProfile:    cfg.SelfRoleProfile,
		})
		if err != nil {
			// Critical: LLM failure means DO NOT advance this session's watermark.
			out.failed = true
			out.errMsg = "LLM extraction failed: " + sanitizeSyncError(err)
			return out
		}
		if !updatesOnly && isGroup && len(resp.Tasks) > 0 {
			validStructure := false
			for _, sug := range resp.Tasks {
				if groupTaskAnchorStructurallyValid(sug, lineIndex) {
					validStructure = true
					break
				}
			}
			if !validStructure {
				// Distinguish malformed task objects/anchors from legitimate
				// empty results: fail the session and preserve the watermark.
				out.failed = true
				out.errMsg = "LLM extraction failed: malformed group task anchor structure"
				return out
			}
		}
		if !updatesOnly {
			resolve := func(sug llm.TaskSuggestion) (int64, int64, bool) {
				if isGroup {
					evidence, ok := verifyGroupTaskEvidence(sug, lineIndex, selfNames)
					if !ok {
						return 0, 0, false
					}
					return evidence.Seq, evidence.Time, true
				}
				return verifyPrivateTaskEvidence(sug, lineIndex, batchMaxSeq, batchMaxTS)
			}
			if !processSuggestions(resp.Tasks, resolve) {
				return out
			}
		}
		if len(resp.Updates) > 0 {
			if !o.applyTaskUpdates(ctx, account, talker, isGroup, resp.Updates, allowedUpdateIDs, lineIndex, sessionOpenTasks, now, &out) {
				return out
			}
		}
	}

	// Every digest batch's LLM extraction and persistence succeeded for this
	// session: advance the session watermark past all fresh messages (including
	// any trailing noise) as one atomic per-session decision.
	advanceTo(maxSeq, maxTS)
	return out
}

const (
	maxAttachmentsPerSession = 3
	attachmentDigestMaxRunes = 500
)

func previewRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// headTailPreview renders a bounded single-line preview keeping both the head
// and the tail of long details (<= max runes including the ellipsis).
func headTailPreview(s string, max int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 4 {
		return string(r[:max])
	}
	head := max * 2 / 3
	tail := max - head - 1
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

func openTaskRefFromTask(t store.Task) llm.OpenTaskRef {
	return llm.OpenTaskRef{
		ID:            t.ID,
		Title:         strings.TrimSpace(t.Title),
		DetailPreview: headTailPreview(t.Detail, 120),
		Deadline:      strings.TrimSpace(t.Deadline),
	}
}

// scopedPromptTitles builds bounded account-scoped title lists for the LLM
// prompt, prioritizing same-session tasks and recently updated entries so
// cross-account or stale task lists never blow the Ollama num_ctx budget.
func scopedPromptTitles(tasks []store.Task, account, talker string, now time.Time, maxOpen, maxDone int) ([]string, []string) {
	type item struct {
		title   string
		same    bool
		updated int64
		order   int
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	var open, done []item
	for i, t := range tasks {
		if strings.TrimSpace(t.Title) == "" {
			continue
		}
		if sa := strings.TrimSpace(t.SourceAccount); sa != "" && sa != account {
			continue
		}
		it := item{
			title:   t.Title,
			same:    talker != "" && strings.TrimSpace(t.SourceTalker) == talker,
			updated: t.UpdatedAt,
			order:   i,
		}
		if strings.EqualFold(strings.TrimSpace(t.Status), "done") {
			// Completed tasks older than 7 days never block fresh recurring
			// tasks, so omit them from the bounded prompt list too.
			ref := t.CompletedAt
			if ref <= 0 {
				ref = t.UpdatedAt
			}
			if ref > 0 && !now.IsZero() && now.Sub(time.Unix(ref, 0)) > completedDedupRetention {
				continue
			}
			done = append(done, it)
		} else {
			open = append(open, it)
		}
	}
	less := func(a, b item) bool {
		if a.same != b.same {
			return a.same
		}
		if a.updated != b.updated {
			return a.updated > b.updated
		}
		return a.order < b.order
	}
	pick := func(items []item, limit int) []string {
		if limit <= 0 || len(items) == 0 {
			return []string{}
		}
		sort.SliceStable(items, func(i, j int) bool { return less(items[i], items[j]) })
		out := make([]string, 0, limit)
		for _, it := range items {
			if len(out) >= limit {
				break
			}
			out = append(out, it.title)
		}
		return out
	}
	openTitles := pick(open, maxOpen)
	doneTitles := pick(done, maxDone)
	return openTitles, doneTitles
}

// extractWithUpdates uses the context-aware extractor method when available,
// falling back to the legacy ExtractTasks method for older implementations.
func extractWithUpdates(ctx context.Context, ex TaskExtractor, req llm.ExtractRequest) (llm.ExtractResponse, error) {
	switch e := ex.(type) {
	case interface {
		ExtractTasksWithUpdates(context.Context, llm.ExtractRequest) (llm.ExtractResponse, error)
	}:
		return e.ExtractTasksWithUpdates(ctx, req)
	case interface {
		ExtractWithUpdates(context.Context, llm.ExtractRequest) (llm.ExtractResponse, error)
	}:
		return e.ExtractWithUpdates(ctx, req)
	case interface {
		Extract(context.Context, llm.ExtractRequest) (llm.ExtractResponse, error)
	}:
		return e.Extract(ctx, req)
	}
	tasks, err := ex.ExtractTasks(ctx, req)
	if err != nil {
		return llm.ExtractResponse{}, err
	}
	return llm.ExtractResponse{Tasks: tasks}, nil
}

var errSkipTaskUpdate = errors.New("pipeline: skip task update")

// exactTalkerInList reports whether talker exactly equals one configured entry
// (never substring matching).
func exactTalkerInList(list []string, talker string) bool {
	t := strings.TrimSpace(talker)
	if t == "" {
		return false
	}
	for _, raw := range list {
		if strings.TrimSpace(raw) == t {
			return true
		}
	}
	return false
}

// messageHitsSelfAlias reports a case-insensitive substring match of a
// non-empty merged self alias in the sender-authored text only.
func messageHitsSelfAlias(m wechat.Message, aliases []string) bool {
	text := strings.ToLower(m.AuthoredText())
	if text == "" {
		return false
	}
	for _, raw := range aliases {
		a := strings.ToLower(strings.TrimSpace(raw))
		if a != "" && strings.Contains(text, a) {
			return true
		}
	}
	return false
}

// messageHasSelfSignal reports deterministic self-relevance evidence on one
// message: IsSelf, AtSelf, metadata @all, or a self-alias mention in authored
// text.
func messageHasSelfSignal(m wechat.Message, aliases []string) bool {
	if m.IsSelf || m.AtSelf || atAllMetaSignal(m) {
		return true
	}
	return messageHitsSelfAlias(m, aliases)
}

func messagesHaveSelfSignal(msgs []wechat.Message, aliases []string) bool {
	for _, m := range msgs {
		if messageHasSelfSignal(m, aliases) {
			return true
		}
	}
	return false
}

// groupImageSelfRelevant gates group vision extraction before any image read
// or vision LLM call. Images that only mention other members are skipped; all
// other group images require a self-relevance signal on the image itself or on
// an adjacent message (within ±2 messages and ±300s, same sender or self).
func groupImageSelfRelevant(fresh []wechat.Message, idx int, img wechat.Message, aliases []string) bool {
	if isIsolatedOthersMention(img) {
		return false
	}
	if messageHasSelfSignal(img, aliases) {
		return true
	}
	lo := idx - 2
	if lo < 0 {
		lo = 0
	}
	hi := idx + 2
	if hi >= len(fresh) {
		hi = len(fresh) - 1
	}
	imgSender := strings.TrimSpace(img.Sender)
	for j := lo; j <= hi; j++ {
		if j == idx {
			continue
		}
		adj := fresh[j]
		if img.Time > 0 && adj.Time > 0 {
			diff := img.Time - adj.Time
			if diff < 0 {
				diff = -diff
			}
			if diff > 300 {
				continue
			}
		}
		sameSender := adj.IsSelf || img.IsSelf || (imgSender != "" && strings.TrimSpace(adj.Sender) == imgSender)
		if !sameSender {
			continue
		}
		if messageHasSelfSignal(adj, aliases) {
			return true
		}
	}
	return false
}

func groupSelfNamesForPrompt(isGroup bool, names []string) []string {
	if !isGroup || len(names) == 0 {
		return nil
	}
	return append([]string(nil), names...)
}

var selfClaimMarkers = []string{
	"我来", "我负责", "我处理", "我测", "我做", "我写", "我改", "我修", "我发",
	"我买", "我订", "我去", "我跟进", "我完成", "我提交", "我准备", "我安排",
	"我确认", "我参加", "我联系", "我通知", "我汇报", "我承担", "我搞定",
	"我帮", "我弄", "我盯", "交给我", "归我", "我这边",
}

var selfClaimRe = regexp.MustCompile(`我[^，。；！？,.!?\s]{0,6}(来|负责|处理|测|做|写|改|修|发|买|订|去|跟进|完成|提交|准备|安排|确认|参加|联系|通知|汇报|承担|搞定|帮|弄|盯|跟)`)

// isSelfClaimMessage reports an explicit independent self-claim/commitment
// authored by the signed-in account (e.g. "出口我来测"), never a mere status
// update or unrelated self message.
func isSelfClaimMessage(m wechat.Message) bool {
	if !m.IsSelf {
		return false
	}
	if ClassifyMessage(m) != ClassActionable {
		return false
	}
	text := m.AuthoredText()
	if text == "" {
		text = m.Content
	}
	if !strings.Contains(text, "我") {
		return false
	}
	for _, kw := range selfClaimMarkers {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return selfClaimRe.MatchString(text)
}

// lineHasSelfRelevance reports whether a digest line carries deterministic
// self-relevance evidence for group ownership verification.
func lineHasSelfRelevance(m wechat.Message, selfNames []string) bool {
	if m.IsSelf || m.AtSelf || atAllMetaSignal(m) {
		return true
	}
	// Authored text @所有人 is a weak broadcast signal; it never overrides a
	// metadata others-mention (checked by isIsolatedOthersMention first).
	if m.AtAllText && !m.HasOtherMention {
		return true
	}
	return messageHitsSelfAlias(m, selfNames)
}

// verifyGroupTaskEvidence is the deterministic Go gate for group-chat task
// suggestions. It returns the exact evidence message to anchor SourceSeq /
// SourceTime on, or ok=false to veto the suggestion.
func metaIsPureErrorImage(meta DigestLineMeta) bool {
	return meta.Msg.Type == 3 && strings.TrimSpace(meta.ImageSummary) != "" && isPureImageNoiseSummary(meta.ImageSummary)
}

func groupTaskAnchorStructurallyValid(sug llm.TaskSuggestion, index map[int]DigestLineMeta) bool {
	if sug.Anchor <= 0 {
		return false
	}
	anchor, ok := index[sug.Anchor]
	if !ok || anchor.IsOverlap || anchor.Kind == ClassNoise {
		return false
	}
	return true
}

// verifyGroupTaskEvidence is the deterministic Go gate for group-chat task
// suggestions. It returns the exact evidence message to anchor SourceSeq /
// SourceTime on, or ok=false to veto the suggestion.
func verifyGroupTaskEvidence(sug llm.TaskSuggestion, index map[int]DigestLineMeta, selfNames []string) (wechat.Message, bool) {
	var zero wechat.Message
	if strings.EqualFold(strings.TrimSpace(sug.Ownership), "other") {
		return zero, false
	}
	if sug.Anchor <= 0 {
		return zero, false
	}
	anchor, ok := index[sug.Anchor]
	if !ok || anchor.IsOverlap || anchor.Kind == ClassNoise {
		return zero, false
	}
	if metaIsPureErrorImage(anchor) {
		return zero, false
	}
	// Collect valid support lines (non-overlap only).
	actionableSupports := make([]DigestLineMeta, 0, len(sug.Support))
	var selfClaim *DigestLineMeta
	for _, n := range sug.Support {
		if n <= 0 {
			continue
		}
		meta, ok := index[n]
		if !ok || meta.IsOverlap || meta.Kind == ClassNoise {
			continue
		}
		if meta.Kind != ClassActionable || metaIsPureErrorImage(meta) {
			continue
		}
		actionableSupports = append(actionableSupports, meta)
		if selfClaim == nil && isSelfClaimMessage(meta.Msg) {
			c := meta
			selfClaim = &c
		}
	}
	// Reading an image never grants ownership by itself. In group chats an
	// image anchor must still carry a real @我 / metadata @所有人 signal or an
	// explicit self-claim (never OCR text, because captions live in a side
	// table and never enter Message.Content/AuthoredText).
	if anchor.Msg.Type == 3 && strings.TrimSpace(anchor.ImageSummary) != "" {
		if !(anchor.Msg.AtSelf || atAllMetaSignal(anchor.Msg) || isSelfClaimMessage(anchor.Msg) || selfClaim != nil) {
			return zero, false
		}
	}
	// Weak ack anchor: require an actionable support line and run ownership
	// checks on that supporting request + anchor.
	if anchor.Kind == ClassContextOnly {
		if len(actionableSupports) == 0 {
			return zero, false
		}
		for _, sup := range actionableSupports {
			if isSelfClaimMessage(sup.Msg) {
				return sup.Msg, true
			}
			if isIsolatedOthersMention(sup.Msg) {
				if selfClaim != nil {
					return selfClaim.Msg, true
				}
				continue
			}
			if lineHasSelfRelevance(sup.Msg, selfNames) {
				return sup.Msg, true
			}
			if selfClaim != nil {
				return selfClaim.Msg, true
			}
		}
		return zero, false
	}
	// Hard veto on others-mention: only an explicit self-claim support line
	// overrides it, and the task anchors on that claim message.
	if isIsolatedOthersMention(anchor.Msg) {
		if selfClaim != nil {
			return selfClaim.Msg, true
		}
		return zero, false
	}
	if lineHasSelfRelevance(anchor.Msg, selfNames) {
		return anchor.Msg, true
	}
	// No self-relevance on the anchor (plain group chatter or a quoted
	// @所有人 that is not authored text): require an explicit self-claim.
	if selfClaim != nil {
		return selfClaim.Msg, true
	}
	return zero, false
}

// verifyPrivateTaskEvidence validates private-chat suggestions. Legacy
// extractors omitting anchor (0) keep batchMaxSeq/batchMaxTS compatibility.
func verifyPrivateTaskEvidence(sug llm.TaskSuggestion, index map[int]DigestLineMeta, fallbackSeq, fallbackTS int64) (int64, int64, bool) {
	if strings.EqualFold(strings.TrimSpace(sug.Ownership), "other") {
		return 0, 0, false
	}
	if sug.Anchor > 0 {
		meta, ok := index[sug.Anchor]
		if !ok || meta.IsOverlap || meta.Kind == ClassNoise || metaIsPureErrorImage(meta) {
			return 0, 0, false
		}
		return meta.Msg.Seq, meta.Msg.Time, true
	}
	return fallbackSeq, fallbackTS, true
}

func normalizeUpdatePriority(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "high", "urgent":
		return "high"
	case "low":
		return "low"
	case "normal", "medium", "med":
		return "normal"
	default:
		return ""
	}
}

// applyTaskUpdates safely appends LLM-provided updates to same-session open
// todos. Only task IDs present in the exact prompt snapshot (allowedUpdateIDs)
// are eligible; account/talker/status are re-verified before mutating; group
// updates anchored on out-of-range or isolated others-mention lines are
// rejected. Detail text is scrubbed and capped; status is never downgraded and
// tasks are never deleted.
func (o *Orchestrator) applyTaskUpdates(
	ctx context.Context,
	account, talker string,
	isGroup bool,
	updates []llm.TaskUpdate,
	allowedUpdateIDs map[string]struct{},
	index map[int]DigestLineMeta,
	sessionOpenTasks []llm.OpenTaskRef,
	now time.Time,
	out *sessionOutcome,
) bool {
	for _, upd := range updates {
		id := strings.TrimSpace(upd.TaskID)
		if id == "" {
			continue
		}
		if _, ok := allowedUpdateIDs[id]; !ok {
			continue
		}
		if isGroup {
			// Group updates must reference a valid positive non-overlap batch
			// line; out-of-range/overlap/isolated others-mention anchors are
			// rejected.
			if upd.Anchor <= 0 {
				continue
			}
			meta, ok := index[upd.Anchor]
			if !ok || meta.IsOverlap || meta.Kind == ClassNoise {
				continue
			}
			if isIsolatedOthersMention(meta.Msg) || metaIsPureErrorImage(meta) {
				continue
			}
		}
		appendDetail := previewRunes(redact.Scrub(strings.TrimSpace(upd.AppendDetail)), 500)
		deadline := previewRunes(redact.Scrub(strings.TrimSpace(upd.Deadline)), 80)
		priority := normalizeUpdatePriority(upd.Priority)
		if appendDetail == "" && deadline == "" && priority == "" {
			continue
		}
		var changed bool
		updated, err := o.store.UpdateTaskWith(ctx, id, func(task *store.Task) error {
			changed = false
			if strings.TrimSpace(task.SourceAccount) != strings.TrimSpace(account) ||
				strings.TrimSpace(task.SourceTalker) != strings.TrimSpace(talker) ||
				task.Status != "todo" {
				return errSkipTaskUpdate
			}
			if appendDetail != "" && !strings.Contains(task.Detail, appendDetail) {
				if strings.TrimSpace(task.Detail) == "" {
					task.Detail = appendDetail
				} else {
					task.Detail = task.Detail + "\n" + appendDetail
				}
				changed = true
			}
			if deadline != "" {
				// Relative deadlines anchor on the anchored message sourceTime
				// when present, otherwise on sync time.
				ref := time.Time{}
				if upd.Anchor > 0 {
					if meta, ok := index[upd.Anchor]; ok && meta.Msg.Time > 0 {
						ref = time.Unix(meta.Msg.Time, 0).In(now.Location())
					}
				}
				lt := ParseLeadTime(deadline, task.Title, task.Detail, ref, now)
				if lt.HasDeadline {
					if task.Deadline != deadline ||
						task.DeadlineAt != lt.DeadlineAt ||
						task.DeadlineDate != lt.DeadlineDate ||
						task.DeadlineTime != lt.DeadlineTime ||
						task.LeadDays != lt.LeadDays ||
						task.LeadCategory != lt.LeadCategory ||
						task.EarlyStartDate != lt.EarlyStartDate {
						changed = true
					}
					task.Deadline = deadline
					task.DeadlineAt = lt.DeadlineAt
					task.DeadlineDate = lt.DeadlineDate
					task.DeadlineTime = lt.DeadlineTime
					task.LeadDays = lt.LeadDays
					task.LeadCategory = lt.LeadCategory
					task.EarlyStartDate = lt.EarlyStartDate
					if task.DedupHash != "" {
						task.DedupHash = DedupHash(task.SourceAccount, task.SourceTalker, strings.TrimSpace(task.Title), task.DeadlineDate)
					}
				}
			}
			if priority != "" && task.Priority != priority {
				task.Priority = priority
				changed = true
			}
			if !changed {
				return errSkipTaskUpdate
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, errSkipTaskUpdate) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDuplicateTask) {
				continue
			}
			out.failed = true
			out.errMsg = "update task failed"
			return false
		}
		for i := range sessionOpenTasks {
			if sessionOpenTasks[i].ID == updated.ID {
				sessionOpenTasks[i].DetailPreview = headTailPreview(updated.Detail, 120)
				sessionOpenTasks[i].Deadline = strings.TrimSpace(updated.Deadline)
			}
		}
		out.updated++
		EnrichTask(&updated, now)
		o.publish("task.changed", map[string]any{"action": "updated", "task": updated})
	}
	return true
}

func normalizeSuggestionPriority(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "high", "urgent":
		return "high"
	case "low":
		return "low"
	default:
		return "normal"
	}
}

func sanitizeSyncError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	// Do not persist/return filesystem paths that include user names or wxids.
	var pe *os.PathError
	if errors.As(err, &pe) {
		msg = fmt.Sprintf("%s failed: %v", pe.Op, pe.Err)
	}
	// Guard against accidental multi-line or verbose payloads.
	if idx := strings.IndexByte(msg, '\n'); idx >= 0 {
		msg = msg[:idx]
	}
	if len(msg) > 240 {
		msg = msg[:240]
	}
	return msg
}

type alertTask struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Priority         string `json:"priority"`
	Deadline         string `json:"deadline"`
	AdvanceBucket    string `json:"advance_bucket"`
	AdvanceBadge     string `json:"advance_badge"`
	SourceTalkerName string `json:"source_talker_name"`
}

func isAdvanceAlertBucket(bucket string) bool {
	switch strings.ToLower(strings.TrimSpace(bucket)) {
	case "advance", "advance_pin":
		return true
	default:
		return false
	}
}

// buildAlertTasks selects up to 10 tasks worth alerting on after a sync run:
// newly created high-priority tasks and newly created or active advance-window
// tasks. It returns only sanitized metadata (never details or raw chat bodies).
func buildAlertTasks(newlyCreated, existingActive []store.Task, now time.Time) []alertTask {
	type candidate struct {
		task store.Task
		rank int
	}
	seen := make(map[string]struct{}, len(newlyCreated)+len(existingActive))
	cands := make([]candidate, 0, len(newlyCreated)+len(existingActive))
	for _, t := range newlyCreated {
		if strings.EqualFold(strings.TrimSpace(t.Status), "done") {
			continue
		}
		EnrichTask(&t, now)
		isHigh := strings.EqualFold(strings.TrimSpace(t.Priority), "high")
		isAdvance := t.IsInAdvanceWindow || isAdvanceAlertBucket(t.AdvanceBucket)
		if !isHigh && !isAdvance {
			continue
		}
		if t.ID != "" {
			if _, dup := seen[t.ID]; dup {
				continue
			}
			seen[t.ID] = struct{}{}
		}
		rank := 1
		if isHigh {
			rank = 0
		}
		cands = append(cands, candidate{task: t, rank: rank})
	}
	for _, t := range existingActive {
		if strings.EqualFold(strings.TrimSpace(t.Status), "done") {
			continue
		}
		EnrichTask(&t, now)
		if !(t.IsInAdvanceWindow || isAdvanceAlertBucket(t.AdvanceBucket)) {
			continue
		}
		if t.ID != "" {
			if _, dup := seen[t.ID]; dup {
				continue
			}
			seen[t.ID] = struct{}{}
		}
		cands = append(cands, candidate{task: t, rank: 2})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].rank != cands[j].rank {
			return cands[i].rank < cands[j].rank
		}
		di, dj := cands[i].task.DeadlineDate, cands[j].task.DeadlineDate
		if di != dj {
			if di == "" {
				return false
			}
			if dj == "" {
				return true
			}
			return di < dj
		}
		ti, tj := cands[i].task.DeadlineTime, cands[j].task.DeadlineTime
		if ti != tj {
			return ti < tj
		}
		if cands[i].task.ID != cands[j].task.ID {
			return cands[i].task.ID < cands[j].task.ID
		}
		return cands[i].task.CreatedAt < cands[j].task.CreatedAt
	})
	if len(cands) > 10 {
		cands = cands[:10]
	}
	out := make([]alertTask, 0, len(cands))
	for _, c := range cands {
		t := c.task
		bucket := t.AdvanceBucket
		if bucket == "advance_pin" {
			bucket = "advance"
		}
		out = append(out, alertTask{
			ID:               t.ID,
			Title:            redact.Scrub(t.Title),
			Priority:         t.Priority,
			Deadline:         redact.Scrub(t.Deadline),
			AdvanceBucket:    bucket,
			AdvanceBadge:     redact.Scrub(t.AdvanceBadge),
			SourceTalkerName: redact.Scrub(t.SourceTalkerName),
		})
	}
	return out
}

func (o *Orchestrator) publish(event string, data any) {
	if o.events == nil {
		return
	}
	o.events.Publish(event, data)
}
