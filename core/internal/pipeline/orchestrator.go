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
	"strconv"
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

// PreWatermarkReader optionally reads read-only context messages at or before
// a session's exact compound watermark position.
type PreWatermarkReader interface {
	GetMessagesBeforeWatermark(ctx context.Context, wxid, talker string, wmTS, wmSeq, minTS int64, limit int) ([]wechat.Message, error)
}

// FreshMessageChecker optionally probes whether a session has any message
// matching a query without loading message rows. *wechat.Service implements it.
// It is optional so existing WeChatBackend test doubles keep their exact
// GetMessages call behavior.
type FreshMessageChecker interface {
	HasMessages(ctx context.Context, wxid, talker string, q wechat.MessageQuery) (bool, error)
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

// visionUnsupportedHint is the deterministic user-actionable hint surfaced in
// sync_runs.error and SSE sync.completed when a model rejects image input.
const visionUnsupportedHint = "当前模型不支持图片输入，请在「AI 引擎」关闭「识别聊天图片」或指定独立识图模型"

// Bounded session error codes persisted to session_sync_state.last_error_code.
const (
	errCodeRead              = store.SessionErrRead
	errCodeLLM               = store.SessionErrLLM
	errCodeLLMTruncated      = store.SessionErrLLMTruncated
	errCodeVisionUnsupported = store.SessionErrVisionUnsupported
	errCodeTimeout           = store.SessionErrTimeout
	errCodeCancelled         = store.SessionErrCancelled
	errCodeStore             = store.SessionErrStore
	errCodeInternal          = store.SessionErrInternal
)

func classifyLLMErrorCode(err error) string {
	if err == nil {
		return errCodeLLM
	}
	switch {
	case errors.Is(err, llm.ErrVisionUnsupported):
		return errCodeVisionUnsupported
	case errors.Is(err, llm.ErrTruncatedResponse):
		return errCodeLLMTruncated
	case errors.Is(err, context.DeadlineExceeded):
		return errCodeTimeout
	case errors.Is(err, context.Canceled):
		return errCodeCancelled
	default:
		return errCodeLLM
	}
}

// effectiveFirstSyncFloor returns the earliest still-needed first-sync floor:
// an existing pending floor is preserved when it is older than the current
// sliding lookback floor.
func effectiveFirstSyncFloor(floorTS int64, st *store.SessionSyncState) int64 {
	if st != nil && st.PendingFloorTS > 0 && (floorTS <= 0 || st.PendingFloorTS < floorTS) {
		return st.PendingFloorTS
	}
	return floorTS
}

// sessionHasCandidate reports whether an incremental session may have fresh
// messages when no lightweight FreshMessageChecker is available. Same-second
// (LastTimestamp == watermark TS) and unknown (0) timestamps are never
// pre-skipped, and legacy seq-only watermarks cannot safely be compared by
// timestamp. Watermark-less sessions use the effective first-sync floor so a
// preserved pending floor keeps older messages reachable.
func sessionHasCandidate(sess wechat.Session, wm *store.Watermark, st *store.SessionSyncState, floorTS int64) bool {
	if wm == nil || (wm.LastTS <= 0 && wm.LastSeq <= 0) {
		eff := effectiveFirstSyncFloor(floorTS, st)
		if sess.LastTimestamp > 0 && eff > 0 && sess.LastTimestamp < eff {
			return false
		}
		return true
	}
	if wm.LastTS > 0 && sess.LastTimestamp > 0 && sess.LastTimestamp < wm.LastTS {
		return false
	}
	return true
}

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
	RunID                string   `json:"run_id"`
	Status               string   `json:"status"`
	Mode                 string   `json:"mode"`
	Account              string   `json:"account,omitempty"`
	LookbackHours        int      `json:"lookback_hours,omitempty"`
	SessionsScanned      int      `json:"sessions_scanned"`
	SessionsWithNew      int      `json:"sessions_with_new"`
	SessionsFailed       int      `json:"sessions_failed"`
	TotalNewMessages     int      `json:"total_new_messages"`
	TasksCreated         int      `json:"tasks_created"`
	TasksDeduplicated    int      `json:"tasks_deduplicated"`
	LLMCalls             int      `json:"llm_calls"`
	WatermarksAdvanced   int      `json:"watermarks_advanced"`
	SessionsDeferred     int      `json:"sessions_deferred"`
	SkippedVoiceMessages int      `json:"skipped_voice_messages"`
	ImagesSkipped        int      `json:"images_skipped,omitempty"`
	VisionUnsupported    bool     `json:"vision_unsupported,omitempty"`
	ErrorCode            string   `json:"error_code,omitempty"`
	DurationMS           int64    `json:"duration_ms"`
	Errors               []string `json:"errors,omitempty"`
	Summary              string   `json:"summary,omitempty"`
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
	// RunTimeout bounds one complete sync run (default 10m when <= 0).
	RunTimeout time.Duration
	// SessionTimeout bounds one session scan. When <= 0 it is derived from the
	// configured LLM timeout (4m..6m).
	SessionTimeout time.Duration
	// Reminders optionally mirrors newly created tasks to Apple Reminders in a
	// best-effort background pass when cfg.RemindersEnabled is true.
	Reminders reminders.SyncEngine
	// ContextProfileOverride optionally overrides the backend-derived context
	// profile (used by eval configurations that set explicit MaxContextTokens /
	// MaxFeedbackExamples).
	ContextProfileOverride *llm.ContextProfile
}

// Orchestrator executes single-flight incremental/rescan sync runs and
// maintains per-session watermarks.
type Orchestrator struct {
	store           *store.Store
	wechat          WeChatBackend
	config          ConfigProvider
	secrets         APIKeyProvider
	events          EventSink
	logger          *slog.Logger
	now             func() time.Time
	newExtractor    ExtractorFactory
	noise           *NoiseFilter
	maxPerSess      int
	sessionWorkers  int
	runTimeout      time.Duration
	sessionTimeout  time.Duration
	reminders       reminders.SyncEngine
	profileOverride *llm.ContextProfile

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
		store:           opts.Store,
		wechat:          opts.WeChat,
		config:          opts.Config,
		secrets:         opts.Secrets,
		events:          opts.Events,
		logger:          logger,
		now:             nowFn,
		newExtractor:    factory,
		noise:           noise,
		maxPerSess:      maxPerSess,
		sessionWorkers:  sessionWorkers,
		runTimeout:      opts.RunTimeout,
		sessionTimeout:  opts.SessionTimeout,
		reminders:       opts.Reminders,
		profileOverride: copyContextProfileOverride(opts.ContextProfileOverride),
		rootCtx:         rootCtx,
		rootCancel:      rootCancel,
	}, nil
}

func copyContextProfileOverride(in *llm.ContextProfile) *llm.ContextProfile {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

const (
	defaultSyncRunTimeout = 10 * time.Minute
	syncSetupTimeout      = 10 * time.Second
	syncFinishTimeout     = 5 * time.Second
)

func (o *Orchestrator) effectiveRunTimeout() time.Duration {
	if o.runTimeout > 0 {
		return o.runTimeout
	}
	return defaultSyncRunTimeout
}

// effectiveSessionTimeout returns the configured per-session timeout, or the
// dynamic default max(4m, min(6m, LLMTimeoutSec*2+60)) when unset. The
// context.WithTimeout derived from runCtx additionally caps it by the
// remaining run timeout.
func (o *Orchestrator) effectiveSessionTimeout(cfg config.Config) time.Duration {
	if o.sessionTimeout > 0 {
		return o.sessionTimeout
	}
	secs := int64(cfg.LLMTimeoutSec)*2 + 60
	var d time.Duration
	if secs >= 360 {
		d = 6 * time.Minute
	} else {
		d = time.Duration(secs) * time.Second
		if d < 4*time.Minute {
			d = 4 * time.Minute
		}
	}
	return d
}

func (o *Orchestrator) isClosed() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.closed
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
func (o *Orchestrator) captureRuntime(ctx context.Context) (config.Config, string, error) {
	cfg := o.config.Current()
	if o.secrets == nil {
		return cfg, "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key, err := o.secrets.GetLLMAPIKey(ctx)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cfg, "", fmt.Errorf("load LLM API key failed: %w", cerr)
		}
		return cfg, "", errors.New("load LLM API key failed")
	}
	return cfg, key, nil
}

// wrapSyncSetupError preserves errors.Is for context.DeadlineExceeded,
// context.Canceled and ErrShuttingDown when setup fails before a run row exists.
func (o *Orchestrator) wrapSyncSetupError(setupCtx, runCtx context.Context, err error) error {
	if o.rootCtx.Err() != nil || o.isClosed() {
		cause := runCtx.Err()
		if cause == nil {
			cause = context.Canceled
		}
		if err != nil && !errors.Is(err, cause) {
			return fmt.Errorf("%w: %w: %v", ErrShuttingDown, cause, err)
		}
		return fmt.Errorf("%w: %w", ErrShuttingDown, cause)
	}
	if cerr := setupCtx.Err(); cerr != nil {
		if err != nil && errors.Is(err, cerr) {
			return err
		}
		if err != nil {
			return fmt.Errorf("sync setup failed: %w: %v", cerr, err)
		}
		return fmt.Errorf("sync setup failed: %w", cerr)
	}
	if cerr := runCtx.Err(); cerr != nil {
		if err != nil && errors.Is(err, cerr) {
			return err
		}
		if err != nil {
			return fmt.Errorf("sync setup failed: %w: %v", cerr, err)
		}
		return fmt.Errorf("sync setup failed: %w", cerr)
	}
	if err != nil {
		return err
	}
	return errors.New("sync setup failed")
}

// StartSync acquires the single-flight lock, records a running sync_run and
// executes the sync asynchronously. The returned run has status "running".
func (o *Orchestrator) StartSync(req SyncRequest) (*store.SyncRun, error) {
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
	o.running = true
	o.runningRunID = ""
	o.wg.Add(1)
	o.mu.Unlock()

	runCtx, cancel := context.WithTimeout(context.Background(), o.effectiveRunTimeout())
	stopRoot := context.AfterFunc(o.rootCtx, cancel)
	setupCtx, setupCancel := context.WithTimeout(runCtx, syncSetupTimeout)
	cfg, apiKey, keyErr := o.captureRuntime(setupCtx)
	if serr := setupCtx.Err(); serr != nil {
		werr := o.wrapSyncSetupError(setupCtx, runCtx, serr)
		setupCancel()
		stopRoot()
		cancel()
		o.clearRunning()
		o.wg.Done()
		return nil, werr
	}
	started := o.now()
	run, err := o.store.CreateSyncRun(setupCtx, store.SyncRun{
		Mode:          req.Mode,
		Trigger:       req.Trigger,
		Status:        "running",
		LookbackHours: req.LookbackHours,
		StartedAt:     started.Unix(),
	})
	if err != nil {
		werr := o.wrapSyncSetupError(setupCtx, runCtx, err)
		setupCancel()
		stopRoot()
		cancel()
		o.clearRunning()
		o.wg.Done()
		return nil, werr
	}
	setupCancel()
	o.mu.Lock()
	o.runningRunID = run.ID
	o.mu.Unlock()
	go func() {
		defer o.wg.Done()
		defer o.clearRunning()
		defer stopRoot()
		defer cancel()
		_, _ = o.execute(runCtx, req, run, cfg, apiKey, keyErr)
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
	if ctx == nil {
		ctx = context.Background()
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
	o.running = true
	o.runningRunID = ""
	o.wg.Add(1)
	o.mu.Unlock()
	defer o.wg.Done()
	defer o.clearRunning()

	runCtx, cancel := context.WithTimeout(ctx, o.effectiveRunTimeout())
	defer cancel()
	stopRoot := context.AfterFunc(o.rootCtx, cancel)
	defer stopRoot()

	setupCtx, setupCancel := context.WithTimeout(runCtx, syncSetupTimeout)
	cfg, apiKey, keyErr := o.captureRuntime(setupCtx)
	if serr := setupCtx.Err(); serr != nil {
		werr := o.wrapSyncSetupError(setupCtx, runCtx, serr)
		setupCancel()
		return nil, werr
	}
	started := o.now()
	run, err := o.store.CreateSyncRun(setupCtx, store.SyncRun{
		Mode:          req.Mode,
		Trigger:       req.Trigger,
		Status:        "running",
		LookbackHours: req.LookbackHours,
		StartedAt:     started.Unix(),
	})
	if err != nil {
		werr := o.wrapSyncSetupError(setupCtx, runCtx, err)
		setupCancel()
		return nil, werr
	}
	setupCancel()
	o.mu.Lock()
	o.runningRunID = run.ID
	o.mu.Unlock()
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
	committed     bool
	voiceSkipped  int
	created       []store.Task
	updated       int
	imagesSkipped int
	errMsg        string
	errCode       string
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
			msg := syncAbortMessage(fatal)
			res.Errors = append(res.Errors, msg)
			run.Error = msg
		} else if res.SessionsFailed > 0 {
			if res.VisionUnsupported {
				res.ErrorCode = store.SessionErrVisionUnsupported
				run.ErrorCode = store.SessionErrVisionUnsupported
				run.Error = fmt.Sprintf("%d session(s) failed; error_code=%s; %s; their watermarks were preserved for retry",
					res.SessionsFailed, store.SessionErrVisionUnsupported, visionUnsupportedHint)
			} else {
				run.Error = fmt.Sprintf("%d session(s) failed; their watermarks were preserved for retry", res.SessionsFailed)
			}
		}
		if res.VisionUnsupported {
			run.VisionUnsupported = true
			// Keep the bounded error code consistent with the vision flag so a
			// reload via scanSyncRun always derives the same state.
			run.ErrorCode = store.SessionErrVisionUnsupported
			if res.ErrorCode == "" {
				res.ErrorCode = store.SessionErrVisionUnsupported
			}
		}
		res.Summary = fmt.Sprintf(
			"sessions=%d with_new=%d failed=%d deferred=%d messages=%d tasks_created=%d duplicates=%d watermarks_advanced=%d skipped_voice=%d",
			res.SessionsScanned, res.SessionsWithNew, res.SessionsFailed, res.SessionsDeferred, res.TotalNewMessages,
			res.TasksCreated, res.TasksDeduplicated, res.WatermarksAdvanced, res.SkippedVoiceMessages,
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
		run.SessionsDeferred = res.SessionsDeferred
		run.SkippedVoiceMessages = res.SkippedVoiceMessages
		run.Summary = res.Summary
		finishCtx, finishCancel := context.WithTimeout(context.Background(), syncFinishTimeout)
		ferr := o.store.FinishSyncRun(finishCtx, run)
		finishCancel()
		if ferr != nil {
			o.logger.Error("finish sync run failed", "run_id", run.ID, "error", sanitizeSyncError(ferr))
			return
		}
		completedEvent := map[string]any{
			"run_id":                 res.RunID,
			"status":                 res.Status,
			"mode":                   res.Mode,
			"account":                res.Account,
			"sessions_scanned":       res.SessionsScanned,
			"sessions_with_new":      res.SessionsWithNew,
			"sessions_failed":        res.SessionsFailed,
			"total_new_messages":     res.TotalNewMessages,
			"tasks_created":          res.TasksCreated,
			"tasks_deduplicated":     res.TasksDeduplicated,
			"llm_calls":              res.LLMCalls,
			"watermarks_advanced":    res.WatermarksAdvanced,
			"sessions_deferred":      res.SessionsDeferred,
			"skipped_voice_messages": res.SkippedVoiceMessages,
			"duration_ms":            res.DurationMS,
			"error":                  run.Error,
			"alert_tasks":            alertTasks,
			"vision_unsupported":     res.VisionUnsupported,
		}
		if res.VisionUnsupported {
			completedEvent["error_code"] = store.SessionErrVisionUnsupported
		}
		o.publish("sync.completed", completedEvent)
	}
	defer func() {
		if r := recover(); r != nil {
			o.logger.Error("sync panic recovered", "run_id", run.ID)
			retErr = errors.New("pipeline: internal sync error")
			finish(retErr)
		}
	}()

	explicitNow := !req.Now.IsZero()
	if err := ctx.Err(); err != nil {
		retErr = err
		finish(err)
		return res, err
	}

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
	profile := llm.ContextProfileForModel(cfg.LLMBackend, cfg.LLMModel)
	if o.profileOverride != nil {
		ov := *o.profileOverride
		if strings.TrimSpace(ov.Backend) == "" {
			ov.Backend = profile.Backend
		}
		profile = ov
	}
	floorTS := now.Unix() - int64(lookback)*3600
	if floorTS < 0 {
		floorTS = 0
	}
	watermarks, err := o.store.ListWatermarks(ctx, acc.Wxid)
	if err != nil {
		retErr = fmt.Errorf("load watermarks: %w", err)
		finish(retErr)
		return res, retErr
	}
	wmByTalker := make(map[string]*store.Watermark, len(watermarks))
	for i := range watermarks {
		w := watermarks[i]
		wmByTalker[strings.TrimSpace(w.Talker)] = &w
	}
	states, err := o.store.ListSessionSyncStates(ctx, acc.Wxid)
	if err != nil {
		retErr = fmt.Errorf("load session state: %w", err)
		finish(retErr)
		return res, retErr
	}
	stateByTalker := make(map[string]*store.SessionSyncState, len(states))
	for i := range states {
		st := states[i]
		stateByTalker[strings.TrimSpace(st.Talker)] = &st
	}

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
					ref: openTaskRefFromTaskProfile(t, profile.DetailPreviewRunes), updated: t.UpdatedAt,
				})
			}
		}
	}
	openTasksByScope := make(map[dedupScopeKey][]llm.OpenTaskRef, len(openEntriesByScope))
	for scope, entries := range openEntriesByScope {
		// Recently updated same-session open tasks first (stable for ties).
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].updated > entries[j].updated })
		openCap := profile.MaxSessionOpenTasks
		if openCap <= 0 {
			openCap = 8
		}
		if len(entries) > openCap {
			entries = entries[:openCap]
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
	totalSessions := 0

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

	type sessionJob struct {
		sess           wechat.Session
		wm             *store.Watermark
		pendingFloor   int64
		gatedByChecker bool
	}
	plannedJobs := make([]sessionJob, 0, len(sessions))
	if req.Mode == "rescan" {
		for _, sess := range sessions {
			talkerKey := strings.TrimSpace(sess.Username)
			var wmCopy *store.Watermark
			if w := wmByTalker[talkerKey]; w != nil {
				c := *w
				wmCopy = &c
			}
			pending := int64(0)
			if st := stateByTalker[talkerKey]; st != nil {
				pending = st.PendingFloorTS
			}
			plannedJobs = append(plannedJobs, sessionJob{sess: sess, wm: wmCopy, pendingFloor: pending})
		}
	} else {
		candidates := make([]wechat.Session, 0, len(sessions))
		provenEmpty := make([]string, 0)
		checkerFresh := make(map[string]struct{})
		checker, hasChecker := o.wechat.(FreshMessageChecker)
		isDeferredHealthy := func(st *store.SessionSyncState) bool {
			return st != nil && st.LastStatus == store.SessionStatusDeferred && st.ConsecutiveFailures == 0
		}
		markProvenEmpty := func(talker string, st *store.SessionSyncState) {
			if isDeferredHealthy(st) {
				provenEmpty = append(provenEmpty, talker)
			}
		}
		abortCanceled := func() (*SyncResult, error) {
			cerr := ctx.Err()
			if cerr == nil {
				cerr = context.Canceled
			}
			retErr = cerr
			finish(cerr)
			return res, cerr
		}
		for _, sess := range sessions {
			if ctx.Err() != nil {
				return abortCanceled()
			}
			talkerKey := strings.TrimSpace(sess.Username)
			wm := wmByTalker[talkerKey]
			st := stateByTalker[talkerKey]
			// Failed sessions are always offered to the fair scheduler so retry
			// caps and exponential backoff decide their slot; never skip or probe
			// them during backoff.
			if st != nil && (st.ConsecutiveFailures > 0 || st.LastStatus == store.SessionStatusFailed) {
				candidates = append(candidates, sess)
				continue
			}
			if hasChecker {
				q := wechat.MessageQuery{}
				if wm != nil && wm.LastTS > 0 {
					q.WatermarkTS = wm.LastTS
					q.WatermarkSeq = wm.LastSeq
				} else if wm != nil && wm.LastSeq > 0 {
					q.AfterSeq = wm.LastSeq
				} else {
					q.StartTime = effectiveFirstSyncFloor(floorTS, st)
				}
				has, perr := checker.HasMessages(ctx, acc.Wxid, talkerKey, q)
				if ctx.Err() != nil {
					return abortCanceled()
				}
				if perr != nil {
					// Fail-safe: let processSession record the bounded read error
					// and backoff instead of silently dropping the session.
					candidates = append(candidates, sess)
					continue
				}
				if has {
					checkerFresh[talkerKey] = struct{}{}
					candidates = append(candidates, sess)
				} else {
					markProvenEmpty(talkerKey, st)
				}
				continue
			}
			if sessionHasCandidate(sess, wm, st, floorTS) {
				candidates = append(candidates, sess)
			} else {
				markProvenEmpty(talkerKey, st)
			}
		}

		selected := candidates
		var deferrals []store.SessionDeferral
		if !hasWatchSessions(cfg.WatchSessions) && cfg.MaxSessions > 0 && len(candidates) > cfg.MaxSessions {
			selected, deferrals = scheduleFairSessions(candidates, wmByTalker, stateByTalker, cfg.MaxSessions, now, floorTS)
		}
		selectedSet := make(map[string]struct{}, len(selected))
		for _, sess := range selected {
			selectedSet[strings.TrimSpace(sess.Username)] = struct{}{}
		}
		deferralSet := make(map[string]struct{}, len(deferrals))
		for _, d := range deferrals {
			deferralSet[strings.TrimSpace(d.Talker)] = struct{}{}
		}
		provenEmptySet := make(map[string]struct{}, len(provenEmpty))
		for _, t := range provenEmpty {
			provenEmptySet[t] = struct{}{}
		}
		var suspended []string
		for talkerKey, st := range stateByTalker {
			if !isDeferredHealthy(st) {
				continue
			}
			if _, ok := selectedSet[talkerKey]; ok {
				continue
			}
			if _, ok := deferralSet[talkerKey]; ok {
				continue
			}
			if _, ok := provenEmptySet[talkerKey]; ok {
				continue
			}
			suspended = append(suspended, talkerKey)
		}
		sort.Strings(suspended)
		if len(deferrals) > 0 || len(provenEmpty) > 0 || len(suspended) > 0 {
			if rerr := o.store.ReconcileSessionDeferrals(ctx, acc.Wxid, deferrals, provenEmpty, suspended, now); rerr != nil {
				retErr = fmt.Errorf("reconcile deferred sessions: %w", rerr)
				finish(retErr)
				return res, retErr
			}
		}
		healthyUnselected := 0
		for _, d := range deferrals {
			st := stateByTalker[strings.TrimSpace(d.Talker)]
			if st == nil || (st.ConsecutiveFailures == 0 && st.LastStatus != store.SessionStatusFailed) {
				healthyUnselected++
			}
		}
		res.SessionsDeferred = healthyUnselected
		for _, sess := range selected {
			talkerKey := strings.TrimSpace(sess.Username)
			var wmCopy *store.Watermark
			if w := wmByTalker[talkerKey]; w != nil {
				c := *w
				wmCopy = &c
			}
			pending := int64(0)
			if st := stateByTalker[talkerKey]; st != nil {
				pending = st.PendingFloorTS
			}
			_, gatedByChecker := checkerFresh[talkerKey]
			plannedJobs = append(plannedJobs, sessionJob{
				sess: sess, wm: wmCopy, pendingFloor: pending, gatedByChecker: gatedByChecker,
			})
		}
	}
	// Persist the earliest first-sync floor for every selected watermark-less
	// session BEFORE workers start. If this run aborts mid-flight (RunTimeout,
	// parent cancel, shutdown), unfinished first-sync sessions keep their floor
	// across later lookback windows.
	if req.Mode != "rescan" && len(plannedJobs) > 0 {
		var floors []store.SessionDeferral
		for _, job := range plannedJobs {
			talkerKey := strings.TrimSpace(job.sess.Username)
			if talkerKey == "" {
				continue
			}
			if job.wm != nil && (job.wm.LastTS > 0 || job.wm.LastSeq > 0) {
				continue
			}
			floor := floorTS
			if job.pendingFloor > 0 && (floor <= 0 || job.pendingFloor < floor) {
				floor = job.pendingFloor
			}
			if floor > 0 {
				floors = append(floors, store.SessionDeferral{Talker: talkerKey, PendingFloorTS: floor})
			}
		}
		if len(floors) > 0 {
			if perr := o.store.PreservePendingFloors(ctx, acc.Wxid, floors, now); perr != nil {
				if ctx.Err() != nil {
					retErr = ctx.Err()
					finish(retErr)
					return res, retErr
				}
				retErr = fmt.Errorf("preserve pending floors: %w", perr)
				finish(retErr)
				return res, retErr
			}
		}
	}
	totalSessions = len(plannedJobs)

	jobs := make(chan sessionJob)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if ctx.Err() != nil {
					break
				}
				talkerKey := strings.TrimSpace(job.sess.Username)
				scopeKey := dedupScopeKey{account: strings.TrimSpace(acc.Wxid), talker: talkerKey}
				sessionOpenTasks := append([]llm.OpenTaskRef(nil), openTasksByScope[scopeKey]...)
				sessCtx, sessCancel := context.WithTimeout(ctx, o.effectiveSessionTimeout(cfg))
				out := o.processSession(
					sessCtx, ctx, acc.Wxid, acc.AccountDir, job.sess, req.Mode, floorTS, now, explicitNow, cfg,
					accountTasks, existingCandidates, sessionOpenTasks,
					getExtractor, o.maxPerSess, &imageBudget,
					job.wm, job.pendingFloor, job.gatedByChecker, profile,
				)
				sessCancel()
				resMu.Lock()
				res.SessionsScanned++
				if out.withNew {
					res.SessionsWithNew++
				}
				if out.failed {
					res.SessionsFailed++
					if out.errCode == errCodeVisionUnsupported {
						res.VisionUnsupported = true
					}
					if out.errMsg != "" && len(res.Errors) < 10 {
						res.Errors = append(res.Errors, out.errMsg)
					}
				}
				res.TotalNewMessages += out.newMessages
				res.TasksCreated += out.tasks
				res.TasksDeduplicated += out.deduped
				res.LLMCalls += out.llmCalls
				res.SkippedVoiceMessages += out.voiceSkipped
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
	for _, job := range plannedJobs {
		select {
		case <-ctx.Done():
			break
		case jobs <- job:
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()

	if err := ctx.Err(); err != nil {
		retErr = err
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

func isStableSessionIDPattern(p string) bool {
	return strings.HasPrefix(p, "wxid_") || strings.HasSuffix(p, "@chatroom") || strings.HasSuffix(p, "@openim")
}

func sessionMatchesAny(patterns []string, s wechat.Session) bool {
	if len(patterns) == 0 {
		return false
	}
	talker := strings.ToLower(strings.TrimSpace(s.Username))
	name := strings.ToLower(strings.TrimSpace(s.DisplayName))
	for _, raw := range patterns {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		// Stable chat/account IDs match ONLY the real session Username (ID),
		// exactly and case-insensitively. Never match display names or
		// substrings for stable IDs so a same-name different-ID group is not
		// muted by mistake.
		if isStableSessionIDPattern(p) {
			if p == talker {
				return true
			}
			continue
		}
		if p == talker || (name != "" && p == name) {
			return true
		}
		if strings.Contains(talker, p) || (name != "" && strings.Contains(name, p)) {
			return true
		}
	}
	return false
}

func hasWatchSessions(watch []string) bool {
	for _, w := range watch {
		if strings.TrimSpace(w) != "" {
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
	// Never slice here: held-out sessions must reach the incremental fair
	// scheduler (retry caps, deferred rotation), and watch_sessions is an
	// exact allowlist that bypasses max_sessions entirely.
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
	sessCtx context.Context,
	runCtx context.Context,
	account string,
	accountDir string,
	sess wechat.Session,
	mode string,
	floorTS int64,
	now time.Time,
	explicitNow bool,
	cfg config.Config,
	accountTasks []store.Task,
	existing map[dedupScopeKey][]DedupCandidate,
	sessionOpenTasks []llm.OpenTaskRef,
	getExtractor func() (TaskExtractor, error),
	maxMessages int,
	imageBudget *atomic.Int64,
	wm *store.Watermark,
	pendingFloor int64,
	gatedByChecker bool,
	profile llm.ContextProfile,
) (out sessionOutcome) {
	out.scanned = true
	talker := sess.Username
	if strings.TrimSpace(talker) == "" {
		out.scanned = false
		return out
	}
	sessionName := sess.DisplayName
	if strings.TrimSpace(sessionName) == "" {
		sessionName = talker
	}
	isGroup := sess.IsGroup || strings.HasSuffix(talker, "@chatroom")
	profile = llm.EffectiveContextProfile(profile)

	// Persist bounded success/failure coverage state for incremental scans only
	// (rescan stays isolated from incremental session_sync_state).
	// Priority order: rescan isolation, already committed, global run abort
	// (never fail/clear pending floors), real failure, then OK for scanned.
	defer func() {
		if mode == "rescan" {
			return
		}
		if out.committed {
			return
		}
		if runCtx.Err() != nil || out.errCode == errCodeCancelled {
			return
		}
		if out.failed {
			code := out.errCode
			if code == "" {
				code = errCodeInternal
			}
			failFloor := int64(0)
			noWm := wm == nil || (wm.LastTS <= 0 && wm.LastSeq <= 0)
			if noWm {
				failFloor = floorTS
				if pendingFloor > 0 && (failFloor <= 0 || pendingFloor < failFloor) {
					failFloor = pendingFloor
				}
			}
			failAt := now
			if !explicitNow {
				failAt = o.now()
			}
			failCtx, failCancel := context.WithTimeout(context.Background(), syncFinishTimeout)
			_, ferr := o.store.FailSessionSync(failCtx, account, talker, code, failAt, failFloor)
			failCancel()
			if ferr != nil {
				o.logger.Warn("record session failure failed", "error", sanitizeSyncError(ferr))
			}
			return
		}
		if out.scanned && sessCtx.Err() == nil {
			// Selected session had no fresh messages / was pre-skipped: mark OK
			// without touching the watermark.
			commitCtx, commitCancel := context.WithTimeout(context.Background(), syncFinishTimeout)
			_, cerr := o.store.CommitSessionSync(commitCtx, account, talker, 0, 0, now, 0)
			commitCancel()
			if cerr != nil {
				o.logger.Warn("mark session scanned failed", "error", sanitizeSyncError(cerr))
			}
		}
	}()

	abortSession := func() {
		out.failed = true
		if runCtx.Err() != nil {
			out.errCode = errCodeCancelled
			out.errMsg = "sync canceled"
		} else {
			out.errCode = errCodeTimeout
			out.errMsg = "session timed out"
		}
	}

	// Watermark pre-skip: in incremental mode a session whose newest known
	// message is strictly older than its saved watermark cannot have fresh
	// messages. Strict '<' preserves same-second higher-seq messages. When a
	// FreshMessageChecker already proved fresh rows exist, lagging SessionTable
	// metadata must never discard the session.
	if !gatedByChecker && mode != "rescan" && wm != nil && wm.LastTS > 0 && sess.LastTimestamp > 0 && sess.LastTimestamp < wm.LastTS {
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
		if pendingFloor > 0 && (q.StartTime <= 0 || pendingFloor < q.StartTime) {
			q.StartTime = pendingFloor
		}
	}

	msgs, err := o.wechat.GetMessages(sessCtx, account, talker, q)
	if err != nil {
		if sessCtx.Err() != nil {
			abortSession()
			return out
		}
		out.failed = true
		out.errCode = errCodeRead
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

	// Voice notes (local_type 34) are structurally unreadable here; count them
	// before any early noise-skip return and commit the count atomically only
	// inside the incremental watermark-commit transaction.
	voiceSkipped := 0
	for _, m := range fresh {
		if m.Type == 34 {
			voiceSkipped++
		}
	}

	// Rescan guard: a Latest window may skip backlog (even when fewer than
	// maxMessages rows were returned). Only advance an existing watermark when
	// the window is contiguous from the prior watermark position.
	advanceAllowed := true
	// Narrow rescan guard: a watermark-less talker protected by an older
	// pending first-sync floor must never get a watermark from a narrower
	// rescan window that could skip messages between pendingFloor and floorTS.
	if mode == "rescan" && (wm == nil || (wm.LastTS <= 0 && wm.LastSeq <= 0)) && pendingFloor > 0 && floorTS > pendingFloor {
		advanceAllowed = false
	}
	if q.Latest && wm != nil && (wm.LastTS > 0 || wm.LastSeq > 0) {
		oldest := fresh[0]
		if positionAfter(oldest.Time, oldest.Seq, wm.LastTS, wm.LastSeq) {
			advanceAllowed = false
			probe := wechat.MessageQuery{Limit: 1, Latest: false}
			if wm.LastTS > 0 {
				probe.WatermarkTS = wm.LastTS
				probe.WatermarkSeq = wm.LastSeq
			} else {
				probe.AfterSeq = wm.LastSeq
			}
			if prev, perr := o.wechat.GetMessages(sessCtx, account, talker, probe); perr == nil {
				if len(prev) == 0 {
					// No unprocessed message exists after the watermark.
					advanceAllowed = true
				} else if prev[0].Time == oldest.Time && prev[0].Seq == oldest.Seq {
					// The very next unprocessed message after the watermark IS
					// the window's oldest message -> contiguous.
					advanceAllowed = true
				}
			}
		}
	}
	advanceTo := func(seq, ts int64) bool {
		if !advanceAllowed {
			return true
		}
		if sessCtx.Err() != nil {
			abortSession()
			return false
		}
		if mode == "rescan" {
			changed, aerr := o.store.AdvanceWatermark(sessCtx, account, talker, seq, ts)
			if aerr != nil {
				if sessCtx.Err() != nil {
					abortSession()
					return false
				}
				out.failed = true
				out.errCode = errCodeStore
				out.errMsg = "advance watermark failed"
				return false
			}
			if changed {
				out.advanced = true
			}
			out.committed = true
			return true
		}
		changed, aerr := o.store.CommitSessionSync(sessCtx, account, talker, seq, ts, now, voiceSkipped)
		if aerr != nil {
			if sessCtx.Err() != nil {
				abortSession()
				return false
			}
			out.failed = true
			out.errCode = errCodeStore
			out.errMsg = "advance watermark failed"
			return false
		}
		if changed {
			out.advanced = true
		}
		out.committed = true
		out.voiceSkipped = voiceSkipped
		return true
	}

	noiseKeywords := NormalizeNoiseKeywords(cfg.NoiseKeywords)
	scope := dedupScopeKey{account: strings.TrimSpace(account), talker: strings.TrimSpace(talker)}
	candidateSet := append([]DedupCandidate(nil), existing[scope]...)

	// Resolve merged self aliases once per group session: all configured
	// aliases (up to 16) participate in local matching; prompt display caps at 8.
	var selfNames []string
	if isGroup {
		if provider, ok := o.wechat.(SelfAliasProvider); ok {
			selfNames = provider.SelfAliases(sessCtx, account, talker)
		}
		selfNames = wechat.MergeSelfAliasesForMatching(cfg.SelfAliases, selfNames)
	}

	// Exact per-group mention_only_sessions gate runs BEFORE vision and
	// attachment extraction. Without any self-relevance signal, skip vision and
	// attachments; skip LLM entirely when no open personal tasks exist, or run
	// strictly in updates-only mode when they do.
	updatesOnly := false
	var batchPollution *feedbackPollutionFilter
	if isGroup && exactTalkerInList(cfg.MentionOnlySessions, talker) && !messagesHaveSelfSignal(fresh, selfNames) {
		if len(sessionOpenTasks) == 0 {
			advanceTo(maxSeq, maxTS)
			return out
		}
		updatesOnly = true
	}

	// processSuggestions validates, gates, filters, deduplicates and persists
	// model suggestions. resolve returns the exact native evidence line (or
	// ok=false to veto the suggestion). It returns false when persistence
	// failed and the caller must preserve the session watermark for retry.
	processSuggestions := func(suggestions []llm.TaskSuggestion, resolve func(llm.TaskSuggestion) (DigestLineMeta, bool), batchEntries []DigestEntry, lineIndex map[int]DigestLineMeta) bool {
		for _, sug := range suggestions {
			deadlineClearedByPollution := false
			if batchPollution != nil {
				if batchPollution.pollutes(sug.Title) || batchPollution.pollutes(sug.Detail) {
					o.logger.Warn("dismiss feedback output pollution rejected", "kind", "task")
					continue
				}
				if batchPollution.pollutes(sug.Deadline) {
					o.logger.Warn("dismiss feedback output pollution cleared", "kind", "task_deadline")
					sug.Deadline = ""
					deadlineClearedByPollution = true
				}
			}
			evidence, ok := resolve(sug)
			if !ok {
				continue
			}
			sourceSeq, sourceTime := evidence.Msg.Seq, evidence.Msg.Time
			// Scrub secrets and labelled credential/temp-code values BEFORE any
			// rune truncation on every persisted output field.
			rawTitle := strings.Join(strings.Fields(scrubTaskOutputText(sug.Title)), " ")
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
			detail := strings.Join(strings.Fields(scrubTaskOutputText(sug.Detail)), " ")
			if r := []rune(detail); len(r) > 600 {
				detail = string(r[:600])
			}
			deadlineRaw := scrubTaskOutputText(sug.Deadline)
			var restoredDeadlineRef time.Time
			if deadlineClearedByPollution && strings.TrimSpace(deadlineRaw) == "" {
				// Re-derive the deadline from the current task's own native
				// anchor/support lines only (never an unrelated same-batch
				// message) instead of leaking the historical example's polluted
				// date or silently dropping the real deadline.
				supportEntries := deadlineSupportEntries(sug, evidence.Msg, lineIndex)
				deadlineRaw, restoredDeadlineRef = visibleDeadlineFromOriginal(evidence.Msg, supportEntries, now.Location(), 80)
			}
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
				OriginSourceSeq:  sourceSeq,
				OriginSourceTime: sourceTime,
				Deadline:         deadlineRaw,
				CreatedAt:        now.Unix(),
				UpdatedAt:        now.Unix(),
			}
			// Source anchor is ALWAYS the new native line; relative deadline
			// calendar resolution is derived separately (new commitment time
			// wins, otherwise the line that stated the deadline).
			createdRef := deadlineCalendarReference(sug, evidence.Msg, batchEntries, now.Location())
			if !restoredDeadlineRef.IsZero() {
				createdRef = restoredDeadlineRef
			}
			ApplyLeadTimeWithReference(&task, createdRef, now)
			task.DedupHash = DedupHash(account, talker, task.Title, task.DeadlineDate)

			if IsFuzzyDuplicateAt(task.Title, task.DeadlineDate, candidateSet, now) {
				out.deduped++
				continue
			}
			created, err := o.store.CreateTask(sessCtx, task)
			if err != nil {
				if sessCtx.Err() != nil {
					abortSession()
					return false
				}
				if errors.Is(err, store.ErrDuplicateTask) {
					out.deduped++
					continue
				}
				// Task persistence failed: preserve this batch's watermark for clean retry.
				out.failed = true
				out.errCode = errCodeStore
				out.errMsg = "save task failed"
				return false
			}
			candidateSet = append(candidateSet, DedupCandidate{
				Title: created.Title, DeadlineDate: created.DeadlineDate,
				Status: created.Status, CompletedAt: created.CompletedAt, UpdatedAt: created.UpdatedAt,
			})
			sessionOpenTasks = prependOpenRef(sessionOpenTasks, openTaskRefFromTaskProfile(created, profile.DetailPreviewRunes), profile.MaxSessionOpenTasks)
			out.tasks++
			EnrichTask(&created, now)
			out.created = append(out.created, created)
			o.publish("task.changed", map[string]any{"action": "created", "task": created})
		}
		return true
	}

	// Opt-in objective screenshot summarization (vision_enabled defaults false).
	// Side-table mode is preserved for Ollama and distinct vision_model configs.
	// Captions live in a side table keyed by the original fresh slice index and
	// are NEVER written into Message.Content, so OCR text cannot spoof sender
	// authorship or group ownership evidence. Pre-watermark messages NEVER enter
	// vision summarization.
	vmode := visionModeForConfig(cfg)
	imageSummaries := map[int]string{}
	nativeImages := map[int]nativeImageAttachment{}
	if vmode == visionModeNative && !updatesOnly {
		// Native interleaved multimodal mode: decrypt/budget fresh images before
		// noise filtering so pure-image notices survive placeholder filtering.
		// The mention-only gate above and group relevance/isolated mention gates
		// inside collectNativeImages run BEFORE any image read.
		var ok bool
		nativeImages, ok = o.collectNativeImages(sessCtx, account, talker, fresh, isGroup, selfNames, imageBudget, &out)
		if !ok {
			if out.errCode == errCodeCancelled && runCtx.Err() == nil {
				out.errCode = errCodeTimeout
				out.errMsg = "session timed out"
			}
			return out
		}
	}
	if vmode == visionModeSideTable && !updatesOnly {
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
				if sessCtx.Err() != nil {
					abortSession()
					return out
				}
				if imageBudget != nil && imageBudget.Load() <= 0 {
					out.imagesSkipped++
					continue
				}
				img, rerr := reader.ReadDecryptedImage(sessCtx, account, m.ImageID, talker, m.Time)
				if rerr != nil {
					if sessCtx.Err() != nil {
						abortSession()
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
					out.errCode = errCodeLLM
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
				summaryRaw, serr := summarizer.SummarizeImage(sessCtx, llm.ImageSummaryRequest{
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
					if sessCtx.Err() != nil {
						abortSession()
						return out
					}
					// Model timeout/network/parse errors fail the session and
					// preserve the watermark for retry.
					out.failed = true
					out.errCode = classifyLLMErrorCode(serr)
					if errors.Is(serr, llm.ErrVisionUnsupported) {
						out.errMsg = visionUnsupportedHint
					} else {
						out.errMsg = "image summary failed: " + sanitizeSyncError(serr)
					}
					return out
				}
				if summary := sanitizeImageSummary(summaryRaw); summary != "" {
					imageSummaries[idx] = summary
				}
			}
		}
	}

	// Deterministic 3-way noise filtering (actionable / context_only / noise),
	// configured keyword noise filtering, and image side channels.
	// A type=3 image with a non-empty summary or a native multimodal attachment
	// is actionable (bypassing placeholderOnlyRe) so pure-image 1-on-1
	// notifications are never dropped.
	type keptEntry struct {
		origIdx   int
		msg       wechat.Message
		cls       MessageClass
		summary   string
		hasNative bool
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
		hasNative := false
		if m.Type == 3 {
			if att, ok := nativeImages[i]; ok && len(att.Data) > 0 && !m.AppMsgNoise {
				hasNative = true
			}
		}
		cls := ClassifyMessage(m)
		if m.Type == 3 && summary != "" {
			cls = ClassActionable
		}
		if hasNative {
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
		kept = append(kept, keptEntry{origIdx: i, msg: m, cls: cls, summary: summary, hasNative: hasNative})
		if cls == ClassActionable {
			actionableCount++
			if hasNative || !(m.Type == 3 && summary != "" && isPureImageNoiseSummary(summary)) {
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
	// mode (no self-relevance signal). Pre-watermark messages never enter here.
	if !updatesOnly && cfg.AttachmentExtractEnabled && strings.TrimSpace(accountDir) != "" {
		used := 0
		for i := range kept {
			if used >= maxAttachmentsPerSession {
				break
			}
			if sessCtx.Err() != nil {
				abortSession()
				return out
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
			if sessCtx.Err() != nil {
				abortSession()
				return out
			}
			// Match recorded FileSize to prevent cross-group same-filename mixups.
			path, lerr := wechat.LocateAttachmentFileWithSize(accountDir, fileName, m.Time, m.Attachment.FileSize)
			if sessCtx.Err() != nil {
				abortSession()
				return out
			}
			if lerr != nil {
				o.logger.Debug("attachment locate skipped", "error", sanitizeSyncError(lerr))
				continue
			}
			snippet, eerr := wechat.ExtractAttachmentTextContext(sessCtx, path, attachmentDigestMaxRunes)
			if sessCtx.Err() != nil {
				abortSession()
				return out
			}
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
		if sessCtx.Err() != nil {
			abortSession()
			return out
		}
	}

	entries := make([]DigestEntry, len(kept))
	for i := range kept {
		ent := DigestEntry{
			Msg:           kept[i].msg,
			ImageSummary:  kept[i].summary,
			OriginalIndex: kept[i].origIdx,
		}
		if kept[i].hasNative {
			if att, ok := nativeImages[kept[i].origIdx]; ok && len(att.Data) > 0 {
				ent.HasNativeImage = true
				ent.NativeImageBytes = len(att.Data)
			}
		}
		entries[i] = ent
	}
	digestOpts := DigestOptions{
		MaxLines:     profile.MaxLines,
		MaxRunes:     llm.DigestBodyMaxRunes(profile),
		MaxLineRunes: profile.MaxLineRunes,
	}
	batches := chunkDigestEntryBatchesWithOptions(sessionName, isGroup, entries, digestOpts)
	if len(batches) == 0 {
		advanceTo(maxSeq, maxTS)
		return out
	}
	// Read-only pre-watermark [前文] context runs only AFTER deterministic
	// noise filtering, group relevance gating and batching, and ONLY for
	// incremental scans with an existing wmTS > 0 and non-empty fresh work.
	var preWatermark []wechat.Message
	if mode != "rescan" && wm != nil && wm.LastTS > 0 && len(fresh) > 0 && profile.PreWatermarkLines > 0 {
		if reader, ok := o.wechat.(PreWatermarkReader); ok {
			minTS := wm.LastTS - 72*3600
			pre, perr := reader.GetMessagesBeforeWatermark(sessCtx, account, talker, wm.LastTS, wm.LastSeq, minTS, profile.PreWatermarkLines)
			if perr != nil {
				if sessCtx.Err() != nil {
					abortSession()
					return out
				}
				out.failed = true
				out.errCode = errCodeRead
				out.errMsg = "load pre-watermark context failed"
				return out
			}
			preWatermark = pre
		}
	}
	// Prepend pre-watermark read-only [前文] context ONLY to Batch 1's Entries
	// (never OwnEntries, vision, attachments, mention counts, anchor or support).
	if len(preWatermark) > 0 {
		preEntries := buildPreWatermarkEntries(preWatermark)
		if len(preEntries) > 0 {
			b := &batches[0]
			merged := make([]DigestEntry, 0, len(preEntries)+len(b.Entries))
			merged = append(merged, preEntries...)
			merged = append(merged, b.Entries...)
			b.Entries = merged
			b.OverlapEntries = append(append([]DigestEntry(nil), preEntries...), b.OverlapEntries...)
			preMsgs := make([]wechat.Message, 0, len(preEntries))
			for _, e := range preEntries {
				preMsgs = append(preMsgs, e.Msg)
			}
			b.Overlap = append(preMsgs, b.Overlap...)
		}
	}
	openTitles, doneTitles := scopedPromptTitles(accountTasks, account, talker, now, 30, 25)

	for _, batch := range batches {
		if sessCtx.Err() != nil {
			abortSession()
			return out
		}
		digest, metas := BuildDigestEntries(sessionName, isGroup, batch.Entries, digestOpts)
		if digest == "" {
			continue
		}
		lineIndex := make(map[int]DigestLineMeta, len(metas))
		for _, meta := range metas {
			lineIndex[meta.LineNum] = meta
		}
		visibleActionable := visibleNativeActionableLines(metas)
		var batchImages []llm.DigestImage
		if vmode == visionModeNative && !updatesOnly {
			batchImages = buildBatchImages(metas, nativeImages)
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
			out.errCode = errCodeLLM
			out.errMsg = "LLM extractor unavailable: " + sanitizeSyncError(err)
			return out
		}
		out.llmCalls++
		visibleOpen := llm.RenderableOpenTasks(sessionOpenTasks, profile.MaxSessionOpenTasks)
		openSnapshot := append([]llm.OpenTaskRef(nil), visibleOpen...)
		allowedUpdateIDs := make(map[string]struct{}, len(openSnapshot))
		for _, ref := range openSnapshot {
			if id := strings.TrimSpace(ref.ID); id != "" {
				allowedUpdateIDs[id] = struct{}{}
			}
		}
		feedbackExamples := o.retrieveFeedbackExamples(
			sessCtx, account, talker, isGroup, updatesOnly, batchImages, metas, selfNames, profile.MaxLineRunes, now,
		)
		resp, err := extractWithUpdates(sessCtx, ex, llm.ExtractRequest{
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
			ContextProfile:     profile,
			Images:             batchImages,
			FeedbackExamples:   feedbackExamples,
		})
		if err != nil {
			if sessCtx.Err() != nil {
				abortSession()
				return out
			}
			// Critical: LLM failure means DO NOT advance this session's watermark.
			// ErrVisionUnsupported fails ONLY this session (never retries
			// text-only) with a user-actionable hint so sibling text sessions
			// still commit cleanly.
			out.failed = true
			out.errCode = classifyLLMErrorCode(err)
			if errors.Is(err, llm.ErrVisionUnsupported) {
				out.errMsg = visionUnsupportedHint
			} else {
				out.errMsg = "LLM extraction failed: " + sanitizeSyncError(err)
			}
			return out
		}
		// Output pollution validation may only use examples the extractor
		// actually reports as rendered. Legacy/custom extractors that do not
		// report RenderedFeedback must not be filtered against attempted
		// candidates that may never have reached the model.
		renderedFeedback := resp.RenderedFeedback
		batchPollution = newFeedbackPollutionFilter(renderedFeedback, visibleDigestTexts(metas, profile.MaxLineRunes), now)
		imageGate := newNativeImageGate(vmode == visionModeNative && !updatesOnly, resp.ImageNotes)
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
				out.errCode = errCodeLLM
				out.errMsg = "LLM extraction failed: malformed group task anchor structure"
				return out
			}
		}
		if !updatesOnly {
			var resolve func(llm.TaskSuggestion) (DigestLineMeta, bool)
			if isGroup {
				resolve = func(sug llm.TaskSuggestion) (DigestLineMeta, bool) {
					return verifyGroupTaskEvidence(sug, lineIndex, selfNames, imageGate)
				}
			} else {
				resolve = func(sug llm.TaskSuggestion) (DigestLineMeta, bool) {
					return verifyPrivateTaskEvidence(sug, lineIndex, visibleActionable, imageGate)
				}
			}
			if !processSuggestions(resp.Tasks, resolve, batch.Entries, lineIndex) {
				return out
			}
		}
		if len(resp.Updates) > 0 {
			if !o.applyTaskUpdates(sessCtx, account, talker, isGroup, resp.Updates, allowedUpdateIDs, lineIndex, visibleActionable, &sessionOpenTasks, &candidateSet, now, &out, profile, batchPollution, imageGate) {
				if sessCtx.Err() != nil {
					abortSession()
				}
				return out
			}
		}
	}
	if sessCtx.Err() != nil {
		abortSession()
		return out
	}

	// Every digest batch's LLM extraction and persistence succeeded for this
	// session: advance the session watermark past all fresh messages (including
	// any trailing noise) as one atomic per-session decision.
	advanceTo(maxSeq, maxTS)
	return out
}

// buildPreWatermarkEntries filters deterministic noise out of pre-watermark
// context messages and marks the rest as read-only overlap entries.
func buildPreWatermarkEntries(msgs []wechat.Message) []DigestEntry {
	out := make([]DigestEntry, 0, len(msgs))
	for _, m := range msgs {
		if m.Type == 10000 || m.Type == 10002 || m.Type == 47 {
			continue
		}
		if ClassifyMessage(m) == ClassNoise {
			continue
		}
		out = append(out, DigestEntry{Msg: m, Overlap: true, OriginalIndex: -1})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Msg.Time != out[j].Msg.Time {
			return out[i].Msg.Time < out[j].Msg.Time
		}
		return out[i].Msg.Seq < out[j].Msg.Seq
	})
	return out
}

// visibleNativeActionableLines returns rendered native (non-[前文])
// non-error-image actionable lines in display order.
func visibleNativeActionableLines(metas []DigestLineMeta) []DigestLineMeta {
	out := make([]DigestLineMeta, 0, len(metas))
	for _, meta := range metas {
		if meta.IsOverlap || meta.Kind != ClassActionable || metaIsPureErrorImage(meta) {
			continue
		}
		out = append(out, meta)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LineNum < out[j].LineNum })
	return out
}

func prependOpenRef(list []llm.OpenTaskRef, ref llm.OpenTaskRef, limit int) []llm.OpenTaskRef {
	if strings.TrimSpace(ref.ID) == "" {
		return list
	}
	if limit <= 0 {
		limit = 8
	}
	out := make([]llm.OpenTaskRef, 0, len(list)+1)
	out = append(out, ref)
	for _, existing := range list {
		if strings.TrimSpace(existing.ID) == strings.TrimSpace(ref.ID) {
			continue
		}
		out = append(out, existing)
		if len(out) >= limit {
			break
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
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
	return openTaskRefFromTaskProfile(t, 120)
}

func openTaskRefFromTaskProfile(t store.Task, previewRunes int) llm.OpenTaskRef {
	if previewRunes <= 0 {
		previewRunes = 120
	}
	return llm.OpenTaskRef{
		ID:            t.ID,
		Title:         strings.TrimSpace(t.Title),
		DetailPreview: headTailPreview(t.Detail, previewRunes),
		Deadline:      strings.TrimSpace(t.Deadline),
	}
}

// scopedPromptTitles builds bounded same-session (source_account,
// source_talker) title lists for the LLM prompt, prioritizing recently
// updated entries so cross-session, cross-account or stale task lists never
// leak into the prompt or blow the Ollama num_ctx budget.
func scopedPromptTitles(tasks []store.Task, account, talker string, now time.Time, maxOpen, maxDone int) ([]string, []string) {
	type item struct {
		title   string
		updated int64
		order   int
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	if talker == "" {
		return []string{}, []string{}
	}
	var open, done []item
	for i, t := range tasks {
		if strings.TrimSpace(t.Title) == "" {
			continue
		}
		if strings.TrimSpace(t.SourceAccount) != account || strings.TrimSpace(t.SourceTalker) != talker {
			continue
		}
		it := item{
			title:   t.Title,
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
		// Empty quote replies / non-quote attachments must never fall back to
		// raw Content (which may embed quoted or forwarded material).
		return false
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

// evidenceMessageText returns only the sender-authored text of one message
// (quote bodies exclude ReferContent; attachment/card display text is not
// authored plain text).
func evidenceMessageText(m wechat.Message) string {
	return strings.TrimSpace(m.AuthoredText())
}

// hasTimeEvidence reports whether text contains an explicit or relative date
// / clock expression usable as new deadline evidence.
func hasTimeEvidence(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	// Use a leap-year reference so bare yearless "2月29日" / "02-29" parses as
	// valid time evidence instead of failing against non-leap 1970.
	ref := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, _, ok := extractDateFromText(text, ref, ref, "start"); ok {
		return true
	}
	if s, e := extractTimePair(text); s != nil || e != nil {
		return true
	}
	return false
}

var priorityEvidenceKeywords = []string{
	"紧急", "加急", "尽快", "马上", "立刻", "立即", "优先", "高优", "重要",
	"务必", "来不及", "不急", "不着急", "低优先", "抽空", "有空再说",
	"urgent", "asap", "priority", "high priority", "low priority",
}

// hasPriorityEvidence reports whether text carries explicit priority/urgency
// wording justifying a priority mutation.
func hasPriorityEvidence(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	for _, kw := range priorityEvidenceKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func sameEvidenceMessage(a, b wechat.Message) bool {
	if a.Time != b.Time || a.Seq != b.Seq {
		return false
	}
	if a.DB != "" && b.DB != "" && a.DB != b.DB {
		return false
	}
	return true
}

// deadlineSupportEntries selects only the batch lines explicitly referenced by
// the current suggestion (anchor + support), excluding overlap/noise/pure-error
// images. Unrelated same-batch messages must never supply a restored deadline.
func deadlineSupportEntries(sug llm.TaskSuggestion, nativeMsg wechat.Message, index map[int]DigestLineMeta) []DigestEntry {
	if len(index) == 0 {
		return nil
	}
	out := make([]DigestEntry, 0, 1+len(sug.Support))
	seen := make([]wechat.Message, 0, 2+len(sug.Support))
	addLine := func(n int) {
		if n <= 0 {
			return
		}
		meta, ok := index[n]
		if !ok || meta.IsOverlap || meta.Kind == ClassNoise || metaIsPureErrorImage(meta) {
			return
		}
		if talker := strings.TrimSpace(meta.Msg.Talker); talker != "" && strings.TrimSpace(nativeMsg.Talker) != "" && talker != strings.TrimSpace(nativeMsg.Talker) {
			return
		}
		for _, prev := range seen {
			if sameEvidenceMessage(prev, meta.Msg) {
				return
			}
		}
		seen = append(seen, meta.Msg)
		out = append(out, DigestEntry{Msg: meta.Msg})
	}
	addLine(sug.Anchor)
	for _, n := range sug.Support {
		addLine(n)
	}
	return out
}

// deadlineEvidenceExcerpt returns a bounded single-line excerpt that keeps the
// trailing date/time evidence span (with a little following context for clock
// time) so an 80-rune preview cap can never discard the real deadline.
func deadlineEvidenceExcerpt(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	type span struct{ start, end int }
	var dateSpans, timeSpans []span
	collect := func(dst *[]span, re *regexp.Regexp) {
		for _, loc := range re.FindAllStringIndex(s, -1) {
			*dst = append(*dst, span{
				start: len([]rune(s[:loc[0]])),
				end:   len([]rune(s[:loc[1]])),
			})
		}
	}
	for _, re := range []*regexp.Regexp{isoDateRe, cnDateRe, mdDateRe, relativeTomorrow, relativeTodayRe, relativeDayAfterTomorrow, weekdayRe} {
		collect(&dateSpans, re)
	}
	for _, re := range []*regexp.Regexp{timeRangeRe, singleTimeRe, cnClockRe} {
		collect(&timeSpans, re)
	}
	spans := dateSpans
	if len(spans) == 0 {
		spans = timeSpans
	}
	if len(spans) == 0 {
		return headTailPreview(s, maxRunes)
	}
	best := spans[0]
	for _, sp := range spans {
		if sp.start >= best.start {
			best = sp
		}
	}
	if best.end-best.start >= maxRunes {
		return string(r[best.start : best.start+maxRunes])
	}
	windowEnd := best.end + maxRunes/4
	if windowEnd > len(r) {
		windowEnd = len(r)
	}
	remaining := maxRunes - (windowEnd - best.start)
	if remaining < 0 {
		windowEnd = best.start + maxRunes
		remaining = 0
	}
	windowStart := best.start - remaining
	if windowStart < 0 {
		windowStart = 0
	}
	if windowEnd-windowStart < maxRunes && windowEnd < len(r) {
		windowEnd += maxRunes - (windowEnd - windowStart)
		if windowEnd > len(r) {
			windowEnd = len(r)
		}
	}
	return strings.TrimSpace(string(r[windowStart:windowEnd]))
}

// visibleDeadlineFromOriginal extracts a scrubbed, bounded deadline source
// phrase from the native evidence line first, then the task's own valid
// anchor/support lines carrying time evidence. It returns the line's timestamp
// as the relative-date calendar reference.
func visibleDeadlineFromOriginal(nativeMsg wechat.Message, entries []DigestEntry, loc *time.Location, maxRunes int) (string, time.Time) {
	toLocal := func(unix int64) time.Time {
		if unix <= 0 {
			return time.Time{}
		}
		t := time.Unix(unix, 0)
		if loc != nil {
			t = t.In(loc)
		}
		return t
	}
	candidates := make([]wechat.Message, 0, len(entries)+1)
	candidates = append(candidates, nativeMsg)
	for _, ent := range entries {
		if ent.Overlap || sameEvidenceMessage(ent.Msg, nativeMsg) {
			continue
		}
		candidates = append(candidates, ent.Msg)
	}
	for _, m := range candidates {
		text := evidenceMessageText(m)
		if text == "" || !hasTimeEvidence(text) {
			continue
		}
		cleaned := redact.ScrubChatText(text)
		if cleaned == "" {
			continue
		}
		phrase := canonicalDeadlinePhrase(cleaned)
		if phrase == "" {
			continue
		}
		return deadlineEvidenceExcerpt(phrase, maxRunes), toLocal(m.Time)
	}
	return "", time.Time{}
}

// canonicalDeadlinePhrase extracts only the matched canonical date/time
// expression from already-scrubbed text (for example "2026-12-31 15:00",
// "明天", "后天" or "本周五 18:00"). Keeping just the clean date/time phrase
// ensures nearby credential-like tokens can never be dragged into
// task.deadline even if a new obfuscation variant appears.
func canonicalDeadlinePhrase(cleaned string) string {
	s := strings.TrimSpace(cleaned)
	if s == "" {
		return ""
	}
	ref := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if span, ok := firstDeadlineDateSpan(s, ref); ok {
		end := span.end
		if ts, okTime := deadlineTimeSpanAfter(s, span.end); okTime {
			end = ts.end
		}
		return strings.TrimSpace(s[span.start:end])
	}
	if span, ok := firstDeadlineTimeSpan(s); ok {
		return strings.TrimSpace(s[span.start:span.end])
	}
	return ""
}

type deadlinePhraseSpan struct{ start, end int }

// firstDeadlineDateSpan mirrors the date selection order and validation of
// extractDateFromText without taking the trailing raw snippet tail.
func firstDeadlineDateSpan(text string, today time.Time) (deadlinePhraseSpan, bool) {
	loc := today.Location()
	for _, m := range isoDateRe.FindAllStringSubmatchIndex(text, -1) {
		start, end := m[0], m[1]
		if start > 0 && isDigitByte(text[start-1]) {
			continue
		}
		if isNonDeadlineContext(text, start, end) {
			continue
		}
		y, _ := strconv.Atoi(matchGroup(text, m, 1))
		mo, _ := strconv.Atoi(matchGroup(text, m, 2))
		da, _ := strconv.Atoi(matchGroup(text, m, 3))
		if _, ok := dateAt(y, time.Month(mo), da, loc); !ok {
			continue
		}
		return deadlinePhraseSpan{start: start, end: end}, true
	}
	for _, m := range cnDateRe.FindAllStringSubmatchIndex(text, -1) {
		start, end := m[0], m[1]
		if start > 0 && isDigitByte(text[start-1]) {
			continue
		}
		if isNonDeadlineContext(text, start, end) {
			continue
		}
		mo, _ := strconv.Atoi(matchGroup(text, m, 1))
		da, _ := strconv.Atoi(matchGroup(text, m, 2))
		if mo < 1 || mo > 12 || da < 1 || da > 31 {
			continue
		}
		if _, ok := inferYear(mo, da, today); !ok {
			continue
		}
		return deadlinePhraseSpan{start: start, end: end}, true
	}
	for _, m := range mdDateRe.FindAllStringSubmatchIndex(text, -1) {
		start, end := m[0], m[1]
		if start > 0 {
			prev := text[start-1]
			if isDigitByte(prev) || prev == '-' || prev == '/' {
				continue
			}
		}
		if end < len(text) && (isDigitByte(text[end]) || text[end] == '-' || text[end] == '/') {
			continue
		}
		after := text[end:]
		if len(after) > 8 {
			after = after[:8]
		}
		if nonDateUnitAfterRe.MatchString(after) {
			continue
		}
		if isNonDeadlineContext(text, start, end) {
			continue
		}
		mo, _ := strconv.Atoi(matchGroup(text, m, 1))
		da, _ := strconv.Atoi(matchGroup(text, m, 2))
		if mo < 1 || mo > 12 || da < 1 || da > 31 {
			continue
		}
		if _, ok := inferYear(mo, da, today); !ok {
			continue
		}
		return deadlinePhraseSpan{start: start, end: end}, true
	}
	for _, re := range []*regexp.Regexp{relativeTodayRe, relativeTomorrow, relativeDayAfterTomorrow} {
		if loc := re.FindStringIndex(text); loc != nil {
			return deadlinePhraseSpan{start: loc[0], end: loc[1]}, true
		}
	}
	if loc := weekdayRe.FindStringIndex(text); loc != nil {
		return deadlinePhraseSpan{start: loc[0], end: loc[1]}, true
	}
	return deadlinePhraseSpan{}, false
}

func deadlineTimeGapOnly(gap string) bool {
	for _, r := range gap {
		switch r {
		case ' ', '\t', '，', ',', '、':
		default:
			return false
		}
	}
	return true
}

// deadlineTimeSpanAfter finds a clock time expression that immediately follows
// the matched date (allowing only whitespace or light punctuation between).
func deadlineTimeSpanAfter(text string, from int) (deadlinePhraseSpan, bool) {
	if from < 0 || from >= len(text) {
		return deadlinePhraseSpan{}, false
	}
	limit := from + 32
	if limit > len(text) {
		limit = len(text)
	}
	tail := text[from:limit]
	bestStart, bestEnd := -1, -1
	for _, re := range []*regexp.Regexp{timeRangeRe, singleTimeRe, cnClockRe} {
		loc := re.FindStringSubmatchIndex(tail)
		if loc == nil {
			continue
		}
		if !deadlineTimeGapOnly(tail[:loc[0]]) {
			continue
		}
		if bestStart < 0 || loc[0] < bestStart || (loc[0] == bestStart && loc[1] > bestEnd) {
			bestStart, bestEnd = loc[0], loc[1]
		}
	}
	if bestStart < 0 {
		return deadlinePhraseSpan{}, false
	}
	return deadlinePhraseSpan{start: from + bestStart, end: from + bestEnd}, true
}

func firstDeadlineTimeSpan(text string) (deadlinePhraseSpan, bool) {
	bestStart, bestEnd := -1, -1
	for _, re := range []*regexp.Regexp{timeRangeRe, singleTimeRe, cnClockRe} {
		loc := re.FindStringIndex(text)
		if loc == nil {
			continue
		}
		if bestStart < 0 || loc[0] < bestStart || (loc[0] == bestStart && loc[1] > bestEnd) {
			bestStart, bestEnd = loc[0], loc[1]
		}
	}
	if bestStart < 0 {
		return deadlinePhraseSpan{}, false
	}
	return deadlinePhraseSpan{start: bestStart, end: bestEnd}, true
}

// deadlineCalendarReference chooses the calendar reference for relative
// deadline parsing without changing the native source anchor: a new time
// signal on the native evidence line wins; otherwise the calendar date of the
// line that stated the deadline (e.g. Day-1 [前文]) is used. Falls back to the
// native line timestamp when no other evidence line exists.
func deadlineCalendarReference(sug llm.TaskSuggestion, nativeMsg wechat.Message, entries []DigestEntry, loc *time.Location) time.Time {
	toLocal := func(unix int64) time.Time {
		t := time.Unix(unix, 0)
		if loc != nil {
			t = t.In(loc)
		}
		return t
	}
	nativeText := evidenceMessageText(nativeMsg)
	if nativeMsg.Time > 0 && hasTimeEvidence(nativeText) {
		return toLocal(nativeMsg.Time)
	}
	deadlineText := strings.TrimSpace(sug.Deadline)
	var matchBefore, anyBefore, matchAny, anyRef time.Time
	for _, ent := range entries {
		m := ent.Msg
		if m.Time <= 0 || sameEvidenceMessage(m, nativeMsg) {
			continue
		}
		text := evidenceMessageText(m)
		if text == "" || !hasTimeEvidence(text) {
			continue
		}
		t := toLocal(m.Time)
		match := deadlineText != "" && (strings.Contains(text, deadlineText) || strings.Contains(deadlineText, text))
		before := nativeMsg.Time <= 0 || m.Time <= nativeMsg.Time
		if match {
			if matchBefore.IsZero() || (before && t.After(matchBefore)) || (!before && matchBefore.IsZero()) {
				if before {
					matchBefore = t
				} else if matchAny.IsZero() || t.Before(matchAny) {
					matchAny = t
				}
			}
		}
		if before {
			if anyBefore.IsZero() || t.After(anyBefore) {
				anyBefore = t
			}
		} else if anyRef.IsZero() || t.Before(anyRef) {
			anyRef = t
		}
	}
	switch {
	case !matchBefore.IsZero():
		return matchBefore
	case !matchAny.IsZero():
		return matchAny
	case !anyBefore.IsZero():
		return anyBefore
	case !anyRef.IsZero():
		return anyRef
	case nativeMsg.Time > 0:
		return toLocal(nativeMsg.Time)
	default:
		return time.Time{}
	}
}

func groupTaskAnchorStructurallyValid(sug llm.TaskSuggestion, index map[int]DigestLineMeta) bool {
	if sug.AnchorInvalid || sug.Anchor <= 0 {
		return false
	}
	anchor, ok := index[sug.Anchor]
	if !ok || anchor.IsOverlap || anchor.Kind == ClassNoise {
		return false
	}
	return true
}

// verifyGroupTaskEvidence is the deterministic Go gate for group-chat task
// suggestions. It returns the exact native evidence line to anchor SourceSeq /
// SourceTime on, or ok=false to veto the suggestion.
func verifyGroupTaskEvidence(sug llm.TaskSuggestion, index map[int]DigestLineMeta, selfNames []string, opts ...nativeImageGate) (DigestLineMeta, bool) {
	var zero DigestLineMeta
	var gate nativeImageGate
	if len(opts) > 0 {
		gate = opts[0]
	}
	if strings.EqualFold(strings.TrimSpace(sug.Ownership), "other") {
		return zero, false
	}
	if sug.AnchorInvalid || sug.Anchor <= 0 {
		return zero, false
	}
	anchor, ok := index[sug.Anchor]
	if !ok || anchor.IsOverlap || anchor.Kind == ClassNoise {
		return zero, false
	}
	if metaIsPureErrorImage(anchor) {
		return zero, false
	}
	// Native pure-image anchor: only kind=notice evidence may create a task.
	if !gate.allowNewTaskAnchor(anchor) {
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
	if anchor.Msg.Type == 3 && (strings.TrimSpace(anchor.ImageSummary) != "" || anchor.HasNativeImage) {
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
				return sup, true
			}
			if isIsolatedOthersMention(sup.Msg) {
				if selfClaim != nil {
					return *selfClaim, true
				}
				continue
			}
			if lineHasSelfRelevance(sup.Msg, selfNames) {
				if !gate.allowNewTaskAnchor(sup) {
					continue
				}
				return sup, true
			}
			if selfClaim != nil {
				return *selfClaim, true
			}
		}
		return zero, false
	}
	// Hard veto on others-mention: only an explicit self-claim support line
	// overrides it, and the task anchors on that claim message.
	if isIsolatedOthersMention(anchor.Msg) {
		if selfClaim != nil {
			return *selfClaim, true
		}
		return zero, false
	}
	if lineHasSelfRelevance(anchor.Msg, selfNames) {
		return anchor, true
	}
	// No self-relevance on the anchor (plain group chatter or a quoted
	// @所有人 that is not authored text): require an explicit self-claim.
	if selfClaim != nil {
		return *selfClaim, true
	}
	return zero, false
}

// verifyPrivateTaskEvidence validates private-chat new task suggestions.
// Explicit anchors must be positive, native (non-overlap), non-noise and not a
// pure-error image. A truly omitted JSON anchor is accepted ONLY when the
// batch has exactly one visible native non-overlap actionable line (never the
// last batch line blindly).
func verifyPrivateTaskEvidence(sug llm.TaskSuggestion, index map[int]DigestLineMeta, visibleActionable []DigestLineMeta, opts ...nativeImageGate) (DigestLineMeta, bool) {
	var zero DigestLineMeta
	var gate nativeImageGate
	if len(opts) > 0 {
		gate = opts[0]
	}
	if strings.EqualFold(strings.TrimSpace(sug.Ownership), "other") {
		return zero, false
	}
	if sug.AnchorInvalid {
		return zero, false
	}
	if sug.AnchorSet && sug.Anchor <= 0 {
		return zero, false
	}
	if sug.Anchor > 0 {
		meta, ok := index[sug.Anchor]
		if !ok || meta.IsOverlap || meta.Kind == ClassNoise || metaIsPureErrorImage(meta) {
			return zero, false
		}
		if !gate.allowNewTaskAnchor(meta) {
			return zero, false
		}
		return meta, true
	}
	if sug.Anchor < 0 || sug.AnchorSet {
		return zero, false
	}
	if len(visibleActionable) != 1 {
		return zero, false
	}
	meta := visibleActionable[0]
	if !gate.allowNewTaskAnchor(meta) {
		return zero, false
	}
	return meta, true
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

func updateDedupCandidate(cands []DedupCandidate, updated store.Task) []DedupCandidate {
	for i := range cands {
		if strings.TrimSpace(cands[i].Title) == strings.TrimSpace(updated.Title) {
			cands[i].DeadlineDate = updated.DeadlineDate
			cands[i].Status = updated.Status
			cands[i].CompletedAt = updated.CompletedAt
			cands[i].UpdatedAt = updated.UpdatedAt
			return cands
		}
	}
	return append(cands, DedupCandidate{
		Title: updated.Title, DeadlineDate: updated.DeadlineDate,
		Status: updated.Status, CompletedAt: updated.CompletedAt, UpdatedAt: updated.UpdatedAt,
	})
}

// applyTaskUpdates safely applies LLM-provided updates to same-session open
// todos. Only task IDs actually rendered in the prompt snapshot
// (allowedUpdateIDs) are eligible; account/talker/status are re-verified
// inside the store transaction. Group updates require a strict positive
// non-overlap non-isolated-other-mention anchor; private updates accept a
// valid explicit native anchor or (when truly omitted) the unique visible
// native actionable line. Deadline/priority mutations require matching new
// evidence on the cited native line. Detail text is scrubbed and capped;
// status is never downgraded and tasks are never deleted.
func (o *Orchestrator) applyTaskUpdates(
	ctx context.Context,
	account, talker string,
	isGroup bool,
	updates []llm.TaskUpdate,
	allowedUpdateIDs map[string]struct{},
	index map[int]DigestLineMeta,
	visibleActionable []DigestLineMeta,
	sessionOpenTasks *[]llm.OpenTaskRef,
	candidateSet *[]DedupCandidate,
	now time.Time,
	out *sessionOutcome,
	profile llm.ContextProfile,
	pollution *feedbackPollutionFilter,
	opts ...nativeImageGate,
) bool {
	var gate nativeImageGate
	if len(opts) > 0 {
		gate = opts[0]
	}
	for _, upd := range updates {
		id := strings.TrimSpace(upd.TaskID)
		if id == "" {
			continue
		}
		if _, ok := allowedUpdateIDs[id]; !ok {
			continue
		}
		if upd.AnchorInvalid {
			continue
		}
		deadlineClearedByPollution := false
		if pollution != nil {
			if pollution.pollutes(upd.AppendDetail) {
				o.logger.Warn("dismiss feedback output pollution rejected", "kind", "update")
				continue
			}
			if pollution.pollutes(upd.Deadline) {
				o.logger.Warn("dismiss feedback output pollution cleared", "kind", "update_deadline")
				upd.Deadline = ""
				deadlineClearedByPollution = true
			}
		}
		var anchorMeta DigestLineMeta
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
			if !gate.allowUpdateAnchor(meta) {
				continue
			}
			anchorMeta = meta
		} else {
			if upd.AnchorSet && upd.Anchor <= 0 {
				continue
			}
			if upd.Anchor > 0 {
				meta, ok := index[upd.Anchor]
				if !ok || meta.IsOverlap || meta.Kind == ClassNoise || metaIsPureErrorImage(meta) {
					continue
				}
				if !gate.allowUpdateAnchor(meta) {
					continue
				}
				anchorMeta = meta
			} else if upd.Anchor < 0 || upd.AnchorSet {
				continue
			} else {
				// Truly omitted anchor: only the unique visible native
				// non-overlap actionable line is allowed.
				if len(visibleActionable) != 1 {
					continue
				}
				anchorMeta = visibleActionable[0]
				if !gate.allowUpdateAnchor(anchorMeta) {
					continue
				}
			}
		}
		anchorTalker := strings.TrimSpace(anchorMeta.Msg.Talker)
		if anchorTalker != "" && anchorTalker != strings.TrimSpace(talker) {
			continue
		}
		nativeText := evidenceMessageText(anchorMeta.Msg)
		deadlineAllowed := hasTimeEvidence(nativeText)
		priorityAllowed := hasPriorityEvidence(nativeText)

		// Scrub secrets and labelled credential/temp-code values BEFORE truncation.
		appendDetail := previewRunes(scrubTaskOutputText(upd.AppendDetail), 500)
		deadline := previewRunes(scrubTaskOutputText(upd.Deadline), 80)
		if deadlineClearedByPollution && deadline == "" && deadlineAllowed {
			if restored, _ := visibleDeadlineFromOriginal(anchorMeta.Msg, nil, now.Location(), 80); restored != "" {
				deadline = previewRunes(restored, 80)
			}
		}
		priority := normalizeUpdatePriority(upd.Priority)
		if deadline != "" && !deadlineAllowed {
			deadline = ""
		}
		if priority != "" && !priorityAllowed {
			priority = ""
		}
		if appendDetail == "" && deadline == "" && priority == "" {
			continue
		}
		var deadlineLT LeadTime
		deadlineAnchor := time.Time{}
		if deadline != "" {
			if anchorMeta.Msg.Time > 0 {
				deadlineAnchor = time.Unix(anchorMeta.Msg.Time, 0).In(now.Location())
			}
			// Parse ONLY the model-provided new deadline text; never re-infer a
			// deadline from old task fields or fall back to unrelated native text.
			lt := ParseLeadTime(deadline, "", "", deadlineAnchor, now)
			if !lt.HasDeadline {
				deadline = ""
			} else {
				deadlineLT = lt
			}
		}
		if appendDetail == "" && deadline == "" && priority == "" {
			continue
		}
		anchorSeq, anchorTS := anchorMeta.Msg.Seq, anchorMeta.Msg.Time
		var changed bool
		var updated store.Task
		updated, err := o.store.UpdateTaskWith(ctx, id, func(task *store.Task) error {
			changed = false
			if strings.TrimSpace(task.SourceAccount) != strings.TrimSpace(account) ||
				strings.TrimSpace(task.SourceTalker) != strings.TrimSpace(talker) ||
				task.Status != "todo" {
				return errSkipTaskUpdate
			}
			if anchorTalker != "" && anchorTalker != strings.TrimSpace(talker) {
				return errSkipTaskUpdate
			}
			contentChanged := false
			if appendDetail != "" && !strings.Contains(task.Detail, appendDetail) {
				if strings.TrimSpace(task.Detail) == "" {
					task.Detail = appendDetail
				} else {
					task.Detail = task.Detail + "\n" + appendDetail
				}
				contentChanged = true
			}
			if deadline != "" && deadlineLT.HasDeadline {
				if task.Deadline != deadline ||
					task.DeadlineAt != deadlineLT.DeadlineAt ||
					task.DeadlineDate != deadlineLT.DeadlineDate ||
					task.DeadlineTime != deadlineLT.DeadlineTime ||
					task.LeadDays != deadlineLT.LeadDays ||
					task.LeadCategory != deadlineLT.LeadCategory ||
					task.EarlyStartDate != deadlineLT.EarlyStartDate {
					contentChanged = true
				}
				task.Deadline = deadline
				task.DeadlineAt = deadlineLT.DeadlineAt
				task.DeadlineDate = deadlineLT.DeadlineDate
				task.DeadlineTime = deadlineLT.DeadlineTime
				task.LeadDays = deadlineLT.LeadDays
				task.LeadCategory = deadlineLT.LeadCategory
				task.EarlyStartDate = deadlineLT.EarlyStartDate
				if task.DedupHash != "" {
					task.DedupHash = DedupHash(task.SourceAccount, task.SourceTalker, strings.TrimSpace(task.Title), task.DeadlineDate)
				}
			}
			if priority != "" && task.Priority != priority {
				task.Priority = priority
				contentChanged = true
			}
			if !contentChanged {
				return errSkipTaskUpdate
			}
			changed = true
			// Write back the real native evidence line's Seq/Time as the source
			// anchor for applied updates.
			if anchorSeq != 0 || anchorTS != 0 {
				task.SourceSeq = anchorSeq
				task.SourceTime = anchorTS
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, errSkipTaskUpdate) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDuplicateTask) {
				continue
			}
			if ctx.Err() != nil {
				return false
			}
			out.failed = true
			out.errCode = errCodeStore
			out.errMsg = "update task failed"
			return false
		}
		if !changed {
			continue
		}
		// Refresh the same-session open-task snapshot for subsequent batches.
		if sessionOpenTasks != nil {
			list := *sessionOpenTasks
			var moved llm.OpenTaskRef
			found := false
			for _, ref := range list {
				if ref.ID == updated.ID {
					moved = ref
					found = true
					break
				}
			}
			if found {
				moved.Title = strings.TrimSpace(updated.Title)
				moved.DetailPreview = headTailPreview(updated.Detail, profile.DetailPreviewRunes)
				moved.Deadline = strings.TrimSpace(updated.Deadline)
				filtered := make([]llm.OpenTaskRef, 0, len(list))
				for _, ref := range list {
					if ref.ID == updated.ID {
						continue
					}
					filtered = append(filtered, ref)
				}
				*sessionOpenTasks = prependOpenRef(filtered, moved, profile.MaxSessionOpenTasks)
			}
		}
		if candidateSet != nil {
			*candidateSet = updateDedupCandidate(*candidateSet, updated)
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

// syncAbortMessage maps run-level context aborts to bounded, user-safe text.
func syncAbortMessage(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "sync timed out"
	case errors.Is(err, context.Canceled):
		return "sync canceled"
	default:
		return sanitizeSyncError(err)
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
