package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"wx-todo-studio/core/internal/pipeline"
	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/store"
)

// digestCounts is the bucket summary returned by GET /v1/tasks/digest.
type digestCounts struct {
	Overdue   int `json:"overdue"`
	Today     int `json:"today"`
	Upcoming  int `json:"upcoming"`
	Later     int `json:"later"`
	DoneToday int `json:"done_today"`
}

// taskDigest is the computed digest payload.
type taskDigest struct {
	Counts   digestCounts
	Markdown string
}

func (s *Server) handleTasksDigest(w http.ResponseWriter, r *http.Request) {
	now := s.opts.Now()
	tasks, _, err := s.opts.Store.ListTasks(r.Context(), store.TaskFilter{Now: now})
	if err != nil {
		mapTaskError(w, err)
		return
	}
	s.decorateTasksDisplayNames(tasks)
	digest := buildTaskDigest(tasks, now)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"generated_at": now.Format(time.RFC3339),
		"counts":       digest.Counts,
		"markdown":     digest.Markdown,
	})
}

func dateOnlyLocal(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

func wholeDaysBetween(a, b time.Time) int {
	au := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	bu := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(bu.Sub(au) / (24 * time.Hour))
}

func timestampFallsOnDate(ts int64, date string, loc *time.Location) bool {
	if ts <= 0 {
		return false
	}
	return time.Unix(ts, 0).In(loc).Format("2006-01-02") == date
}

func digestTaskLine(t store.Task) string {
	title := redact.Scrub(strings.Join(strings.Fields(strings.TrimSpace(t.Title)), " "))
	if title == "" {
		title = "（无标题）"
	}
	var head []string
	if strings.EqualFold(strings.TrimSpace(t.Priority), "high") {
		head = append(head, "[高]")
	}
	head = append(head, title)

	var meta []string
	chat := strings.TrimSpace(t.SourceTalkerDisplayName)
	if chat == "" {
		chat = strings.TrimSpace(t.SourceTalkerName)
	}
	if chat == "" {
		chat = strings.TrimSpace(t.SourceTalker)
	}
	if chat != "" {
		meta = append(meta, redact.Scrub(chat))
	}
	deadline := strings.TrimSpace(t.Deadline)
	if deadline == "" && strings.TrimSpace(t.DeadlineDate) != "" {
		deadline = strings.TrimSpace(t.DeadlineDate)
		if dt := strings.TrimSpace(t.DeadlineTime); dt != "" {
			deadline += " " + dt
		}
	}
	if deadline != "" {
		meta = append(meta, "截止："+redact.Scrub(deadline))
	}
	line := "- " + strings.Join(head, " ")
	if len(meta) > 0 {
		line += " — " + strings.Join(meta, " · ")
	}
	return line
}

// buildTaskDigest classifies tasks into overdue/today/upcoming/later/done_today
// buckets relative to now's local date and renders a copy-ready Chinese
// Markdown summary. Only safe metadata is included (never detail/raw chat).
func buildTaskDigest(tasks []store.Task, now time.Time) taskDigest {
	loc := now.Location()
	todayStart := dateOnlyLocal(now, loc)
	today := todayStart.Format("2006-01-02")

	var overdue, todayTasks, upcoming, later, doneToday []store.Task
	for i := range tasks {
		t := tasks[i]
		pipeline.EnrichTask(&t, now)
		status := strings.ToLower(strings.TrimSpace(t.Status))
		if status == "done" {
			// CompletedAt is authoritative; UpdatedAt is only a legacy fallback
			// for rows persisted before CompletedAt was recorded.
			doneRef := t.CompletedAt
			if doneRef <= 0 {
				doneRef = t.UpdatedAt
			}
			if timestampFallsOnDate(doneRef, today, loc) {
				doneToday = append(doneToday, t)
			}
			continue
		}
		dueDate := strings.TrimSpace(t.DeadlineDate)
		if dueDate == "" && t.DeadlineAt > 0 {
			dueDate = time.Unix(t.DeadlineAt, 0).In(loc).Format("2006-01-02")
		}
		switch {
		case t.IsExpired:
			overdue = append(overdue, t)
		case dueDate == today:
			todayTasks = append(todayTasks, t)
		case dueWithinNextDays(todayStart, dueDate, 3, loc):
			upcoming = append(upcoming, t)
		case t.IsInAdvanceWindow:
			upcoming = append(upcoming, t)
		default:
			later = append(later, t)
		}
	}

	counts := digestCounts{
		Overdue:   len(overdue),
		Today:     len(todayTasks),
		Upcoming:  len(upcoming),
		Later:     len(later),
		DoneToday: len(doneToday),
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# 待办摘要（%s）\n", today)
	activeTotal := counts.Overdue + counts.Today + counts.Upcoming + counts.Later
	parts := make([]string, 0, 4)
	if counts.Overdue > 0 {
		parts = append(parts, fmt.Sprintf("逾期 %d", counts.Overdue))
	}
	if counts.Today > 0 {
		parts = append(parts, fmt.Sprintf("今日 %d", counts.Today))
	}
	if counts.Upcoming > 0 {
		parts = append(parts, fmt.Sprintf("临期 %d", counts.Upcoming))
	}
	if counts.Later > 0 {
		parts = append(parts, fmt.Sprintf("稍后 %d", counts.Later))
	}
	b.WriteByte('\n')
	if activeTotal == 0 {
		fmt.Fprintf(&b, "> 待办 0 · 今日完成 %d\n", counts.DoneToday)
	} else {
		fmt.Fprintf(&b, "> 待办 %d（%s） · 今日完成 %d\n", activeTotal, strings.Join(parts, " · "), counts.DoneToday)
	}
	if activeTotal == 0 && counts.DoneToday == 0 {
		b.WriteString("\n暂无待办事项\n")
		return taskDigest{Counts: counts, Markdown: b.String()}
	}
	sections := []struct {
		title string
		tasks []store.Task
	}{
		{"已逾期", overdue},
		{"今天截止", todayTasks},
		{"即将到期", upcoming},
		{"稍后", later},
		{"今日完成", doneToday},
	}
	for _, sec := range sections {
		if len(sec.tasks) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## %s（%d）\n", sec.title, len(sec.tasks))
		for _, t := range sec.tasks {
			b.WriteString(digestTaskLine(t))
			b.WriteByte('\n')
		}
	}
	return taskDigest{Counts: counts, Markdown: b.String()}
}

func dueWithinNextDays(todayStart time.Time, dueDate string, days int, loc *time.Location) bool {
	if strings.TrimSpace(dueDate) == "" {
		return false
	}
	due, err := time.ParseInLocation("2006-01-02", dueDate, loc)
	if err != nil {
		return false
	}
	diff := wholeDaysBetween(todayStart, due)
	return diff >= 1 && diff <= days
}
