package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/store"
)

type startSyncRequest struct {
	Mode          string `json:"mode"`
	LookbackHours int    `json:"lookback_hours"`
	ForceDecrypt  bool   `json:"force_decrypt"`
	Wxid          string `json:"wxid"`
}

func (s *Server) handleStartSync(w http.ResponseWriter, r *http.Request) {
	if s.opts.Orchestrator == nil {
		writeError(w, http.StatusServiceUnavailable, "sync engine unavailable")
		return
	}
	var req startSyncRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	run, err := s.opts.Orchestrator.StartSync(pipeline.SyncRequest{
		Mode:          req.Mode,
		LookbackHours: req.LookbackHours,
		Trigger:       "manual",
		ForceDecrypt:  req.ForceDecrypt,
		Wxid:          req.Wxid,
	})
	if err != nil {
		var inProgress *pipeline.SyncInProgressError
		switch {
		case errors.Is(err, pipeline.ErrSyncInProgress) && errors.As(err, &inProgress):
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":     false,
				"error":  "sync already in progress",
				"run_id": inProgress.RunID,
			})
		case errors.Is(err, store.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, pipeline.ErrShuttingDown):
			writeError(w, http.StatusServiceUnavailable, "daemon is shutting down")
		default:
			writeError(w, http.StatusInternalServerError, "failed to start sync")
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":     true,
		"run_id": run.ID,
		"status": run.Status,
		"mode":   run.Mode,
	})
}

func (s *Server) handleListSyncRuns(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		if n > 200 {
			n = 200
		}
		limit = n
	}
	runs, err := s.opts.Store.ListSyncRuns(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list sync runs")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "runs": runs})
}

// activeSyncAccount resolves the configured active WeChat account, falling
// back to the primary discovered account.
func (s *Server) activeSyncAccount(ctx context.Context) string {
	if s.opts.Config != nil {
		if wx := strings.TrimSpace(s.opts.Config.Current().WeChatAccount); wx != "" {
			return wx
		}
	}
	if s.opts.WeChat != nil {
		if acc, err := s.opts.WeChat.ResolveAccount(""); err == nil && acc != nil {
			return strings.TrimSpace(acc.Wxid)
		}
	}
	return ""
}

func (s *Server) handleSyncCoverage(w http.ResponseWriter, r *http.Request) {
	if s.opts.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	account := s.activeSyncAccount(r.Context())
	cov, err := s.opts.Store.GetSyncCoverage(r.Context(), account)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load sync coverage")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                         true,
		"account":                    account,
		"deferred_sessions":          cov.DeferredSessions,
		"failed_sessions":            cov.FailedSessions,
		"oldest_deferred_at":         cov.OldestDeferredAt,
		"skipped_voice_total":        cov.SkippedVoiceTotal,
		"last_run_sessions_deferred": cov.LastRunSessionsDeferred,
		"last_run_skipped_voice":     cov.LastRunSkippedVoice,
	})
}

func (s *Server) handleGetSyncRun(w http.ResponseWriter, r *http.Request) {
	if s.opts.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "invalid sync run id")
		return
	}
	run, err := s.opts.Store.GetSyncRun(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "sync run not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load sync run")
		return
	}
	// Return the canonical run envelope plus top-level run fields so both
	// nested and flat read-only consumers see terminal counters.
	resp := map[string]any{"ok": true, "run": run}
	if raw, merr := json.Marshal(run); merr == nil {
		var flat map[string]any
		if json.Unmarshal(raw, &flat) == nil {
			for k, v := range flat {
				if _, exists := resp[k]; !exists {
					resp[k] = v
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
