// Package mcp implements a dependency-free Model Context Protocol (MCP)
// server over newline-delimited JSON-RPC 2.0 on stdio.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"

	"wx-todo-studio/mcp-server/internal/coreclient"
)

const (
	// DefaultVersion is the MCP server version reported in initialize.
	DefaultVersion = "1.7.0"
	// ServerName is the MCP serverInfo.name.
	ServerName = "wx-todo-studio"

	// maxMessageBytes caps a single JSON-RPC line (16 MiB) so a huge request
	// cannot exhaust memory or force Scanner to reallocate unboundedly.
	maxMessageBytes = 16 << 20

	// latestProtocolVersion is the newest MCP protocol revision we implement.
	latestProtocolVersion = "2025-06-18"
)

var supportedProtocolVersions = map[string]struct{}{
	"2025-06-18": {},
	"2025-03-26": {},
	"2024-11-05": {},
}

// Server reads JSON-RPC messages from in and writes responses to out.
// Requests are handled sequentially, which is the expected behaviour for a
// stdio MCP server.
type Server struct {
	core    *coreclient.Client
	in      io.Reader
	out     io.Writer
	logger  *log.Logger
	version string
	writeMu sync.Mutex
}

// NewServer constructs an MCP server backed by core. logger may be nil.
func NewServer(core *coreclient.Client, in io.Reader, out io.Writer, logger *log.Logger, version string) *Server {
	if version == "" {
		version = DefaultVersion
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &Server{
		core:    core,
		in:      in,
		out:     out,
		logger:  logger,
		version: version,
	}
}

// Serve processes newline-delimited JSON-RPC messages until EOF or a read
// error. It returns nil on clean EOF.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	scanner := bufio.NewScanner(s.in)
	scanner.Buffer(make([]byte, 0, 64*1024), maxMessageBytes)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		resp := s.handleMessageSafe(ctx, line)
		if resp == nil {
			continue
		}
		if err := s.writeResponse(resp); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) || strings.Contains(err.Error(), "token too long") {
			_ = s.writeResponse(errorResponse(nil, codeParseError, "Parse error: message exceeds maximum size", nil))
		}
		return fmt.Errorf("read MCP stdio stream: %w", err)
	}
	return nil
}

func (s *Server) writeResponse(resp *Response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("encode MCP response: %w", err)
	}
	data = append(data, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.out.Write(data); err != nil {
		return fmt.Errorf("write MCP response: %w", err)
	}
	return nil
}

func (s *Server) handleMessageSafe(ctx context.Context, line []byte) (resp *Response) {
	var parsedID json.RawMessage
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logger.Printf("recovered from panic while handling MCP request: %v", recovered)
			resp = errorResponse(parsedID, codeInternalError, "Internal error", nil)
		}
	}()
	return s.handleMessage(ctx, line, &parsedID)
}

func (s *Server) handleMessage(ctx context.Context, line []byte, parsedID *json.RawMessage) *Response {
	trimmed := bytes.TrimSpace(line)
	if !json.Valid(trimmed) {
		return errorResponse(nil, codeParseError, "Parse error: invalid JSON", nil)
	}
	if trimmed[0] == '[' {
		// JSON-RPC batching was removed from MCP; reject explicitly instead of
		// silently mis-handling it.
		return errorResponse(nil, codeInvalidRequest, "Invalid Request: JSON-RPC batch requests are not supported", nil)
	}

	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return errorResponse(nil, codeInvalidRequest, "Invalid Request: expected a JSON object", nil)
	}

	idRaw, hasID := envelope["id"]
	if hasID && !validRequestID(idRaw) {
		return errorResponse(nil, codeInvalidRequest, "Invalid Request: id must be a string, number, or null", nil)
	}
	if hasID && parsedID != nil {
		// Remember the validated request id so a recovered panic can still
		// return a properly correlated JSON-RPC error response.
		*parsedID = append(json.RawMessage(nil), idRaw...)
	}

	versionRaw, hasVersion := envelope["jsonrpc"]
	var rpcVersion string
	if !hasVersion || json.Unmarshal(versionRaw, &rpcVersion) != nil || rpcVersion != "2.0" {
		return errorResponse(idRaw, codeInvalidRequest, `Invalid Request: jsonrpc must be "2.0"`, nil)
	}

	methodRaw, hasMethod := envelope["method"]
	var method string
	if !hasMethod || json.Unmarshal(methodRaw, &method) != nil || method == "" {
		return errorResponse(idRaw, codeInvalidRequest, "Invalid Request: method must be a non-empty string", nil)
	}

	params := envelope["params"]

	// Requests without an id member are notifications; they never receive a
	// response (not even errors).
	if !hasID {
		s.handleNotification(method)
		return nil
	}

	switch method {
	case "initialize":
		return s.handleInitialize(idRaw, params)
	case "ping":
		if rpcErr := validateOptionalObjectParams(params); rpcErr != nil {
			return errorResponse(idRaw, rpcErr.Code, rpcErr.Message, nil)
		}
		return resultResponse(idRaw, map[string]any{})
	case "tools/list":
		if rpcErr := validateOptionalObjectParams(params); rpcErr != nil {
			return errorResponse(idRaw, rpcErr.Code, rpcErr.Message, nil)
		}
		return resultResponse(idRaw, map[string]any{"tools": toolDefinitions()})
	case "tools/call":
		return s.handleToolsCall(ctx, idRaw, params)
	default:
		return errorResponse(idRaw, codeMethodNotFound, fmt.Sprintf("Method not found: %s", method), nil)
	}
}

func (s *Server) handleNotification(method string) {
	switch method {
	case "notifications/initialized", "notifications/cancelled":
		// Accepted and ignored: we handle every request synchronously.
	default:
		// Unknown notifications are ignored per JSON-RPC 2.0.
	}
}

func validateOptionalObjectParams(params json.RawMessage) *RPCError {
	if len(bytes.TrimSpace(params)) == 0 || isJSONNull(params) {
		return nil
	}
	trimmed := bytes.TrimSpace(params)
	if trimmed[0] != '{' {
		return invalidParams("params must be an object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return invalidParams("params must be an object")
	}
	return nil
}

type initializeParams struct {
	ProtocolVersion string          `json:"protocolVersion"`
	Capabilities    json.RawMessage `json:"capabilities"`
	ClientInfo      json.RawMessage `json:"clientInfo"`
}

func (s *Server) handleInitialize(id json.RawMessage, params json.RawMessage) *Response {
	var p initializeParams
	if len(bytes.TrimSpace(params)) > 0 && !isJSONNull(params) {
		trimmed := bytes.TrimSpace(params)
		if trimmed[0] != '{' {
			return errorResponse(id, codeInvalidParams, "Invalid params: initialize params must be an object", nil)
		}
		if err := json.Unmarshal(trimmed, &p); err != nil {
			return errorResponse(id, codeInvalidParams, "Invalid params: initialize params have invalid shape", nil)
		}
	}
	negotiated := latestProtocolVersion
	if _, ok := supportedProtocolVersions[p.ProtocolVersion]; ok {
		negotiated = p.ProtocolVersion
	}
	result := map[string]any{
		"protocolVersion": negotiated,
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
		},
		"serverInfo": map[string]any{
			"name":    ServerName,
			"version": s.version,
		},
		"instructions": "Local read-only WeChat 4.x todo studio. Use the todo_* tools to manage local tasks, todo_context to read surrounding chat messages for a WeChat-derived task, todo_digest to generate a categorized Markdown day summary, todo_sync_now to trigger message extraction, wechat_status to inspect decrypted WeChat database readiness, and core_health to verify the local core-daemon is online. WeChat databases are never modified.",
	}
	return resultResponse(id, result)
}
