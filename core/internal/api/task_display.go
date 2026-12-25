package api

import (
	"sort"
	"strings"

	"wx-todo-studio/core/internal/store"
)

// isUnnamedRoomTask reports whether a task references a @chatroom whose
// persisted raw name is empty or equal to the raw chatroom ID, so a friendlier
// display name (real contact name or synthesized members) may be projected.
func isUnnamedRoomTask(t *store.Task) bool {
	if t == nil {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(t.SourceType), "wechat") {
		return false
	}
	talker := strings.TrimSpace(t.SourceTalker)
	if talker == "" || !strings.HasSuffix(talker, "@chatroom") {
		return false
	}
	rawName := strings.TrimSpace(t.SourceTalkerName)
	return rawName == "" || rawName == talker
}

// decorateTasksDisplayNames fills the non-persisted SourceTalkerDisplayName
// projection for @chatroom tasks whose persisted raw name is empty or the raw
// ID, using the hot immutable contact snapshot only. A real contact.db group
// name is preferred over member synthesis. It never persists or mutates
// SourceTalkerName and never blocks on SQLite I/O: a cold cache degrades
// cleanly and triggers a coalesced background warm.
func (s *Server) decorateTasksDisplayNames(tasks []store.Task) {
	if s == nil || s.opts.WeChat == nil || len(tasks) == 0 {
		return
	}
	// Fallback account may only come from explicit config; never discover or
	// pick accounts from the filesystem on the read path.
	configAccount := ""
	if s.opts.Config != nil {
		configAccount = strings.TrimSpace(s.opts.Config.Current().WeChatAccount)
	}
	taskAccounts := make([]string, len(tasks))
	byAccount := map[string][]string{}
	seen := map[string]map[string]struct{}{}
	for i := range tasks {
		t := &tasks[i]
		if !isUnnamedRoomTask(t) {
			continue
		}
		account := strings.TrimSpace(t.SourceAccount)
		if account == "" {
			account = configAccount
		}
		if account == "" {
			continue
		}
		taskAccounts[i] = account
		ids := seen[account]
		if ids == nil {
			ids = map[string]struct{}{}
			seen[account] = ids
		}
		talker := strings.TrimSpace(t.SourceTalker)
		if _, dup := ids[talker]; dup {
			continue
		}
		ids[talker] = struct{}{}
		byAccount[account] = append(byAccount[account], talker)
	}
	if len(byAccount) == 0 {
		return
	}
	accounts := make([]string, 0, len(byAccount))
	for account := range byAccount {
		accounts = append(accounts, account)
	}
	sort.Strings(accounts)
	resolved := make(map[string]map[string]string, len(accounts))
	for _, account := range accounts {
		resolved[account] = s.opts.WeChat.ResolveRoomDisplayNamesNonBlocking(account, byAccount[account])
	}
	for i := range tasks {
		account := taskAccounts[i]
		if account == "" {
			continue
		}
		talker := strings.TrimSpace(tasks[i].SourceTalker)
		if syn := strings.TrimSpace(resolved[account][talker]); syn != "" {
			tasks[i].SourceTalkerDisplayName = syn
		}
	}
}

func (s *Server) decorateSingleTaskDisplayName(task *store.Task) {
	if s == nil || task == nil {
		return
	}
	tasks := []store.Task{*task}
	s.decorateTasksDisplayNames(tasks)
	*task = tasks[0]
}
