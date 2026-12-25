package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"wx-todo-studio/core/internal/wechat"
)

type taskContextResponse struct {
	OK         bool                    `json:"ok"`
	Available  bool                    `json:"available"`
	Reason     string                  `json:"reason,omitempty"`
	TaskID     string                  `json:"task_id"`
	Talker     string                  `json:"talker"`
	TalkerName string                  `json:"talker_name"`
	Messages   []wechat.ContextMessage `json:"messages"`
}

// parseContextWindowParam parses an optional before/after query parameter,
// applying the default when absent and clamping the value to 0..20.
func parseContextWindowParam(raw string, def int) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	if n < 0 {
		n = 0
	}
	if n > 20 {
		n = 20
	}
	return n, true
}

func (s *Server) writeTaskContextUnavailable(w http.ResponseWriter, taskID, reason, talker, talkerName string) {
	writeJSON(w, http.StatusOK, taskContextResponse{
		OK:         true,
		Available:  false,
		Reason:     reason,
		TaskID:     taskID,
		Talker:     talker,
		TalkerName: talkerName,
		Messages:   []wechat.ContextMessage{},
	})
}

// taskContextFallbackName keeps a real display name when present, and for a
// @chatroom that would otherwise show its raw ID it projects the real
// contact.db group name or synthesized member list from a hot contact snapshot
// when available.
func (s *Server) taskContextFallbackName(explicitAccount, talker, current string) string {
	talker = strings.TrimSpace(talker)
	name := strings.TrimSpace(current)
	if name != "" && name != talker {
		return name
	}
	if s == nil || s.opts.WeChat == nil || talker == "" || !strings.HasSuffix(talker, "@chatroom") {
		return name
	}
	account := strings.TrimSpace(explicitAccount)
	if account == "" && s.opts.Config != nil {
		account = strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
	}
	if account == "" {
		return name
	}
	if resolved := s.opts.WeChat.ResolveRoomDisplayNamesNonBlocking(account, []string{talker}); resolved[talker] != "" {
		return resolved[talker]
	}
	return name
}

func (s *Server) handleTaskContext(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing task id")
		return
	}
	q := r.URL.Query()
	before, ok := parseContextWindowParam(q.Get("before"), 5)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid before")
		return
	}
	after, ok := parseContextWindowParam(q.Get("after"), 3)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid after")
		return
	}

	task, err := s.opts.Store.GetTask(r.Context(), id)
	if err != nil {
		mapTaskError(w, err)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(task.SourceType), "wechat") || strings.TrimSpace(task.SourceTalker) == "" {
		s.writeTaskContextUnavailable(w, task.ID, "manual_task", "", "")
		return
	}

	talker := strings.TrimSpace(task.SourceTalker)
	fallbackName := strings.TrimSpace(task.SourceTalkerName)
	if s.opts.WeChat == nil {
		s.writeTaskContextUnavailable(w, task.ID, "wechat_not_decrypted", talker, fallbackName)
		return
	}
	fallbackName = s.taskContextFallbackName(task.SourceAccount, talker, fallbackName)

	result, err := s.opts.WeChat.GetContextAround(
		r.Context(), task.SourceAccount, talker, task.SourceSeq, task.SourceTime, before, after,
	)
	if err != nil {
		switch {
		case errors.Is(err, wechat.ErrNotDecrypted),
			errors.Is(err, wechat.ErrNoAccounts),
			errors.Is(err, wechat.ErrAccountNotFound):
			s.writeTaskContextUnavailable(w, task.ID, "wechat_not_decrypted", talker, fallbackName)
		default:
			writeError(w, http.StatusInternalServerError, "failed to read task context")
		}
		return
	}

	talkerName := strings.TrimSpace(result.TalkerName)
	if talkerName == "" || talkerName == talker {
		talkerName = s.taskContextFallbackName(task.SourceAccount, talker, fallbackName)
	}
	if talkerName == "" {
		talkerName = talker
	}
	messages := result.Messages
	if messages == nil {
		messages = []wechat.ContextMessage{}
	}
	writeJSON(w, http.StatusOK, taskContextResponse{
		OK:         true,
		Available:  true,
		TaskID:     task.ID,
		Talker:     talker,
		TalkerName: talkerName,
		Messages:   messages,
	})
}
