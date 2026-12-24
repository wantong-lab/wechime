// Package coreclient is a small HTTP-over-Unix-domain-socket client for
// core-daemon. It never opens TCP sockets: the only transport is the 0600
// Unix domain socket under $WX_TODO_HOME/core.sock.
package coreclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"wx-todo-studio/mcp-server/internal/redact"
)

const (
	// DefaultTimeout bounds ordinary API requests (health, tasks, status).
	DefaultTimeout = 15 * time.Second
	// DefaultSyncTimeout bounds sync trigger requests.
	DefaultSyncTimeout = 60 * time.Second
	// MaxResponseBytes caps how much of a core response we are willing to read.
	MaxResponseBytes = 16 << 20
	// maxErrorBytes caps error payload text extracted from non-2xx responses.
	maxErrorBytes = 512
	// socketPathEnv / homeEnv control socket resolution.
	socketPathEnv = "WX_TODO_SOCKET"
	homeEnv       = "WX_TODO_HOME"
)

// APIError represents a non-2xx HTTP response from core-daemon.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	if e.StatusCode > 0 {
		return fmt.Sprintf("core-daemon API error (HTTP %d): %s", e.StatusCode, e.Message)
	}
	return e.Message
}

// Client talks to core-daemon over a Unix domain socket.
type Client struct {
	socketPath  string
	httpClient  *http.Client
	Timeout     time.Duration
	SyncTimeout time.Duration
}

// ResolveSocketPath determines the core-daemon socket path from the
// environment. Precedence:
//  1. $WX_TODO_SOCKET (explicit path override)
//  2. $WX_TODO_HOME/core.sock
//  3. ~/Library/Application Support/wx-todo-studio/core.sock
func ResolveSocketPath() (string, error) {
	if p := os.Getenv(socketPathEnv); p != "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", socketPathEnv, err)
		}
		return abs, nil
	}
	home := os.Getenv(homeEnv)
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home directory: %w", err)
		}
		home = filepath.Join(userHome, "Library", "Application Support", "wx-todo-studio")
	}
	absHome, err := filepath.Abs(home)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", homeEnv, err)
	}
	return filepath.Join(absHome, "core.sock"), nil
}

// New creates a Client bound to socketPath.
func New(socketPath string) *Client {
	socket := socketPath
	transport := &http.Transport{
		// Never use environment proxies; traffic is strictly local UDS.
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: 2 * time.Second}
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableCompression:  true,
		MaxIdleConns:        2,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     30 * time.Second,
	}
	return &Client{
		socketPath: socket,
		httpClient: &http.Client{
			Transport: transport,
			// Never follow redirects: the only valid peer is the local UDS.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		Timeout:     DefaultTimeout,
		SyncTimeout: DefaultSyncTimeout,
	}
}

// SocketPath returns the socket path this client is bound to.
func (c *Client) SocketPath() string { return c.socketPath }

// CloseIdleConnections releases pooled UDS connections.
func (c *Client) CloseIdleConnections() {
	if t, ok := c.httpClient.Transport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
}

// checkSocket verifies, before every dial, that the socket is a real Unix
// domain socket owned by the current user with no group/other access. This
// prevents connecting to a spoofed or misconfigured path.
func (c *Client) checkSocket() error {
	info, err := os.Lstat(c.socketPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("core-daemon is offline: socket %s not found (is core-daemon running?)", c.socketPath)
		}
		return fmt.Errorf("core-daemon is offline: cannot stat socket %s: %v", c.socketPath, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to connect: %s is not a Unix domain socket", c.socketPath)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("refusing to connect: socket %s has insecure permissions %04o (expected 0600)", c.socketPath, perm)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if int(st.Uid) != os.Getuid() {
			return fmt.Errorf("refusing to connect: socket %s is owned by uid %d, not current uid %d", c.socketPath, st.Uid, os.Getuid())
		}
	}
	return nil
}

// DoJSON performs a JSON request over the UDS. A nil/zero timeout falls back
// to the client's default timeout. Empty 2xx responses are returned as "{}".
func (c *Client) DoJSON(ctx context.Context, method, path string, query url.Values, body any, timeout time.Duration) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = c.Timeout
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if err := c.checkSocket(); err != nil {
		return nil, err
	}

	var bodyReader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode request body: %w", err)
		}
		bodyReader = bytes.NewReader(encoded)
	}

	requestURL := &url.URL{Scheme: "http", Host: "unix", Path: path}
	if len(query) > 0 {
		requestURL.RawQuery = query.Encode()
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, requestURL.String(), bodyReader)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if reqCtx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("core-daemon request timed out after %s (socket %s)", timeout, c.socketPath)
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("core-daemon request canceled: %w", ctx.Err())
		}
		return nil, fmt.Errorf("core-daemon is offline or unreachable at %s: %v", c.socketPath, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read core-daemon response: %w", err)
	}
	if int64(len(raw)) > MaxResponseBytes {
		return nil, fmt.Errorf("core-daemon response exceeded %d bytes", MaxResponseBytes)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Message:    extractErrorMessage(raw, resp.Status),
		}
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return json.RawMessage("{}"), nil
	}
	if !json.Valid(trimmed) {
		return nil, fmt.Errorf("core-daemon returned invalid JSON (HTTP %d)", resp.StatusCode)
	}
	return json.RawMessage(trimmed), nil
}

func extractErrorMessage(raw []byte, fallback string) string {
	trimmed := bytes.TrimSpace(raw)

	var flat struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if len(trimmed) > 0 && json.Unmarshal(trimmed, &flat) == nil {
		for _, candidate := range []string{flat.Error, flat.Message, flat.Detail} {
			if s := strings.TrimSpace(candidate); s != "" {
				return truncate(redact.Scrub(s), maxErrorBytes)
			}
		}
	}
	var nested struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if len(trimmed) > 0 && json.Unmarshal(trimmed, &nested) == nil {
		if s := strings.TrimSpace(nested.Error.Message); s != "" {
			return truncate(redact.Scrub(s), maxErrorBytes)
		}
	}
	text := strings.TrimSpace(string(trimmed))
	if text == "" {
		text = fallback
	}
	return truncate(redact.Scrub(text), maxErrorBytes)
}

// GetDigest fetches the categorized task digest from core-daemon over the
// local 0600 Unix domain socket. Numbers are preserved as json.Number.
func (c *Client) GetDigest(ctx context.Context) (map[string]any, error) {
	raw, err := c.DoJSON(ctx, http.MethodGet, "/v1/tasks/digest", nil, nil, 0)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var out map[string]any
	if err := decoder.Decode(&out); err != nil || out == nil {
		return nil, fmt.Errorf("core-daemon returned an unexpected digest payload")
	}
	return out, nil
}

func truncate(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
