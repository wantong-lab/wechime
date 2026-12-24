package pipeline

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"
)

// SchedulerOptions configures the background sync scheduler.
type SchedulerOptions struct {
	Orchestrator *Orchestrator
	Config       ConfigProvider
	Logger       *slog.Logger
	Tick         time.Duration
	Now          func() time.Time
}

// Scheduler periodically triggers incremental syncs respecting
// sync_interval_minutes and quiet_hours_start..quiet_hours_end.
type Scheduler struct {
	orch   *Orchestrator
	config ConfigProvider
	logger *slog.Logger
	tick   time.Duration
	now    func() time.Time

	mu      sync.Mutex
	lastRun time.Time
}

// NewScheduler constructs a Scheduler. The first scheduled run occurs one
// interval after Run begins.
func NewScheduler(opts SchedulerOptions) *Scheduler {
	tick := opts.Tick
	if tick <= 0 {
		tick = 30 * time.Second
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Scheduler{
		orch:   opts.Orchestrator,
		config: opts.Config,
		logger: logger,
		tick:   tick,
		now:    nowFn,
	}
}

// Run blocks until ctx is canceled, checking every tick whether a sync is due.
func (s *Scheduler) Run(ctx context.Context) {
	s.mu.Lock()
	s.lastRun = s.now()
	s.mu.Unlock()
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.maybeRun(ctx)
		}
	}
}

func (s *Scheduler) maybeRun(ctx context.Context) bool {
	if s.orch == nil || s.config == nil {
		return false
	}
	cfg := s.config.Current()
	if !cfg.SyncEnabled {
		return false
	}
	now := s.now()
	intervalMin := cfg.SyncIntervalMin
	if intervalMin <= 0 {
		intervalMin = 60
	}
	s.mu.Lock()
	last := s.lastRun
	s.mu.Unlock()
	if !last.IsZero() && now.Before(last.Add(time.Duration(intervalMin)*time.Minute)) {
		return false
	}
	if cfg.InQuietHours(now) {
		return false
	}
	_, err := s.orch.StartSync(SyncRequest{
		Mode:    "incremental",
		Trigger: "schedule",
		Now:     now,
	})
	if err != nil {
		if errors.Is(err, ErrSyncInProgress) || errors.Is(err, ErrShuttingDown) {
			return false
		}
		s.logger.Warn("scheduled sync start failed", "error", sanitizeSyncError(err))
		return false
	}
	s.mu.Lock()
	s.lastRun = now
	s.mu.Unlock()
	s.logger.Info("scheduled sync started")
	return true
}
