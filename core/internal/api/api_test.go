package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/reminders"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/testutil"
	"wx-todo-studio/core/internal/wechat"
)

const (
	testFriendA  = "wxid_friend_a"
	testFriendB  = "wxid_friend_b"
	testFriendC  = "wxid_friend_c"
	testGroupA   = "group_a@chatroom"
	testOfficial = "gh_official_account"
)

type mockLLM struct {
	mu           sync.Mutex
	server       *httptest.Server
	failSubstr   map[string]bool
	failAll      bool
	delay        time.Duration
	calls        []string // user prompt snippets
	authHeaders  []string
	paths        []string
	modelsStatus int
}

func newMockLLM() *mockLLM {
	m := &mockLLM{failSubstr: map[string]bool{}, modelsStatus: http.StatusOK}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.paths = append(m.paths, r.URL.Path)
		m.authHeaders = append(m.authHeaders, r.Header.Get("Authorization"))
		failAll := m.failAll
		failSubstr := map[string]bool{}
		for k, v := range m.failSubstr {
			failSubstr[k] = v
		}
		delay := m.delay
		modelsStatus := m.modelsStatus
		m.mu.Unlock()
		if r.URL.Path == "/v1/models" {
			if modelsStatus != http.StatusOK {
				http.Error(w, "denied", modelsStatus)
				return
			}
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Stream bool `json:"stream"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		user := ""
		for _, msg := range payload.Messages {
			if msg.Role == "user" {
				user = msg.Content
			}
		}
		m.mu.Lock()
		m.calls = append(m.calls, user)
		m.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if failAll {
			http.Error(w, "mock failure", http.StatusInternalServerError)
			return
		}
		for substr, yes := range failSubstr {
			if yes && strings.Contains(user, substr) {
				http.Error(w, "mock failure", http.StatusInternalServerError)
				return
			}
		}
		content := m.replyForUser(user)
		resp := map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": content}}},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	return m
}

func (m *mockLLM) replyForUser(user string) string {
	switch {
	case strings.Contains(user, "A联系人"):
		return `{"tasks":[{"title":"提交项目报告","detail":"明天下午三点前","deadline":"2026-12-24 15:00","priority":"high"},{"title":"买牛奶","detail":"","deadline":"","priority":"low"}]}`
	case strings.Contains(user, "B联系人"):
		return `{"tasks":[{"title":"考试报名","detail":"周五截止","deadline":"2026-12-25","priority":"normal"}]}`
	default:
		return `{"tasks":[]}`
	}
}

func (m *mockLLM) setFail(substr string, fail bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failSubstr[substr] = fail
}

func (m *mockLLM) setDelay(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delay = d
}

func (m *mockLLM) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func (m *mockLLM) callsSnapshot() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

func (m *mockLLM) close() { m.server.Close() }

type testEnv struct {
	t        *testing.T
	home     config.Home
	root     string
	acc      *testutil.SyntheticAccount
	mem      *secrets.MemoryStore
	st       *store.Store
	cfgMgr   *config.Manager
	svc      *wechat.Service
	hub      *Hub
	orch     *pipeline.Orchestrator
	srv      *Server
	sockPath string
	client   *http.Client
	llm      *mockLLM
	now      time.Time
	serveErr chan error
}

type envOptions struct {
	withMessages         bool
	now                  time.Time
	heartbeat            time.Duration
	noLLM                bool
	masterPassphraseHex  string
	masterPassphraseIter int
	extraMessages        []testutil.MessageRow
	contacts             []testutil.Contact
	chatRooms            []testutil.ChatRoomRow
	strangers            []testutil.StrangerRow
	reminders            reminders.SyncEngine
}

func newTestEnv(t *testing.T, opts envOptions) *testEnv {
	t.Helper()
	if opts.now.IsZero() {
		loc := time.FixedZone("CST", 8*3600)
		opts.now = time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	}
	// Keep the temp root short: macOS sun_path is limited to ~104 bytes and
	// t.TempDir() embeds the (long) test name.
	dir, err := os.MkdirTemp("", "wxe2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	wechatRoot := filepath.Join(dir, "xwechat_files")
	nowUnix := opts.now.Unix()
	msgTime := nowUnix - 600
	synthOpts := testutil.SyntheticAccountOptions{
		Wxid:            "wxid_e2e_acct",
		IncludeNoiseDBs: true,
		Contacts: []testutil.Contact{
			{Username: testFriendA, Remark: "A联系人", NickName: "A昵称"},
			{Username: testFriendB, Remark: "B联系人", NickName: "B昵称"},
			{Username: testFriendC, Remark: "C噪声", NickName: "C昵称"},
			{Username: testGroupA, Remark: "项目群"},
			{Username: testOfficial, Remark: "官方活动号"},
		},
		Sessions: []testutil.SessionRow{
			{Username: testFriendA, LastTimestamp: msgTime + 2},
			{Username: testFriendB, LastTimestamp: msgTime + 1},
			{Username: testFriendC, LastTimestamp: msgTime + 2},
			{Username: testGroupA, LastTimestamp: msgTime + 5},
			{Username: testOfficial, LastTimestamp: msgTime + 1},
		},
		Messages: []testutil.MessageRow{
			{Talker: testFriendA, Seq: 1, Time: msgTime, Type: 1, Content: "明天下午三点前提交项目报告，别忘了"},
			{Talker: testFriendA, Seq: 2, Time: msgTime + 2, Type: 1, Content: "收到", IsSelf: true},
			{Talker: testFriendB, Seq: 1, Time: msgTime + 1, Type: 1, Content: "周五考试报名截止，请尽快报名"},
			{Talker: testFriendC, Seq: 1, Time: msgTime, Type: 1, Content: "收到"},
			{Talker: testFriendC, Seq: 2, Time: msgTime + 2, Type: 1, Content: "👍"},
			{Talker: testGroupA, Seq: 1, Time: msgTime + 3, Type: 1, Content: "张三:\n明天晚上七点半小组会议讨论项目报告"},
			{Talker: testGroupA, Seq: 2, Time: msgTime + 5, Type: 1, CompressContent: "压缩的会议提醒：周五提交论文"},
			{Talker: testOfficial, Seq: 1, Time: msgTime + 1, Type: 1, Content: "官方活动通知：明天有讲座"},
		},
		Shard:                4,
		MasterPassphraseHex:  opts.masterPassphraseHex,
		MasterPassphraseIter: opts.masterPassphraseIter,
	}
	if len(opts.contacts) > 0 {
		synthOpts.Contacts = opts.contacts
	}
	if len(opts.chatRooms) > 0 {
		synthOpts.ChatRooms = opts.chatRooms
	}
	if len(opts.strangers) > 0 {
		synthOpts.Strangers = opts.strangers
	}
	if len(opts.extraMessages) > 0 {
		synthOpts.Messages = append(synthOpts.Messages, opts.extraMessages...)
	}
	if !opts.withMessages {
		// Still build full account by default; flag reserved for future.
	}
	acc, err := testutil.BuildSyntheticAccount(wechatRoot, synthOpts)
	if err != nil {
		t.Fatalf("build synthetic account: %v", err)
	}
	home, err := config.ResolveHome(filepath.Join(dir, "home"))
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Ensure(); err != nil {
		t.Fatal(err)
	}
	llmMock := newMockLLM()
	t.Cleanup(func() { llmMock.close() })
	baseURL := llmMock.server.URL
	if opts.noLLM {
		baseURL = "http://127.0.0.1:1"
	}
	cfgMgr, err := config.NewManager(home.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfgMgr.Update(func(c *config.Config) error {
		c.LLMBackend = "openai_compatible"
		c.LLMBaseURL = baseURL
		c.LLMModel = "mock-model"
		c.LLMTimeoutSec = 5
		c.LLMRetries = 0
		c.LLMMaxConcurrency = 2
		c.SyncEnabled = false
		c.LookbackHours = 3
		c.WeChatAccount = acc.Wxid
		c.QuietHoursStart = 23
		c.QuietHoursEnd = 6
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mem := secrets.NewMemoryStore()
	if err := mem.SaveWeChatKeys(context.Background(), acc.Wxid, acc.Keys); err != nil {
		t.Fatal(err)
	}
	// Seed an LLM API key for masking tests.
	if err := mem.SaveLLMAPIKey(context.Background(), "sk-secret-e2e-key-4321"); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(context.Background(), home.AppDBPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := wechat.NewService(wechat.ServiceOptions{
		WeChatRoot:    wechatRoot,
		DecryptedRoot: home.DecryptedDir,
		SnapshotRoot:  home.SnapshotRoot,
		State:         st,
		Keys:          mem,
		Workers:       2,
		Page1Retries:  -1,
		RetryBackoff:  time.Millisecond,
	})
	hub := NewHub()
	now := opts.now
	orch, err := pipeline.NewOrchestrator(pipeline.OrchestratorOptions{
		Store:     st,
		WeChat:    svc,
		Config:    configProvider{m: cfgMgr},
		Secrets:   mem,
		Events:    hub,
		Now:       func() time.Time { return now },
		Reminders: opts.reminders,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = orch.Close() })
	srvOpts := Options{
		SocketPath:   home.SocketPath,
		Store:        st,
		Orchestrator: orch,
		WeChat:       svc,
		Secrets:      mem,
		Config:       cfgMgr,
		Events:       hub,
		Reminders:    opts.reminders,
		Version:      "test-version",
		Now:          func() time.Time { return now },
	}
	if opts.heartbeat > 0 {
		srvOpts.Heartbeat = opts.heartbeat
	}
	srv, err := NewServer(srvOpts)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		select {
		case <-serveErr:
		case <-time.After(3 * time.Second):
		}
	})
	return &testEnv{
		t: t, home: home, root: wechatRoot, acc: acc, mem: mem, st: st, cfgMgr: cfgMgr,
		svc: svc, hub: hub, orch: orch, srv: srv, sockPath: home.SocketPath,
		client: unixClient(home.SocketPath, 10*time.Second), llm: llmMock, now: now, serveErr: serveErr,
	}
}

type configProvider struct{ m *config.Manager }

func (p configProvider) Current() config.Config { return p.m.Current() }

func unixTransport(sockPath string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
	}
}

func unixClient(sockPath string, timeout time.Duration) *http.Client {
	return &http.Client{Transport: unixTransport(sockPath), Timeout: timeout}
}

func (e *testEnv) request(method, path string, body any) (int, []byte, map[string]any) {
	e.t.Helper()
	var rdr io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		rdr = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, "http://unix"+path, rdr)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read %s response: %v", path, err)
	}
	var parsed map[string]any
	if len(raw) > 0 && raw[0] == '{' {
		_ = json.Unmarshal(raw, &parsed)
	}
	return resp.StatusCode, raw, parsed
}

type sseEvent struct {
	name string
	data string
}

type sseRecorder struct {
	mu     sync.Mutex
	events []sseEvent
	notify chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
}

func (e *testEnv) startSSE() *sseRecorder {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/v1/events", nil)
	if err != nil {
		cancel()
		e.t.Fatal(err)
	}
	client := &http.Client{Transport: unixTransport(e.sockPath)}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		e.t.Fatalf("start SSE: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		e.t.Fatalf("SSE status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		cancel()
		e.t.Fatalf("SSE content-type = %q", ct)
	}
	rec := &sseRecorder{notify: make(chan struct{}, 1), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(rec.done)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		var name, data string
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				if name != "" {
					rec.mu.Lock()
					rec.events = append(rec.events, sseEvent{name: name, data: data})
					rec.mu.Unlock()
					select {
					case rec.notify <- struct{}{}:
					default:
					}
				}
				name, data = "", ""
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if v, ok := strings.CutPrefix(line, "event:"); ok {
				name = strings.TrimSpace(v)
			} else if v, ok := strings.CutPrefix(line, "data:"); ok {
				if data != "" {
					data += "\n"
				}
				data += strings.TrimSpace(v)
			}
		}
	}()
	e.t.Cleanup(func() { rec.close() })
	return rec
}

func (r *sseRecorder) close() {
	r.cancel()
}

func (r *sseRecorder) snapshot() []sseEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sseEvent(nil), r.events...)
}

func (r *sseRecorder) waitFor(timeout time.Duration, pred func(sseEvent) bool) (sseEvent, bool) {
	deadline := time.Now().Add(timeout)
	for {
		for _, ev := range r.snapshot() {
			if pred(ev) {
				return ev, true
			}
		}
		remain := time.Until(deadline)
		if remain <= 0 {
			return sseEvent{}, false
		}
		sleep := 20 * time.Millisecond
		if remain < sleep {
			sleep = remain
		}
		select {
		case <-r.notify:
		case <-time.After(sleep):
		}
	}
}

func (r *sseRecorder) waitClosed(timeout time.Duration) bool {
	select {
	case <-r.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (e *testEnv) waitSyncRun(runID string, timeout time.Duration) map[string]any {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		status, _, body := e.request(http.MethodGet, "/v1/sync/runs?limit=50", nil)
		if status == http.StatusOK {
			runs, _ := body["runs"].([]any)
			for _, raw := range runs {
				run, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if run["id"] == runID && run["status"] != "running" {
					return run
				}
			}
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("sync run %s did not finish; last body=%v", runID, body)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func serverOptionsFor(env *testEnv, sockPath string, hub *Hub) Options {
	if hub == nil {
		hub = NewHub()
	}
	return Options{
		SocketPath:   sockPath,
		Store:        env.st,
		Orchestrator: env.orch,
		WeChat:       env.svc,
		Secrets:      env.mem,
		Config:       env.cfgMgr,
		Events:       hub,
		Version:      "test-version",
		Now:          func() time.Time { return env.now },
	}
}

func TestUDSLifecycleStaleSocketAndSingleInstance(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})

	// Stop the helper server to free the socket path for lifecycle testing.
	shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := env.srv.Shutdown(shCtx); err != nil {
		t.Fatalf("initial shutdown: %v", err)
	}
	cancel()
	if _, err := os.Stat(env.sockPath); !os.IsNotExist(err) {
		t.Fatalf("socket not removed after shutdown: %v", err)
	}

	// Drop a stale socket (listener closed without unlink).
	staleLn, err := net.Listen("unix", env.sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if ul, ok := staleLn.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	_ = staleLn.Close()
	if fi, err := os.Lstat(env.sockPath); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("stale socket not present: fi=%v err=%v", fi, err)
	}

	// New server must recover the stale socket.
	srv2, err := NewServer(serverOptionsFor(env, env.sockPath, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv2.Listen(); err != nil {
		t.Fatalf("stale socket recovery failed: %v", err)
	}
	mode, err := srv2.SocketMode()
	if err != nil || mode != 0o600 {
		t.Fatalf("socket mode = %o err=%v", mode, err)
	}
	fi, err := os.Lstat(env.sockPath)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket file type wrong: %v %v", fi, err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv2.Serve() }()

	// A second server on the live socket must be rejected with ErrAlreadyRunning.
	srvDup, err := NewServer(serverOptionsFor(env, env.sockPath, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := srvDup.Listen(); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}
	// Shutting down the rejected server must not unlink the live owner's socket.
	dupCtx, cancelDup := context.WithTimeout(context.Background(), time.Second)
	if err := srvDup.Shutdown(dupCtx); err != nil {
		t.Fatalf("shutdown rejected server: %v", err)
	}
	cancelDup()
	if fi, err := os.Lstat(env.sockPath); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("rejected server Shutdown removed live socket: fi=%v err=%v", fi, err)
	}
	client := unixClient(env.sockPath, 3*time.Second)
	resp, err := client.Get("http://unix/v1/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health after stale recovery: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Shutdown stops Serve cleanly and removes the socket.
	shCtx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	if err := srv2.Shutdown(shCtx2); err != nil {
		t.Fatalf("shutdown srv2: %v", err)
	}
	cancel2()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("serve returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serve did not return after shutdown")
	}
	if _, err := os.Stat(env.sockPath); !os.IsNotExist(err) {
		t.Fatal("socket left behind after shutdown")
	}

	// A regular file at the socket path must be refused and left intact.
	shortDir, err := os.MkdirTemp("", "wxreg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(shortDir)
	regularPath := filepath.Join(shortDir, "r.sock")
	if err := os.WriteFile(regularPath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	srvFile, err := NewServer(serverOptionsFor(env, regularPath, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := srvFile.Listen(); err == nil {
		t.Fatal("expected error for regular file socket path")
	}
	if data, err := os.ReadFile(regularPath); err != nil || string(data) != "keep" {
		t.Fatalf("regular file was modified: data=%q err=%v", data, err)
	}
}

func TestUDSParentDirTightenedAndUmaskRestored(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	root, err := os.MkdirTemp("", "wxsock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	parent := filepath.Join(root, "p")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(parent, "core.sock")

	oldUmask := syscall.Umask(0o027)
	t.Cleanup(func() { syscall.Umask(oldUmask) })
	srv, err := NewServer(serverOptionsFor(env, sockPath, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	if got := syscall.Umask(0o027); got != 0o027 {
		t.Fatalf("process umask not restored after Listen: got %o want 027", got)
	}
	pfi, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if pfi.Mode().Perm() != 0o700 {
		t.Fatalf("existing parent mode = %o, want 0700", pfi.Mode().Perm())
	}
	mode, err := srv.SocketMode()
	if err != nil || mode != 0o600 {
		t.Fatalf("socket mode = %o err=%v, want 0600", mode, err)
	}
}

func TestHTTPEndpointsTaskCRUDConfigAndSSE(t *testing.T) {
	env := newTestEnv(t, envOptions{})
	sse := env.startSSE()
	hello, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" })
	if !ok {
		t.Fatalf("hello event not received; events=%+v", sse.snapshot())
	}
	var helloData map[string]any
	if err := json.Unmarshal([]byte(hello.data), &helloData); err != nil || helloData["ok"] != true {
		t.Fatalf("hello payload: %s %v", hello.data, err)
	}

	// Health.
	status, raw, body := env.request(http.MethodGet, "/v1/health", nil)
	if status != 200 || body["ok"] != true || body["version"] != "test-version" || body["sync_running"] != false {
		t.Fatalf("health: %d %s", status, raw)
	}
	// GET config sanitized.
	status, raw, body = env.request(http.MethodGet, "/v1/config", nil)
	if status != 200 || body["api_key_set"] != true || body["api_key_masked"] != "sk-****4321" {
		t.Fatalf("config: %d %s", status, raw)
	}
	if strings.Contains(string(raw), "sk-secret-e2e-key-4321") {
		t.Fatalf("config leaked raw API key: %s", raw)
	}
	if body["llm_model"] != "mock-model" || body["sync_enabled"] != false {
		t.Fatalf("config values: %s", raw)
	}

	// PUT config with aliases and new API key; raw key never echoed/persisted.
	newKey := "sk-new-key-9876543210-ABCD"
	status, raw, body = env.request(http.MethodPut, "/v1/config", map[string]any{
		"api_key":               newKey,
		"llm_model":             "mock-model-2",
		"sync_interval_minutes": 30,
		"quiet_hours_start":     22,
		"quiet_hours_end":       7,
		"watch_sessions":        []string{"a", "a", " b "},
		"theme_id":              "qq-2007",
		"wechat_root":           env.root,
	})
	if status != 200 || body["ok"] != true || body["api_key_masked"] != "sk-****ABCD" || body["llm_model"] != "mock-model-2" || body["wechat_root"] != env.root {
		t.Fatalf("put config: %d %s", status, raw)
	}
	if _, _, gotCfg := env.request(http.MethodGet, "/v1/config", nil); gotCfg["wechat_root"] != env.root {
		t.Fatalf("GET config did not round-trip wechat_root: %v", gotCfg)
	}
	if strings.Contains(string(raw), newKey) {
		t.Fatalf("PUT config leaked raw key: %s", raw)
	}
	cfgRaw, _ := os.ReadFile(env.home.ConfigPath)
	if strings.Contains(string(cfgRaw), newKey) || strings.Contains(string(cfgRaw), "api_key") {
		t.Fatalf("config.json leaked key: %s", cfgRaw)
	}
	cfgNow := env.cfgMgr.Current()
	if cfgNow.SyncIntervalMin != 30 || cfgNow.QuietHoursStart != 22 || len(cfgNow.WatchSessions) != 2 || cfgNow.WeChatRoot != env.root {
		t.Fatalf("config not persisted: %+v", cfgNow)
	}
	storedKey, _ := env.mem.GetLLMAPIKey(context.Background())
	if storedKey != newKey {
		t.Fatalf("API key not stored in secret store")
	}
	if ev, ok := sse.waitFor(time.Second, func(ev sseEvent) bool { return ev.name == "config.changed" }); !ok || strings.Contains(ev.data, newKey) {
		t.Fatalf("config.changed event missing/leaked: %+v", ev)
	}
	// Invalid config rejected without mutating.
	status, _, body = env.request(http.MethodPut, "/v1/config", map[string]any{"sync_interval_minutes": 0})
	if status != 400 || body["ok"] != false || env.cfgMgr.Current().SyncIntervalMin != 30 {
		t.Fatalf("invalid config update: %d %v", status, body)
	}
	// Bad JSON.
	status, _, _ = env.request(http.MethodPut, "/v1/config", "not an object")
	// json.Marshal(string) makes a valid JSON string, decode into map fails -> 400.
	if status != 400 {
		t.Fatalf("bad JSON status = %d", status)
	}

	// LLM test endpoint via mock models endpoint.
	status, raw, body = env.request(http.MethodPost, "/v1/llm/test", nil)
	if status != 200 || body["ok"] != true {
		t.Fatalf("llm test: %d %s", status, raw)
	}
	env.llm.mu.Lock()
	env.llm.modelsStatus = http.StatusUnauthorized
	env.llm.mu.Unlock()
	status, raw, body = env.request(http.MethodPost, "/v1/llm/test", nil)
	if status != http.StatusBadGateway || body["ok"] != false || strings.Contains(string(raw), newKey) {
		t.Fatalf("llm test failure: %d %s", status, raw)
	}
	env.llm.mu.Lock()
	env.llm.modelsStatus = http.StatusOK
	env.llm.mu.Unlock()

	// Task create.
	status, raw, body = env.request(http.MethodPost, "/v1/tasks", map[string]any{
		"title": "提交项目报告", "detail": "周五前", "deadline": "2026-12-25 18:00", "priority": "high",
	})
	if status != http.StatusCreated || body["ok"] != true {
		t.Fatalf("create task: %d %s", status, raw)
	}
	task1 := body["task"].(map[string]any)
	id1 := task1["id"].(string)
	if task1["lead_days"].(float64) != 7 || task1["deadline_date"] != "2026-12-25" ||
		task1["advance_bucket"] != "advance_pin" || task1["is_in_advance_window"] != true {
		t.Fatalf("created task enrichment: %s", raw)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks", map[string]any{
		"title": "买菜", "due_text": "明天",
	})
	if status != http.StatusCreated {
		t.Fatalf("create task2: %d %s", status, raw)
	}
	task2 := body["task"].(map[string]any)
	id2 := task2["id"].(string)
	if task2["deadline_date"] != "2026-12-24" || task2["lead_days"].(float64) != 0 || task2["advance_bucket"] != "normal" {
		t.Fatalf("task2 enrichment: %s", raw)
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/tasks", map[string]any{"title": "  "}); status != 400 {
		t.Fatalf("empty title status = %d", status)
	}

	// List with filters, sort, pagination.
	status, raw, body = env.request(http.MethodGet, "/v1/tasks", nil)
	if status != 200 || body["total"].(float64) != 2 {
		t.Fatalf("list: %d %s", status, raw)
	}
	list := body["tasks"].([]any)
	if list[0].(map[string]any)["id"] != id1 {
		t.Fatalf("default lead_time sort wrong: %s", raw)
	}
	_, _, body = env.request(http.MethodGet, "/v1/tasks?priority=high&status=open&q=报告&platform=macos&sort=deadline&limit=10&offset=0", nil)
	if body["total"].(float64) != 1 {
		t.Fatalf("filtered list: %v", body)
	}
	_, _, body = env.request(http.MethodGet, "/v1/tasks?status=open&limit=1&offset=1", nil)
	if body["total"].(float64) != 2 || len(body["tasks"].([]any)) != 1 {
		t.Fatalf("pagination: %v", body)
	}
	if status, _, _ := env.request(http.MethodGet, "/v1/tasks?limit=abc", nil); status != 400 {
		t.Fatal("expected 400 for invalid limit")
	}

	// PATCH: complete then reopen with new deadline/title.
	status, raw, body = env.request(http.MethodPatch, "/v1/tasks/"+id1, map[string]any{"status": "done"})
	if status != 200 {
		t.Fatalf("patch done: %d %s", status, raw)
	}
	t1 := body["task"].(map[string]any)
	if t1["status"] != "done" || (t1["advance_badge"] != nil && t1["advance_badge"] != "") || t1["advance_bucket"] != "normal" || t1["completed_at"].(float64) <= 0 {
		t.Fatalf("patched done task: %s", raw)
	}
	status, raw, body = env.request(http.MethodPatch, "/v1/tasks/"+id1, map[string]any{
		"status": "todo", "title": "临时修改", "deadline": "今天 23:00",
	})
	if status != 200 {
		t.Fatalf("patch reopen: %d %s", status, raw)
	}
	t1 = body["task"].(map[string]any)
	if t1["status"] != "todo" || t1["deadline_date"] != "2026-12-23" || t1["deadline_time"] != "23:00" || t1["advance_bucket"] != "advance_pin" {
		t.Fatalf("reopened task: %s", raw)
	}
	if status, _, _ := env.request(http.MethodPatch, "/v1/tasks/"+id1, map[string]any{"status": "bogus"}); status != 400 {
		t.Fatal("expected 400 invalid status")
	}
	if status, _, _ := env.request(http.MethodPatch, "/v1/tasks/missing", map[string]any{"status": "done"}); status != 404 {
		t.Fatal("expected 404 missing task")
	}
	// DELETE.
	if status, _, _ := env.request(http.MethodDelete, "/v1/tasks/"+id2, nil); status != 200 {
		t.Fatal("delete failed")
	}
	if status, _, _ := env.request(http.MethodDelete, "/v1/tasks/"+id2, nil); status != 404 {
		t.Fatal("double delete should 404")
	}
	// create done task and clear-done.
	status, _, body = env.request(http.MethodPost, "/v1/tasks", map[string]any{"title": "已完成事项", "status": "done"})
	if status != 201 {
		t.Fatalf("create done: %d", status)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/tasks/clear-done", nil)
	if status != 200 || body["deleted"].(float64) != 1 {
		t.Fatalf("clear done: %d %s", status, raw)
	}
	_, _, body = env.request(http.MethodGet, "/v1/tasks", nil)
	if body["total"].(float64) != 1 {
		t.Fatalf("tasks after clear: %v", body)
	}
	// Task events arrived.
	for _, name := range []string{"created", "updated", "deleted", "cleared"} {
		action := name
		if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool {
			if ev.name != "task.changed" {
				return false
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(ev.data), &m)
			return m["action"] == action
		}); !ok {
			t.Errorf("missing task.changed action %s; events=%+v", action, sse.snapshot())
		}
	}
	// Unknown route 404 JSON.
	status, raw, _ = env.request(http.MethodGet, "/v1/nope", nil)
	if status != 404 || !strings.Contains(string(raw), "not found") {
		t.Fatalf("unknown route: %d %s", status, raw)
	}

	// Graceful shutdown closes SSE clients and removes the socket.
	shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := env.srv.Shutdown(shCtx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	cancel()
	if !sse.waitClosed(2 * time.Second) {
		t.Fatal("SSE stream did not close on shutdown")
	}
	if _, err := os.Stat(env.sockPath); !os.IsNotExist(err) {
		t.Fatal("socket not removed on shutdown")
	}
}

func TestSSEHeartbeat(t *testing.T) {
	env := newTestEnv(t, envOptions{heartbeat: 60 * time.Millisecond})
	req, _ := http.NewRequest(http.MethodGet, "http://unix/v1/events", nil)
	client := &http.Client{Transport: unixTransport(env.sockPath)}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	seenPing := false
	deadline := time.Now().Add(2 * time.Second)
	for scanner.Scan() && time.Now().Before(deadline) {
		if scanner.Text() == ": ping" {
			seenPing = true
			break
		}
	}
	if !seenPing {
		t.Fatal("heartbeat ping not observed")
	}
}

func TestWeChatEndpointsSecurityAndKeys(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	allSecrets := []string{}
	for _, k := range env.acc.Keys {
		allSecrets = append(allSecrets, k)
	}
	allSecrets = append(allSecrets, "sk-secret-e2e-key-4321")

	// Status before decrypt: keys masked only.
	status, raw, body := env.request(http.MethodGet, "/v1/wechat/status", nil)
	if status != 200 || body["ok"] != true || body["available"] != true || body["keys_imported"] != true || body["decrypted_ready"] != false {
		t.Fatalf("wechat status: %d %s", status, raw)
	}
	for _, sec := range allSecrets {
		if strings.Contains(string(raw), sec) {
			t.Fatalf("wechat status leaked secret: %s", raw)
		}
	}
	if !strings.Contains(string(raw), "****") {
		t.Fatalf("wechat status missing masked previews: %s", raw)
	}
	if status, _, _ := env.request(http.MethodGet, "/v1/wechat/status?wxid=nope", nil); status != 404 {
		t.Fatalf("unknown account status = %d", status)
	}

	// Decrypt endpoint.
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{})
	if status != 200 || body["ok"] != true || body["account"] != env.acc.Wxid {
		t.Fatalf("decrypt: %d %s", status, raw)
	}
	for _, sec := range allSecrets {
		if strings.Contains(string(raw), sec) {
			t.Fatalf("decrypt response leaked secret: %s", raw)
		}
	}
	if entries, _ := os.ReadDir(env.home.SnapshotRoot); len(entries) != 0 {
		t.Fatalf("snapshot leftovers after API decrypt: %v", entries)
	}
	status, raw, body = env.request(http.MethodGet, "/v1/wechat/status", nil)
	if status != 200 || body["decrypted_ready"] != true {
		t.Fatalf("status after decrypt: %d %s", status, raw)
	}
	// Second decrypt reuses cache and reports all skipped.
	status, _, body = env.request(http.MethodPost, "/v1/wechat/decrypt", map[string]any{})
	if status != 200 || body["ok"] != true || len(body["skipped"].([]any)) != len(env.acc.Keys) || len(body["decrypted"].([]any)) != 0 {
		t.Fatalf("cache decrypt: %d %v", status, body)
	}

	// Invalid key rejected without echo.
	badKey := strings.Repeat("fe", 32)
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid,
		"keys": map[string]string{"contact/contact.db": badKey},
	})
	if status != 400 || body["ok"] != false || strings.Contains(string(raw), badKey) {
		t.Fatalf("bad key import: %d %s", status, raw)
	}
	// Non-core rel rejected.
	status, raw, _ = env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid,
		"keys": map[string]string{"message/media_0.db": env.acc.Keys["contact/contact.db"]},
	})
	if status != 400 || strings.Contains(string(raw), env.acc.Keys["contact/contact.db"]) {
		t.Fatalf("non-core key import: %d %s", status, raw)
	}
	// Valid per-DB key map.
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid,
		"keys": map[string]string{"contact/contact.db": env.acc.Keys["contact/contact.db"]},
	})
	if status != 200 || body["ok"] != true {
		t.Fatalf("valid key import: %d %s", status, raw)
	}
	for _, sec := range allSecrets {
		if strings.Contains(string(raw), sec) {
			t.Fatalf("key import leaked secret: %s", raw)
		}
	}
	// Single key form tries all core DBs; only the matching DB is saved.
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{
		"wxid": env.acc.Wxid,
		"key":  env.acc.Keys["session/session.db"],
	})
	if status != 200 || body["ok"] != true {
		t.Fatalf("single key import: %d %s", status, raw)
	}
	saved := body["saved"].([]any)
	if len(saved) != 1 || saved[0] != "session/session.db" {
		t.Fatalf("single key saved = %v", saved)
	}
	if body["derivation_method"] != "raw" {
		t.Fatalf("raw key derivation_method = %v, want raw", body["derivation_method"])
	}
	// Import legacy JSON endpoint.
	legacy := map[string]any{
		env.acc.Wxid: map[string]any{
			"keys": map[string]any{
				"contact/contact.db":   map[string]any{"key_hex": env.acc.Keys["contact/contact.db"]},
				"session/session.db":   map[string]any{"key_hex": env.acc.Keys["session/session.db"]},
				"message/message_4.db": map[string]any{"key_hex": env.acc.Keys["message/message_4.db"]},
				"message/media_0.db":   map[string]any{"key_hex": strings.Repeat("11", 32)},
			},
		},
	}
	legacyBytes, _ := json.Marshal(legacy)
	legacyPath := filepath.Join(t.TempDir(), "macos_wechat_keys.json")
	if err := os.WriteFile(legacyPath, legacyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	status, raw, body = env.request(http.MethodPost, "/v1/wechat/keys/import-legacy", map[string]any{"path": legacyPath})
	if status != 200 || body["ok"] != true || body["imported"].(float64) != 3 {
		t.Fatalf("legacy import: %d %s", status, raw)
	}
	for _, sec := range allSecrets {
		if strings.Contains(string(raw), sec) {
			t.Fatalf("legacy import leaked secret: %s", raw)
		}
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/wechat/keys/import-legacy", map[string]any{"path": filepath.Join(t.TempDir(), "missing.json")}); status != 404 {
		t.Fatalf("missing legacy file status = %d", status)
	}
	if status, _, _ := env.request(http.MethodPost, "/v1/wechat/keys", map[string]any{}); status != 400 {
		t.Fatalf("empty keys status = %d", status)
	}
}

func TestSyncEndToEndWatermarksAndSingleFlight(t *testing.T) {
	env := newTestEnv(t, envOptions{})
	sse := env.startSSE()
	if _, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "hello" }); !ok {
		t.Fatal("SSE hello missing")
	}
	// Make friend B fail on the first sync.
	env.llm.setFail("B联系人", true)
	status, raw, body := env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "incremental"})
	if status != http.StatusAccepted {
		t.Fatalf("start sync: %d %s", status, raw)
	}
	runID := body["run_id"].(string)
	run := env.waitSyncRun(runID, 5*time.Second)
	if run["status"] != "completed" || run["mode"] != "incremental" || run["trigger"] != "manual" {
		t.Fatalf("first run meta: %v", run)
	}
	if run["sessions_scanned"].(float64) != 4 || run["sessions_failed"].(float64) != 1 || run["sessions_with_new"].(float64) != 4 {
		t.Fatalf("first run session counts: %v", run)
	}
	if run["tasks_created"].(float64) != 2 || run["llm_calls"].(float64) != 3 || run["watermarks_advanced"].(float64) != 3 {
		t.Fatalf("first run task/llm counts: %v", run)
	}
	_, _, tasksResp := env.request(http.MethodGet, "/v1/tasks", nil)
	tasks := tasksResp["tasks"].([]any)
	if len(tasks) != 2 {
		t.Fatalf("expected 2 tasks from A, got %d: %v", len(tasks), tasksResp)
	}
	// Watermarks directly from store.
	ctx := context.Background()
	wmA, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendA)
	wmB, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendB)
	wmC, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendC)
	wmGroup, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testGroupA)
	wmOff, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testOfficial)
	if wmA == nil || wmB != nil || wmC == nil || wmGroup == nil || wmOff != nil {
		t.Fatalf("watermarks first sync: A=%v B=%v C=%v group=%v off=%v", wmA, wmB, wmC, wmGroup, wmOff)
	}
	if ev, ok := sse.waitFor(2*time.Second, func(ev sseEvent) bool { return ev.name == "sync.completed" }); !ok {
		t.Fatalf("sync.completed event missing: %+v", sse.snapshot())
	} else {
		var m map[string]any
		_ = json.Unmarshal([]byte(ev.data), &m)
		if m["run_id"] != runID || m["status"] != "completed" {
			t.Fatalf("sync.completed payload: %s", ev.data)
		}
	}
	if _, ok := sse.waitFor(time.Second, func(ev sseEvent) bool { return ev.name == "sync.progress" }); !ok {
		t.Fatal("sync.progress event missing")
	}

	// Second sync with B now succeeding and a deliberate delay to test single-flight.
	env.llm.setFail("B联系人", false)
	env.llm.setDelay(800 * time.Millisecond)
	status, raw, body = env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "incremental"})
	if status != http.StatusAccepted {
		t.Fatalf("second sync start: %d %s", status, raw)
	}
	runID2 := body["run_id"].(string)
	status, raw, body = env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "incremental"})
	if status != http.StatusConflict || body["ok"] != false || body["run_id"] != runID2 {
		t.Fatalf("single-flight second POST: %d %s", status, raw)
	}
	run2 := env.waitSyncRun(runID2, 5*time.Second)
	env.llm.setDelay(0)
	if run2["tasks_created"].(float64) != 1 || run2["sessions_failed"].(float64) != 0 || run2["llm_calls"].(float64) != 1 || run2["sessions_with_new"].(float64) != 1 || run2["watermarks_advanced"].(float64) != 1 {
		t.Fatalf("second run counts: %v", run2)
	}
	wmB2, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendB)
	if wmB2 == nil || wmB2.LastSeq != 1 {
		t.Fatalf("B watermark after retry: %+v", wmB2)
	}
	_, _, tasksResp = env.request(http.MethodGet, "/v1/tasks", nil)
	if tasksResp["total"].(float64) != 3 {
		t.Fatalf("tasks after second sync: %v", tasksResp)
	}

	// Rescan reprocesses but deduplicates and never rolls back watermarks.
	wmABefore, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendA)
	status, raw, body = env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "rescan", "lookback_hours": 3})
	if status != http.StatusAccepted {
		t.Fatalf("rescan start: %d %s", status, raw)
	}
	run3 := env.waitSyncRun(body["run_id"].(string), 5*time.Second)
	if run3["tasks_created"].(float64) != 0 || run3["sessions_failed"].(float64) != 0 {
		t.Fatalf("rescan counts: %v", run3)
	}
	if run3["tasks_deduplicated"].(float64) == 0 {
		t.Fatalf("rescan should deduplicate existing tasks: %v", run3)
	}
	wmAAfter, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendA)
	if wmAAfter == nil || wmAAfter.LastSeq < wmABefore.LastSeq || wmAAfter.LastTS < wmABefore.LastTS {
		t.Fatalf("rescan rolled back watermark: before=%+v after=%+v", wmABefore, wmAAfter)
	}

	// Invalid sync body validation.
	if status, _, _ := env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "nope"}); status != 400 {
		t.Fatalf("invalid mode status = %d", status)
	}
	// Sync runs listing.
	_, _, runsResp := env.request(http.MethodGet, "/v1/sync/runs?limit=10", nil)
	if len(runsResp["runs"].([]any)) != 3 {
		t.Fatalf("sync runs list: %v", runsResp)
	}
	// Ensure no chat content or raw secrets in runs/responses.
	runsJSON, _ := json.Marshal(runsResp)
	for _, leak := range []string{"周六", "提交项目报告", "周五考试报名", "sk-secret-e2e-key-4321"} {
		if strings.Contains(string(runsJSON), leak) {
			t.Fatalf("sync runs leaked %q: %s", leak, runsJSON)
		}
	}
}

func TestSyncExistingWatermarkPreservedOnLLMFailure(t *testing.T) {
	env := newTestEnv(t, envOptions{})
	ctx := context.Background()
	nowUnix := env.now.Unix()
	// Pretend friend A was already processed at an earlier point (seq 1, 700s ago)
	// so its two messages become "fresh" again and A is sent to the LLM.
	origTS := nowUnix - 700
	if _, err := env.st.AdvanceWatermark(ctx, env.acc.Wxid, testFriendA, 1, origTS); err != nil {
		t.Fatal(err)
	}
	// A's LLM extraction fails; B/C/group succeed.
	env.llm.setFail("A联系人", true)
	status, raw, body := env.request(http.MethodPost, "/v1/sync", map[string]any{"mode": "incremental"})
	if status != http.StatusAccepted {
		t.Fatalf("sync: %d %s", status, raw)
	}
	run := env.waitSyncRun(body["run_id"].(string), 5*time.Second)
	if run["sessions_failed"].(float64) != 1 || run["sessions_scanned"].(float64) != 4 {
		t.Fatalf("expected A-only failure: %v", run)
	}
	wmA, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendA)
	if wmA == nil || wmA.LastSeq != 1 || wmA.LastTS != origTS {
		t.Fatalf("existing watermark changed after LLM failure: %+v", wmA)
	}
	wmB, _ := env.st.GetWatermark(ctx, env.acc.Wxid, testFriendB)
	if wmB == nil || wmB.LastSeq != 1 {
		t.Fatalf("B should have advanced: %+v", wmB)
	}
}

func TestConcurrentAPIRequests(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				status, raw, _ := env.request(http.MethodPost, "/v1/tasks", map[string]any{
					"title": fmt.Sprintf("并发任务-%d-%d", n, j),
				})
				if status != http.StatusCreated {
					t.Errorf("create %d/%d status=%d body=%s", n, j, status, raw)
					return
				}
				if st, _, _ := env.request(http.MethodGet, "/v1/tasks", nil); st != 200 {
					t.Errorf("list status=%d", st)
					return
				}
				if st, _, _ := env.request(http.MethodGet, "/v1/wechat/status", nil); st != 200 {
					t.Errorf("status=%d", st)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	_, _, body := env.request(http.MethodGet, "/v1/tasks?limit=1000", nil)
	if body["total"].(float64) != 64 {
		t.Fatalf("total tasks = %v, want 64", body["total"])
	}
}

var _ = errors.New
var _ = fmt.Sprintf
var _ = httptest.NewServer
var _ = time.Second

func TestShutdownCancelsActiveRequestContexts(t *testing.T) {
	env := newTestEnv(t, envOptions{})
	env.llm.mu.Lock()
	env.llm.modelsStatus = http.StatusNotFound
	env.llm.mu.Unlock()
	env.llm.setDelay(5 * time.Second)

	done := make(chan struct{})
	go func() {
		defer close(done)
		req, err := http.NewRequest(http.MethodPost, "http://unix/v1/llm/test", nil)
		if err != nil {
			return
		}
		resp, err := env.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for env.llm.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if env.llm.callCount() == 0 {
		t.Fatal("LLM test request did not reach mock server")
	}
	start := time.Now()
	shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	if err := env.srv.Shutdown(shCtx); err != nil {
		t.Fatalf("shutdown with active request: %v", err)
	}
	cancel()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("shutdown did not cancel active request promptly: %v", elapsed)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("active request did not finish after shutdown")
	}
}

func TestConcurrentTaskPatchesKeepDerivedFieldsConsistent(t *testing.T) {
	env := newTestEnv(t, envOptions{noLLM: true})
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		status, raw, body := env.request(http.MethodPost, "/v1/tasks", map[string]any{
			"title": "普通事项", "deadline": "2026-12-20",
		})
		if status != http.StatusCreated {
			t.Fatalf("create %d: %d %s", i, status, raw)
		}
		id := body["task"].(map[string]any)["id"].(string)
		start := make(chan struct{})
		results := make(chan int, 2)
		go func() {
			<-start
			st, _, _ := env.request(http.MethodPatch, "/v1/tasks/"+id, map[string]any{"title": "提交项目报告"})
			results <- st
		}()
		go func() {
			<-start
			st, _, _ := env.request(http.MethodPatch, "/v1/tasks/"+id, map[string]any{"deadline": "2026-12-25"})
			results <- st
		}()
		close(start)
		for k := 0; k < 2; k++ {
			if st := <-results; st != http.StatusOK {
				t.Fatalf("concurrent patch %d status=%d", i, st)
			}
		}
		task, err := env.st.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Title != "提交项目报告" || task.Deadline != "2026-12-25" ||
			task.DeadlineDate != "2026-12-25" || task.LeadDays != 7 || task.LeadCategory != "competition" {
			t.Fatalf("iteration %d inconsistent derived fields: %+v", i, task)
		}
	}
}
