package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/reminders"
	"wx-todo-studio/core/internal/store"
)

type remindersSyncRequest struct {
	Force    bool   `json:"force"`
	ListName string `json:"list_name"`
}

const remindersPermissionHint = "macOS Automation permission may be required: open System Settings > Privacy & Security > Automation and allow Reminders for core-daemon (or the terminal running it), then retry."

func (s *Server) handleRemindersSync(w http.ResponseWriter, r *http.Request) {
	cfg := s.opts.Config.Current()
	var req remindersSyncRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	listName := cfg.RemindersListName
	if raw := strings.TrimSpace(req.ListName); raw != "" {
		normalized := config.NormalizeReminderListName(raw)
		if utf8.RuneCountInString(normalized) > config.MaxRemindersListNameRunes {
			writeError(w, http.StatusBadRequest, "reminders_list_name must be at most 64 characters")
			return
		}
		listName = normalized
	}
	listName = config.NormalizeReminderListName(listName)

	// Opt-in contract: unless config explicitly enables Reminders or the
	// caller forces a one-off sync, never spawn osascript.
	if !cfg.RemindersEnabled && !req.Force {
		writeJSON(w, http.StatusOK, reminders.SyncReport{
			OK:       true,
			Enabled:  false,
			ListName: listName,
		})
		return
	}
	if s.opts.Reminders == nil {
		writeError(w, http.StatusServiceUnavailable, "reminders sync engine unavailable")
		return
	}
	tasks, _, err := s.opts.Store.ListTasks(r.Context(), store.TaskFilter{})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load tasks")
		return
	}
	report, syncErr := s.opts.Reminders.Sync(r.Context(), listName, tasks)
	if syncErr != nil {
		hint := remindersPermissionHint
		if errors.Is(syncErr, reminders.ErrPermissionDenied) {
			hint = "macOS Automation permission denied: grant Reminders access in System Settings > Privacy & Security > Automation for core-daemon (or your terminal), then retry."
		}
		msg := reminders.SanitizeError(syncErr)
		if msg == "" {
			msg = "reminders sync failed"
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":        false,
			"enabled":   cfg.RemindersEnabled,
			"list_name": listName,
			"error":     msg,
			"hint":      hint,
		})
		return
	}
	if report == nil {
		report = &reminders.SyncReport{OK: true, Enabled: true, ListName: listName}
	}
	writeJSON(w, http.StatusOK, report)
}
