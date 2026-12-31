package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

func (s *Server) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/tasks", s.handleListTasks)
	mux.HandleFunc("POST /v1/tasks", s.handleCreateTask)
	mux.HandleFunc("POST /v1/tasks/clear-done", s.handleClearDone)
	mux.HandleFunc("POST /v1/tasks/bulk", s.handleBulkTasks)
	mux.HandleFunc("POST /v1/tasks/restore", s.handleRestoreTask)
	mux.HandleFunc("GET /v1/tasks/digest", s.handleTasksDigest)
	mux.HandleFunc("PATCH /v1/tasks/{id}", s.handleUpdateTask)
	mux.HandleFunc("DELETE /v1/tasks/{id}", s.handleDeleteTask)
	mux.HandleFunc("POST /v1/tasks/{id}/dismiss", s.handleDismissTask)
	mux.HandleFunc("POST /v1/tasks/{id}/dismiss-with-feedback", s.handleDismissWithFeedback)
	mux.HandleFunc("GET /v1/tasks/{id}/dismiss-context", s.handleTaskDismissContext)
	mux.HandleFunc("POST /v1/dismiss-operations/{id}/undo", s.handleUndoDismissOperation)
	mux.HandleFunc("GET /v1/dismiss-feedback", s.handleListDismissFeedback)
	mux.HandleFunc("GET /v1/dismiss-feedback/{id}", s.handleGetDismissFeedback)
	mux.HandleFunc("PATCH /v1/dismiss-feedback/{id}", s.handlePatchDismissFeedback)
	mux.HandleFunc("DELETE /v1/dismiss-feedback/{id}", s.handleDeleteDismissFeedback)
	mux.HandleFunc("GET /v1/dismiss-feedback/{id}/recapture-preview", s.handleDismissFeedbackRecapturePreview)
	mux.HandleFunc("POST /v1/dismiss-feedback/{id}/recapture", s.handleDismissFeedbackRecapture)
	mux.HandleFunc("GET /v1/tasks/{id}/context", s.handleTaskContext)
	mux.HandleFunc("POST /v1/sync", s.handleStartSync)
	mux.HandleFunc("GET /v1/sync/runs", s.handleListSyncRuns)
	mux.HandleFunc("GET /v1/sync/runs/{id}", s.handleGetSyncRun)
	mux.HandleFunc("GET /v1/sync/coverage", s.handleSyncCoverage)
	mux.HandleFunc("GET /v1/wechat/status", s.handleWeChatStatus)
	mux.HandleFunc("GET /v1/wechat/sessions", s.handleWeChatSessions)
	mux.HandleFunc("POST /v1/wechat/decrypt", s.handleWeChatDecrypt)
	mux.HandleFunc("POST /v1/wechat/keys/import-legacy", s.handleImportLegacyKeys)
	mux.HandleFunc("POST /v1/wechat/keys", s.handleSaveWeChatKeys)
	mux.HandleFunc("POST /v1/wechat/image-key", s.handleSetWeChatImageKey)
	mux.HandleFunc("POST /v1/wechat/image-key/auto", s.handleAutoWeChatImageKey)
	mux.HandleFunc("GET /v1/wechat/images/{id}", s.handleGetWeChatImage)
	mux.HandleFunc("GET /v1/chat/search", s.handleChatSearch)
	mux.HandleFunc("GET /v1/chat/history", s.handleChatHistory)
	mux.HandleFunc("GET /v1/chat/contacts", s.handleChatContacts)
	mux.HandleFunc("GET /v1/config", s.handleGetConfig)
	mux.HandleFunc("PUT /v1/config", s.handlePutConfig)
	mux.HandleFunc("POST /v1/reminders/sync", s.handleRemindersSync)
	mux.HandleFunc("POST /v1/llm/test", s.handleLLMTest)
	mux.HandleFunc("GET /v1/events", s.handleEvents)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	const maxBody = 1 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return err
		}
		return errors.New("invalid JSON body")
	}
	// Reject trailing garbage after the JSON document.
	var extra any
	if err := dec.Decode(&extra); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return errors.New("invalid JSON body")
	}
	return errors.New("invalid JSON body")
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	err := decodeJSONBody(w, r, dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	syncRunning := false
	if s.opts.Orchestrator != nil {
		syncRunning, _ = s.opts.Orchestrator.Running()
	}
	now := s.opts.Now()
	uptime := now.Sub(s.startedAt)
	if uptime < 0 {
		uptime = 0
	}
	deferredSessions := 0
	lastRunDeferred := 0
	if s.opts.Store != nil {
		if cov, err := s.opts.Store.GetSyncCoverage(r.Context(), s.activeSyncAccount(r.Context())); err == nil {
			deferredSessions = cov.DeferredSessions
			lastRunDeferred = cov.LastRunSessionsDeferred
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                         true,
		"status":                     "ok",
		"version":                    s.opts.Version,
		"started_at":                 s.startedAt.Unix(),
		"uptime_sec":                 int64(uptime.Seconds()),
		"sync_running":               syncRunning,
		"time":                       now.Unix(),
		"deferred_sessions":          deferredSessions,
		"last_run_sessions_deferred": lastRunDeferred,
		"capabilities": map[string]any{
			"dismiss_feedback": 1,
			"dismiss_undo":     1,
		},
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	hub := s.hub
	id, ch := hub.subscribe()
	defer hub.unsubscribe(id)

	hello, _ := json.Marshal(map[string]any{
		"ok":         true,
		"version":    s.opts.Version,
		"started_at": s.startedAt.Unix(),
		"time":       s.opts.Now().Unix(),
	})
	if err := writeSSE(w, flusher, "hello", hello); err != nil {
		return
	}
	ticker := time.NewTicker(s.opts.Heartbeat)
	defer ticker.Stop()
	closedCh := hub.closedSignal()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-closedCh:
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := writeSSE(w, flusher, ev.Name, ev.Data); err != nil {
				return
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
