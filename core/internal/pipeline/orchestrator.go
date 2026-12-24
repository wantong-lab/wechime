package pipeline

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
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
	cfg := o.config.Current()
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
		_, _ = o.execute(o.rootCtx, req, run, cfg)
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
	cfg := o.config.Current()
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
	return o.execute(runCtx, req, run, cfg)
}

type sessionOutcome struct {
	scanned     bool
	withNew     bool
	failed      bool
	newMessages int
	tasks       int
	deduped     int
	llmCalls    int
	advanced    bool
	created     []store.Task
	errMsg      string
}

func (o *Orchestrator) execute(ctx context.Context, req SyncRequest, run store.SyncRun, cfg config.Config) (res *SyncResult, retErr error) {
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
	openTitles := make([]string, 0, len(allTasks))
	doneTitles := make([]string, 0)
	existingCandidates := map[dedupScopeKey][]DedupCandidate{}
	openTasksByTalker := map[string][]llm.OpenTaskRef{}
	openTaskIDsByTalker := map[string]map[string]struct{}{}
	for _, t := range allTasks {
		if strings.TrimSpace(t.Title) == "" {
			continue
		}
		if t.Status == "done" {
			doneTitles = append(doneTitles, t.Title)
		} else {
			openTitles = append(openTitles, t.Title)
		}
		if t.SourceTalker != "" {
			scope := dedupScopeKey{account: strings.TrimSpace(t.SourceAccount), talker: strings.TrimSpace(t.SourceTalker)}
			existingCandidates[scope] = append(existingCandidates[scope], DedupCandidate{
				Title:        t.Title,
				DeadlineDate: t.DeadlineDate,
			})
			if t.Status != "done" {
				talkerKey := strings.TrimSpace(t.SourceTalker)
				if t.Status == "todo" {
					if ids := openTaskIDsByTalker[talkerKey]; ids == nil {
						openTaskIDsByTalker[talkerKey] = map[string]struct{}{t.ID: {}}
					} else {
						ids[t.ID] = struct{}{}
					}
				}
				if len(openTasksByTalker[talkerKey]) < 8 {
					openTasksByTalker[talkerKey] = append(openTasksByTalker[talkerKey], openTaskRefFromTask(t))
				}
			}
		}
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
		var apiKey string
		if o.secrets != nil {
			k, kerr := o.secrets.GetLLMAPIKey(ctx)
			if kerr != nil {
				return nil, errors.New("load LLM API key failed")
			}
			apiKey = k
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
				sessionOpenTasks := append([]llm.OpenTaskRef(nil), openTasksByTalker[talkerKey]...)
				sessionOpenTaskIDs := make(map[string]struct{}, len(openTaskIDsByTalker[talkerKey]))
				for id := range openTaskIDsByTalker[talkerKey] {
					sessionOpenTaskIDs[id] = struct{}{}
				}
				out := o.processSession(
					ctx, acc.Wxid, acc.AccountDir, sess, req.Mode, floorTS, now, cfg,
					openTitles, doneTitles, existingCandidates, sessionOpenTasks, sessionOpenTaskIDs,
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
	if res.TasksCreated > 0 {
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
				continue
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

func messagePosition(msgs []wechat.Message) (maxSeq, maxTS int64) {
	for _, m := range msgs {
		if m.Seq > maxSeq {
			maxSeq = m.Seq
		}
		if m.Time > maxTS {
			maxTS = m.Time
		}
	}
	return maxSeq, maxTS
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
	openTitles, doneTitles []string,
	existing map[dedupScopeKey][]DedupCandidate,
	sessionOpenTasks []llm.OpenTaskRef,
	openTaskIDs map[string]struct{},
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

	advanceTo := func(seq, ts int64) bool {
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
	scope := dedupScopeKey{account: account, talker: talker}
	localCandidates := make([]DedupCandidate, 0)

	// processSuggestions validates, filters, deduplicates and persists model
	// suggestions. It returns false when persistence failed and the caller must
	// preserve the session watermark for retry.
	processSuggestions := func(suggestions []llm.TaskSuggestion, sourceSeq, sourceTime int64) bool {
		for _, sug := range suggestions {
			title := strings.Join(strings.Fields(strings.TrimSpace(sug.Title)), " ")
			if title == "" {
				continue
			}
			if ContainsNoiseKeyword(title, noiseKeywords) {
				continue
			}
			if r := []rune(title); len(r) > 120 {
				title = string(r[:120])
			}
			detail := strings.Join(strings.Fields(strings.TrimSpace(sug.Detail)), " ")
			if r := []rune(detail); len(r) > 600 {
				detail = string(r[:600])
			}
			deadlineRaw := strings.TrimSpace(sug.Deadline)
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
			ApplyLeadTime(&task, now)
			task.DedupHash = DedupHash(account, talker, task.Title, task.DeadlineDate)

			cands := existing[scope]
			if len(localCandidates) > 0 {
				combined := make([]DedupCandidate, 0, len(cands)+len(localCandidates))
				combined = append(combined, cands...)
				combined = append(combined, localCandidates...)
				cands = combined
			}
			if IsFuzzyDuplicate(task.Title, task.DeadlineDate, cands) {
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
			localCandidates = append(localCandidates, DedupCandidate{Title: created.Title, DeadlineDate: created.DeadlineDate})
			if openTaskIDs != nil {
				openTaskIDs[created.ID] = struct{}{}
			}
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

	// Opt-in multimodal vision extraction for image messages. Disabled by
	// default: zero calls and zero latency when cfg.VisionEnabled is false.
	if cfg.VisionEnabled {
		reader, _ := o.wechat.(ImageReader)
		if reader != nil && imageBudget != nil {
			for _, m := range fresh {
				if m.Type != 3 || strings.TrimSpace(m.ImageID) == "" {
					continue
				}
				if ctx.Err() != nil {
					out.failed = true
					out.errMsg = "sync canceled"
					return out
				}
				if imageBudget.Load() <= 0 {
					break
				}
				img, rerr := reader.ReadDecryptedImage(ctx, account, m.ImageID, talker, m.Time)
				if rerr != nil {
					if ctx.Err() != nil {
						out.failed = true
						out.errMsg = "sync canceled"
						return out
					}
					// Missing, key-unavailable, undecryptable or oversized image:
					// skip silently and continue with the rest of the session.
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
				imageExtractor, ok := ex.(ImageExtractor)
				if !ok {
					break
				}
				if imageBudget.Add(-1) < 0 {
					imageBudget.Add(1)
					break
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
				suggestions, serr := imageExtractor.ExtractFromImage(ctx, llm.ImageExtractRequest{
					SessionName: sessionName,
					SenderName:  senderName,
					TimeISO:     timeISO,
					MIMEType:    mime,
					ImageBase64: base64.StdEncoding.EncodeToString(img.Data),
					Strictness:  cfg.ExtractStrictness,
					Now:         now,
				})
				if serr != nil {
					// Vision LLM failure must not advance this session's watermark.
					out.failed = true
					out.errMsg = "vision extraction failed: " + sanitizeSyncError(serr)
					return out
				}
				if len(suggestions) > 0 {
					kept := make([]llm.TaskSuggestion, 0, len(suggestions))
					for _, sug := range suggestions {
						if ContainsNoiseKeyword(sug.Title, noiseKeywords) || ContainsNoiseKeyword(sug.Detail, noiseKeywords) {
							continue
						}
						kept = append(kept, sug)
					}
					if !processSuggestions(kept, m.Seq, m.Time) {
						return out
					}
				}
			}
		}
	}

	// Deterministic noise filtering, then configured keyword noise filtering
	// before any message reaches the LLM.
	filtered := o.noise.Filter(fresh)
	if len(noiseKeywords) > 0 && len(filtered.Actionable) > 0 {
		kept := make([]wechat.Message, 0, len(filtered.Actionable))
		for _, m := range filtered.Actionable {
			if ContainsNoiseKeyword(m.Content, noiseKeywords) {
				continue
			}
			kept = append(kept, m)
		}
		filtered.Actionable = kept
	}
	if len(filtered.Actionable) == 0 {
		// Zero actionable messages after filtering: safe to advance this session.
		advanceTo(maxSeq, maxTS)
		return out
	}

	// Map each actionable message back to its position in fresh so watermark
	// advances include interleaved/trailing noise messages too.
	actionableIdx := make([]int, len(filtered.Actionable))
	lookup := 0
	for ai, am := range filtered.Actionable {
		matched := false
		for lookup < len(fresh) {
			if fresh[lookup] == am {
				actionableIdx[ai] = lookup
				lookup++
				matched = true
				break
			}
			lookup++
		}
		if !matched {
			actionableIdx[ai] = len(fresh) - 1
		}
	}
	// Bounded read-only attachment text extraction (DOCX/XLSX/text PDF):
	// at most 3 attachments per session sync; errors are non-fatal and keep the
	// original "[文件] <name>" line intact.
	if cfg.AttachmentExtractEnabled && strings.TrimSpace(accountDir) != "" {
		used := 0
		for i := range filtered.Actionable {
			if used >= maxAttachmentsPerSession {
				break
			}
			m := &filtered.Actionable[i]
			if m.Type != 49 || m.AppMsgType != 6 || m.Attachment == nil {
				continue
			}
			fileName := strings.TrimSpace(m.Attachment.FileName)
			if fileName == "" {
				continue
			}
			used++
			path, lerr := wechat.LocateAttachmentFile(accountDir, fileName, m.Time)
			if lerr != nil {
				o.logger.Debug("attachment locate skipped", "error", sanitizeSyncError(lerr))
				continue
			}
			snippet, eerr := wechat.ExtractAttachmentText(path, attachmentDigestMaxRunes)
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

	batches := chunkDigestBatches(sessionName, isGroup, filtered.Actionable)
	// Resolve signed-in account aliases once per group session so every digest
	// batch uses the same deterministic identity context.
	var selfNames []string
	if isGroup {
		if provider, ok := o.wechat.(SelfAliasProvider); ok {
			selfNames = provider.SelfAliases(ctx, account, talker)
		}
	}
	// Process in digest-sized chronological batches so no actionable message is
	// silently dropped by digest line/rune clipping before the watermark moves.
	actOffset := 0
	for bi, batch := range batches {
		actEnd := actOffset + len(batch) - 1
		if actEnd >= len(actionableIdx) {
			actEnd = len(actionableIdx) - 1
		}
		freshEnd := len(fresh) - 1
		if bi < len(batches)-1 && actEnd+1 < len(actionableIdx) {
			// Include any noise between this batch and the next actionable message.
			freshEnd = actionableIdx[actEnd+1] - 1
		}
		if freshEnd < 0 {
			freshEnd = 0
		}
		if freshEnd >= len(fresh) {
			freshEnd = len(fresh) - 1
		}
		batchMaxSeq, batchMaxTS := messagePosition(fresh[:freshEnd+1])
		actOffset = actEnd + 1
		digest := BuildDigest(sessionName, isGroup, batch)
		if digest == "" {
			continue
		}
		selfMsgCount, atSelfCount, atAllCount := 0, 0, 0
		for _, m := range batch {
			if m.IsSelf {
				selfMsgCount++
			}
			if m.AtSelf {
				atSelfCount++
			}
			if m.AtAll {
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
		})
		if err != nil {
			// Critical: LLM failure means DO NOT advance this session's watermark.
			out.failed = true
			out.errMsg = "LLM extraction failed: " + sanitizeSyncError(err)
			return out
		}
		if !processSuggestions(resp.Tasks, batchMaxSeq, batchMaxTS) {
			return out
		}
		if len(resp.Updates) > 0 {
			if !o.applyTaskUpdates(ctx, talker, resp.Updates, openTaskIDs, sessionOpenTasks, now, &out) {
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

func openTaskRefFromTask(t store.Task) llm.OpenTaskRef {
	return llm.OpenTaskRef{
		ID:            t.ID,
		Title:         strings.TrimSpace(t.Title),
		DetailPreview: previewRunes(t.Detail, 120),
		Deadline:      strings.TrimSpace(t.Deadline),
	}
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
// todos. Unknown/cross-session/done task IDs are ignored; detail text is
// scrubbed and capped; status is never downgraded and tasks are never deleted.
func (o *Orchestrator) applyTaskUpdates(
	ctx context.Context,
	talker string,
	updates []llm.TaskUpdate,
	openTaskIDs map[string]struct{},
	sessionOpenTasks []llm.OpenTaskRef,
	now time.Time,
	out *sessionOutcome,
) bool {
	for _, upd := range updates {
		id := strings.TrimSpace(upd.TaskID)
		if id == "" {
			continue
		}
		if _, ok := openTaskIDs[id]; !ok {
			continue
		}
		appendDetail := previewRunes(redact.Scrub(strings.TrimSpace(upd.AppendDetail)), 500)
		deadline := previewRunes(strings.TrimSpace(upd.Deadline), 80)
		priority := normalizeUpdatePriority(upd.Priority)
		if appendDetail == "" && deadline == "" && priority == "" {
			continue
		}
		var changed bool
		updated, err := o.store.UpdateTaskWith(ctx, id, func(task *store.Task) error {
			changed = false
			if strings.TrimSpace(task.SourceTalker) != talker || task.Status != "todo" {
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
				created := time.Time{}
				if task.CreatedAt > 0 {
					created = time.Unix(task.CreatedAt, 0).In(now.Location())
				}
				lt := ParseLeadTime(deadline, task.Title, task.Detail, created, now)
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
				sessionOpenTasks[i].DetailPreview = previewRunes(updated.Detail, 120)
				sessionOpenTasks[i].Deadline = strings.TrimSpace(updated.Deadline)
			}
		}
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
