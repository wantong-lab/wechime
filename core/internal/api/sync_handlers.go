package api

import (
	"errors"
	"net/http"
	"strconv"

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
