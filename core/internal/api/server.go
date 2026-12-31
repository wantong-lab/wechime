package api

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/reminders"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

// ErrAlreadyRunning indicates another live core-daemon owns the UDS.
var ErrAlreadyRunning = errors.New("api: another core-daemon is already running on this socket")

// umaskMu serializes the process-wide umask window used while binding the UDS
// so concurrent listeners cannot observe a temporarily loosened/tightened mask.
var umaskMu sync.Mutex

func listenUnixWithUmask(sockPath string) (net.Listener, error) {
	umaskMu.Lock()
	defer umaskMu.Unlock()
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	return net.Listen("unix", sockPath)
}

// Options configures the UDS HTTP+SSE server.
type Options struct {
	SocketPath     string
	Store          *store.Store
	Orchestrator   *pipeline.Orchestrator
	WeChat         *wechat.Service
	Secrets        secrets.Store
	Config         *config.Manager
	Events         *Hub
	Reminders      reminders.SyncEngine
	Logger         *slog.Logger
	Version        string
	Heartbeat      time.Duration
	Now            func() time.Time
	LegacyKeysPath string
}

// Server serves the Phase 1 REST + SSE API over a 0600 Unix domain socket.
type Server struct {
	opts       Options
	hub        *Hub
	httpSrv    *http.Server
	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu          sync.Mutex
	listener    net.Listener
	lockFile    *os.File
	listening   bool
	serving     bool
	shutdown    bool
	startedAt   time.Time
	serveDone   chan struct{}
	shutdownErr error

	// accountMu serializes account-switch config writes (PUT /v1/config) against
	// dismiss/feedback critical sections so a concurrent account switch can never
	// leave a handler committing/deleting old-account rows after its account check.
	accountMu sync.RWMutex

	// Process-local serialization shared by old/new dismiss routes and request
	// idempotency (never held across process restarts).
	requestLocks       keyedLocker
	taskLocks          keyedLocker
	restoreRequestLock keyedLocker
	restoreMu          sync.Mutex
	restoreRequests    map[string]restoreIdempotencyEntry

	// Dismiss-feedback maintenance is throttled and also driven by a low-
	// frequency background ticker while the server is serving.
	maintMu          sync.Mutex
	lastDismissMaint int64
	maintWG          sync.WaitGroup
}

// NewServer validates options and builds a server (not listening yet).
func NewServer(opts Options) (*Server, error) {
	if opts.SocketPath == "" {
		return nil, errors.New("api: SocketPath is required")
	}
	if opts.Store == nil {
		return nil, errors.New("api: Store is required")
	}
	if opts.Config == nil {
		return nil, errors.New("api: Config is required")
	}
	if opts.Secrets == nil {
		return nil, errors.New("api: Secrets is required")
	}
	if opts.Version == "" {
		opts.Version = "0.1.0"
	}
	if opts.Heartbeat <= 0 {
		opts.Heartbeat = 25 * time.Second
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.Events == nil {
		opts.Events = NewHub()
	}
	if opts.LegacyKeysPath == "" {
		opts.LegacyKeysPath = secrets.DefaultLegacyKeysPath()
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Server{
		opts:       opts,
		hub:        opts.Events,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
		startedAt:  opts.Now(),
		serveDone:  make(chan struct{}),
	}, nil
}

// Hub returns the SSE hub used by this server.
func (s *Server) Hub() *Hub { return s.hub }

// SocketPath returns the configured socket path.
func (s *Server) SocketPath() string { return s.opts.SocketPath }

// SocketMode returns the permission bits of the bound socket once listening.
func (s *Server) SocketMode() (os.FileMode, error) {
	fi, err := os.Stat(s.opts.SocketPath)
	if err != nil {
		return 0, err
	}
	return fi.Mode().Perm(), nil
}

// Listen binds the Unix domain socket with stale-socket recovery and
// single-instance locking. It never opens a TCP listener.
func (s *Server) Listen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listening {
		return errors.New("api: already listening")
	}
	if s.shutdown {
		return errors.New("api: server already shut down")
	}
	sockPath := s.opts.SocketPath
	dir := filepath.Dir(sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Tighten a pre-existing parent directory too (MkdirAll preserves loose modes).
	if dir != "." && dir != string(filepath.Separator) {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	lockPath := sockPath + ".lock"
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	_ = lockFile.Chmod(0o600)
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return ErrAlreadyRunning
		}
		return err
	}
	releaseLock := func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}

	// Stale socket recovery: if a socket already exists, dial it first.
	if fi, err := os.Lstat(sockPath); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			releaseLock()
			return errors.New("api: socket path exists and is not a Unix socket")
		}
		conn, dialErr := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			releaseLock()
			return ErrAlreadyRunning
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, syscall.ENOENT) {
			releaseLock()
			return errors.New("api: existing socket is not stale and could not be dialed")
		}
		if rmErr := os.Remove(sockPath); rmErr != nil && !os.IsNotExist(rmErr) {
			releaseLock()
			return rmErr
		}
	} else if !os.IsNotExist(err) {
		releaseLock()
		return err
	}

	ln, err := listenUnixWithUmask(sockPath)
	if err != nil {
		releaseLock()
		return err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		releaseLock()
		return err
	}
	s.listener = ln
	s.lockFile = lockFile
	s.listening = true
	s.httpSrv = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
		BaseContext: func(net.Listener) context.Context {
			return s.baseCtx
		},
	}
	return nil
}

// Serve blocks serving HTTP on the bound UDS until Shutdown. It returns nil
// on graceful shutdown.
func (s *Server) Serve() error {
	s.mu.Lock()
	ln := s.listener
	srv := s.httpSrv
	if ln == nil || srv == nil {
		s.mu.Unlock()
		return errors.New("api: call Listen before Serve")
	}
	if s.shutdown {
		s.mu.Unlock()
		return errors.New("api: server already shut down")
	}
	if s.serving {
		s.mu.Unlock()
		return errors.New("api: server already serving")
	}
	s.serving = true
	// Register and launch the maintenance goroutine while holding s.mu so a
	// concurrent Shutdown cannot pass maintWG.Wait before this Add runs.
	s.maintWG.Add(1)
	go func() {
		defer s.maintWG.Done()
		s.dismissMaintenanceLoop()
	}()
	s.mu.Unlock()
	err := srv.Serve(ln)
	close(s.serveDone)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown closes SSE subscribers, gracefully stops HTTP, unlinks the socket
// and releases the single-instance lock. It is safe to call once.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if s.shutdown {
		err := s.shutdownErr
		s.mu.Unlock()
		return err
	}
	s.shutdown = true
	hub := s.hub
	srv := s.httpSrv
	ln := s.listener
	lockFile := s.lockFile
	serving := s.serving
	ownedSocket := s.listening
	baseCancel := s.baseCancel
	s.listener = nil
	s.lockFile = nil
	s.listening = false
	s.mu.Unlock()

	if baseCancel != nil {
		// Cancel request contexts so long-running handlers (decrypt, LLM test,
		// legacy import) abort promptly instead of outliving the store.
		baseCancel()
	}
	// Wait for the background maintenance loop before returning so callers may
	// safely close the store immediately after Shutdown.
	s.maintWG.Wait()
	if hub != nil {
		hub.Close()
	}

	var firstErr error
	if srv != nil {
		if err := srv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			firstErr = err
			_ = srv.Close()
		}
	}
	if ln != nil {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) && firstErr == nil {
			firstErr = err
		}
	}
	if serving {
		select {
		case <-s.serveDone:
		case <-ctx.Done():
			if firstErr == nil {
				firstErr = ctx.Err()
			}
		}
	}
	if ownedSocket {
		if err := os.Remove(s.opts.SocketPath); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	if lockFile != nil {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}
	s.mu.Lock()
	s.shutdownErr = firstErr
	s.mu.Unlock()
	return firstErr
}

// Handler returns the HTTP handler (useful for direct httptest in unit tests).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.opts.Logger.Error("http handler panic", "path", r.URL.Path)
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		mux.ServeHTTP(w, r)
	})
}
