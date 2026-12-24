package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/mcp-server/internal/coreclient"
)

// shortTempDir creates a directory under /tmp so Unix socket paths stay under
// macOS's 104-byte sun_path limit.
func shortTempDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		t.Fatalf("create temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func shortSocketPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(shortTempDir(t, "wxtm-"), "core.sock")
	if len(path) > 100 {
		t.Fatalf("socket path too long for macOS: %s", path)
	}
	return path
}

type recordedRequest struct {
	Method   string
	Path     string
	RawQuery string
	Query    url.Values
	Body     []byte
	Header   http.Header
}

type mockCore struct {
	mu       sync.Mutex
	requests []recordedRequest
	handler  func(rec recordedRequest) (int, string)
	sock     string
}

func (m *mockCore) Requests() []recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

func startMockCore(t *testing.T, handler func(rec recordedRequest) (int, string)) *mockCore {
	t.Helper()
	sock := shortSocketPath(t)
	return startMockCoreAt(t, sock, handler)
}

func startMockCoreAt(t *testing.T, sock string, handler func(rec recordedRequest) (int, string)) *mockCore {
	t.Helper()
	mock := &mockCore{handler: handler, sock: sock}
	httpServer := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
			rec := recordedRequest{
				Method:   r.Method,
				Path:     r.URL.Path,
				RawQuery: r.URL.RawQuery,
				Query:    r.URL.Query(),
				Body:     body,
				Header:   r.Header.Clone(),
			}
			mock.mu.Lock()
			mock.requests = append(mock.requests, rec)
			h := mock.handler
			mock.mu.Unlock()
			if h == nil {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":"mock handler not configured"}`)
				return
			}
			status, respBody := h(rec)
			if status == 0 {
				status = http.StatusOK
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, respBody)
		}),
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sock, err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		t.Fatalf("chmod socket: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = httpServer.Serve(ln)
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
		_ = ln.Close()
		<-done
		_ = os.Remove(sock)
	})
	return mock
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %v: %v", v, err)
	}
	return string(b)
}

func requestLine(t *testing.T, id any, method string, params any) string {
	t.Helper()
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		msg["params"] = params
	}
	return mustJSON(t, msg)
}

func notificationLine(t *testing.T, method string, params any) string {
	t.Helper()
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		msg["params"] = params
	}
	return mustJSON(t, msg)
}

func toolCallLine(t *testing.T, id any, name string, args any) string {
	t.Helper()
	params := map[string]any{"name": name}
	if args != nil {
		params["arguments"] = args
	}
	return requestLine(t, id, "tools/call", params)
}

func joinLines(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

// runMCP drives a Server in-process with a fake core socket and returns the
// parsed response objects (in order).
func runMCP(t *testing.T, sock string, input string) ([]map[string]any, string) {
	t.Helper()
	return runMCPWithTimeout(t, sock, input, 3*time.Second)
}

func runMCPWithTimeout(t *testing.T, sock string, input string, timeout time.Duration) ([]map[string]any, string) {
	t.Helper()
	client := coreclient.New(sock)
	client.Timeout = timeout
	client.SyncTimeout = timeout
	defer client.CloseIdleConnections()

	var out, errBuf bytes.Buffer
	logger := log.New(&errBuf, "", 0)
	server := NewServer(client, strings.NewReader(input), &out, logger, DefaultVersion)
	if err := server.Serve(context.Background()); err != nil {
		t.Fatalf("Serve returned error: %v\nstdout: %s\nstderr: %s", err, out.String(), errBuf.String())
	}
	return parseResponseLines(t, out.String()), errBuf.String()
}

// runMCPRaw is like runMCP but does not fail when Serve returns an error.
func runMCPRaw(t *testing.T, sock string, input string) (string, error) {
	t.Helper()
	client := coreclient.New(sock)
	client.Timeout = time.Second
	client.SyncTimeout = time.Second
	defer client.CloseIdleConnections()

	var out, errBuf bytes.Buffer
	logger := log.New(&errBuf, "", 0)
	server := NewServer(client, strings.NewReader(input), &out, logger, DefaultVersion)
	err := server.Serve(context.Background())
	return out.String(), err
}

func parseResponseLines(t *testing.T, raw string) []map[string]any {
	t.Helper()
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(trimmed, "\n")
	responses := make([]map[string]any, 0, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			t.Fatalf("response line %d is empty; stdout=%q", i, raw)
		}
		var obj map[string]any
		decoder := json.NewDecoder(strings.NewReader(line))
		if err := decoder.Decode(&obj); err != nil {
			t.Fatalf("response line %d is not valid JSON: %q: %v", i, line, err)
		}
		// Ensure there is no trailing garbage on the line.
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			t.Fatalf("response line %d contains multiple JSON values: %q", i, line)
		}
		if obj["jsonrpc"] != "2.0" {
			t.Fatalf("response line %d has jsonrpc=%v, want 2.0", i, obj["jsonrpc"])
		}
		responses = append(responses, obj)
	}
	return responses
}

type toolCallView struct {
	Text       string
	Structured map[string]any
	IsError    bool
	RawResult  map[string]any
}

func expectToolResult(t *testing.T, resp map[string]any) toolCallView {
	t.Helper()
	if errObj, hasErr := resp["error"]; hasErr {
		t.Fatalf("expected tool call result, got JSON-RPC error: %v", errObj)
	}
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response missing result object: %v", resp)
	}
	content, ok := res["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("result missing content array: %v", res)
	}
	first, ok := content[0].(map[string]any)
	if !ok || first["type"] != "text" {
		t.Fatalf("first content block is not text: %v", content[0])
	}
	text, _ := first["text"].(string)
	structured, _ := res["structuredContent"].(map[string]any)
	isError, _ := res["isError"].(bool)
	return toolCallView{
		Text:       text,
		Structured: structured,
		IsError:    isError,
		RawResult:  res,
	}
}

func expectRPCError(t *testing.T, resp map[string]any, wantID any) (int, string) {
	t.Helper()
	errObj, ok := resp["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected JSON-RPC error, got: %v", resp)
	}
	codeFloat, ok := errObj["code"].(float64)
	if !ok {
		t.Fatalf("error code missing/non-numeric: %v", errObj)
	}
	msg, _ := errObj["message"].(string)
	if msg == "" {
		t.Fatalf("error message empty: %v", errObj)
	}
	if _, hasResult := resp["result"]; hasResult {
		t.Fatalf("error response must not contain result: %v", resp)
	}
	gotID, hasID := resp["id"]
	if !hasID {
		t.Fatalf("error response missing id member: %v", resp)
	}
	if wantID == nil {
		if gotID != nil {
			t.Fatalf("id = %v, want null", gotID)
		}
	} else if fmt.Sprint(gotID) != fmt.Sprint(wantID) {
		t.Fatalf("id = %v, want %v", gotID, wantID)
	}
	return int(codeFloat), msg
}

func decodeTextJSON(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("content text is not valid JSON: %v\ntext: %s", err, text)
	}
	return value
}
