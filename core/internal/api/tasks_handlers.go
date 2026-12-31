package api

import (
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/store"
)

func mapTaskError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "task not found")
	case errors.Is(err, store.ErrDuplicateTask):
		writeError(w, http.StatusConflict, "an active duplicate task already exists")
	case errors.Is(err, store.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "task operation failed")
	}
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := store.TaskFilter{
		Status:     q.Get("status"),
		Priority:   q.Get("priority"),
		Platform:   q.Get("platform"),
		SourceType: q.Get("source_type"),
		Search:     q.Get("q"),
		Sort:       q.Get("sort"),
		Limit:      200,
		Offset:     0,
		Now:        s.opts.Now(),
	}
	if filter.Search == "" {
		filter.Search = q.Get("search")
	}
	if filter.Search == "" {
		filter.Search = q.Get("query")
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		if n > 1000 {
			n = 1000
		}
		if n > 0 {
			filter.Limit = n
		}
	}
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid offset")
			return
		}
		filter.Offset = n
	}
	tasks, total, err := s.opts.Store.ListTasks(r.Context(), filter)
	if err != nil {
		mapTaskError(w, err)
		return
	}
	doneTotal, err := s.opts.Store.CountDoneTasks(r.Context())
	if err != nil {
		mapTaskError(w, err)
		return
	}
	now := filter.Now
	// Revisions are always computed from the persisted (pre-Enrich) fields so
	// dynamically enriched display metadata can never invalidate optimistic
	// concurrency for old rows carrying relative deadline text.
	revs := make([]string, len(tasks))
	for i := range tasks {
		revs[i] = store.ComputeTaskRevision(tasks[i])
	}
	for i := range tasks {
		pipeline.EnrichTask(&tasks[i], now)
		tasks[i].TaskRevision = revs[i]
	}
	s.decorateTasksDisplayNames(tasks)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"tasks":      tasks,
		"total":      total,
		"done_total": doneTotal,
		"count":      len(tasks),
	})
}

type createTaskRequest struct {
	Title       string `json:"title"`
	Detail      string `json:"detail"`
	Deadline    string `json:"deadline"`
	DeadlineRaw string `json:"deadline_raw"`
	DueText     string `json:"due_text"`
	Priority    string `json:"priority"`
	Status      string `json:"status"`
	Platform    string `json:"platform"`
	SourceType  string `json:"source_type"`
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var req createTaskRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		writeError(w, http.StatusBadRequest, "title must not be empty")
		return
	}
	deadline := strings.TrimSpace(req.Deadline)
	if deadline == "" {
		deadline = strings.TrimSpace(req.DeadlineRaw)
	}
	if deadline == "" {
		deadline = strings.TrimSpace(req.DueText)
	}
	now := s.opts.Now()
	task := store.Task{
		Title:      title,
		Detail:     strings.TrimSpace(req.Detail),
		Deadline:   deadline,
		Priority:   req.Priority,
		Status:     req.Status,
		Platform:   req.Platform,
		SourceType: req.SourceType,
		CreatedAt:  now.Unix(),
		UpdatedAt:  now.Unix(),
	}
	if strings.TrimSpace(task.Priority) == "" {
		task.Priority = "normal"
	}
	if strings.TrimSpace(task.Status) == "" {
		task.Status = "todo"
	}
	if strings.TrimSpace(task.Platform) == "" {
		task.Platform = "macos"
	}
	if strings.TrimSpace(task.SourceType) == "" {
		task.SourceType = "manual"
	}
	pipeline.ApplyLeadTime(&task, now)
	created, err := s.opts.Store.CreateTask(r.Context(), task)
	if err != nil {
		mapTaskError(w, err)
		return
	}
	rev := store.ComputeTaskRevision(created)
	pipeline.EnrichTask(&created, now)
	created.TaskRevision = rev
	s.hub.Publish("task.changed", map[string]any{"action": "created", "task": created})
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "task": created, "task_revision": rev})
}

type updateTaskRequest struct {
	Title       *string `json:"title"`
	Detail      *string `json:"detail"`
	Status      *string `json:"status"`
	Priority    *string `json:"priority"`
	Platform    *string `json:"platform"`
	Deadline    *string `json:"deadline"`
	DeadlineRaw *string `json:"deadline_raw"`
	DueText     *string `json:"due_text"`
}

func (s *Server) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.TrimSpace(id) == "" {
		writeError(w, http.StatusBadRequest, "missing task id")
		return
	}
	var req updateTaskRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	now := s.opts.Now()
	var newDeadline *string
	if req.Deadline != nil {
		newDeadline = req.Deadline
	} else if req.DeadlineRaw != nil {
		newDeadline = req.DeadlineRaw
	} else if req.DueText != nil {
		newDeadline = req.DueText
	}
	explicitClearDeadline := newDeadline != nil && strings.TrimSpace(*newDeadline) == ""
	needLead := req.Title != nil || req.Detail != nil || (newDeadline != nil && !explicitClearDeadline)
	// Recompute derived fields inside the serialized store transaction so
	// concurrent PATCH requests cannot overwrite them from stale reads.
	updated, err := s.opts.Store.UpdateTaskWith(r.Context(), id, func(task *store.Task) error {
		if req.Title != nil {
			task.Title = *req.Title
		}
		if req.Detail != nil {
			task.Detail = *req.Detail
		}
		if req.Status != nil {
			task.Status = *req.Status
		}
		if req.Priority != nil {
			task.Priority = *req.Priority
		}
		if req.Platform != nil {
			task.Platform = *req.Platform
		}
		if newDeadline != nil {
			task.Deadline = *newDeadline
		}
		if explicitClearDeadline {
			// Explicit deadline: "" clears all derived deadline metadata and
			// must NOT be re-inferred from title/detail.
			task.Deadline = ""
			task.DeadlineAt = 0
			task.DeadlineDate = ""
			task.DeadlineTime = ""
			task.LeadDays = 0
			task.LeadCategory = "none"
			task.EarlyStartDate = ""
		} else if needLead {
			title := strings.TrimSpace(task.Title)
			detail := strings.TrimSpace(task.Detail)
			deadline := strings.TrimSpace(task.Deadline)
			// Relative deadlines (明天/本周五) are evaluated against edit time.
			lt := pipeline.ParseLeadTime(deadline, title, detail, time.Time{}, now)
			task.DeadlineAt = lt.DeadlineAt
			task.DeadlineDate = lt.DeadlineDate
			task.DeadlineTime = lt.DeadlineTime
			task.LeadDays = lt.LeadDays
			task.LeadCategory = lt.LeadCategory
			task.EarlyStartDate = lt.EarlyStartDate
		}
		if task.DedupHash != "" && (req.Title != nil || newDeadline != nil) {
			task.DedupHash = pipeline.DedupHash(task.SourceAccount, task.SourceTalker, strings.TrimSpace(task.Title), task.DeadlineDate)
		}
		return nil
	})
	if err != nil {
		mapTaskError(w, err)
		return
	}
	rev := store.ComputeTaskRevision(updated)
	pipeline.EnrichTask(&updated, now)
	updated.TaskRevision = rev
	s.decorateSingleTaskDisplayName(&updated)
	s.hub.Publish("task.changed", map[string]any{"action": "updated", "task": updated})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "task": updated, "task_revision": rev})
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if strings.TrimSpace(id) == "" {
		writeError(w, http.StatusBadRequest, "missing task id")
		return
	}
	if err := s.opts.Store.DeleteTask(r.Context(), id); err != nil {
		mapTaskError(w, err)
		return
	}
	s.hub.Publish("task.changed", map[string]any{"action": "deleted", "id": id})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": true, "id": id})
}

func (s *Server) handleClearDone(w http.ResponseWriter, r *http.Request) {
	deleted, err := s.opts.Store.ClearDone(r.Context())
	if err != nil {
		mapTaskError(w, err)
		return
	}
	s.hub.Publish("task.changed", map[string]any{"action": "cleared", "deleted": deleted})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

type bulkTasksRequest struct {
	IDs    []string `json:"ids"`
	Action string   `json:"action"`
	Status string   `json:"status"`
}

func (s *Server) handleBulkTasks(w http.ResponseWriter, r *http.Request) {
	var req bulkTasksRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > 200 {
		writeError(w, http.StatusBadRequest, "ids must contain between 1 and 200 task ids")
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = strings.ToLower(strings.TrimSpace(req.Status))
		if action != "" && action != "done" && action != "todo" {
			writeError(w, http.StatusBadRequest, "status must be done or todo")
			return
		}
	}
	switch action {
	case "done", "todo", "delete":
	default:
		writeError(w, http.StatusBadRequest, "action must be done, todo or delete")
		return
	}
	ids := make([]string, 0, len(req.IDs))
	seen := make(map[string]struct{}, len(req.IDs))
	for _, raw := range req.IDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			writeError(w, http.StatusBadRequest, "task id must not be empty")
			return
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	affected, affectedIDs, err := s.opts.Store.BulkUpdateTasksDetailed(r.Context(), ids, action)
	if err != nil {
		mapTaskError(w, err)
		return
	}
	s.hub.Publish("task.changed", map[string]any{
		"action":       "bulk",
		"op":           action,
		"affected":     affected,
		"affected_ids": affectedIDs,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"affected":     affected,
		"affected_ids": affectedIDs,
		"action":       action,
	})
}

type dismissTaskRequest struct {
	MuteChat     bool   `json:"mute_chat"`
	NoiseKeyword string `json:"noise_keyword"`
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func (s *Server) handleDismissTask(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing task id")
		return
	}
	var req dismissTaskRequest
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// Legacy /dismiss shares the per-task_id mutex with dismiss-with-feedback.
	unlockTask := s.taskLocks.lock(id)
	defer unlockTask()
	task, err := s.opts.Store.GetTask(r.Context(), id)
	if err != nil {
		mapTaskError(w, err)
		return
	}

	mutedChat := false
	chatName := ""
	if req.MuteChat {
		chatName = strings.TrimSpace(task.SourceTalkerName)
		if chatName == "" {
			chatName = strings.TrimSpace(task.SourceTalker)
		}
		mutedChat = chatName != ""
	}
	keyword := truncateRunes(strings.TrimSpace(req.NoiseKeyword), 64)
	// Pre-validate the keyword cap before mutating anything.
	if keyword != "" {
		cur := s.opts.Config.Current()
		found := false
		for _, kw := range cur.NoiseKeywords {
			if strings.EqualFold(strings.TrimSpace(kw), keyword) {
				found = true
				break
			}
		}
		if !found && len(cur.NoiseKeywords) >= 100 {
			writeError(w, http.StatusBadRequest, "noise_keywords must contain at most 100 entries")
			return
		}
	}

	// Persist config changes before deleting the task so a config save failure
	// returns an error and leaves the task intact (no SSE emitted).
	addedKeyword := ""
	configChanged := false
	if mutedChat || keyword != "" {
		before := s.opts.Config.Current()
		updated, uerr := s.opts.Config.Update(func(c *config.Config) error {
			if mutedChat {
				c.IgnoreSessions = append(c.IgnoreSessions, chatName)
			}
			if keyword != "" {
				c.NoiseKeywords = append(c.NoiseKeywords, keyword)
			}
			return nil
		})
		if uerr != nil {
			if errors.Is(uerr, config.ErrInvalidConfig) {
				writeError(w, http.StatusBadRequest, uerr.Error())
			} else {
				writeError(w, http.StatusInternalServerError, "save config failed")
			}
			return
		}
		if keyword != "" {
			addedKeyword = keyword
		}
		configChanged = !reflect.DeepEqual(before, updated)
	}

	if err := s.opts.Store.DeleteTask(r.Context(), id); err != nil {
		mapTaskError(w, err)
		return
	}

	s.hub.Publish("task.changed", map[string]any{
		"action":    "deleted",
		"id":        id,
		"dismissed": true,
	})
	if configChanged {
		if view, verr := s.configViewFor(r.Context()); verr == nil {
			s.hub.Publish("config.changed", view)
		}
	}
	mutedChatName := ""
	if mutedChat {
		mutedChatName = chatName
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"dismissed":     true,
		"id":            id,
		"muted_chat":    mutedChatName,
		"added_keyword": addedKeyword,
	})
}

type restoreTaskRequest struct {
	RequestID        string `json:"request_id"`
	ID               string `json:"id"`
	Title            string `json:"title"`
	Detail           string `json:"detail"`
	Deadline         string `json:"deadline"`
	DeadlineRaw      string `json:"deadline_raw"`
	DueText          string `json:"due_text"`
	Priority         string `json:"priority"`
	Status           string `json:"status"`
	Platform         string `json:"platform"`
	SourceType       string `json:"source_type"`
	SourceAccount    string `json:"source_account"`
	SourceTalker     string `json:"source_talker"`
	SourceChatName   string `json:"source_chat_name"`
	SourceTalkerName string `json:"source_talker_name"`
	SourceSender     string `json:"source_sender"`
	SourceMsgSeq     int64  `json:"source_msg_seq"`
	SourceSeq        int64  `json:"source_seq"`
	SourceTime       int64  `json:"source_time"`
	OriginSourceSeq  int64  `json:"origin_source_seq"`
	OriginSourceTime int64  `json:"origin_source_time"`
	CreatedAt        int64  `json:"created_at"`
	CompletedAt      int64  `json:"completed_at"`
	DeadlineDate     string `json:"deadline_date"`
}

type restoreIdempotencyEntry struct {
	TaskID    string
	ExpiresAt int64
}

const restoreRequestTTLSeconds = int64(10 * 60)

func (s *Server) lookupRestoreRequest(requestID string, nowUnix int64) (string, bool) {
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	if s.restoreRequests == nil {
		return "", false
	}
	for id, entry := range s.restoreRequests {
		if entry.ExpiresAt <= nowUnix {
			delete(s.restoreRequests, id)
		}
	}
	entry, ok := s.restoreRequests[requestID]
	if !ok {
		return "", false
	}
	return entry.TaskID, true
}

func (s *Server) rememberRestoreRequest(requestID, taskID string, expiresAt int64) {
	if requestID == "" || taskID == "" {
		return
	}
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	if s.restoreRequests == nil {
		s.restoreRequests = map[string]restoreIdempotencyEntry{}
	}
	s.restoreRequests[requestID] = restoreIdempotencyEntry{TaskID: taskID, ExpiresAt: expiresAt}
}

func (s *Server) handleRestoreTask(w http.ResponseWriter, r *http.Request) {
	var req restoreTaskRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	requestID := strings.TrimSpace(req.RequestID)
	if len(requestID) > 256 {
		writeError(w, http.StatusBadRequest, "request_id is too long")
		return
	}
	now := s.opts.Now()
	if requestID != "" {
		unlock := s.restoreRequestLock.lock(requestID)
		defer unlock()
		if taskID, ok := s.lookupRestoreRequest(requestID, now.Unix()); ok {
			if existing, gerr := s.opts.Store.GetTask(r.Context(), taskID); gerr == nil {
				rev := store.ComputeTaskRevision(*existing)
				pipeline.EnrichTask(existing, now)
				existing.TaskRevision = rev
				s.decorateSingleTaskDisplayName(existing)
				writeJSON(w, http.StatusCreated, map[string]any{
					"ok": true, "task": existing, "task_revision": rev, "idempotent": true,
				})
				return
			} else if !errors.Is(gerr, store.ErrNotFound) {
				mapTaskError(w, gerr)
				return
			}
			// The request_id was already consumed to create a task that has
			// since been deleted. Never create a second task under a new ID.
			writeCoded(w, http.StatusConflict, "RESTORE_REQUEST_CONSUMED", "restore request_id was already consumed and the restored task no longer exists")
			return
		}
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		writeError(w, http.StatusBadRequest, "title must not be empty")
		return
	}
	deadline := strings.TrimSpace(req.Deadline)
	if deadline == "" {
		deadline = strings.TrimSpace(req.DeadlineRaw)
	}
	if deadline == "" {
		deadline = strings.TrimSpace(req.DueText)
	}
	chatName := strings.TrimSpace(req.SourceChatName)
	if chatName == "" {
		chatName = strings.TrimSpace(req.SourceTalkerName)
	}
	seq := req.SourceMsgSeq
	if seq == 0 {
		seq = req.SourceSeq
	}
	if req.CreatedAt < 0 || req.CompletedAt < 0 {
		writeError(w, http.StatusBadRequest, "created_at/completed_at must not be negative")
		return
	}
	if req.OriginSourceSeq < 0 || req.OriginSourceTime < 0 {
		writeError(w, http.StatusBadRequest, "origin_source_seq/origin_source_time must not be negative")
		return
	}
	createdAt := now.Unix()
	if req.CreatedAt > 0 {
		createdAt = req.CreatedAt
	}
	task := store.Task{
		Title:            title,
		Detail:           strings.TrimSpace(req.Detail),
		Status:           strings.TrimSpace(req.Status),
		Priority:         strings.TrimSpace(req.Priority),
		Platform:         strings.TrimSpace(req.Platform),
		SourceType:       strings.TrimSpace(req.SourceType),
		SourceAccount:    strings.TrimSpace(req.SourceAccount),
		SourceTalker:     strings.TrimSpace(req.SourceTalker),
		SourceTalkerName: chatName,
		SourceSeq:        seq,
		SourceTime:       req.SourceTime,
		OriginSourceSeq:  req.OriginSourceSeq,
		OriginSourceTime: req.OriginSourceTime,
		Deadline:         deadline,
		CreatedAt:        createdAt,
		UpdatedAt:        now.Unix(),
		CompletedAt:      req.CompletedAt,
	}
	if task.Priority == "" {
		task.Priority = "normal"
	}
	if task.Status == "" && req.CompletedAt > 0 {
		// Preserve completed_at when a caller restores a completed task
		// snapshot without explicitly repeating status=done.
		task.Status = "done"
	}
	if task.Status == "" {
		task.Status = "todo"
	}
	if task.Platform == "" {
		task.Platform = "macos"
	}
	if task.SourceType == "" {
		task.SourceType = "manual"
	}
	// Preserve the original created_at so relative deadlines ("明天") resolve
	// against the original creation time instead of shifting to today.
	pipeline.ApplyLeadTime(&task, now)
	if explicitDate := strings.TrimSpace(req.DeadlineDate); explicitDate != "" {
		task.DeadlineDate = explicitDate
	}
	if task.SourceTalker != "" {
		task.DedupHash = pipeline.DedupHash(task.SourceAccount, task.SourceTalker, task.Title, task.DeadlineDate)
	}

	// Reuse the supplied snapshot ID when it is free; otherwise fall back to a
	// fresh ULID.
	taskID := strings.TrimSpace(req.ID)
	if taskID != "" {
		if _, gerr := s.opts.Store.GetTask(r.Context(), taskID); gerr == nil {
			taskID = ""
		} else if !errors.Is(gerr, store.ErrNotFound) {
			mapTaskError(w, gerr)
			return
		}
	}
	task.ID = taskID
	created, err := s.opts.Store.CreateTask(r.Context(), task)
	if err != nil {
		var de *store.DuplicateTaskError
		if task.ID != "" && errors.As(err, &de) && (de.ExistingID == "" || de.ExistingID == task.ID) {
			task.ID = ""
			created, err = s.opts.Store.CreateTask(r.Context(), task)
		}
	}
	if err != nil {
		mapTaskError(w, err)
		return
	}
	if requestID != "" {
		s.rememberRestoreRequest(requestID, created.ID, now.Unix()+restoreRequestTTLSeconds)
	}
	rev := store.ComputeTaskRevision(created)
	pipeline.EnrichTask(&created, now)
	created.TaskRevision = rev
	s.decorateSingleTaskDisplayName(&created)
	s.hub.Publish("task.changed", map[string]any{
		"action":   "created",
		"restored": true,
		"task":     created,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "task": created, "task_revision": rev})
}
