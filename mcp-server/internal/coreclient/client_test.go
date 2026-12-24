package coreclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func shortSocketPath(t *testing.T) string {
	t.Helper()
	// macOS caps sun_path at 104 bytes; t.TempDir() is often too long.
	dir, err := os.MkdirTemp("/tmp", "wxtc-")
	if err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "core.sock")
	if len(path) > 100 {
		t.Fatalf("socket path too long for macOS: %s", path)
	}
	return path
}

func startUnixHTTPServer(t *testing.T, sock string, handler http.Handler) *http.Server {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sock, err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		t.Fatalf("chmod socket: %v", err)
	}
	srv := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
		<-done
		_ = os.Remove(sock)
	})
	return srv
}

func TestResolveSocketPath(t *testing.T) {
	t.Run("explicit socket wins", func(t *testing.T) {
		t.Setenv("WX_TODO_SOCKET", "/tmp/custom socket.sock")
		t.Setenv("WX_TODO_HOME", "/tmp/ignored-home")
		got, err := ResolveSocketPath()
		if err != nil {
			t.Fatalf("ResolveSocketPath: %v", err)
		}
		if got != "/tmp/custom socket.sock" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("WX_TODO_HOME", func(t *testing.T) {
		t.Setenv("WX_TODO_SOCKET", "")
		t.Setenv("WX_TODO_HOME", "/tmp/my wx home")
		got, err := ResolveSocketPath()
		if err != nil {
			t.Fatalf("ResolveSocketPath: %v", err)
		}
		if got != "/tmp/my wx home/core.sock" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("default Library Application Support", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("WX_TODO_SOCKET", "")
		t.Setenv("WX_TODO_HOME", "")
		t.Setenv("HOME", home)
		got, err := ResolveSocketPath()
		if err != nil {
			t.Fatalf("ResolveSocketPath: %v", err)
		}
		want := filepath.Join(home, "Library", "Application Support", "wx-todo-studio", "core.sock")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestDoJSONSuccessAndRequestShape(t *testing.T) {
	sock := shortSocketPath(t)
	var seen struct {
		method string
		path   string
		query  url.Values
		body   map[string]any
		accept string
		ctype  string
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.method = r.Method
		seen.path = r.URL.Path
		seen.query = r.URL.Query()
		seen.accept = r.Header.Get("Accept")
		seen.ctype = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen.body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"task":{"id":"01ABC"}}`)
	})
	startUnixHTTPServer(t, sock, handler)

	client := New(sock)
	defer client.CloseIdleConnections()
	query := url.Values{"q": {"hello world"}, "status": {"pending"}}
	raw, err := client.DoJSON(context.Background(), http.MethodPost, "/v1/tasks", query, map[string]any{"title": "写周报"}, 0)
	if err != nil {
		t.Fatalf("DoJSON: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp["ok"] != true {
		t.Fatalf("unexpected response: %s", raw)
	}
	if seen.method != http.MethodPost || seen.path != "/v1/tasks" {
		t.Fatalf("seen method/path = %s %s", seen.method, seen.path)
	}
	if seen.query.Get("q") != "hello world" || seen.query.Get("status") != "pending" {
		t.Fatalf("query not propagated: %v", seen.query)
	}
	if seen.body["title"] != "写周报" {
		t.Fatalf("body not propagated: %v", seen.body)
	}
	if seen.accept != "application/json" || seen.ctype != "application/json" {
		t.Fatalf("headers accept=%q content-type=%q", seen.accept, seen.ctype)
	}
}

func TestDoJSONEmpty2xxReturnsEmptyObject(t *testing.T) {
	sock := shortSocketPath(t)
	startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	client := New(sock)
	defer client.CloseIdleConnections()
	raw, err := client.DoJSON(context.Background(), http.MethodPatch, "/v1/tasks/01ABC", nil, map[string]any{"status": "done"}, 0)
	if err != nil {
		t.Fatalf("DoJSON: %v", err)
	}
	if string(raw) != "{}" {
		t.Fatalf("got %q, want {}", raw)
	}
}

func TestDoJSONAPIErrors(t *testing.T) {
	key := strings.Repeat("abcdef01", 8)

	tests := []struct {
		name       string
		status     int
		body       string
		wantSubstr []string
		notContain []string
	}{
		{
			name:       "json error field",
			status:     http.StatusNotFound,
			body:       `{"error":"task not found"}`,
			wantSubstr: []string{"HTTP 404", "task not found"},
		},
		{
			name:       "json message field",
			status:     http.StatusUnprocessableEntity,
			body:       `{"message":"invalid title"}`,
			wantSubstr: []string{"HTTP 422", "invalid title"},
		},
		{
			name:       "nested error message",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"bad request detail"}}`,
			wantSubstr: []string{"HTTP 400", "bad request detail"},
		},
		{
			name:       "plain text",
			status:     http.StatusInternalServerError,
			body:       "boom",
			wantSubstr: []string{"HTTP 500", "boom"},
		},
		{
			name:       "secrets scrubbed",
			status:     http.StatusBadRequest,
			body:       `{"error":"bad key ` + key + ` and sk-live-secretvalue123"}`,
			wantSubstr: []string{"HTTP 400", "[REDACTED]", "sk-[REDACTED]"},
			notContain: []string{key, "sk-live-secretvalue123"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sock := shortSocketPath(t)
			startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			client := New(sock)
			defer client.CloseIdleConnections()
			_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/tasks", nil, nil, 0)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error is %T, want *APIError: %v", err, err)
			}
			if apiErr.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", apiErr.StatusCode, tc.status)
			}
			for _, want := range tc.wantSubstr {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q missing %q", err.Error(), want)
				}
			}
			for _, bad := range tc.notContain {
				if strings.Contains(err.Error(), bad) {
					t.Fatalf("error %q leaked %q", err.Error(), bad)
				}
			}
		})
	}
}

func TestDoJSONTruncatesLongErrorsSafely(t *testing.T) {
	sock := shortSocketPath(t)
	longBody := strings.Repeat("中", 1000)
	startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, longBody)
	}))
	client := New(sock)
	defer client.CloseIdleConnections()
	_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
	if err == nil {
		t.Fatal("expected error")
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("error message is not valid UTF-8: %q", err.Error())
	}
	if !strings.HasSuffix(err.Error(), "…") {
		t.Fatalf("long error message was not truncated: %q", err.Error())
	}
	if len([]rune(err.Error())) > maxErrorBytes+64 {
		t.Fatalf("error message too long after truncation: %d runes", len([]rune(err.Error())))
	}
}

func TestDoJSONOfflineMissingSocket(t *testing.T) {
	sock := shortSocketPath(t) // never created
	client := New(sock)
	defer client.CloseIdleConnections()
	start := time.Now()
	_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
	if err == nil {
		t.Fatal("expected error for missing socket")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("missing socket error took too long: %s", elapsed)
	}
	for _, want := range []string{"offline", "not found", sock} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err.Error(), want)
		}
	}
}

func TestDoJSONOfflineStaleSocketConnectionRefused(t *testing.T) {
	sock := shortSocketPath(t)
	addr := &net.UnixAddr{Name: sock, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatalf("chmod stale socket: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(sock) })

	client := New(sock)
	defer client.CloseIdleConnections()
	start := time.Now()
	_, err = client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
	if err == nil {
		t.Fatal("expected error for stale socket")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stale socket error took too long: %s", elapsed)
	}
	if !strings.Contains(err.Error(), "offline or unreachable") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDoJSONRejectsInsecureSockets(t *testing.T) {
	t.Run("world readable socket", func(t *testing.T) {
		sock := shortSocketPath(t)
		var hits atomic.Int64
		startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(w, `{}`)
		}))
		if err := os.Chmod(sock, 0o644); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		client := New(sock)
		defer client.CloseIdleConnections()
		_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
		if err == nil || !strings.Contains(err.Error(), "insecure permissions") {
			t.Fatalf("expected insecure permissions error, got %v", err)
		}
		if !strings.Contains(err.Error(), "0644") {
			t.Fatalf("error should include actual mode: %v", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("request reached server despite insecure socket")
		}
	})

	t.Run("group writable socket", func(t *testing.T) {
		sock := shortSocketPath(t)
		startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{}`)
		}))
		if err := os.Chmod(sock, 0o660); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		client := New(sock)
		defer client.CloseIdleConnections()
		_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
		if err == nil || !strings.Contains(err.Error(), "insecure permissions") {
			t.Fatalf("expected insecure permissions error, got %v", err)
		}
	})

	t.Run("regular file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "core.sock")
		if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
		client := New(path)
		defer client.CloseIdleConnections()
		_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
		if err == nil || !strings.Contains(err.Error(), "not a Unix domain socket") {
			t.Fatalf("expected not-a-socket error, got %v", err)
		}
	})

	t.Run("symlink refused", func(t *testing.T) {
		sock := shortSocketPath(t)
		startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{}`)
		}))
		linkDir := t.TempDir()
		link := filepath.Join(linkDir, "core.sock")
		if err := os.Symlink(sock, link); err != nil {
			t.Skipf("symlink not supported: %v", err)
		}
		client := New(link)
		defer client.CloseIdleConnections()
		_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
		if err == nil || !strings.Contains(err.Error(), "not a Unix domain socket") {
			t.Fatalf("expected symlink refusal, got %v", err)
		}
	})
}

func TestDoJSONTimeout(t *testing.T) {
	sock := shortSocketPath(t)
	startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	client := New(sock)
	defer client.CloseIdleConnections()
	client.Timeout = 150 * time.Millisecond
	start := time.Now()
	_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout did not bound request: %s", elapsed)
	}
}

func TestDoJSONInvalidResponseJSON(t *testing.T) {
	sock := shortSocketPath(t)
	startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "{not json")
	}))
	client := New(sock)
	defer client.CloseIdleConnections()
	_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
	if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("expected invalid JSON error, got %v", err)
	}
}

func TestDoJSONCanceledContext(t *testing.T) {
	sock := shortSocketPath(t)
	startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	client := New(sock)
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.DoJSON(ctx, http.MethodGet, "/v1/health", nil, nil, 0)
	if err == nil {
		t.Fatal("expected canceled error")
	}
	if !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDoJSONDoesNotFollowRedirects(t *testing.T) {
	sock := shortSocketPath(t)
	var redirected atomic.Int64
	startUnixHTTPServer(t, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/health" {
			w.Header().Set("Location", "http://example.invalid/should-not-be-followed")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, `{"error":"redirected"}`)
			return
		}
		redirected.Add(1)
		_, _ = io.WriteString(w, `{}`)
	}))
	client := New(sock)
	defer client.CloseIdleConnections()
	_, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/health", nil, nil, 0)
	if err == nil {
		t.Fatal("expected redirect to be rejected as non-2xx")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusFound {
		t.Fatalf("expected APIError 302, got %v", err)
	}
	if redirected.Load() != 0 {
		t.Fatalf("client followed redirect %d times", redirected.Load())
	}
}
