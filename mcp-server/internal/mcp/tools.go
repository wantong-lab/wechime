package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"wx-todo-studio/mcp-server/internal/redact"
)

var (
	taskIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	taskStatusRegexp = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)

	syncModeIncremental = "incremental"
	syncModeRescan      = "rescan"

	minLookbackHours int64 = 1
	maxLookbackHours int64 = 8760
)

// contentBlock is an MCP text content block.
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// callResult is the MCP tools/call result payload.
type callResult struct {
	Content           []contentBlock `json:"content"`
	StructuredContent any            `json:"structuredContent,omitempty"`
	IsError           bool           `json:"isError,omitempty"`
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "todo_list",
			"description": "List local todo tasks with optional filters. Read-only: does not modify WeChat or task data.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{
						"type":        "string",
						"description": "Filter by task status (for example pending or done).",
					},
					"priority": map[string]any{
						"type":        "string",
						"description": "Filter by task priority (for example low, medium, high, urgent).",
					},
					"platform": map[string]any{
						"type":        "string",
						"description": "Filter by task platform/source (for example wechat or manual).",
					},
					"q": map[string]any{
						"type":        "string",
						"description": "Case-insensitive keyword search over task title and detail.",
					},
				},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "List todos",
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "todo_add",
			"description": "Create a manual todo task in the local app database.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{
						"type":        "string",
						"description": "Short task title (required, non-empty).",
						"minLength":   1,
						"maxLength":   1000,
					},
					"detail": map[string]any{
						"type":        "string",
						"description": "Optional longer task detail or notes.",
						"maxLength":   20000,
					},
					"priority": map[string]any{
						"type":        "string",
						"description": "Optional priority label (for example low, medium, high, urgent).",
						"maxLength":   64,
					},
					"deadline_raw": map[string]any{
						"type":        "string",
						"description": "Optional raw deadline expression (for example 明天 18:00 or 2026-12-31).",
						"maxLength":   256,
					},
				},
				"required":             []string{"title"},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Add todo",
				"readOnlyHint":    false,
				"destructiveHint": false,
				"idempotentHint":  false,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "todo_complete",
			"description": "Mark a task done or reopen it by setting its status (default: done).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Task ID (ULID) to update.",
						"minLength":   1,
						"maxLength":   128,
					},
					"status": map[string]any{
						"type":        "string",
						"description": "Target status, for example done (complete) or pending (reopen). Defaults to done.",
						"default":     "done",
						"maxLength":   32,
					},
				},
				"required":             []string{"id"},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Complete todo",
				"readOnlyHint":    false,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "todo_sync_now",
			"description": "Trigger a local WeChat read-only message scan and todo extraction now. Starts an asynchronous sync run and returns its run ID/status.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode": map[string]any{
						"type":        "string",
						"enum":        []string{syncModeIncremental, syncModeRescan},
						"default":     syncModeIncremental,
						"description": "incremental scans since per-session watermarks; rescan re-scans a lookback window.",
					},
					"lookback_hours": map[string]any{
						"type":        "integer",
						"minimum":     minLookbackHours,
						"maximum":     maxLookbackHours,
						"description": "Optional lookback window in hours (mostly used with rescan mode).",
					},
				},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Sync WeChat now",
				"readOnlyHint":    false,
				"destructiveHint": false,
				"idempotentHint":  false,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "wechat_status",
			"description": "Return masked local WeChat database readiness: key counts, masked key previews, decrypted database count, account ID, and last sync summary. Never returns raw keys.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "WeChat status",
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "core_health",
			"description": "Check that the local core-daemon is online over its 0600 Unix domain socket and return its version/health payload.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Core health",
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "todo_context",
			"description": "Fetch surrounding WeChat messages (context backtrace) for a WeChat-derived task directly from the local read-only decrypted database copies. Read-only; secrets are scrubbed before returning.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Task ID (ULID) to fetch surrounding chat context for.",
						"minLength":   1,
						"maxLength":   128,
					},
					"before": map[string]any{
						"type":        "integer",
						"description": "Number of messages to include before the task anchor (0..20).",
						"minimum":     0,
						"maximum":     20,
						"default":     5,
					},
					"after": map[string]any{
						"type":        "integer",
						"description": "Number of messages to include after the task anchor (0..20).",
						"minimum":     0,
						"maximum":     20,
						"default":     3,
					},
				},
				"required":             []string{"id"},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Task chat context",
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "todo_digest",
			"description": "Generate a categorized Markdown digest of today's, overdue and upcoming tasks from the local app database. Read-only; secrets are scrubbed before returning.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Todo digest",
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
	}
}

func (s *Server) handleToolsCall(ctx context.Context, id json.RawMessage, params json.RawMessage) *Response {
	trimmed := bytes.TrimSpace(params)
	if len(trimmed) == 0 || isJSONNull(trimmed) {
		return errorResponse(id, codeInvalidParams, "Invalid params: tools/call requires a params object", nil)
	}
	if trimmed[0] != '{' {
		return errorResponse(id, codeInvalidParams, "Invalid params: tools/call params must be an object", nil)
	}
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(trimmed, &call); err != nil {
		return errorResponse(id, codeInvalidParams, "Invalid params: tools/call params are malformed", nil)
	}
	if strings.TrimSpace(call.Name) == "" {
		return errorResponse(id, codeInvalidParams, `Invalid params: missing tool "name"`, nil)
	}
	result, rpcErr := s.callTool(ctx, call.Name, call.Arguments)
	if rpcErr != nil {
		return errorResponse(id, rpcErr.Code, rpcErr.Message, rpcErr.Data)
	}
	return resultResponse(id, result)
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (any, *RPCError) {
	switch name {
	case "todo_list":
		return s.toolTodoList(ctx, rawArgs)
	case "todo_add":
		return s.toolTodoAdd(ctx, rawArgs)
	case "todo_complete":
		return s.toolTodoComplete(ctx, rawArgs)
	case "todo_sync_now":
		return s.toolTodoSyncNow(ctx, rawArgs)
	case "wechat_status":
		return s.toolWechatStatus(ctx, rawArgs)
	case "core_health":
		return s.toolCoreHealth(ctx, rawArgs)
	case "todo_context":
		return s.toolTodoContext(ctx, rawArgs)
	case "todo_digest":
		return s.toolTodoDigest(ctx, rawArgs)
	default:
		return nil, invalidParams(fmt.Sprintf("Unknown tool: %s", name))
	}
}

func (s *Server) toolTodoList(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "status", "priority", "platform", "q")
	if rpcErr != nil {
		return nil, rpcErr
	}
	query := url.Values{}
	filters := []struct {
		name     string
		maxRunes int
	}{
		{"status", 128},
		{"priority", 128},
		{"platform", 128},
		{"q", 2000},
	}
	for _, filter := range filters {
		value, present, err := argString(args, filter.name, false, filter.maxRunes)
		if err != nil {
			return nil, err
		}
		if present && value != "" {
			query.Set(filter.name, value)
		}
	}
	raw, err := s.core.DoJSON(ctx, http.MethodGet, "/v1/tasks", query, nil, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolTodoAdd(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "title", "detail", "priority", "deadline_raw")
	if rpcErr != nil {
		return nil, rpcErr
	}
	title, _, rpcErr := argString(args, "title", true, 1000)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if strings.TrimSpace(title) == "" {
		return nil, invalidParams(`argument "title" must not be empty`)
	}

	body := map[string]any{"title": title}
	detail, present, rpcErr := argString(args, "detail", false, 20000)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present && detail != "" {
		body["detail"] = detail
	}
	priority, present, rpcErr := argString(args, "priority", false, 64)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present && priority != "" {
		body["priority"] = priority
	}
	deadlineRaw, present, rpcErr := argString(args, "deadline_raw", false, 256)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present && deadlineRaw != "" {
		body["deadline_raw"] = deadlineRaw
	}

	raw, err := s.core.DoJSON(ctx, http.MethodPost, "/v1/tasks", nil, body, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolTodoComplete(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "id", "status")
	if rpcErr != nil {
		return nil, rpcErr
	}
	id, _, rpcErr := argString(args, "id", true, 128)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if !taskIDPattern.MatchString(id) {
		return nil, invalidParams(`argument "id" must be 1-128 characters of [A-Za-z0-9._-] starting with an alphanumeric character`)
	}

	status, present, rpcErr := argString(args, "status", false, 32)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if !present {
		status = "done"
	} else {
		status = strings.TrimSpace(status)
	}
	if !taskStatusRegexp.MatchString(status) {
		return nil, invalidParams(`argument "status" must match [A-Za-z][A-Za-z0-9_-]{0,31}`)
	}

	path := "/v1/tasks/" + url.PathEscape(id)
	raw, err := s.core.DoJSON(ctx, http.MethodPatch, path, nil, map[string]any{"status": status}, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolTodoSyncNow(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "mode", "lookback_hours")
	if rpcErr != nil {
		return nil, rpcErr
	}
	mode, present, rpcErr := argString(args, "mode", false, 32)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if !present {
		mode = syncModeIncremental
	} else {
		mode = strings.TrimSpace(mode)
	}
	if mode != syncModeIncremental && mode != syncModeRescan {
		return nil, invalidParams(`argument "mode" must be "incremental" or "rescan"`)
	}

	body := map[string]any{"mode": mode}
	lookback, rpcErr := argInt(args, "lookback_hours", false, minLookbackHours, maxLookbackHours)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if lookback != nil {
		body["lookback_hours"] = *lookback
	}

	timeout := s.core.SyncTimeout
	if timeout <= 0 {
		timeout = time.Minute
	}
	raw, err := s.core.DoJSON(ctx, http.MethodPost, "/v1/sync", nil, body, timeout)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolWechatStatus(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	if _, rpcErr := decodeArgs(rawArgs); rpcErr != nil {
		return nil, rpcErr
	}
	raw, err := s.core.DoJSON(ctx, http.MethodGet, "/v1/wechat/status", nil, nil, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	parsed, decErr := decodeJSONValue(raw)
	if decErr != nil {
		return s.toolError(fmt.Errorf("core-daemon returned an unexpected status payload")), nil
	}
	return toolSuccessValue(redact.WechatStatus(parsed)), nil
}

func (s *Server) toolCoreHealth(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	if _, rpcErr := decodeArgs(rawArgs); rpcErr != nil {
		return nil, rpcErr
	}
	raw, err := s.core.DoJSON(ctx, http.MethodGet, "/v1/health", nil, nil, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolTodoContext(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "id", "before", "after")
	if rpcErr != nil {
		return nil, rpcErr
	}
	id, _, rpcErr := argString(args, "id", true, 128)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if !taskIDPattern.MatchString(id) {
		return nil, invalidParams(`argument "id" must be 1-128 characters of [A-Za-z0-9._-] starting with an alphanumeric character`)
	}
	before, rpcErr := argInt(args, "before", false, 0, 20)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if before == nil {
		v := int64(5)
		before = &v
	}
	after, rpcErr := argInt(args, "after", false, 0, 20)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if after == nil {
		v := int64(3)
		after = &v
	}

	query := url.Values{}
	query.Set("before", strconv.FormatInt(*before, 10))
	query.Set("after", strconv.FormatInt(*after, 10))
	path := "/v1/tasks/" + url.PathEscape(id) + "/context"
	raw, err := s.core.DoJSON(ctx, http.MethodGet, path, query, nil, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolTodoDigest(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	if _, rpcErr := decodeArgs(rawArgs); rpcErr != nil {
		return nil, rpcErr
	}
	digest, err := s.core.GetDigest(ctx)
	if err != nil {
		return s.toolError(err), nil
	}
	encoded, merr := json.Marshal(digest)
	if merr != nil {
		return s.toolError(fmt.Errorf("encode digest payload failed")), nil
	}
	return toolSuccessJSON(json.RawMessage(encoded)), nil
}

// ---- argument parsing helpers ----

func decodeArgs(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, *RPCError) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || isJSONNull(trimmed) {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, invalidParams("arguments must be a JSON object")
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &args); err != nil {
		return nil, invalidParams("arguments must be a JSON object")
	}
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	allowSet := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		allowSet[name] = struct{}{}
	}
	for name := range args {
		if _, ok := allowSet[name]; !ok {
			return nil, invalidParams(fmt.Sprintf("unknown argument %q", name))
		}
	}
	return args, nil
}

func argString(args map[string]json.RawMessage, name string, required bool, maxRunes int) (string, bool, *RPCError) {
	raw, ok := args[name]
	if !ok {
		if required {
			return "", false, invalidParams(fmt.Sprintf("missing required argument %q", name))
		}
		return "", false, nil
	}
	if isJSONNull(raw) {
		if required {
			return "", false, invalidParams(fmt.Sprintf("argument %q is required and must be a string", name))
		}
		return "", false, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false, invalidParams(fmt.Sprintf("argument %q must be a string", name))
	}
	if maxRunes > 0 && utf8.RuneCountInString(value) > maxRunes {
		return "", false, invalidParams(fmt.Sprintf("argument %q exceeds maximum length of %d characters", name, maxRunes))
	}
	return value, true, nil
}

func argInt(args map[string]json.RawMessage, name string, required bool, min, max int64) (*int64, *RPCError) {
	raw, ok := args[name]
	if !ok {
		if required {
			return nil, invalidParams(fmt.Sprintf("missing required argument %q", name))
		}
		return nil, nil
	}
	if isJSONNull(raw) {
		if required {
			return nil, invalidParams(fmt.Sprintf("argument %q is required and must be an integer", name))
		}
		return nil, nil
	}
	trimmed := bytes.TrimSpace(raw)
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, invalidParams(fmt.Sprintf("argument %q must be an integer", name))
	}
	num, ok := value.(json.Number)
	if !ok {
		return nil, invalidParams(fmt.Sprintf("argument %q must be an integer", name))
	}
	text := num.String()
	if strings.ContainsAny(text, ".eE") {
		return nil, invalidParams(fmt.Sprintf("argument %q must be an integer", name))
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return nil, invalidParams(fmt.Sprintf("argument %q must be an integer", name))
	}
	if parsed < min || parsed > max {
		return nil, invalidParams(fmt.Sprintf("argument %q must be between %d and %d", name, min, max))
	}
	return &parsed, nil
}

// ---- result helpers ----

func decodeJSONValue(raw json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

func toolSuccessJSON(raw json.RawMessage) callResult {
	value, err := decodeJSONValue(raw)
	if err != nil {
		return toolSuccessText(string(raw))
	}
	// Defense in depth: every successful tool payload is deep-sanitized before
	// it reaches an MCP client, even though core-daemon already masks secrets.
	return toolSuccessValue(redact.Sanitize(value))
}

func toolSuccessText(text string) callResult {
	return callResult{
		Content: []contentBlock{{Type: "text", Text: redact.Scrub(text)}},
	}
}

func toolSuccessValue(value any) callResult {
	result := callResult{
		Content: []contentBlock{{Type: "text", Text: prettyJSON(value)}},
	}
	if obj, ok := value.(map[string]any); ok {
		result.StructuredContent = obj
	}
	return result
}

func (s *Server) toolError(err error) callResult {
	message := "core-daemon request failed"
	if err != nil {
		if text := strings.TrimSpace(err.Error()); text != "" {
			message = text
		}
	}
	message = redact.Scrub(message)
	return callResult{
		Content:           []contentBlock{{Type: "text", Text: "Error: " + message}},
		StructuredContent: map[string]any{"error": message},
		IsError:           true,
	}
}

func prettyJSON(value any) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return fmt.Sprintf("%v", value)
	}
	return strings.TrimRight(buf.String(), "\n")
}
