// Command core-daemon is the unprivileged local WeChat todo engine daemon.
// It listens exclusively on a 0600 Unix domain socket and never exposes TCP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"wx-todo-studio/core/internal/api"
	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/logx"
	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/reminders"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

const version = "1.9.0"

type managerConfigProvider struct {
	m *config.Manager
}

func (p managerConfigProvider) Current() config.Config { return p.m.Current() }

func main() {
	os.Exit(run())
}

func run() int {
	// Restrict newly created files/sockets to the current user.
	syscall.Umask(0o077)
	var homeFlag string
	var showVersion bool
	fs := flag.NewFlagSet("core-daemon", flag.ContinueOnError)
	fs.StringVar(&homeFlag, "home", "", "override runtime data directory (default $WX_TODO_HOME or Application Support)")
	fs.BoolVar(&showVersion, "version", false, "print version and exit")
	if err := fs.Parse(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "usage: core-daemon [--home DIR] [--version]")
		return 2
	}
	if showVersion {
		fmt.Println(version)
		return 0
	}
	// Hard privilege separation: the daemon must run unprivileged.
	if os.Geteuid() == 0 {
		fmt.Fprintln(os.Stderr, "core-daemon must not run as root; run it as the logged-in user")
		return 1
	}
	home, err := config.ResolveHome(homeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve runtime home:", err)
		return 1
	}
	if err := home.Ensure(); err != nil {
		fmt.Fprintln(os.Stderr, "create runtime dirs:", err)
		return 1
	}
	rot, err := logx.NewRotatingWriter(home.LogFile, 5*1024*1024, 3)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open log file:", err)
		return 1
	}
	defer rot.Close()
	logger := slog.New(slog.NewJSONHandler(rot, &slog.HandlerOptions{Level: slog.LevelInfo}))

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	st, err := store.Open(sigCtx, home.AppDBPath)
	if err != nil {
		logger.Error("open app store failed", "error", err.Error())
		return 1
	}
	cfgMgr, err := config.NewManager(home.ConfigPath)
	if err != nil {
		logger.Error("load config failed", "error", err.Error())
		_ = st.Close()
		return 1
	}
	sec, err := buildSecretStore(home)
	if err != nil {
		logger.Error("initialize secret store failed", "error", err.Error())
		_ = st.Close()
		return 1
	}
	cfg := cfgMgr.Current()
	wechatRoot := strings.TrimSpace(cfg.WeChatRoot)
	if wechatRoot == "" {
		wechatRoot = wechat.DefaultAccountsRoot()
	}
	wechatSvc := wechat.NewService(wechat.ServiceOptions{
		WeChatRoot:    wechatRoot,
		DecryptedRoot: home.DecryptedDir,
		SnapshotRoot:  home.SnapshotRoot,
		State:         st,
		Keys:          sec,
	})
	hub := api.NewHub()
	remSyncer := reminders.NewSyncer(st, reminders.OsascriptRunner{})
	orch, err := pipeline.NewOrchestrator(pipeline.OrchestratorOptions{
		Store:     st,
		WeChat:    wechatSvc,
		Config:    managerConfigProvider{m: cfgMgr},
		Secrets:   sec,
		Events:    hub,
		Logger:    logger,
		Reminders: remSyncer,
	})
	if err != nil {
		logger.Error("initialize orchestrator failed", "error", err.Error())
		_ = st.Close()
		return 1
	}
	srv, err := api.NewServer(api.Options{
		SocketPath:   home.SocketPath,
		Store:        st,
		Orchestrator: orch,
		WeChat:       wechatSvc,
		Secrets:      sec,
		Config:       cfgMgr,
		Events:       hub,
		Reminders:    remSyncer,
		Logger:       logger,
		Version:      version,
	})
	if err != nil {
		logger.Error("initialize api server failed", "error", err.Error())
		_ = st.Close()
		return 1
	}
	// Acquire the exclusive socket lock BEFORE touching interrupted sync runs so
	// a second instance can never rewrite a live daemon's running run rows.
	if err := srv.Listen(); err != nil {
		if errors.Is(err, api.ErrAlreadyRunning) {
			logger.Error("core-daemon already running; refusing to start a second instance")
		} else {
			logger.Error("bind unix socket failed", "error", err.Error())
		}
		_ = orch.Close()
		_ = wechatSvc.Close()
		_ = st.Close()
		return 1
	}
	if n, err := st.FailInterruptedSyncRuns(sigCtx); err != nil {
		logger.Warn("mark interrupted sync runs failed", "error", err.Error())
	} else if n > 0 {
		logger.Warn("marked interrupted sync runs as failed", "count", n)
	}
	logger.Info("core-daemon started", "socket", home.SocketPath, "version", version)

	runCtx, cancelRun := context.WithCancel(sigCtx)
	defer cancelRun()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve() }()
	// Background startup work runs only after the exclusive socket lock is held
	// so a second instance can never rewrite config.json from a stale snapshot.
	// Binding is bounded by bindUniqueWeChatAccountTimeout, broadcasts
	// config.changed on success, and only then warms the contact cache.
	var prewarmWG sync.WaitGroup
	prewarmWG.Add(1)
	defer prewarmWG.Wait()
	prewarmCtx, cancelPrewarm := context.WithCancel(sigCtx)
	defer cancelPrewarm()
	go func() {
		defer prewarmWG.Done()
		if prewarmCtx.Err() != nil {
			return
		}
		if bindUniqueWeChatAccount(prewarmCtx, cfgMgr, wechatSvc, logger) {
			srv.PublishConfigChanged(prewarmCtx)
		}
		warmContactCache(prewarmCtx, cfgMgr, wechatSvc)
	}()
	scheduler := pipeline.NewScheduler(pipeline.SchedulerOptions{
		Orchestrator: orch,
		Config:       managerConfigProvider{m: cfgMgr},
		Logger:       logger,
	})
	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		scheduler.Run(runCtx)
	}()

	exitCode := 0
	select {
	case <-sigCtx.Done():
		logger.Info("shutdown signal received")
	case err := <-serveErr:
		if err != nil {
			logger.Error("http server stopped unexpectedly", "error", err.Error())
			exitCode = 1
		}
		cancelRun()
	}

	cancelRun()
	// Join the startup account bind and contact prewarm before tearing down
	// services so shutdown leaves zero background goroutines running.
	cancelPrewarm()
	prewarmWG.Wait()
	schedTimer := time.NewTimer(3 * time.Second)
	select {
	case <-schedDone:
	case <-schedTimer.C:
		logger.Warn("scheduler shutdown incomplete")
	}
	schedTimer.Stop()
	// Finish the orchestrator BEFORE the API server releases the exclusive
	// socket lock: no background sync/LLM/decrypt work may survive past the
	// point another instance can bind the socket.
	orchCtx, cancelOrch := context.WithTimeout(context.Background(), 15*time.Second)
	if err := orch.Shutdown(orchCtx); err != nil {
		logger.Warn("orchestrator shutdown incomplete", "error", err.Error())
	}
	cancelOrch()
	// Then gracefully stop the API (canceling active request contexts) and
	// release the socket lock.
	srvCtx, cancelSrv := context.WithTimeout(context.Background(), 10*time.Second)
	if err := srv.Shutdown(srvCtx); err != nil {
		logger.Warn("server shutdown incomplete", "error", err.Error())
	}
	cancelSrv()
	if err := wechatSvc.Close(); err != nil {
		logger.Warn("wechat service close failed", "error", err.Error())
	}
	if err := st.Close(); err != nil {
		logger.Warn("store close failed", "error", err.Error())
	}
	logger.Info("core-daemon stopped")
	return exitCode
}

const bindUniqueWeChatAccountTimeout = 2 * time.Second

var errWeChatAccountAlreadyConfigured = errors.New("wechat account already configured")

type wechatAccountConfigManager interface {
	Current() config.Config
	Update(fn func(*config.Config) error) (config.Config, error)
}

type wechatAccountService interface {
	AccountsContext(ctx context.Context) ([]wechat.Account, error)
}

// discoverAccountsForBind is a package-level seam so tests can simulate slow
// or controlled filesystem enumeration without changing production behavior.
var discoverAccountsForBind = func(ctx context.Context, wechatSvc wechatAccountService) ([]wechat.Account, error) {
	return wechatSvc.AccountsContext(ctx)
}

// bindUniqueWeChatAccount fills an empty wechat_account with the only local
// WeChat account when exactly one exists and reports whether it persisted a
// newly bound account. Zero or multiple accounts are left untouched so
// multi-account hosts are never guessed by database size.
func bindUniqueWeChatAccount(ctx context.Context, cfgMgr wechatAccountConfigManager, wechatSvc wechatAccountService, logger *slog.Logger) bool {
	if cfgMgr == nil || wechatSvc == nil {
		return false
	}
	if strings.TrimSpace(cfgMgr.Current().WeChatAccount) != "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	discoverCtx, cancel := context.WithTimeout(ctx, bindUniqueWeChatAccountTimeout)
	defer cancel()
	accounts, err := discoverAccountsForBind(discoverCtx, wechatSvc)
	if err != nil {
		warnAccountBind(logger, "discover_failed")
		return false
	}
	if err := discoverCtx.Err(); err != nil {
		warnAccountBind(logger, "discover_failed")
		return false
	}
	if len(accounts) != 1 {
		return false
	}
	wxid := strings.TrimSpace(accounts[0].Wxid)
	if wxid == "" {
		return false
	}
	if _, err := cfgMgr.Update(func(c *config.Config) error {
		if strings.TrimSpace(c.WeChatAccount) != "" {
			return errWeChatAccountAlreadyConfigured
		}
		c.WeChatAccount = wxid
		return nil
	}); err != nil {
		if !errors.Is(err, errWeChatAccountAlreadyConfigured) {
			warnAccountBind(logger, "save_config_failed")
		}
		return false
	}
	if logger != nil {
		logger.Info("auto-bound unique local wechat account")
	}
	return true
}

func warnAccountBind(logger *slog.Logger, reason string) {
	if logger == nil {
		return
	}
	// Never log err.Error(): filesystem errors can contain paths with wxid_*.
	logger.Warn("wechat account auto-bind failed", "reason", reason)
}

const contactPrewarmTimeout = 5 * time.Second

type contactPrewarmService interface {
	ResolveAccountContext(ctx context.Context, wxid string) (*wechat.Account, error)
	WarmContactCache(ctx context.Context, accountWxid string) bool
}

// resolveAccountForPrewarm is a package-level seam so tests can simulate slow
// account resolution during contact cache warm.
var resolveAccountForPrewarm = func(ctx context.Context, wechatSvc contactPrewarmService, wxid string) (*wechat.Account, error) {
	return wechatSvc.ResolveAccountContext(ctx, wxid)
}

// warmContactCache resolves the primary account within a bounded context
// derived from ctx and warms the contact cache. It returns promptly when ctx is
// already canceled or cancels during account resolution so shutdown never waits
// on a background filesystem scan.
func warmContactCache(ctx context.Context, cfgMgr wechatAccountConfigManager, wechatSvc contactPrewarmService) {
	if cfgMgr == nil || wechatSvc == nil || ctx == nil || ctx.Err() != nil {
		return
	}
	account := strings.TrimSpace(cfgMgr.Current().WeChatAccount)
	if account == "" {
		// Only this background goroutine resolves the primary account so API
		// read paths never scan the filesystem.
		resolveCtx, cancelResolve := context.WithTimeout(ctx, contactPrewarmTimeout)
		acc, err := resolveAccountForPrewarm(resolveCtx, wechatSvc, "")
		cancelResolve()
		if err != nil || acc == nil {
			return
		}
		account = acc.Wxid
	}
	if ctx.Err() != nil {
		return
	}
	warmCtx, cancelWarm := context.WithTimeout(ctx, contactPrewarmTimeout)
	defer cancelWarm()
	_ = wechatSvc.WarmContactCache(warmCtx, account)
}

func buildSecretStore(home config.Home) (secrets.Store, error) {
	backend := strings.ToLower(strings.TrimSpace(os.Getenv("WX_TODO_SECRET_BACKEND")))
	switch backend {
	case "", "keychain":
		return secrets.NewKeychainStore(), nil
	case "memory":
		return secrets.NewMemoryStore(), nil
	case "file":
		path := strings.TrimSpace(os.Getenv("WX_TODO_SECRET_FILE"))
		if path == "" {
			path = filepath.Join(home.Root, "secrets.json")
		}
		return secrets.NewFileStore(path)
	default:
		return nil, fmt.Errorf("unsupported WX_TODO_SECRET_BACKEND %q", backend)
	}
}
