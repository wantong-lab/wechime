package mcp

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func moduleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func buildTestBinary(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "wx-todo-mcp")
	build := exec.Command("go", "build", "-o", binPath, "./cmd/wx-todo-mcp")
	build.Dir = moduleRoot(t)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, output)
	}
	return binPath
}

func cleanEnv(overrides map[string]string) []string {
	skip := map[string]bool{
		"WX_TODO_HOME":   true,
		"WX_TODO_SOCKET": true,
	}
	for key := range overrides {
		skip[key] = true
	}
	var env []string
	for _, entry := range os.Environ() {
		key := entry
		if idx := strings.IndexByte(entry, '='); idx >= 0 {
			key = entry[:idx]
		}
		if skip[key] {
			continue
		}
		env = append(env, entry)
	}
	for key, value := range overrides {
		env = append(env, key+"="+value)
	}
	return env
}

func TestMainBinaryStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping binary build test in -short mode")
	}
	binPath := buildTestBinary(t)

	t.Run("version flag", func(t *testing.T) {
		cmd := exec.Command(binPath, "--version")
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("--version failed: %v", err)
		}
		if !strings.Contains(string(output), "wx-todo-mcp") || !strings.Contains(string(output), DefaultVersion) {
			t.Fatalf("unexpected version output: %q", output)
		}
	})

	t.Run("stdio handshake and tools", func(t *testing.T) {
		home := shortTempDir(t, "wxbin-")
		sock := filepath.Join(home, "core.sock")
		mock := startMockCoreAt(t, sock, allToolsHandler)

		input := joinLines(
			requestLine(t, 1, "initialize", map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{},
				"clientInfo":      map[string]any{"name": "e2e-test", "version": "1.0"},
			}),
			notificationLine(t, "notifications/initialized", nil),
			requestLine(t, 2, "tools/list", nil),
			toolCallLine(t, 3, "core_health", nil),
			toolCallLine(t, 4, "todo_add", map[string]any{"title": "binary test"}),
			toolCallLine(t, 5, "todo_list", map[string]any{"q": "binary"}),
			toolCallLine(t, 6, "wechat_status", nil),
			toolCallLine(t, 7, "todo_context", map[string]any{"id": "01BINARYCTX"}),
			toolCallLine(t, 8, "todo_digest", nil),
		)

		cmd := exec.Command(binPath)
		cmd.Env = cleanEnv(map[string]string{"WX_TODO_HOME": home})
		cmd.Stdin = strings.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		if err != nil {
			t.Fatalf("binary failed: %v\nstderr: %s", err, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr: %s", stderr.String())
		}
		responses := parseResponseLines(t, string(stdout))
		if len(responses) != 8 {
			t.Fatalf("got %d responses, want 8:\n%s", len(responses), stdout)
		}
		for i, wantID := range []float64{1, 2, 3, 4, 5, 6, 7, 8} {
			if responses[i]["id"] != wantID {
				t.Fatalf("response %d id = %v, want %v", i, responses[i]["id"], wantID)
			}
		}
		initResult := responses[0]["result"].(map[string]any)
		if initResult["protocolVersion"] != "2025-06-18" {
			t.Fatalf("protocolVersion = %v", initResult["protocolVersion"])
		}
		toolsList := responses[1]["result"].(map[string]any)["tools"].([]any)
		if len(toolsList) != 11 {
			t.Fatalf("tools/list returned %d tools, want 11", len(toolsList))
		}
		health := expectToolResult(t, responses[2])
		if health.IsError || health.Structured["status"] != "ok" {
			t.Fatalf("core_health failed: %+v", health)
		}
		add := expectToolResult(t, responses[3])
		if add.IsError || add.Structured["task"].(map[string]any)["id"] != "01NEWTASK" {
			t.Fatalf("todo_add failed: %+v", add)
		}
		list := expectToolResult(t, responses[4])
		if list.IsError || list.Structured["seen"].(map[string]any)["q"] != "binary" {
			t.Fatalf("todo_list failed: %+v", list)
		}
		status := expectToolResult(t, responses[5])
		if status.IsError || status.Structured["ready"] != true {
			t.Fatalf("wechat_status failed: %+v", status)
		}
		ctxView := expectToolResult(t, responses[6])
		if ctxView.IsError || ctxView.Structured["task_id"] != "01BINARYCTX" || ctxView.Structured["available"] != true {
			t.Fatalf("todo_context failed: %+v", ctxView)
		}
		digestView := expectToolResult(t, responses[7])
		if digestView.IsError || digestView.Structured["ok"] != true {
			t.Fatalf("todo_digest failed: %+v", digestView)
		}
		if md, _ := digestView.Structured["markdown"].(string); !strings.Contains(md, "待办摘要") {
			t.Fatalf("todo_digest markdown missing: %+v", digestView.Structured)
		}
		reqs := mock.Requests()
		if len(reqs) != 6 {
			t.Fatalf("got %d core requests, want 6", len(reqs))
		}
	})

	t.Run("offline daemon", func(t *testing.T) {
		emptyHome := shortTempDir(t, "wxoff-")
		input := joinLines(
			requestLine(t, 1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}),
			toolCallLine(t, 2, "core_health", nil),
		)
		cmd := exec.Command(binPath)
		cmd.Env = cleanEnv(map[string]string{"WX_TODO_HOME": emptyHome})
		cmd.Stdin = strings.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		start := time.Now()
		stdout, err := cmd.Output()
		if err != nil {
			t.Fatalf("binary failed in offline mode: %v\nstderr: %s", err, stderr.String())
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("offline invocation took too long: %s", elapsed)
		}
		responses := parseResponseLines(t, string(stdout))
		if len(responses) != 2 {
			t.Fatalf("got %d responses, want 2", len(responses))
		}
		view := expectToolResult(t, responses[1])
		if !view.IsError || !strings.Contains(view.Text, "offline") {
			t.Fatalf("offline call did not return clear error: %+v", view)
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr: %s", stderr.String())
		}
	})

	t.Run("socket flag override", func(t *testing.T) {
		mock := startMockCore(t, allToolsHandler)
		emptyHome := shortTempDir(t, "wxflg-")
		cmd := exec.Command(binPath, "--socket", mock.sock)
		cmd.Env = cleanEnv(map[string]string{"WX_TODO_HOME": emptyHome})
		cmd.Stdin = strings.NewReader(
			requestLine(t, 1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}) + "\n" +
				toolCallLine(t, 2, "core_health", nil) + "\n",
		)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		if err != nil {
			t.Fatalf("binary failed with --socket: %v\nstderr: %s", err, stderr.String())
		}
		responses := parseResponseLines(t, string(stdout))
		if len(responses) != 2 {
			t.Fatalf("got %d responses, want 2", len(responses))
		}
		view := expectToolResult(t, responses[1])
		if view.IsError || view.Structured["status"] != "ok" {
			t.Fatalf("--socket override failed: %+v", view)
		}
		if len(mock.Requests()) != 1 {
			t.Fatalf("expected 1 request through --socket override, got %d", len(mock.Requests()))
		}
	})

	t.Run("empty stdin exits cleanly", func(t *testing.T) {
		cmd := exec.Command(binPath)
		cmd.Env = cleanEnv(map[string]string{"WX_TODO_HOME": shortTempDir(t, "wxeof-")})
		cmd.Stdin = strings.NewReader("")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("empty stdin should exit 0: %v\n%s", err, output)
		}
	})

	t.Run("invalid flag exits nonzero", func(t *testing.T) {
		cmd := exec.Command(binPath, "--definitely-not-a-flag")
		cmd.Env = cleanEnv(map[string]string{"WX_TODO_HOME": shortTempDir(t, "wxbad-")})
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			t.Fatal("expected nonzero exit for invalid flag")
		}
		if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 2 {
			t.Fatalf("exit error = %v, want code 2", err)
		}
	})
}
