package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/ulid"
	"wx-todo-studio/core/internal/wechat"
)

type apiCodedError struct {
	Status  int
	Code    string
	Message string
	Extra   map[string]any
}

func (e *apiCodedError) Error() string { return e.Message }

func codedErr(status int, code, message string) *apiCodedError {
	return &apiCodedError{Status: status, Code: code, Message: message}
}

func codedErrExtra(status int, code, message string, extra map[string]any) *apiCodedError {
	return &apiCodedError{Status: status, Code: code, Message: message, Extra: extra}
}

func writeAPIError(w http.ResponseWriter, err error) bool {
	var ce *apiCodedError
	if !errors.As(err, &ce) || ce == nil {
		return false
	}
	body := map[string]any{"ok": false, "code": ce.Code, "error": ce.Message}
	for k, v := range ce.Extra {
		if k == "ok" || k == "code" || k == "error" {
			continue
		}
		body[k] = v
	}
	writeJSON(w, ce.Status, body)
	return true
}

func writeCoded(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": message})
}

func accountMismatchCodedErr(active string) *apiCodedError {
	if active == "" {
		return codedErr(http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
	}
	return codedErr(http.StatusConflict, "ACCOUNT_CHANGED", "current WeChat account changed; reload before retrying")
}

func (s *Server) writeAccountMismatch(w http.ResponseWriter, active string) {
	writeAPIError(w, accountMismatchCodedErr(active))
}

func attachTaskRevision(t *store.Task) string {
	if t == nil {
		return ""
	}
	rev := store.ComputeTaskRevision(*t)
	t.TaskRevision = rev
	return rev
}

// currentFeedbackAccount resolves the canonical current WeChat account used
// for every dismiss feedback route. It ONLY reads the configured active
// account; it must never auto-resolve the largest/primary local WeChat DB
// fallback. Empty means callers return 400 ACCOUNT_UNAVAILABLE.
func (s *Server) currentFeedbackAccount(_ context.Context) string {
	if s.opts.Config == nil {
		return ""
	}
	return strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
}

// maybeMaintainDismissData runs expired-row/snapshot cleanup at most once per
// throttle interval. Called from feedback routes and the background loop so a
// long-running daemon never accumulates expired rows between dismissals.
const dismissMaintenanceIntervalSeconds = int64(3600)

func (s *Server) maybeMaintainDismissData(ctx context.Context, nowUnix int64) {
	if s == nil || s.opts.Store == nil {
		return
	}
	s.maintMu.Lock()
	if s.lastDismissMaint != 0 && nowUnix-s.lastDismissMaint >= 0 &&
		nowUnix-s.lastDismissMaint < dismissMaintenanceIntervalSeconds {
		s.maintMu.Unlock()
		return
	}
	s.lastDismissMaint = nowUnix
	s.maintMu.Unlock()
	_ = s.opts.Store.MaintainDismissDataAt(ctx, nowUnix)
}

func (s *Server) dismissMaintenanceLoop() {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-s.baseCtx.Done():
			return
		case <-ticker.C:
			s.maybeMaintainDismissData(s.baseCtx, s.opts.Now().Unix())
		}
	}
}

func parseFeedbackContextJSON(raw string) []wechat.DismissContextMessage {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return []wechat.DismissContextMessage{}
	}
	var msgs []wechat.DismissContextMessage
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil || msgs == nil {
		return []wechat.DismissContextMessage{}
	}
	return msgs
}

type dismissFeedbackView struct {
	store.DismissFeedback
	Messages      []wechat.DismissContextMessage `json:"messages"`
	ContextDigest string                         `json:"context_digest"`
}

func buildDismissFeedbackView(f store.DismissFeedback) dismissFeedbackView {
	msgs := parseFeedbackContextJSON(f.ContextJSON)
	return dismissFeedbackView{
		DismissFeedback: f,
		Messages:        msgs,
		ContextDigest:   wechat.ContextDigest(msgs),
	}
}

type dismissContextPayload struct {
	TaskRevision  string                         `json:"task_revision,omitempty"`
	ContextStatus string                         `json:"context_status"`
	ContextDigest string                         `json:"context_digest"`
	Messages      []wechat.DismissContextMessage `json:"messages"`
}

// readTaskDismissContext computes the current strict context preview for one
// WeChat group task. Legacy tasks (origin anchors both zero) always report
// legacy_unverified and best-effort preview the old source anchor.
func (s *Server) readTaskDismissContext(ctx context.Context, task *store.Task, account string) dismissContextPayload {
	empty := []wechat.DismissContextMessage{}
	emptyDigest := wechat.ContextDigest(empty)
	payload := dismissContextPayload{
		TaskRevision:  store.ComputeTaskRevision(*task),
		ContextStatus: wechat.StrictContextUnavailable,
		ContextDigest: emptyDigest,
		Messages:      empty,
	}
	if task == nil || !strings.EqualFold(strings.TrimSpace(task.SourceType), "wechat") ||
		strings.TrimSpace(task.SourceTalker) == "" || !strings.HasSuffix(strings.TrimSpace(task.SourceTalker), "@chatroom") {
		payload.ContextStatus = wechat.StrictContextUnsupported
		return payload
	}
	legacy := task.OriginSourceSeq == 0 && task.OriginSourceTime == 0
	if legacy {
		payload.ContextStatus = wechat.StrictContextLegacyUnverified
		// Best-effort old-anchor preview only when the old anchor is non-zero.
		if task.SourceSeq != 0 || task.SourceTime != 0 {
			if s.opts.WeChat == nil {
				return payload
			}
			res, err := s.opts.WeChat.GetStrictDismissContext(ctx, account, task.SourceTalker, task.SourceSeq, task.SourceTime)
			if err != nil || res == nil || res.ContextStatus != wechat.StrictContextCaptured {
				return payload
			}
			msgs := res.Messages
			if msgs == nil {
				msgs = empty
			}
			payload.Messages = msgs
			payload.ContextDigest = wechat.ContextDigest(msgs)
		}
		return payload
	}
	if s.opts.WeChat == nil {
		return payload
	}
	res, err := s.opts.WeChat.GetStrictDismissContext(ctx, account, task.SourceTalker, task.OriginSourceSeq, task.OriginSourceTime)
	if err != nil || res == nil {
		return payload
	}
	msgs := res.Messages
	if msgs == nil {
		msgs = empty
	}
	status := res.ContextStatus
	switch status {
	case wechat.StrictContextCaptured, wechat.StrictContextAnchorMissing, wechat.StrictContextUnavailable:
	default:
		status = wechat.StrictContextUnavailable
	}
	payload.ContextStatus = status
	payload.Messages = msgs
	payload.ContextDigest = wechat.ContextDigest(msgs)
	return payload
}

type dismissWithFeedbackRequest struct {
	RequestID             string `json:"request_id"`
	ExpectedTaskRevision  string `json:"expected_task_revision"`
	Reason                string `json:"reason"`
	ContextMode           string `json:"context_mode"`
	IncludeLegacyContext  bool   `json:"include_legacy_context"`
	ExpectedContextDigest string `json:"expected_context_digest"`
	MuteChat              bool   `json:"mute_chat"`
	NoiseKeyword          string `json:"noise_keyword"`
}

type dismissReceipt struct {
	OperationID   string `json:"operation_id"`
	TaskID        string `json:"task_id"`
	FeedbackID    string `json:"feedback_id"`
	ContextStatus string `json:"context_status"`
	ContextCount  int    `json:"context_count"`
	MutedChat     string `json:"muted_chat"`
	AddedKeyword  string `json:"added_keyword"`
	ConfigChanged bool   `json:"config_changed"`
	UndoExpiresAt int64  `json:"undo_expires_at"`
}

func requestFingerprint(currentAccount, taskID string, req dismissWithFeedbackRequest, cleanReason, keyword string) string {
	payload, _ := json.Marshal(struct {
		Account               string `json:"account"`
		TaskID                string `json:"task_id"`
		ExpectedTaskRevision  string `json:"expected_task_revision"`
		Reason                string `json:"reason"`
		ContextMode           string `json:"context_mode"`
		IncludeLegacyContext  bool   `json:"include_legacy_context"`
		ExpectedContextDigest string `json:"expected_context_digest"`
		MuteChat              bool   `json:"mute_chat"`
		NoiseKeyword          string `json:"noise_keyword"`
	}{
		Account: currentAccount, TaskID: taskID,
		ExpectedTaskRevision: strings.TrimSpace(req.ExpectedTaskRevision),
		Reason:               cleanReason, ContextMode: strings.TrimSpace(req.ContextMode),
		IncludeLegacyContext:  req.IncludeLegacyContext,
		ExpectedContextDigest: strings.TrimSpace(req.ExpectedContextDigest),
		MuteChat:              req.MuteChat, NoiseKeyword: keyword,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func committedDismissResponse(opID, taskID, feedbackID string, feedbackRevision int, receipt dismissReceipt, serverNow int64) map[string]any {
	if receipt.OperationID == "" {
		receipt.OperationID = opID
	}
	if receipt.TaskID == "" {
		receipt.TaskID = taskID
	}
	if receipt.FeedbackID == "" {
		receipt.FeedbackID = feedbackID
	}
	return map[string]any{
		"ok":              true,
		"operation_state": store.DismissOperationCommitted,
		"dismissed":       true,
		"operation_id":    opID,
		"task_id":         taskID,
		"feedback_id":     feedbackID,
		"feedback": map[string]any{
			"id":       feedbackID,
			"revision": feedbackRevision,
		},
		"context_status": receipt.ContextStatus,
		"context_count":  receipt.ContextCount,
		"muted_chat":     receipt.MutedChat,
		"added_keyword":  receipt.AddedKeyword,
		"config_changed": receipt.ConfigChanged,
		"undo": map[string]any{
			"operation_id":      opID,
			"expires_at":        receipt.UndoExpiresAt,
			"feedback_id":       feedbackID,
			"feedback_revision": feedbackRevision,
		},
		"server_now": serverNow,
	}
}

func undoneDismissResponse(op *store.DismissOperation, alreadyUndone bool, serverNow int64) map[string]any {
	return map[string]any{
		"ok":               true,
		"operation_state":  store.DismissOperationUndone,
		"already_undone":   alreadyUndone,
		"dismissed":        false,
		"restored":         false,
		"feedback_removed": false,
		"operation_id":     op.ID,
		"task_id":          op.TaskID,
		"feedback_id":      op.FeedbackID,
		"server_now":       serverNow,
	}
}

func replayDismissOperation(op *store.DismissOperation, serverNow int64) (map[string]any, error) {
	if op.State == store.DismissOperationUndone {
		return undoneDismissResponse(op, true, serverNow), nil
	}
	var receipt dismissReceipt
	_ = json.Unmarshal([]byte(op.ResultJSON), &receipt)
	if receipt.UndoExpiresAt == 0 {
		receipt.UndoExpiresAt = op.UndoExpiresAt
	}
	if receipt.TaskID == "" {
		receipt.TaskID = op.TaskID
	}
	if receipt.FeedbackID == "" {
		receipt.FeedbackID = op.FeedbackID
	}
	if receipt.OperationID == "" {
		receipt.OperationID = op.ID
	}
	return committedDismissResponse(op.ID, op.TaskID, op.FeedbackID, op.FeedbackRevision, receipt, serverNow), nil
}

func truncateFeedbackRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func cleanFeedbackReason(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if utf8.RuneCountInString(trimmed) > 160 {
		return "", false
	}
	clean := redact.ScrubChatText(trimmed)
	if clean == "" || utf8.RuneCountInString(clean) > 160 {
		return "", false
	}
	return clean, true
}

func (s *Server) handleDismissWithFeedback(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimSpace(r.PathValue("id"))
	if taskID == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "missing task id")
		return
	}
	var req dismissWithFeedbackRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body")
		return
	}
	req.RequestID = strings.TrimSpace(req.RequestID)
	req.ExpectedTaskRevision = strings.TrimSpace(req.ExpectedTaskRevision)
	req.ContextMode = strings.ToLower(strings.TrimSpace(req.ContextMode))
	req.ExpectedContextDigest = strings.TrimSpace(req.ExpectedContextDigest)
	req.NoiseKeyword = strings.TrimSpace(req.NoiseKeyword)
	if req.RequestID == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "request_id must not be empty")
		return
	}
	if req.ExpectedTaskRevision == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "expected_task_revision must not be empty")
		return
	}
	cleanReason, ok := cleanFeedbackReason(req.Reason)
	if !ok {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "reason must be 1..160 characters")
		return
	}
	switch req.ContextMode {
	case "fresh", "preview_matched", "reason_only":
	default:
		writeCoded(w, http.StatusBadRequest, "INVALID_CONTEXT_MODE", "invalid context_mode")
		return
	}
	if req.IncludeLegacyContext && req.ContextMode != "preview_matched" {
		writeCoded(w, http.StatusBadRequest, "INVALID_CONTEXT_MODE", "include_legacy_context requires preview_matched")
		return
	}
	if req.ContextMode == "preview_matched" && req.ExpectedContextDigest == "" {
		writeCoded(w, http.StatusBadRequest, "INVALID_CONTEXT_MODE", "preview_matched requires expected_context_digest")
		return
	}
	currentAccount := s.currentFeedbackAccount(r.Context())
	if currentAccount == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	fingerprint := requestFingerprint(currentAccount, taskID, req, cleanReason, req.NoiseKeyword)

	// Step 2: per-request_id lock and global request_id lookup (no account
	// filter) BEFORE any dynamic validation.
	unlockRequest := s.requestLocks.lock(req.RequestID)
	defer unlockRequest()
	// Hold the account read lock across the authoritative receipt replay so a
	// concurrent PUT /v1/config account switch cannot interleave here.
	s.accountMu.RLock()
	if lockedAccount := s.currentFeedbackAccount(r.Context()); lockedAccount != currentAccount {
		s.accountMu.RUnlock()
		s.writeAccountMismatch(w, lockedAccount)
		return
	}
	if existing, err := s.opts.Store.GetDismissOperationByRequestID(r.Context(), req.RequestID); err == nil {
		if existing.SourceAccount != currentAccount || existing.RequestFingerprint != fingerprint {
			s.accountMu.RUnlock()
			writeCoded(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "request_id was already used with a different request")
			return
		}
		// Sample server_now only after acquiring the lock.
		serverNow := s.opts.Now().Unix()
		resp, _ := replayDismissOperation(existing, serverNow)
		s.accountMu.RUnlock()
		writeJSON(w, http.StatusOK, resp)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		s.accountMu.RUnlock()
		writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to read dismiss operation")
		return
	}
	s.accountMu.RUnlock()

	// Step 3: config journal precheck, keyword validation, task checks.
	precheckNow := s.opts.Now().Unix()
	configAlreadyApplied := false
	var appliedOp config.AppliedDismissConfigOp
	hasConfigRequest := req.MuteChat || req.NoiseKeyword != ""
	if found, ok := s.opts.Config.Current().FindAppliedDismissConfigOp(req.RequestID, precheckNow); ok {
		if found.SourceAccount != currentAccount || found.RequestFingerprint != fingerprint {
			writeCoded(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "request_id was already used with a different request")
			return
		}
		appliedOp = found
		configAlreadyApplied = true
	}
	if !configAlreadyApplied {
		if req.NoiseKeyword != "" {
			if utf8.RuneCountInString(req.NoiseKeyword) > 64 {
				writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "noise_keyword must be at most 64 characters")
				return
			}
			cur := s.opts.Config.Current()
			exists := false
			for _, kw := range cur.NoiseKeywords {
				if strings.EqualFold(strings.TrimSpace(kw), req.NoiseKeyword) {
					exists = true
					break
				}
			}
			if !exists && len(cur.NoiseKeywords) >= 100 {
				writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "noise_keywords must contain at most 100 entries")
				return
			}
		}
	}
	task, err := s.opts.Store.GetTask(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeCoded(w, http.StatusNotFound, "NOT_FOUND", "task not found")
		} else {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load task")
		}
		return
	}
	if strings.TrimSpace(task.SourceAccount) != currentAccount {
		writeCoded(w, http.StatusNotFound, "NOT_FOUND", "task not found")
		return
	}
	if !strings.EqualFold(strings.TrimSpace(task.SourceType), "wechat") ||
		strings.TrimSpace(task.SourceTalker) == "" ||
		!strings.HasSuffix(strings.TrimSpace(task.SourceTalker), "@chatroom") {
		writeCoded(w, http.StatusBadRequest, "UNSUPPORTED_TASK", "dismiss feedback is only supported for group chats")
		return
	}
	if store.ComputeTaskRevision(*task) != req.ExpectedTaskRevision {
		writeCoded(w, http.StatusConflict, "TASK_CHANGED", "task changed; reload before dismissing")
		return
	}

	// Step 4: context read outside the task lock.
	legacyTask := task.OriginSourceSeq == 0 && task.OriginSourceTime == 0
	contextStatus := wechat.StrictContextUnavailable
	contextMessages := []wechat.DismissContextMessage{}
	sourceSeq := task.OriginSourceSeq
	sourceTime := task.OriginSourceTime
	switch req.ContextMode {
	case "reason_only":
		contextMessages = []wechat.DismissContextMessage{}
		contextStatus = wechat.StrictContextUnavailable
		if legacyTask {
			contextStatus = wechat.StrictContextLegacyUnverified
			sourceSeq, sourceTime = 0, 0
		}
	case "fresh":
		if legacyTask {
			contextStatus = wechat.StrictContextLegacyUnverified
			contextMessages = []wechat.DismissContextMessage{}
			sourceSeq, sourceTime = 0, 0
		} else {
			res, rerr := func() (*wechat.StrictContextResult, error) {
				if s.opts.WeChat == nil {
					return nil, nil
				}
				return s.opts.WeChat.GetStrictDismissContext(r.Context(), currentAccount, task.SourceTalker, task.OriginSourceSeq, task.OriginSourceTime)
			}()
			if rerr == nil && res != nil {
				contextStatus = res.ContextStatus
				if res.Messages != nil {
					contextMessages = res.Messages
				}
			}
		}
	case "preview_matched":
		var preview dismissContextPayload
		if legacyTask {
			preview = s.readTaskDismissContext(r.Context(), task, currentAccount)
		} else {
			empty := []wechat.DismissContextMessage{}
			preview = dismissContextPayload{
				TaskRevision: store.ComputeTaskRevision(*task), ContextStatus: wechat.StrictContextUnavailable,
				ContextDigest: wechat.ContextDigest(empty), Messages: empty,
			}
			if s.opts.WeChat != nil {
				if res, rerr := s.opts.WeChat.GetStrictDismissContext(r.Context(), currentAccount, task.SourceTalker, task.OriginSourceSeq, task.OriginSourceTime); rerr == nil && res != nil {
					preview.ContextStatus = res.ContextStatus
					if res.Messages != nil {
						preview.Messages = res.Messages
					}
					preview.ContextDigest = wechat.ContextDigest(preview.Messages)
				}
			}
		}
		if preview.ContextDigest != req.ExpectedContextDigest {
			writeAPIError(w, codedErrExtra(http.StatusConflict, "CONTEXT_CHANGED", "context changed; re-check the preview", map[string]any{
				"preview":        preview,
				"task_revision":  preview.TaskRevision,
				"context_status": preview.ContextStatus,
				"context_digest": preview.ContextDigest,
				"messages":       preview.Messages,
			}))
			return
		}
		if legacyTask {
			contextStatus = wechat.StrictContextLegacyUnverified
			if req.IncludeLegacyContext {
				contextMessages = preview.Messages
				sourceSeq, sourceTime = task.SourceSeq, task.SourceTime
			} else {
				contextMessages = []wechat.DismissContextMessage{}
				sourceSeq, sourceTime = 0, 0
			}
		} else {
			contextStatus = preview.ContextStatus
			contextMessages = preview.Messages
			sourceSeq, sourceTime = task.OriginSourceSeq, task.OriginSourceTime
		}
	}
	if contextMessages == nil {
		contextMessages = []wechat.DismissContextMessage{}
	}
	contextJSON := wechat.CanonicalContextJSON(contextMessages)

	// Step 5: per-task_id lock shared with legacy /dismiss, revalidate task,
	// then idempotently apply config writes inside one atomic config update.
	unlockTask := s.taskLocks.lock(taskID)
	defer unlockTask()
	// Critical section: config journal write, SQLite commit and response
	// publication all happen under the account read lock, so account switch
	// through PUT /v1/config waits and can never interleave mid-transaction.
	s.accountMu.RLock()
	defer s.accountMu.RUnlock()
	if lockedAccount := s.currentFeedbackAccount(r.Context()); lockedAccount != currentAccount {
		s.writeAccountMismatch(w, lockedAccount)
		return
	}
	task, err = s.opts.Store.GetTask(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeCoded(w, http.StatusNotFound, "NOT_FOUND", "task not found")
		} else {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load task")
		}
		return
	}
	if strings.TrimSpace(task.SourceAccount) != currentAccount {
		writeCoded(w, http.StatusNotFound, "NOT_FOUND", "task not found")
		return
	}
	if !strings.EqualFold(strings.TrimSpace(task.SourceType), "wechat") ||
		strings.TrimSpace(task.SourceTalker) == "" ||
		!strings.HasSuffix(strings.TrimSpace(task.SourceTalker), "@chatroom") {
		writeCoded(w, http.StatusBadRequest, "UNSUPPORTED_TASK", "dismiss feedback is only supported for group chats")
		return
	}
	if store.ComputeTaskRevision(*task) != req.ExpectedTaskRevision {
		writeCoded(w, http.StatusConflict, "TASK_CHANGED", "task changed; reload before dismissing")
		return
	}

	mutedChatResult := ""
	addedKeywordResult := ""
	configChangedResult := false
	configVisibleChanged := false
	configJournalApplied := false
	if configAlreadyApplied {
		mutedChatResult = appliedOp.MutedChat
		addedKeywordResult = appliedOp.AddedKeyword
		configChangedResult = appliedOp.MutedChat != "" || appliedOp.AddedKeyword != ""
	} else if hasConfigRequest {
		// New feedback route mutes the exact stable SourceTalker ID (legacy
		// /dismiss keeps its historical chat-name compatibility behavior).
		chatName := strings.TrimSpace(task.SourceTalker)
		mutedChat := ""
		if req.MuteChat && chatName != "" {
			mutedChat = chatName
		}
		keyword := req.NoiseKeyword
		completedIDs, cerr := s.opts.Store.DismissOperationRequestIDs(r.Context())
		if cerr != nil {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to inspect dismiss receipts")
			return
		}
		before := s.opts.Config.Current()
		newOp := config.AppliedDismissConfigOp{
			RequestID: req.RequestID, SourceAccount: currentAccount, RequestFingerprint: fingerprint,
		}
		appliedByConcurrent := false
		updated, uerr := s.opts.Config.Update(func(c *config.Config) error {
			applyNow := s.opts.Now().Unix()
			if active := strings.TrimSpace(c.WeChatAccount); active != currentAccount {
				return accountMismatchCodedErr(active)
			}
			newOp.AppliedAt = applyNow
			if existing, ok := c.FindAppliedDismissConfigOp(req.RequestID, applyNow); ok {
				if existing.SourceAccount != currentAccount || existing.RequestFingerprint != fingerprint {
					return config.ErrDismissConfigOpConflict
				}
				newOp = existing
				appliedByConcurrent = true
				return nil
			}
			if mutedChat != "" && !containsFold(c.IgnoreSessions, mutedChat) {
				c.IgnoreSessions = append(c.IgnoreSessions, mutedChat)
				newOp.MutedChat = mutedChat
			}
			if keyword != "" && !containsFold(c.NoiseKeywords, keyword) {
				c.NoiseKeywords = append(c.NoiseKeywords, keyword)
				newOp.AddedKeyword = keyword
			}
			if err := c.RecordAppliedDismissConfigOp(newOp, applyNow, completedIDs); err != nil {
				return err
			}
			return nil
		})
		if uerr != nil {
			var coded *apiCodedError
			if errors.As(uerr, &coded) {
				writeAPIError(w, coded)
				return
			}
			switch {
			case errors.Is(uerr, config.ErrDismissConfigOpsBusy):
				writeCoded(w, http.StatusServiceUnavailable, "CONFIG_OPS_BUSY", "config journal is busy; retry later")
			case errors.Is(uerr, config.ErrDismissConfigOpConflict):
				writeCoded(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "request_id was already used with a different request")
			case errors.Is(uerr, config.ErrInvalidConfig):
				writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", uerr.Error())
			default:
				writeCoded(w, http.StatusInternalServerError, "CONFIG_SAVE_FAILED", "save config failed")
			}
			return
		}
		appliedOp = newOp
		configAlreadyApplied = appliedByConcurrent
		mutedChatResult = appliedOp.MutedChat
		addedKeywordResult = appliedOp.AddedKeyword
		configVisibleChanged = !sameStringSlice(before.IgnoreSessions, updated.IgnoreSessions) ||
			!sameStringSlice(before.NoiseKeywords, updated.NoiseKeywords)
		configChangedResult = configVisibleChanged || appliedByConcurrent
		configJournalApplied = true
	}
	configEffectApplied := configJournalApplied || configAlreadyApplied

	// Step 6: single atomic SQLite transaction.
	feedbackID := ""
	operationID := ""
	receipt := dismissReceipt{
		TaskID: taskID, ContextStatus: contextStatus, ContextCount: len(contextMessages),
		MutedChat: mutedChatResult, AddedKeyword: addedKeywordResult,
		ConfigChanged: configChangedResult,
	}
	var replayOp *store.DismissOperation
	commitNow := int64(0)
	txErr := s.opts.Store.WithWriteTx(r.Context(), func(tx *sql.Tx) error {
		// Sample the commit-time clock only after the write lock is held so a
		// lock wait can never produce an already-expired Undo window.
		commitNow = s.opts.Now().Unix()
		if active := s.currentFeedbackAccount(r.Context()); active != currentAccount {
			return accountMismatchCodedErr(active)
		}
		if existing, err := store.GetDismissOperationByRequestIDTx(r.Context(), tx, req.RequestID); err == nil {
			if existing.SourceAccount != currentAccount || existing.RequestFingerprint != fingerprint {
				return codedErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "request_id was already used with a different request")
			}
			replayOp = existing
			if active := s.currentFeedbackAccount(r.Context()); active != currentAccount {
				return accountMismatchCodedErr(active)
			}
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to read dismiss operation")
		}
		txTask, err := store.GetTaskTx(r.Context(), tx, taskID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "task not found")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load task")
		}
		if strings.TrimSpace(txTask.SourceAccount) != currentAccount {
			return codedErr(http.StatusNotFound, "NOT_FOUND", "task not found")
		}
		if store.ComputeTaskRevision(*txTask) != req.ExpectedTaskRevision {
			return codedErr(http.StatusConflict, "TASK_CHANGED", "task changed; reload before dismissing")
		}
		feedbackID = ulid.New()
		operationID = ulid.New()
		title := truncateFeedbackRunes(redact.ScrubChatText(txTask.Title), 120)
		if title == "" {
			title = "（未命名待办）"
		}
		fb := store.DismissFeedback{
			ID: feedbackID, OperationID: operationID, SourceTaskID: taskID,
			SourceAccount: currentAccount, SourceTalker: strings.TrimSpace(txTask.SourceTalker),
			SourceTalkerName: redact.Scrub(strings.TrimSpace(txTask.SourceTalkerName)),
			SourceSeq:        sourceSeq, SourceTime: sourceTime,
			TaskTitle: title, Reason: cleanReason, Scope: store.FeedbackScopeSameChat,
			ContextJSON: contextJSON, ContextStatus: contextStatus,
			ContextVersion: store.FeedbackContextVersion,
			CreatedAt:      commitNow, UpdatedAt: commitNow,
			ExpiresAt: commitNow + store.FeedbackExpirySeconds, Revision: 1,
		}
		if err := store.InsertDismissFeedbackTx(r.Context(), tx, fb); err != nil {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to save dismiss feedback")
		}
		snapshotJSON, err := store.MarshalTaskSnapshot(*txTask)
		if err != nil {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to snapshot task")
		}
		receipt.OperationID = operationID
		receipt.FeedbackID = feedbackID
		receipt.UndoExpiresAt = commitNow + store.DismissUndoWindowSeconds
		resultRaw, _ := json.Marshal(receipt)
		op := store.DismissOperation{
			ID: operationID, RequestID: req.RequestID, TaskID: taskID,
			SourceAccount: currentAccount, RequestFingerprint: fingerprint,
			TaskSnapshotJSON: snapshotJSON, FeedbackID: feedbackID, FeedbackRevision: 1,
			State: store.DismissOperationCommitted, ResultJSON: string(resultRaw),
			CreatedAt: commitNow, UndoExpiresAt: receipt.UndoExpiresAt,
		}
		if err := store.InsertDismissOperationTx(r.Context(), tx, op); err != nil {
			if errors.Is(err, store.ErrRequestConflict) {
				return codedErr(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "request_id conflict")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to save dismiss operation")
		}
		rows, err := store.DeleteTaskTx(r.Context(), tx, taskID)
		if err != nil {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to delete task")
		}
		if rows != 1 {
			return codedErr(http.StatusConflict, "TASK_CHANGED", "task changed; reload before dismissing")
		}
		if active := s.currentFeedbackAccount(r.Context()); active != currentAccount {
			return accountMismatchCodedErr(active)
		}
		return nil
	})
	if txErr != nil {
		var ce *apiCodedError
		if configEffectApplied {
			// Any failure after the config journal was written/applied
			// (including non-coded transaction or commit errors and repeated
			// retries of an already-applied request) uses one contract and
			// re-broadcasts config.changed so all windows resync.
			msg := "config applied but dismiss failed; retry with the same request_id"
			extra := map[string]any{
				"muted_chat":     mutedChatResult,
				"added_keyword":  addedKeywordResult,
				"config_changed": configChangedResult,
			}
			if errors.As(txErr, &ce) && ce.Extra != nil {
				for k, v := range ce.Extra {
					extra[k] = v
				}
			}
			if view, verr := s.configViewFor(r.Context()); verr == nil {
				s.hub.Publish("config.changed", view)
			}
			writeAPIError(w, codedErrExtra(http.StatusInternalServerError, "CONFIG_APPLIED_DISMISS_FAILED", msg, extra))
			return
		}
		if errors.As(txErr, &ce) {
			writeAPIError(w, ce)
			return
		}
		writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to dismiss task")
		return
	}
	if replayOp != nil {
		resp, _ := replayDismissOperation(replayOp, commitNow)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if configVisibleChanged {
		if view, verr := s.configViewFor(r.Context()); verr == nil {
			s.hub.Publish("config.changed", view)
		}
	}
	s.maybeMaintainDismissData(r.Context(), commitNow)
	s.hub.Publish("task.changed", map[string]any{"action": "deleted", "id": taskID, "dismissed": true})
	s.hub.Publish("feedback.changed", map[string]any{"action": "created", "id": feedbackID, "revision": 1})
	writeJSON(w, http.StatusOK, committedDismissResponse(operationID, taskID, feedbackID, 1, receipt, commitNow))
}

func containsFold(list []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), want) {
			return true
		}
	}
	return false
}

func sameStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type undoDismissRequest struct {
	KeepFeedback bool `json:"keep_feedback"`
}

func (s *Server) handleUndoDismissOperation(w http.ResponseWriter, r *http.Request) {
	opID := strings.TrimSpace(r.PathValue("id"))
	if opID == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "missing operation id")
		return
	}
	var req undoDismissRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body")
		return
	}
	currentAccount := s.currentFeedbackAccount(r.Context())
	if currentAccount == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	nowSeconds := int64(0)
	unlock := s.requestLocks.lock("undo:" + opID)
	defer unlock()
	s.accountMu.RLock()
	defer s.accountMu.RUnlock()
	alreadyUndone := false
	restored := store.Task{}
	feedbackRemoved := false
	feedbackRevision := 0
	var opCopy store.DismissOperation
	err := s.opts.Store.WithWriteTx(r.Context(), func(tx *sql.Tx) error {
		// Sample expiry time only after acquiring the lock and entering the
		// serialized write transaction so lock waits cannot keep an expired
		// operation valid.
		nowSeconds = s.opts.Now().Unix()
		if active := s.currentFeedbackAccount(r.Context()); active != currentAccount {
			return accountMismatchCodedErr(active)
		}
		op, err := store.GetDismissOperationByIDTx(r.Context(), tx, opID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss operation not found")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load dismiss operation")
		}
		if strings.TrimSpace(op.SourceAccount) != currentAccount {
			return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss operation not found")
		}
		opCopy = *op
		if op.State == store.DismissOperationUndone {
			alreadyUndone = true
			if active := s.currentFeedbackAccount(r.Context()); active != currentAccount {
				return accountMismatchCodedErr(active)
			}
			return nil
		}
		if nowSeconds >= op.UndoExpiresAt {
			return codedErr(http.StatusGone, "UNDO_EXPIRED", "undo window has expired")
		}
		// Original task ID must be free.
		if _, err := store.GetTaskTx(r.Context(), tx, op.TaskID); err == nil {
			return codedErr(http.StatusConflict, "TASK_CONFLICT", "original task id is already occupied")
		} else if !errors.Is(err, store.ErrNotFound) {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to check task id")
		}
		snapshotTask, err := store.ParseTaskSnapshot(op.TaskSnapshotJSON)
		if err != nil {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "dismiss task snapshot is unavailable")
		}
		if snapAccount := strings.TrimSpace(snapshotTask.SourceAccount); snapAccount != "" && snapAccount != currentAccount {
			return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss task snapshot is unavailable")
		}
		// Active dedup conflict.
		if snapshotTask.DedupHash != "" && !strings.EqualFold(strings.TrimSpace(snapshotTask.Status), "done") {
			var dupID string
			err := tx.QueryRowContext(r.Context(),
				"SELECT id FROM tasks WHERE dedup_hash = ? AND dedup_hash <> '' AND status <> 'done' LIMIT 1",
				snapshotTask.DedupHash).Scan(&dupID)
			switch {
			case err == nil:
				return codedErr(http.StatusConflict, "DUPLICATE_ACTIVE_TASK", "an active duplicate task already exists")
			case !errors.Is(err, sql.ErrNoRows):
				return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to check duplicate task")
			}
		}
		// Feedback consistency + atomic removal.
		fb, ferr := store.GetDismissFeedbackAnyTx(r.Context(), tx, op.FeedbackID)
		if ferr == nil && fb != nil {
			if strings.TrimSpace(fb.SourceAccount) != currentAccount {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
			}
			if fb.Revision != op.FeedbackRevision && !req.KeepFeedback {
				return codedErr(http.StatusConflict, "FEEDBACK_CHANGED", "dismiss feedback was modified")
			}
			if fb.Revision == op.FeedbackRevision {
				feedbackRevision = fb.Revision
				if _, derr := store.DeleteDismissFeedbackTx(r.Context(), tx, fb.ID); derr != nil {
					return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to remove dismiss feedback")
				}
				feedbackRemoved = true
			}
		} else if ferr != nil && !errors.Is(ferr, store.ErrNotFound) {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load dismiss feedback")
		}
		snapshotTask.ID = op.TaskID
		created, err := s.opts.Store.InsertTaskTx(r.Context(), tx, snapshotTask)
		if err != nil {
			if errors.Is(err, store.ErrDuplicateTask) {
				return codedErr(http.StatusConflict, "DUPLICATE_ACTIVE_TASK", "an active duplicate task already exists")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to restore task")
		}
		restored = created
		if err := store.MarkDismissOperationUndoneTx(r.Context(), tx, op.ID); err != nil {
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update dismiss operation")
		}
		if active := s.currentFeedbackAccount(r.Context()); active != currentAccount {
			return accountMismatchCodedErr(active)
		}
		return nil
	})
	if err != nil {
		if !writeAPIError(w, err) {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to undo dismiss operation")
		}
		return
	}
	if alreadyUndone {
		s.maybeMaintainDismissData(r.Context(), nowSeconds)
		writeJSON(w, http.StatusOK, undoneDismissResponse(&opCopy, true, nowSeconds))
		return
	}
	restoredRev := store.ComputeTaskRevision(restored)
	pipeline.EnrichTask(&restored, s.opts.Now())
	restored.TaskRevision = restoredRev
	s.decorateSingleTaskDisplayName(&restored)
	s.maybeMaintainDismissData(r.Context(), nowSeconds)
	s.hub.Publish("task.changed", map[string]any{
		"action": "created", "restored": true, "task": restored,
	})
	if feedbackRemoved {
		s.hub.Publish("feedback.changed", map[string]any{
			"action": "deleted", "id": opCopy.FeedbackID, "revision": feedbackRevision,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"operation_state":  store.DismissOperationUndone,
		"already_undone":   false,
		"restored":         true,
		"feedback_removed": feedbackRemoved,
		"operation_id":     opCopy.ID,
		"task_id":          opCopy.TaskID,
		"task":             restored,
		"task_revision":    restoredRev,
		"server_now":       nowSeconds,
	})
}

// ---- Feedback management API ----

func (s *Server) handleTaskDismissContext(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "missing task id")
		return
	}
	account := s.currentFeedbackAccount(r.Context())
	if account == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	task, err := s.opts.Store.GetTask(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeCoded(w, http.StatusNotFound, "NOT_FOUND", "task not found")
		} else {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load task")
		}
		return
	}
	if strings.TrimSpace(task.SourceAccount) != account {
		writeCoded(w, http.StatusNotFound, "NOT_FOUND", "task not found")
		return
	}
	payload := s.readTaskDismissContext(r.Context(), task, account)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"task_revision":  payload.TaskRevision,
		"context_status": payload.ContextStatus,
		"context_digest": payload.ContextDigest,
		"messages":       payload.Messages,
	})
}

func (s *Server) handleListDismissFeedback(w http.ResponseWriter, r *http.Request) {
	account := s.currentFeedbackAccount(r.Context())
	if account == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	q := r.URL.Query()
	limit := 20
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err != nil || n < 1 {
			writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "invalid limit")
			return
		}
		if n > 50 {
			n = 50
		}
		limit = n
	}
	offset := 0
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err != nil || n < 0 {
			writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "invalid offset")
			return
		}
		offset = n
	}
	page, err := s.opts.Store.ListDismissFeedback(r.Context(), store.DismissFeedbackFilter{
		Account: account, Now: s.opts.Now().Unix(), Limit: limit, Offset: offset,
		Talker: strings.TrimSpace(q.Get("talker")), Query: strings.TrimSpace(q.Get("q")),
	})
	if err != nil {
		writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list dismiss feedback")
		return
	}
	items := make([]dismissFeedbackView, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, buildDismissFeedbackView(item))
	}
	talks := page.Talks
	if talks == nil {
		talks = []store.DismissFeedbackTalk{}
	}
	s.maybeMaintainDismissData(r.Context(), s.opts.Now().Unix())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"items":  items,
		"total":  page.Total,
		"talks":  talks,
		"limit":  limit,
		"offset": offset,
	})
}

func (s *Server) handleGetDismissFeedback(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	account := s.currentFeedbackAccount(r.Context())
	if account == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	fb, err := s.opts.Store.GetDismissFeedback(r.Context(), id, account, s.opts.Now().Unix())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeCoded(w, http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
		} else {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load dismiss feedback")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": buildDismissFeedbackView(*fb)})
}

type patchDismissFeedbackRequest struct {
	Reason   string `json:"reason"`
	Revision int    `json:"revision"`
}

func (s *Server) handlePatchDismissFeedback(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "missing feedback id")
		return
	}
	account := s.currentFeedbackAccount(r.Context())
	if account == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	var req patchDismissFeedbackRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body")
		return
	}
	if req.Revision < 1 {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "revision must be >= 1")
		return
	}
	cleanReason, ok := cleanFeedbackReason(req.Reason)
	if !ok {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "reason must be 1..160 characters")
		return
	}
	s.accountMu.RLock()
	defer s.accountMu.RUnlock()
	if active := s.currentFeedbackAccount(r.Context()); active != account {
		s.writeAccountMismatch(w, active)
		return
	}
	nowSeconds := int64(0)
	var updated store.DismissFeedback
	err := s.opts.Store.WithWriteTx(r.Context(), func(tx *sql.Tx) error {
		nowSeconds = s.opts.Now().Unix()
		if active := s.currentFeedbackAccount(r.Context()); active != account {
			return accountMismatchCodedErr(active)
		}
		current, err := store.CheckDismissFeedbackRevisionTx(r.Context(), tx, id, account, nowSeconds, req.Revision)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
			}
			if errors.Is(err, store.ErrRevisionConflict) {
				return codedErr(http.StatusConflict, "FEEDBACK_CHANGED", "dismiss feedback was modified")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load dismiss feedback")
		}
		_ = current
		updated, err = store.UpdateDismissFeedbackReasonTx(r.Context(), tx, id, account, nowSeconds, cleanReason)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
			}
			if errors.Is(err, store.ErrRevisionConflict) {
				return codedErr(http.StatusConflict, "FEEDBACK_CHANGED", "dismiss feedback was modified")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update dismiss feedback")
		}
		if active := s.currentFeedbackAccount(r.Context()); active != account {
			return accountMismatchCodedErr(active)
		}
		return nil
	})
	if err != nil {
		if !writeAPIError(w, err) {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update dismiss feedback")
		}
		return
	}
	s.hub.Publish("feedback.changed", map[string]any{"action": "updated", "id": updated.ID, "revision": updated.Revision})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": buildDismissFeedbackView(updated)})
}

type revisionBody struct {
	Revision int `json:"revision"`
}

func (s *Server) handleDeleteDismissFeedback(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "missing feedback id")
		return
	}
	account := s.currentFeedbackAccount(r.Context())
	if account == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	var req revisionBody
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body")
		return
	}
	if req.Revision < 1 {
		if raw := strings.TrimSpace(r.URL.Query().Get("revision")); raw != "" {
			_, _ = fmt.Sscanf(raw, "%d", &req.Revision)
		}
	}
	if req.Revision < 1 {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "revision must be >= 1")
		return
	}
	s.accountMu.RLock()
	defer s.accountMu.RUnlock()
	if active := s.currentFeedbackAccount(r.Context()); active != account {
		s.writeAccountMismatch(w, active)
		return
	}
	nowSeconds := int64(0)
	var deleted store.DismissFeedback
	err := s.opts.Store.WithWriteTx(r.Context(), func(tx *sql.Tx) error {
		nowSeconds = s.opts.Now().Unix()
		if active := s.currentFeedbackAccount(r.Context()); active != account {
			return accountMismatchCodedErr(active)
		}
		current, err := store.DeleteDismissFeedbackWithRevisionTx(r.Context(), tx, id, account, nowSeconds, req.Revision)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
			}
			if errors.Is(err, store.ErrRevisionConflict) {
				return codedErr(http.StatusConflict, "FEEDBACK_CHANGED", "dismiss feedback was modified")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to delete dismiss feedback")
		}
		deleted = current
		if active := s.currentFeedbackAccount(r.Context()); active != account {
			return accountMismatchCodedErr(active)
		}
		return nil
	})
	if err != nil {
		if !writeAPIError(w, err) {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to delete dismiss feedback")
		}
		return
	}
	s.hub.Publish("feedback.changed", map[string]any{"action": "deleted", "id": deleted.ID, "revision": deleted.Revision})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": true, "id": deleted.ID})
}

func (s *Server) readFeedbackRecaptureContext(ctx context.Context, account string, fb store.DismissFeedback) (contextStatus string, messages []wechat.DismissContextMessage, digest string) {
	empty := []wechat.DismissContextMessage{}
	emptyDigest := wechat.ContextDigest(empty)
	legacy := fb.ContextStatus == store.FeedbackContextLegacyUnverified
	contextStatus = wechat.StrictContextUnavailable
	messages = empty
	if s.opts.WeChat == nil {
		if legacy {
			contextStatus = wechat.StrictContextLegacyUnverified
		}
		return contextStatus, messages, emptyDigest
	}
	res, err := s.opts.WeChat.GetStrictDismissContext(ctx, account, fb.SourceTalker, fb.SourceSeq, fb.SourceTime)
	if err != nil || res == nil {
		if legacy {
			contextStatus = wechat.StrictContextLegacyUnverified
		}
		return contextStatus, messages, emptyDigest
	}
	if res.Messages != nil {
		messages = res.Messages
	}
	contextStatus = res.ContextStatus
	if legacy {
		contextStatus = wechat.StrictContextLegacyUnverified
	}
	if contextStatus == wechat.StrictContextLegacyUnverified {
		// A legacy recapture only keeps readable snippets; otherwise empty.
		if res.ContextStatus != wechat.StrictContextCaptured {
			messages = empty
		}
	}
	digest = wechat.ContextDigest(messages)
	return contextStatus, messages, digest
}

func (s *Server) handleDismissFeedbackRecapturePreview(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	account := s.currentFeedbackAccount(r.Context())
	if account == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	s.accountMu.RLock()
	defer s.accountMu.RUnlock()
	if active := s.currentFeedbackAccount(r.Context()); active != account {
		s.writeAccountMismatch(w, active)
		return
	}
	fb, err := s.opts.Store.GetDismissFeedback(r.Context(), id, account, s.opts.Now().Unix())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeCoded(w, http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
		} else {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load dismiss feedback")
		}
		return
	}
	if fb.SourceSeq == 0 && fb.SourceTime == 0 {
		writeCoded(w, http.StatusBadRequest, "ANCHOR_UNAVAILABLE", "original anchor is unavailable")
		return
	}
	status, messages, digest := s.readFeedbackRecaptureContext(r.Context(), account, *fb)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"revision":       fb.Revision,
		"context_status": status,
		"context_digest": digest,
		"messages":       messages,
	})
}

type recaptureDismissFeedbackRequest struct {
	Revision              int    `json:"revision"`
	ExpectedContextDigest string `json:"expected_context_digest"`
	IncludeLegacyContext  bool   `json:"include_legacy_context"`
}

func (s *Server) handleDismissFeedbackRecapture(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "missing feedback id")
		return
	}
	account := s.currentFeedbackAccount(r.Context())
	if account == "" {
		writeCoded(w, http.StatusBadRequest, "ACCOUNT_UNAVAILABLE", "current WeChat account is unavailable")
		return
	}
	var req recaptureDismissFeedbackRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON body")
		return
	}
	req.ExpectedContextDigest = strings.TrimSpace(req.ExpectedContextDigest)
	if req.Revision < 1 {
		writeCoded(w, http.StatusBadRequest, "BAD_REQUEST", "revision must be >= 1")
		return
	}
	if req.ExpectedContextDigest == "" {
		writeCoded(w, http.StatusBadRequest, "EXPECTED_CONTEXT_DIGEST_REQUIRED", "expected_context_digest is required")
		return
	}
	s.accountMu.RLock()
	defer s.accountMu.RUnlock()
	if active := s.currentFeedbackAccount(r.Context()); active != account {
		s.writeAccountMismatch(w, active)
		return
	}
	nowSeconds := s.opts.Now().Unix()
	fb, err := s.opts.Store.GetDismissFeedback(r.Context(), id, account, nowSeconds)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeCoded(w, http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
		} else {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load dismiss feedback")
		}
		return
	}
	if fb.Revision != req.Revision {
		writeCoded(w, http.StatusConflict, "FEEDBACK_CHANGED", "dismiss feedback was modified")
		return
	}
	if fb.SourceSeq == 0 && fb.SourceTime == 0 {
		writeCoded(w, http.StatusBadRequest, "ANCHOR_UNAVAILABLE", "original anchor is unavailable")
		return
	}
	status, messages, digest := s.readFeedbackRecaptureContext(r.Context(), account, *fb)
	legacyRequired := fb.ContextStatus == store.FeedbackContextLegacyUnverified || status == wechat.StrictContextLegacyUnverified
	if legacyRequired {
		status = wechat.StrictContextLegacyUnverified
		if !req.IncludeLegacyContext {
			writeCoded(w, http.StatusBadRequest, "LEGACY_CONFIRM_REQUIRED", "legacy context requires explicit confirmation")
			return
		}
	}
	if digest != req.ExpectedContextDigest {
		preview := map[string]any{
			"revision":       fb.Revision,
			"context_status": status,
			"context_digest": digest,
			"messages":       messages,
		}
		writeAPIError(w, codedErrExtra(http.StatusConflict, "CONTEXT_CHANGED", "context changed; re-check the preview", map[string]any{
			"preview":        preview,
			"revision":       fb.Revision,
			"context_status": status,
			"context_digest": digest,
			"messages":       messages,
		}))
		return
	}
	contextJSON := wechat.CanonicalContextJSON(messages)
	var updated store.DismissFeedback
	err = s.opts.Store.WithWriteTx(r.Context(), func(tx *sql.Tx) error {
		nowSeconds = s.opts.Now().Unix()
		if active := s.currentFeedbackAccount(r.Context()); active != account {
			return accountMismatchCodedErr(active)
		}
		if _, err := store.CheckDismissFeedbackRevisionTx(r.Context(), tx, id, account, nowSeconds, req.Revision); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
			}
			if errors.Is(err, store.ErrRevisionConflict) {
				return codedErr(http.StatusConflict, "FEEDBACK_CHANGED", "dismiss feedback was modified")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load dismiss feedback")
		}
		updated, err = store.UpdateDismissFeedbackContextTx(r.Context(), tx, id, account, nowSeconds, contextJSON, status)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return codedErr(http.StatusNotFound, "NOT_FOUND", "dismiss feedback not found")
			}
			if errors.Is(err, store.ErrRevisionConflict) {
				return codedErr(http.StatusConflict, "FEEDBACK_CHANGED", "dismiss feedback was modified")
			}
			return codedErr(http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update dismiss feedback")
		}
		if active := s.currentFeedbackAccount(r.Context()); active != account {
			return accountMismatchCodedErr(active)
		}
		return nil
	})
	if err != nil {
		if !writeAPIError(w, err) {
			writeCoded(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to update dismiss feedback")
		}
		return
	}
	s.hub.Publish("feedback.changed", map[string]any{"action": "updated", "id": updated.ID, "revision": updated.Revision})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"item":           buildDismissFeedbackView(updated),
		"revision":       updated.Revision,
		"context_status": updated.ContextStatus,
		"context_digest": digest,
		"messages":       messages,
	})
}
