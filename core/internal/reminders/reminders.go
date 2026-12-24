// Package reminders implements opt-in one-way local synchronization from
// local todo tasks to Apple Reminders.app via fixed static AppleScripts.
//
// Security contract:
//   - Task/list text is NEVER interpolated into AppleScript source.
//   - Every call executes /usr/bin/osascript -e <fixed script> -- <argv...>
//     with a bounded per-call timeout and explicit context cancellation.
//   - All task text is scrubbed with redact.Scrub and control-char sanitized
//     before it reaches argv.
package reminders

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/store"
)

const (
	osascriptBinary = "/usr/bin/osascript"

	defaultOSAScriptTimeout = 10 * time.Second
	maxActiveTasksPerSync   = 100
	maxReminderTitleRunes   = 240
	maxReminderNotesRunes   = 2000
	maxReminderIDRunes      = 512
	maxErrorRunes           = 240
)

// ErrPermissionDenied indicates macOS Automation permission was refused for
// Reminders.app (AppleScript error -1743).
var ErrPermissionDenied = errors.New(
	"reminders: macOS Automation permission denied for Reminders.app; grant access in System Settings > Privacy & Security > Automation",
)

// Fixed AppleScript programs. User/task data is passed only as argv items.
const (
	ensureListScript = `on run argv
	set listName to item 1 of argv
	tell application "Reminders"
		if not (exists list listName) then
			make new list with properties {name:listName}
		end if
	end tell
	return "OK"
end run`

	createReminderScript = `on run argv
	set listName to item 1 of argv
	set reminderName to item 2 of argv
	set reminderBody to item 3 of argv
	set dueUnix to (item 4 of argv) as integer
	set nowUnix to (item 5 of argv) as integer
	set prio to (item 6 of argv) as integer
	tell application "Reminders"
		set theList to list listName
		set theReminder to make new reminder at end of theList with properties {name:reminderName, body:reminderBody, priority:prio}
		if dueUnix > 0 then
			set due date of theReminder to ((current date) + (dueUnix - nowUnix))
		end if
		return (id of theReminder as text)
	end tell
end run`

	updateReminderScript = `on run argv
	set listName to item 1 of argv
	set targetID to item 2 of argv
	set reminderName to item 3 of argv
	set reminderBody to item 4 of argv
	set dueUnix to (item 5 of argv) as integer
	set nowUnix to (item 6 of argv) as integer
	set prio to (item 7 of argv) as integer
	tell application "Reminders"
		set theList to list listName
		repeat with r in (every reminder of theList)
			if (id of r as text) is targetID then
				set name of r to reminderName
				set body of r to reminderBody
				set priority of r to prio
				set completed of r to false
				if dueUnix > 0 then
					set due date of r to ((current date) + (dueUnix - nowUnix))
				else
					try
						set due date of r to missing value
					end try
				end if
				return "UPDATED"
			end if
		end repeat
	end tell
	return "MISSING"
end run`

	completeReminderScript = `on run argv
	set listName to item 1 of argv
	set targetID to item 2 of argv
	tell application "Reminders"
		set theList to list listName
		repeat with r in (every reminder of theList)
			if (id of r as text) is targetID then
				set completed of r to true
				return "COMPLETED"
			end if
		end repeat
	end tell
	return "MISSING"
end run`
)

// Runner executes one fixed AppleScript program with positional argv items.
type Runner interface {
	Run(ctx context.Context, script string, args []string) (string, error)
}

// OsascriptRunner executes /usr/bin/osascript -e <script> -- <args...>.
type OsascriptRunner struct {
	// Timeout bounds each osascript process; default 10s.
	Timeout time.Duration
}

// Run executes script with args passed strictly as argv after "--". It never
// uses a shell and never forwards stdout/stderr except a bounded sanitized
// error summary.
func (r OsascriptRunner) Run(ctx context.Context, script string, args []string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultOSAScriptTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	argv := make([]string, 0, len(args)+3)
	argv = append(argv, "-e", script, "--")
	argv = append(argv, args...)
	cmd := exec.CommandContext(runCtx, osascriptBinary, argv...)
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("reminders: osascript canceled: %w", ctxErr)
		}
		if runCtx.Err() != nil {
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				return "", fmt.Errorf("reminders: osascript timed out after %s: %w", timeout, context.DeadlineExceeded)
			}
			return "", fmt.Errorf("reminders: osascript canceled: %w", runCtx.Err())
		}
		msg := sanitizeErrorText(stderr.String())
		if msg == "" {
			msg = sanitizeErrorText(err.Error())
		}
		if isPermissionDeniedText(msg) {
			return "", fmt.Errorf("%w: %s", ErrPermissionDenied, msg)
		}
		return "", fmt.Errorf("reminders: osascript failed: %s", msg)
	}
	return strings.TrimSpace(string(out)), nil
}

// SyncReport summarizes one opt-in Reminders synchronization pass.
type SyncReport struct {
	OK        bool     `json:"ok"`
	Enabled   bool     `json:"enabled"`
	ListName  string   `json:"list_name"`
	Created   int      `json:"created"`
	Updated   int      `json:"updated"`
	Completed int      `json:"completed"`
	Skipped   int      `json:"skipped"`
	Errors    []string `json:"errors,omitempty"`
}

// SyncEngine is satisfied by *Syncer; API and orchestrator depend on this
// interface for test injection.
type SyncEngine interface {
	Sync(ctx context.Context, listName string, tasks []store.Task) (*SyncReport, error)
}

// Syncer performs idempotent one-way local sync of tasks into Apple Reminders.
type Syncer struct {
	Store  *store.Store
	Runner Runner
	Now    func() time.Time

	mu sync.Mutex
}

// NewSyncer creates a Syncer with default wall-clock time.
func NewSyncer(st *store.Store, runner Runner) *Syncer {
	return &Syncer{Store: st, Runner: runner, Now: time.Now}
}

// Sync creates/updates Reminders for active tasks (capped at 100 per sync) and
// completes reminders whose linked tasks are done or gone. Every task text
// passed to Reminders is scrubbed and control-char sanitized. It returns a
// report alongside any fatal error (for example permission denied/timeout).
func (s *Syncer) Sync(ctx context.Context, listName string, tasks []store.Task) (*SyncReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || s.Store == nil {
		return nil, errors.New("reminders: store is required")
	}
	if s.Runner == nil {
		return nil, errors.New("reminders: runner is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	nowFn := s.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	list := config.NormalizeReminderListName(redact.Scrub(listName))
	if utf8.RuneCountInString(list) > config.MaxRemindersListNameRunes {
		return nil, fmt.Errorf("%w: reminders list name must be at most %d characters", store.ErrInvalidInput, config.MaxRemindersListNameRunes)
	}
	report := &SyncReport{OK: true, Enabled: true, ListName: list}
	if err := ctx.Err(); err != nil {
		report.OK = false
		return report, err
	}
	if err := s.ensureList(ctx, list); err != nil {
		return s.fail(report, err)
	}

	// Reload authoritative tasks and reminder links INSIDE the sync mutex so
	// stale caller snapshots can never resurrect changed/deleted tasks.
	reloadTasks := func() ([]store.Task, error) {
		live, _, err := s.Store.ListTasks(ctx, store.TaskFilter{})
		if err != nil {
			return nil, err
		}
		return live, nil
	}
	reloadLinks := func() (map[string]store.ReminderLink, error) {
		links, err := s.Store.ListReminderLinks(ctx)
		if err != nil {
			return nil, err
		}
		byTask := make(map[string]store.ReminderLink, len(links))
		for _, l := range links {
			byTask[l.TaskID] = l
		}
		return byTask, nil
	}
	buildTasksByID := func(list []store.Task) map[string]store.Task {
		byID := make(map[string]store.Task, len(list))
		for _, t := range list {
			id := strings.TrimSpace(t.ID)
			if id == "" {
				continue
			}
			byID[id] = t
		}
		return byID
	}

	var err error
	tasks, err = reloadTasks()
	if err != nil {
		report.OK = false
		return report, err
	}
	linkByTask, err := reloadLinks()
	if err != nil {
		report.OK = false
		return report, err
	}

	active := make([]store.Task, 0, len(tasks))
	for _, t := range tasks {
		if strings.TrimSpace(t.ID) == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(t.Status), "done") {
			continue
		}
		active = append(active, t)
	}
	nowUnix := nowFn().Unix()
	// The 100-item batch cap counts only actual created/updated/completed
	// operations; unchanged skips do not consume the budget.
	ops := 0
	for _, t := range active {
		if err := ctx.Err(); err != nil {
			report.OK = false
			return report, err
		}
		title := sanitizeReminderText(t.Title, maxReminderTitleRunes)
		if title == "" {
			report.Errors = append(report.Errors, "skipped task with empty title")
			continue
		}
		notes := sanitizeReminderText(t.Detail, maxReminderNotesRunes)
		priority := normalizePriorityLabel(t.Priority)
		dueUnix := t.DeadlineAt
		if dueUnix < 0 {
			dueUnix = 0
		}
		hash := reminderContentHash(title, notes, dueUnix, priority, list)
		link, linked := linkByTask[t.ID]
		switch {
		case !linked || link.ReminderID == "" || strings.TrimSpace(link.ListName) != list:
			if ops >= maxActiveTasksPerSync {
				report.Skipped++
				continue
			}
			id, cerr := s.createReminder(ctx, list, title, notes, dueUnix, nowUnix, priority)
			if cerr != nil {
				return s.fail(report, cerr)
			}
			next := store.ReminderLink{
				TaskID: t.ID, ReminderID: id, ListName: list,
				LastStatus: "todo", LastHash: hash, UpdatedAt: nowUnix,
			}
			if err := s.Store.UpsertReminderLink(ctx, next); err != nil {
				report.OK = false
				return report, err
			}
			linkByTask[t.ID] = next
			ops++
			report.Created++
		case link.LastHash != hash || link.LastStatus != "todo":
			if ops >= maxActiveTasksPerSync {
				report.Skipped++
				continue
			}
			resp, uerr := s.updateReminder(ctx, list, link.ReminderID, title, notes, dueUnix, nowUnix, priority)
			if uerr != nil {
				return s.fail(report, uerr)
			}
			if resp == "MISSING" {
				id, cerr := s.createReminder(ctx, list, title, notes, dueUnix, nowUnix, priority)
				if cerr != nil {
					return s.fail(report, cerr)
				}
				next := store.ReminderLink{
					TaskID: t.ID, ReminderID: id, ListName: list,
					LastStatus: "todo", LastHash: hash, UpdatedAt: nowUnix,
				}
				if err := s.Store.UpsertReminderLink(ctx, next); err != nil {
					report.OK = false
					return report, err
				}
				linkByTask[t.ID] = next
			} else {
				next := store.ReminderLink{
					TaskID: t.ID, ReminderID: link.ReminderID, ListName: list,
					LastStatus: "todo", LastHash: hash, UpdatedAt: nowUnix,
				}
				if err := s.Store.UpsertReminderLink(ctx, next); err != nil {
					report.OK = false
					return report, err
				}
				linkByTask[t.ID] = next
			}
			ops++
			report.Updated++
		default:
			report.Skipped++
		}
	}

	// Reload authoritative tasks + links again before deciding any reminder is
	// orphaned/deleted so deletions/completions that happened during the active
	// pass are honored and stale caller snapshots never leak through.
	tasks, err = reloadTasks()
	if err != nil {
		report.OK = false
		return report, err
	}
	linkByTask, err = reloadLinks()
	if err != nil {
		report.OK = false
		return report, err
	}
	tasksByID := buildTasksByID(tasks)
	linkIDs := make([]string, 0, len(linkByTask))
	for id := range linkByTask {
		linkIDs = append(linkIDs, id)
	}
	sort.Strings(linkIDs)
	for _, taskID := range linkIDs {
		link := linkByTask[taskID]
		if link.LastStatus == "done" || link.ReminderID == "" {
			continue
		}
		task, exists := tasksByID[taskID]
		if exists && !strings.EqualFold(strings.TrimSpace(task.Status), "done") {
			// Task still exists and is active.
			continue
		}
		if ops >= maxActiveTasksPerSync {
			report.Skipped++
			continue
		}
		if err := ctx.Err(); err != nil {
			report.OK = false
			return report, err
		}
		completeList := strings.TrimSpace(link.ListName)
		if completeList == "" {
			completeList = list
		}
		completeList = config.NormalizeReminderListName(redact.Scrub(completeList))
		resp, cerr := s.completeReminder(ctx, completeList, link.ReminderID)
		if cerr != nil {
			return s.fail(report, cerr)
		}
		if resp != "COMPLETED" && resp != "MISSING" {
			return s.fail(report, fmt.Errorf("reminders: unexpected completion response"))
		}
		next := link
		next.ListName = strings.TrimSpace(link.ListName)
		if next.ListName == "" {
			next.ListName = list
		}
		next.LastStatus = "done"
		next.UpdatedAt = nowUnix
		if err := s.Store.UpsertReminderLink(ctx, next); err != nil {
			report.OK = false
			return report, err
		}
		linkByTask[taskID] = next
		ops++
		report.Completed++
	}
	return report, nil
}

func (s *Syncer) fail(report *SyncReport, err error) (*SyncReport, error) {
	report.OK = false
	if msg := SanitizeError(err); msg != "" {
		report.Errors = append(report.Errors, msg)
	}
	return report, err
}

func (s *Syncer) run(ctx context.Context, script string, args []string) (string, error) {
	out, err := s.Runner.Run(ctx, script, args)
	if err != nil {
		return "", safeRunnerError(err)
	}
	return strings.TrimSpace(out), nil
}

func safeRunnerError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrPermissionDenied) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("reminders: osascript canceled: %w", context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("reminders: osascript timed out: %w", context.DeadlineExceeded)
	}
	msg := SanitizeError(err)
	if msg == "" {
		msg = "reminders runner failed"
	}
	if isPermissionDeniedText(msg) {
		return fmt.Errorf("%w: %s", ErrPermissionDenied, msg)
	}
	if strings.HasPrefix(msg, "reminders:") {
		return errors.New(msg)
	}
	return errors.New("reminders: " + msg)
}

func (s *Syncer) ensureList(ctx context.Context, list string) error {
	resp, err := s.run(ctx, ensureListScript, []string{list})
	if err != nil {
		return err
	}
	if resp != "OK" {
		return errors.New("reminders: ensure list failed")
	}
	return nil
}

func (s *Syncer) createReminder(ctx context.Context, list, title, notes string, dueUnix, nowUnix int64, priority string) (string, error) {
	resp, err := s.run(ctx, createReminderScript, []string{
		list,
		title,
		notes,
		strconv.FormatInt(dueUnix, 10),
		strconv.FormatInt(nowUnix, 10),
		strconv.Itoa(priorityNumber(priority)),
	})
	if err != nil {
		return "", err
	}
	if !validReminderID(resp) {
		return "", errors.New("reminders: create reminder returned an invalid id")
	}
	return resp, nil
}

func (s *Syncer) updateReminder(ctx context.Context, list, reminderID, title, notes string, dueUnix, nowUnix int64, priority string) (string, error) {
	if !validReminderID(reminderID) {
		return "", errors.New("reminders: invalid reminder id")
	}
	resp, err := s.run(ctx, updateReminderScript, []string{
		list,
		reminderID,
		title,
		notes,
		strconv.FormatInt(dueUnix, 10),
		strconv.FormatInt(nowUnix, 10),
		strconv.Itoa(priorityNumber(priority)),
	})
	if err != nil {
		return "", err
	}
	switch resp {
	case "UPDATED", "MISSING":
		return resp, nil
	default:
		return "", errors.New("reminders: update reminder failed")
	}
}

func (s *Syncer) completeReminder(ctx context.Context, list, reminderID string) (string, error) {
	if !validReminderID(reminderID) {
		return "", errors.New("reminders: invalid reminder id")
	}
	resp, err := s.run(ctx, completeReminderScript, []string{list, reminderID})
	if err != nil {
		return "", err
	}
	switch resp {
	case "COMPLETED", "MISSING":
		return resp, nil
	default:
		return "", errors.New("reminders: complete reminder failed")
	}
}

func validReminderID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || utf8.RuneCountInString(id) > maxReminderIDRunes {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func normalizePriorityLabel(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "high", "urgent":
		return "high"
	case "low":
		return "low"
	default:
		return "normal"
	}
}

// priorityNumber maps local priority to Reminders priority integers
// (0 none, 1-4 high, 5 medium, 6-9 low).
func priorityNumber(label string) int {
	switch label {
	case "high":
		return 1
	case "low":
		return 9
	default:
		return 5
	}
}

func reminderContentHash(title, notes string, deadlineAt int64, priority, listName string) string {
	h := sha256.New()
	var lenBuf [8]byte
	writeStr := func(v string) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(v)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(v))
	}
	writeStr(title)
	writeStr(notes)
	binary.BigEndian.PutUint64(lenBuf[:], uint64(deadlineAt))
	_, _ = h.Write(lenBuf[:])
	writeStr(priority)
	writeStr(listName)
	return hex.EncodeToString(h.Sum(nil))
}

// sanitizeReminderText scrubs secrets and removes control characters (keeping
// single-line text) before a value is passed to osascript argv or hashed.
func sanitizeReminderText(s string, maxRunes int) string {
	s = redact.Scrub(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	s = strings.Join(strings.Fields(b.String()), " ")
	if maxRunes > 0 {
		if r := []rune(s); len(r) > maxRunes {
			s = string(r[:maxRunes])
		}
	}
	return s
}

// SanitizeError returns a bounded, secret-scrubbed single-line error summary
// safe for API responses and logs.
func SanitizeError(err error) string {
	if err == nil {
		return ""
	}
	return sanitizeErrorText(err.Error())
}

func sanitizeErrorText(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = s[:idx]
	}
	s = redact.Scrub(s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxErrorRunes {
		s = string(r[:maxErrorRunes])
	}
	return s
}

func isPermissionDeniedText(msg string) bool {
	lower := strings.ToLower(msg)
	for _, needle := range []string{
		"-1743",
		"not authorized",
		"not allowed",
		"errAEEventNotPermitted",
		"automation",
		"apple events",
	} {
		if strings.Contains(lower, strings.ToLower(needle)) {
			return true
		}
	}
	return false
}
