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

const (
	todoTitleMaxRunes = 120
	todoTitleMaxBytes = 500
	todoListLimitMax  = 1000
	maxListOffset     = int64(9007199254740991)
)

var (
	taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

	syncModeIncremental = "incremental"
	syncModeRescan      = "rescan"

	minLookbackHours int64 = 0
	maxLookbackHours int64 = 720

	todoListStatuses  = []string{"all", "todo", "done"}
	todoDoneStatuses  = []string{"todo", "done"}
	todoListSources   = []string{"wechat", "manual"}
	todoListSortModes = []string{"smart", "lead_time", "deadline", "priority", "created", "updated", "title"}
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
			"description": "List local todo tasks with optional filters, sorting and pagination. Read-only: does not modify WeChat or task data.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{
						"type":        "string",
						"enum":        todoListStatuses,
						"default":     "all",
						"description": "Filter by task status: todo, done, or all (default).",
					},
					"priority": map[string]any{
						"type":        "string",
						"description": "Filter by task priority (normal, high, or low).",
					},
					"platform": map[string]any{
						"type":        "string",
						"description": "Filter by task platform (Core stores WeChat-extracted tasks with platform macos).",
					},
					"source_type": map[string]any{
						"type":        "string",
						"enum":        todoListSources,
						"description": "Filter by task source type: wechat or manual.",
					},
					"q": map[string]any{
						"type":        "string",
						"description": "Case-insensitive keyword search over task title and detail.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     todoListLimitMax,
						"default":     200,
						"description": "Maximum number of tasks to return (1..1000, default 200).",
					},
					"offset": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"description": "Number of tasks to skip for pagination (default 0).",
					},
					"sort": map[string]any{
						"type":        "string",
						"enum":        todoListSortModes,
						"default":     "smart",
						"description": "Sort order: smart (default, lead-time urgency), lead_time, deadline, priority, created, updated, or title.",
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
						"description": "Short task title (required, non-empty; at most 120 characters and 500 UTF-8 bytes).",
						"minLength":   1,
						"maxLength":   todoTitleMaxRunes,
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
						"enum":        todoDoneStatuses,
						"description": "Target status: done (complete) or todo (reopen). Defaults to done.",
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
						"description": "Optional lookback window in hours (0..720; mostly used with rescan mode).",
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
		{
			"name":        "chat_search",
			"description": "Search local read-only WeChat chat messages by keyword, talker, sender or time range. Recommended 2-step workflow: first call chat_search to locate matching messages (note the returned talker and seq/time), then call chat_history with that talker and anchor_seq to read surrounding context. Read-only: never sends messages or modifies WeChat; secrets are scrubbed before returning.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"q": map[string]any{
						"type":        "string",
						"description": "Case-insensitive keyword to search in message content, quotes, cards and attachment names (max 128 characters).",
						"maxLength":   128,
					},
					"talker": map[string]any{
						"type":        "string",
						"description": "Optional comma-separated list of up to 5 talker wxids or display/group names to restrict the search.",
						"maxLength":   512,
					},
					"sender": map[string]any{
						"type":        "string",
						"description": "Optional sender filter: raw wxid or resolved display name.",
						"maxLength":   256,
					},
					"start": map[string]any{
						"type":        "string",
						"description": "Optional range start: unix seconds, YYYY-MM-DD, YYYY-MM-DD/HH:MM, or RFC3339.",
						"maxLength":   64,
					},
					"end": map[string]any{
						"type":        "string",
						"description": "Optional range end: unix seconds, YYYY-MM-DD, YYYY-MM-DD/HH:MM, or RFC3339 (date-only includes 23:59:59 local time).",
						"maxLength":   64,
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum number of newest matching messages to return (1..100).",
						"minimum":     1,
						"maximum":     100,
						"default":     30,
					},
				},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Search chat messages",
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "chat_history",
			"description": "Read chronological chat history for one WeChat conversation from the local read-only decrypted database copies. Use this after chat_search to inspect context around a matched message: pass talker plus anchor_seq with before/after, or pass start/end with limit for a time window. Read-only; secrets are scrubbed before returning.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"talker": map[string]any{
						"type":        "string",
						"description": "Conversation wxid or display/group name (required).",
						"minLength":   1,
						"maxLength":   256,
					},
					"anchor_seq": map[string]any{
						"type":        "integer",
						"description": "Optional anchor message sort_seq around which to read context (typically a seq returned by chat_search).",
						"minimum":     0,
						"maximum":     9007199254740991,
					},
					"before": map[string]any{
						"type":        "integer",
						"description": "Messages included before the anchor (0..30, default 8).",
						"minimum":     0,
						"maximum":     30,
						"default":     8,
					},
					"after": map[string]any{
						"type":        "integer",
						"description": "Messages included after the anchor (0..30, default 8).",
						"minimum":     0,
						"maximum":     30,
						"default":     8,
					},
					"start": map[string]any{
						"type":        "string",
						"description": "Optional range start: unix seconds, YYYY-MM-DD, YYYY-MM-DD/HH:MM, or RFC3339.",
						"maxLength":   64,
					},
					"end": map[string]any{
						"type":        "string",
						"description": "Optional range end: unix seconds, YYYY-MM-DD, YYYY-MM-DD/HH:MM, or RFC3339.",
						"maxLength":   64,
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum messages for time-window history (1..100, default 40).",
						"minimum":     1,
						"maximum":     100,
						"default":     40,
					},
				},
				"required":             []string{"talker"},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Chat history",
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		},
		{
			"name":        "contact_query",
			"description": "Query local WeChat contacts and groups by name/remark, optionally resolving group members (contact remark > chat_room ext_buffer display name > nickname > stranger > raw wxid). Read-only; secrets are scrubbed before returning.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"q": map[string]any{
						"type":        "string",
						"description": "Optional case-insensitive keyword matched against wxid, display name, remark and nickname.",
						"maxLength":   256,
					},
					"type": map[string]any{
						"type":        "string",
						"enum":        []string{"all", "contact", "group"},
						"default":     "all",
						"description": "Filter contacts, groups or both.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum contacts to return (1..100, default 30).",
						"minimum":     1,
						"maximum":     100,
						"default":     30,
					},
					"include_members": map[string]any{
						"type":        "boolean",
						"description": "When true, include resolved members for group entries.",
						"default":     false,
					},
				},
				"additionalProperties": false,
			},
			"annotations": map[string]any{
				"title":           "Query contacts",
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
	case "chat_search":
		return s.toolChatSearch(ctx, rawArgs)
	case "chat_history":
		return s.toolChatHistory(ctx, rawArgs)
	case "contact_query":
		return s.toolContactQuery(ctx, rawArgs)
	default:
		return nil, invalidParams(fmt.Sprintf("Unknown tool: %s", name))
	}
}

func (s *Server) toolTodoList(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "status", "priority", "platform", "source_type", "q", "limit", "offset", "sort")
	if rpcErr != nil {
		return nil, rpcErr
	}
	query := url.Values{}

	status, present, rpcErr := argString(args, "status", false, 32)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present {
		status = strings.ToLower(strings.TrimSpace(status))
		if status != "" {
			if !containsString(todoListStatuses, status) {
				return nil, invalidParams(`argument "status" must be "all", "todo" or "done"`)
			}
			if status != "all" {
				query.Set("status", status)
			}
		}
	}

	sourceType, present, rpcErr := argString(args, "source_type", false, 32)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present {
		sourceType = strings.ToLower(strings.TrimSpace(sourceType))
		if sourceType != "" {
			if !containsString(todoListSources, sourceType) {
				return nil, invalidParams(`argument "source_type" must be "wechat" or "manual"`)
			}
			query.Set("source_type", sourceType)
		}
	}

	filters := []struct {
		name     string
		maxRunes int
	}{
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

	limit, rpcErr := argInt(args, "limit", false, 1, todoListLimitMax)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if limit != nil {
		query.Set("limit", strconv.FormatInt(*limit, 10))
	}

	offset, rpcErr := argInt(args, "offset", false, 0, maxListOffset)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if offset != nil {
		query.Set("offset", strconv.FormatInt(*offset, 10))
	}

	sortMode, present, rpcErr := argString(args, "sort", false, 32)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present {
		sortMode = strings.ToLower(strings.TrimSpace(sortMode))
		if sortMode != "" {
			if !containsString(todoListSortModes, sortMode) {
				return nil, invalidParams(`argument "sort" must be one of "smart", "lead_time", "deadline", "priority", "created", "updated" or "title"`)
			}
			query.Set("sort", sortMode)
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
	title, _, rpcErr := argString(args, "title", true, 0)
	if rpcErr != nil {
		return nil, rpcErr
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, invalidParams(`argument "title" must not be empty`)
	}
	if utf8.RuneCountInString(title) > todoTitleMaxRunes {
		return nil, invalidParams(fmt.Sprintf(`argument "title" exceeds maximum length of %d characters`, todoTitleMaxRunes))
	}
	if len(title) > todoTitleMaxBytes {
		return nil, invalidParams(fmt.Sprintf(`argument "title" exceeds maximum length of %d bytes`, todoTitleMaxBytes))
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
		status = strings.ToLower(strings.TrimSpace(status))
		if !containsString(todoDoneStatuses, status) {
			return nil, invalidParams(`argument "status" must be "todo" or "done"`)
		}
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

// toolCoreHealth returns the core-daemon /v1/health payload verbatim except
// for the defense-in-depth redact.Sanitize pass in toolSuccessJSON, so v1.8
// coverage fields (last_run_sessions_deferred, deferred_sessions) pass through
// alongside the daemon version/status fields.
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

func (s *Server) toolChatSearch(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "q", "talker", "sender", "start", "end", "limit")
	if rpcErr != nil {
		return nil, rpcErr
	}
	query := url.Values{}
	for _, spec := range []struct {
		name     string
		maxRunes int
	}{
		{"q", 128},
		{"talker", 512},
		{"sender", 256},
		{"start", 64},
		{"end", 64},
	} {
		value, present, err := argString(args, spec.name, false, spec.maxRunes)
		if err != nil {
			return nil, err
		}
		if present && strings.TrimSpace(value) != "" {
			query.Set(spec.name, value)
		}
	}
	limit, rpcErr := argInt(args, "limit", false, 1, 100)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if limit != nil {
		query.Set("limit", strconv.FormatInt(*limit, 10))
	}
	raw, err := s.core.DoJSON(ctx, http.MethodGet, "/v1/chat/search", query, nil, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolChatHistory(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "talker", "anchor_seq", "before", "after", "start", "end", "limit")
	if rpcErr != nil {
		return nil, rpcErr
	}
	talker, _, rpcErr := argString(args, "talker", true, 256)
	if rpcErr != nil {
		return nil, rpcErr
	}
	talker = strings.TrimSpace(talker)
	if talker == "" {
		return nil, invalidParams(`argument "talker" must not be empty`)
	}
	query := url.Values{}
	query.Set("talker", talker)
	anchor, rpcErr := argInt(args, "anchor_seq", false, 0, 9007199254740991)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if anchor != nil {
		query.Set("anchor_seq", strconv.FormatInt(*anchor, 10))
	}
	for _, spec := range []struct {
		name     string
		maxRunes int
	}{
		{"start", 64},
		{"end", 64},
	} {
		value, present, err := argString(args, spec.name, false, spec.maxRunes)
		if err != nil {
			return nil, err
		}
		if present && strings.TrimSpace(value) != "" {
			query.Set(spec.name, value)
		}
	}
	for _, name := range []string{"before", "after"} {
		value, rpcErr := argInt(args, name, false, 0, 30)
		if rpcErr != nil {
			return nil, rpcErr
		}
		if value != nil {
			query.Set(name, strconv.FormatInt(*value, 10))
		}
	}
	limit, rpcErr := argInt(args, "limit", false, 1, 100)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if limit != nil {
		query.Set("limit", strconv.FormatInt(*limit, 10))
	}
	raw, err := s.core.DoJSON(ctx, http.MethodGet, "/v1/chat/history", query, nil, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func (s *Server) toolContactQuery(ctx context.Context, rawArgs json.RawMessage) (any, *RPCError) {
	args, rpcErr := decodeArgs(rawArgs, "q", "type", "limit", "include_members")
	if rpcErr != nil {
		return nil, rpcErr
	}
	query := url.Values{}
	q, present, rpcErr := argString(args, "q", false, 256)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present && strings.TrimSpace(q) != "" {
		query.Set("q", q)
	}
	kind, present, rpcErr := argString(args, "type", false, 16)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if present {
		kind = strings.ToLower(strings.TrimSpace(kind))
		switch kind {
		case "all", "contact", "group":
			query.Set("type", kind)
		default:
			return nil, invalidParams(`argument "type" must be "all", "contact" or "group"`)
		}
	}
	limit, rpcErr := argInt(args, "limit", false, 1, 100)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if limit != nil {
		query.Set("limit", strconv.FormatInt(*limit, 10))
	}
	includeMembers, rpcErr := argBool(args, "include_members", false)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if includeMembers != nil {
		query.Set("include_members", strconv.FormatBool(*includeMembers))
	}
	raw, err := s.core.DoJSON(ctx, http.MethodGet, "/v1/chat/contacts", query, nil, 0)
	if err != nil {
		return s.toolError(err), nil
	}
	return toolSuccessJSON(raw), nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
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

func argBool(args map[string]json.RawMessage, name string, required bool) (*bool, *RPCError) {
	raw, ok := args[name]
	if !ok {
		if required {
			return nil, invalidParams(fmt.Sprintf("missing required argument %q", name))
		}
		return nil, nil
	}
	if isJSONNull(raw) {
		if required {
			return nil, invalidParams(fmt.Sprintf("argument %q is required and must be a boolean", name))
		}
		return nil, nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, invalidParams(fmt.Sprintf("argument %q must be a boolean", name))
	}
	return &value, nil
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
