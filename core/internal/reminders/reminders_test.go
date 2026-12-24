package reminders

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/store"
)

// replaceReminderStoreTasks makes the Syncer's authoritative store mirror the
// caller-supplied task snapshot so Syncer.Sync can reload inside its mutex.
func replaceReminderStoreTasks(t *testing.T, st *store.Store, tasks []store.Task) {
	t.Helper()
	ctx := context.Background()
	existing, _, err := st.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatalf("list store tasks: %v", err)
	}
	for _, old := range existing {
		if derr := st.DeleteTask(ctx, old.ID); derr != nil && !errors.Is(derr, store.ErrNotFound) {
			t.Fatalf("delete store task %s: %v", old.ID, derr)
		}
	}
	for _, task := range tasks {
		if task.Status == "" {
			task.Status = "todo"
		}
		if task.Priority == "" {
			task.Priority = "normal"
		}
		if task.Platform == "" {
			task.Platform = "macos"
		}
		if task.SourceType == "" {
			task.SourceType = "manual"
		}
		if _, cerr := st.CreateTask(ctx, task); cerr != nil {
			t.Fatalf("seed store task %q: %v", task.Title, cerr)
		}
	}
}

func syncReminderTasks(ctx context.Context, t *testing.T, syn *Syncer, listName string, tasks []store.Task) (*SyncReport, error) {
	t.Helper()
	replaceReminderStoreTasks(t, syn.Store, tasks)
	return syn.Sync(ctx, listName, tasks)
}

func openReminderStore(t *testing.T) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

type runnerCall struct {
	script string
	args   []string
}

type fakeReminder struct {
	id        string
	list      string
	name      string
	body      string
	dueUnix   int64
	priority  string
	completed bool
}

type fakeRunner struct {
	mu           sync.Mutex
	calls        []runnerCall
	reminders    map[string]*fakeReminder
	lists        map[string]bool
	seq          int
	ensureErr    error
	createErr    error
	updateErr    error
	completeErr  error
	ensureResp   string
	updateResp   string
	completeResp string
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		reminders: map[string]*fakeReminder{},
		lists:     map[string]bool{},
	}
}

func (f *fakeRunner) Run(ctx context.Context, script string, args []string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, runnerCall{script: script, args: append([]string(nil), args...)})
	switch script {
	case ensureListScript:
		if f.ensureErr != nil {
			return "", f.ensureErr
		}
		if len(args) < 1 {
			return "", errors.New("missing list arg")
		}
		f.lists[args[0]] = true
		if f.ensureResp != "" {
			return f.ensureResp, nil
		}
		return "OK", nil
	case createReminderScript:
		if f.createErr != nil {
			return "", f.createErr
		}
		if len(args) < 6 {
			return "", errors.New("missing create args")
		}
		f.seq++
		id := fmt.Sprintf("x-apple-reminder://%d", f.seq)
		due, _ := strconv.ParseInt(args[3], 10, 64)
		f.reminders[id] = &fakeReminder{
			id: id, list: args[0], name: args[1], body: args[2],
			dueUnix: due, priority: args[5],
		}
		f.lists[args[0]] = true
		return id, nil
	case updateReminderScript:
		if f.updateErr != nil {
			return "", f.updateErr
		}
		if len(args) < 7 {
			return "", errors.New("missing update args")
		}
		if f.updateResp != "" {
			return f.updateResp, nil
		}
		rem, ok := f.reminders[args[1]]
		if !ok {
			return "MISSING", nil
		}
		due, _ := strconv.ParseInt(args[4], 10, 64)
		rem.list = args[0]
		rem.name = args[2]
		rem.body = args[3]
		rem.dueUnix = due
		rem.priority = args[6]
		rem.completed = false
		return "UPDATED", nil
	case completeReminderScript:
		if f.completeErr != nil {
			return "", f.completeErr
		}
		if len(args) < 2 {
			return "", errors.New("missing complete args")
		}
		if f.completeResp != "" {
			return f.completeResp, nil
		}
		rem, ok := f.reminders[args[1]]
		if !ok {
			return "MISSING", nil
		}
		rem.completed = true
		return "COMPLETED", nil
	default:
		return "", errors.New("unexpected script")
	}
}

func (f *fakeRunner) callsWith(script string) []runnerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runnerCall
	for _, c := range f.calls {
		if c.script == script {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeRunner) allCalls() []runnerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]runnerCall(nil), f.calls...)
}

func linkFor(t *testing.T, st *store.Store, taskID string) store.ReminderLink {
	t.Helper()
	links, err := st.ListReminderLinks(context.Background())
	if err != nil {
		t.Fatalf("ListReminderLinks: %v", err)
	}
	for _, l := range links {
		if l.TaskID == taskID {
			return l
		}
	}
	t.Fatalf("no reminder link for %s: %+v", taskID, links)
	return store.ReminderLink{}
}

func TestSyncLifecycleIdempotentUpdateCompleteReopen(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	fixedNow := time.Unix(1798020000, 0)
	syn.Now = func() time.Time { return fixedNow }

	ctx := context.Background()
	tasks := []store.Task{{
		ID: "task-1", Title: "明天提交项目报告", Detail: "记得带 U 盘", Status: "todo",
		Priority: "high", DeadlineAt: fixedNow.Unix() + 3600,
	}}
	listInput := "  工作 待办\n列表  "
	report, err := syncReminderTasks(ctx, t, syn, listInput, tasks)
	if err != nil {
		t.Fatalf("first Sync: %v", err)
	}
	const wantList = "工作 待办 列表"
	if !report.OK || !report.Enabled || report.ListName != wantList ||
		report.Created != 1 || report.Updated != 0 || report.Completed != 0 || report.Skipped != 0 {
		t.Fatalf("first report = %+v", report)
	}
	ensures := runner.callsWith(ensureListScript)
	if len(ensures) != 1 || len(ensures[0].args) != 1 || ensures[0].args[0] != wantList {
		t.Fatalf("ensure calls = %+v", ensures)
	}
	creates := runner.callsWith(createReminderScript)
	if len(creates) != 1 {
		t.Fatalf("create calls = %d", len(creates))
	}
	wantArgs := []string{
		wantList, "明天提交项目报告", "记得带 U 盘",
		strconv.FormatInt(fixedNow.Unix()+3600, 10),
		strconv.FormatInt(fixedNow.Unix(), 10),
		"1", // high priority
	}
	if strings.Join(creates[0].args, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("create args = %#v, want %#v", creates[0].args, wantArgs)
	}
	link := linkFor(t, st, "task-1")
	if link.ListName != wantList || link.LastStatus != "todo" || link.LastHash == "" ||
		!strings.HasPrefix(link.ReminderID, "x-apple-reminder://") {
		t.Fatalf("first link = %+v", link)
	}

	// Idempotent second sync: no create/update, one skipped.
	report, err = syncReminderTasks(ctx, t, syn, wantList, tasks)
	if err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if report.Created != 0 || report.Updated != 0 || report.Completed != 0 || report.Skipped != 1 {
		t.Fatalf("second report = %+v", report)
	}
	if len(runner.callsWith(createReminderScript)) != 1 || len(runner.callsWith(updateReminderScript)) != 0 {
		t.Fatalf("idempotent sync triggered writes")
	}

	// Content change updates existing reminder and hash.
	updatedTasks := []store.Task{{
		ID: "task-1", Title: "明天提交项目报告（终稿）", Detail: "记得带 U 盘和充电器", Status: "todo",
		Priority: "low", DeadlineAt: fixedNow.Unix() + 7200,
	}}
	report, err = syncReminderTasks(ctx, t, syn, wantList, updatedTasks)
	if err != nil {
		t.Fatalf("update Sync: %v", err)
	}
	if report.Created != 0 || report.Updated != 1 || report.Completed != 0 || report.Skipped != 0 {
		t.Fatalf("update report = %+v", report)
	}
	updates := runner.callsWith(updateReminderScript)
	if len(updates) != 1 || updates[0].args[1] != link.ReminderID ||
		updates[0].args[2] != "明天提交项目报告（终稿）" || updates[0].args[6] != "9" {
		t.Fatalf("update calls = %+v", updates)
	}
	link2 := linkFor(t, st, "task-1")
	if link2.LastHash == link.LastHash || link2.ReminderID != link.ReminderID || link2.LastStatus != "todo" {
		t.Fatalf("link after update = %+v", link2)
	}

	// Done task completes the reminder once and records last_status=done.
	doneTasks := []store.Task{{
		ID: "task-1", Title: "明天提交项目报告（终稿）", Detail: "记得带 U 盘和充电器", Status: "done",
		Priority: "low", DeadlineAt: fixedNow.Unix() + 7200,
	}}
	report, err = syncReminderTasks(ctx, t, syn, wantList, doneTasks)
	if err != nil {
		t.Fatalf("complete Sync: %v", err)
	}
	if report.Created != 0 || report.Updated != 0 || report.Completed != 1 || report.Skipped != 0 {
		t.Fatalf("complete report = %+v", report)
	}
	completes := runner.callsWith(completeReminderScript)
	if len(completes) != 1 || completes[0].args[1] != link.ReminderID {
		t.Fatalf("complete calls = %+v", completes)
	}
	link3 := linkFor(t, st, "task-1")
	if link3.LastStatus != "done" {
		t.Fatalf("link after complete = %+v", link3)
	}
	if rem := runner.reminders[link.ReminderID]; rem == nil || !rem.completed {
		t.Fatalf("fake reminder not completed: %+v", rem)
	}

	// Repeating done sync does not complete again.
	report, err = syncReminderTasks(ctx, t, syn, wantList, doneTasks)
	if err != nil {
		t.Fatalf("repeat done Sync: %v", err)
	}
	if report.Completed != 0 || len(runner.callsWith(completeReminderScript)) != 1 {
		t.Fatalf("repeat complete = %+v", report)
	}

	// Reopened task updates existing reminder (reopens completed=false).
	report, err = syncReminderTasks(ctx, t, syn, wantList, updatedTasks)
	if err != nil {
		t.Fatalf("reopen Sync: %v", err)
	}
	if report.Updated != 1 {
		t.Fatalf("reopen report = %+v", report)
	}
	link4 := linkFor(t, st, "task-1")
	if link4.LastStatus != "todo" {
		t.Fatalf("reopen link = %+v", link4)
	}
	if rem := runner.reminders[link.ReminderID]; rem == nil || rem.completed {
		t.Fatalf("reopened reminder still completed: %+v", rem)
	}
}

func TestSyncRecreatesMissingReminderAndHandlesListChange(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	fixedNow := time.Unix(1798020000, 0)
	syn.Now = func() time.Time { return fixedNow }
	ctx := context.Background()

	tasks := []store.Task{{ID: "task-2", Title: "初版标题", Status: "todo", Priority: "normal"}}
	if _, err := syncReminderTasks(ctx, t, syn, "微信待办", tasks); err != nil {
		t.Fatalf("first Sync: %v", err)
	}
	firstLink := linkFor(t, st, "task-2")
	// Simulate the reminder being deleted in Reminders.app, then edit task so
	// update is attempted and returns MISSING.
	delete(runner.reminders, firstLink.ReminderID)
	runner.mu.Lock()
	runner.seq++ // ensure recreated id differs from old
	runner.mu.Unlock()
	tasks[0].Title = "修订版标题"
	report, err := syncReminderTasks(ctx, t, syn, "微信待办", tasks)
	if err != nil {
		t.Fatalf("recreate Sync: %v", err)
	}
	if report.Created != 0 || report.Updated != 1 {
		t.Fatalf("recreate report = %+v", report)
	}
	if len(runner.callsWith(updateReminderScript)) != 1 || len(runner.callsWith(createReminderScript)) != 2 {
		t.Fatalf("recreate calls update=%d create=%d",
			len(runner.callsWith(updateReminderScript)), len(runner.callsWith(createReminderScript)))
	}
	secondLink := linkFor(t, st, "task-2")
	if secondLink.ReminderID == firstLink.ReminderID || secondLink.ReminderID == "" {
		t.Fatalf("recreated link did not switch reminder id: old=%+v new=%+v", firstLink, secondLink)
	}
	if rem := runner.reminders[secondLink.ReminderID]; rem == nil || rem.name != "修订版标题" {
		t.Fatalf("recreated reminder = %+v", rem)
	}

	// List name change creates a new reminder in the new list.
	report, err = syncReminderTasks(ctx, t, syn, "新列表", tasks)
	if err != nil {
		t.Fatalf("list change Sync: %v", err)
	}
	if report.Created != 1 || report.Updated != 0 {
		t.Fatalf("list change report = %+v", report)
	}
	thirdLink := linkFor(t, st, "task-2")
	if thirdLink.ListName != "新列表" || thirdLink.ReminderID == secondLink.ReminderID {
		t.Fatalf("list change link = %+v", thirdLink)
	}
	creates := runner.callsWith(createReminderScript)
	if len(creates) != 3 || creates[2].args[0] != "新列表" {
		t.Fatalf("list change create calls = %+v", creates)
	}
}

func TestSyncInjectionPayloadsStayInArgvOnly(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	ctx := context.Background()
	payloadTitle := `x"; do shell script "touch /tmp/wx_todo_pwned"; --`
	payloadDetail := `$(rm -rf /) ` + "\n" + `set x to 1` + "\x00" + `'; tell application "Finder" to delete every item`
	payloadList := `列表"; do shell script "id"; #`
	tasks := []store.Task{{
		ID: "task-inj", Title: payloadTitle, Detail: payloadDetail,
		Status: "todo", Priority: "normal",
	}}
	report, err := syncReminderTasks(ctx, t, syn, payloadList, tasks)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if report.Created != 1 {
		t.Fatalf("report = %+v", report)
	}
	fixedScripts := map[string]bool{
		ensureListScript:       true,
		createReminderScript:   true,
		updateReminderScript:   true,
		completeReminderScript: true,
	}
	for _, call := range runner.allCalls() {
		if !fixedScripts[call.script] {
			t.Fatalf("unexpected script executed: %q", call.script)
		}
		if !strings.Contains(call.script, "on run argv") {
			t.Fatalf("script lacks on run argv: %q", call.script)
		}
		for _, payload := range []string{"do shell script", "/tmp/wx_todo_pwned", "rm -rf", "Finder", "set x to 1"} {
			if strings.Contains(call.script, payload) {
				t.Fatalf("payload %q interpolated into script:\n%s", payload, call.script)
			}
		}
		for _, arg := range call.args {
			if strings.ContainsAny(arg, "\x00\n\r\t") {
				t.Fatalf("control chars not sanitized in argv: %q", arg)
			}
		}
	}
	creates := runner.callsWith(createReminderScript)
	if len(creates) != 1 {
		t.Fatalf("create calls = %d", len(creates))
	}
	args := creates[0].args
	if args[0] != `列表"; do shell script "id"; #` {
		t.Fatalf("sanitized list argv = %q", args[0])
	}
	if args[1] != payloadTitle {
		t.Fatalf("title argv = %q", args[1])
	}
	if strings.Contains(args[2], "\n") || strings.Contains(args[2], "\x00") {
		t.Fatalf("detail argv not control-sanitized: %q", args[2])
	}
}

func TestSyncArgvOnlyOsascriptNoExecutionOfPayload(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("osascript is macOS-only")
	}
	if _, err := os.Stat(osascriptBinary); err != nil {
		t.Skip("osascript unavailable")
	}
	payload := `"; do shell script "touch /tmp/wx_todo_should_not_exist"; --`
	out, err := (OsascriptRunner{Timeout: 5 * time.Second}).Run(
		context.Background(),
		"on run argv\nreturn item 1 of argv\nend run",
		[]string{payload},
	)
	if err != nil {
		t.Fatalf("osascript benign argv run: %v", err)
	}
	if out != payload {
		t.Fatalf("argv was not preserved literally: got %q want %q", out, payload)
	}
	if _, err := os.Stat("/tmp/wx_todo_should_not_exist"); err == nil {
		_ = os.Remove("/tmp/wx_todo_should_not_exist")
		t.Fatal("argv payload executed as AppleScript/shell")
	}
}

func TestSyncSanitizesSecretsAndControlsAndIsDeterministic(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	t0 := time.Unix(1798020000, 0)
	syn.Now = func() time.Time { return t0 }
	ctx := context.Background()
	secretHex := strings.Repeat("ab", 32)
	apiSecret := "sk-super-secret-1234567890"
	task := store.Task{
		ID:       "task-sec",
		Title:    "确认 " + apiSecret + " 事项",
		Detail:   "密钥 " + secretHex + "\n第二行\t\x00结束",
		Status:   "todo",
		Priority: "normal",
	}
	if _, err := syncReminderTasks(ctx, t, syn, "列表", []store.Task{task}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	creates := runner.callsWith(createReminderScript)
	if len(creates) != 1 {
		t.Fatalf("create calls = %d", len(creates))
	}
	titleArg := creates[0].args[1]
	bodyArg := creates[0].args[2]
	if strings.Contains(titleArg, apiSecret) || !strings.Contains(titleArg, "sk-[REDACTED]") {
		t.Fatalf("title not scrubbed: %q", titleArg)
	}
	if strings.Contains(bodyArg, secretHex) || strings.Contains(bodyArg, apiSecret) || !strings.Contains(bodyArg, "[REDACTED]") {
		t.Fatalf("body not scrubbed: %q", bodyArg)
	}
	if strings.ContainsAny(titleArg+bodyArg, "\n\r\t\x00") {
		t.Fatalf("control chars leaked to argv: title=%q body=%q", titleArg, bodyArg)
	}
	// Hash is deterministic regardless of wall-clock change.
	syn.Now = func() time.Time { return t0.Add(10 * time.Minute) }
	report, err := syncReminderTasks(ctx, t, syn, "列表", []store.Task{task})
	if err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if report.Skipped != 1 || report.Created != 0 || report.Updated != 0 {
		t.Fatalf("second report = %+v", report)
	}
	if len(runner.callsWith(createReminderScript)) != 1 || len(runner.callsWith(updateReminderScript)) != 0 {
		t.Fatalf("clock change triggered update")
	}
}

func TestSyncActiveTaskCap(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	ctx := context.Background()
	tasks := make([]store.Task, 0, 105)
	for i := 0; i < 105; i++ {
		tasks = append(tasks, store.Task{
			ID:       fmt.Sprintf("task-%03d", i),
			Title:    fmt.Sprintf("任务 %d", i),
			Status:   "todo",
			Priority: "normal",
		})
	}
	report, err := syncReminderTasks(ctx, t, syn, "列表", tasks)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if report.Created != 100 {
		t.Fatalf("Created = %d, want 100", report.Created)
	}
	if got := len(runner.callsWith(createReminderScript)); got != 100 {
		t.Fatalf("create calls = %d, want 100", got)
	}
	links, err := st.ListReminderLinks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 100 {
		t.Fatalf("links = %d, want 100", len(links))
	}
}

func TestSyncPermissionDeniedAndTimeout(t *testing.T) {
	st := openReminderStore(t)
	ctx := context.Background()

	t.Run("permission denied classified and redacted", func(t *testing.T) {
		runner := newFakeRunner()
		runner.ensureErr = errors.New(`execution error: Not authorized to send Apple events to Reminders. (-1743) key=sk-secret-abcd1234`)
		syn := NewSyncer(st, runner)
		report, err := syncReminderTasks(ctx, t, syn, "列表", nil)
		if !errors.Is(err, ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied, got %v", err)
		}
		if report == nil || report.OK {
			t.Fatalf("report = %+v", report)
		}
		if len(report.Errors) == 0 || strings.Contains(strings.Join(report.Errors, " "), "sk-secret-abcd1234") {
			t.Fatalf("report errors not sanitized: %+v", report.Errors)
		}
		if !strings.Contains(SanitizeError(err), "-1743") && !strings.Contains(SanitizeError(err), "Automation") {
			t.Fatalf("sanitized error lost permission signal: %q", SanitizeError(err))
		}
	})

	t.Run("runner error sanitized", func(t *testing.T) {
		runner := newFakeRunner()
		runner.ensureErr = errors.New("boom sk-secret-abcd1234")
		syn := NewSyncer(st, runner)
		report, err := syncReminderTasks(ctx, t, syn, "列表", nil)
		if err == nil || report == nil || report.OK {
			t.Fatalf("expected error report, got report=%+v err=%v", report, err)
		}
		if strings.Contains(err.Error(), "sk-secret-abcd1234") || strings.Contains(strings.Join(report.Errors, " "), "sk-secret-abcd1234") {
			t.Fatalf("runner error leaked secret: err=%q errors=%v", err, report.Errors)
		}
	})

	t.Run("sync context timeout", func(t *testing.T) {
		blocking := blockingRunner{}
		syn := NewSyncer(st, blocking)
		timeoutCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
		defer cancel()
		t0 := time.Now()
		report, err := syncReminderTasks(timeoutCtx, t, syn, "列表", nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}
		if report == nil || report.OK {
			t.Fatalf("timeout report = %+v", report)
		}
		if time.Since(t0) > time.Second {
			t.Fatalf("timeout did not abort promptly: %s", time.Since(t0))
		}
	})

	t.Run("osascript runner timeout", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("osascript is macOS-only")
		}
		if _, err := os.Stat(osascriptBinary); err != nil {
			t.Skip("osascript unavailable")
		}
		t0 := time.Now()
		_, err := (OsascriptRunner{Timeout: 150 * time.Millisecond}).Run(
			ctx, "on run argv\ndelay 10\nreturn \"done\"\nend run", nil,
		)
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected timeout error, got %v", err)
		}
		if time.Since(t0) > 3*time.Second {
			t.Fatalf("osascript timeout took too long: %s", time.Since(t0))
		}
	})
}

type blockingRunner struct{}

func (blockingRunner) Run(ctx context.Context, script string, args []string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestSyncEmptyTasksStillEnsuresList(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	report, err := syncReminderTasks(context.Background(), t, syn, "  ", nil)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if report.ListName != "微信待办" || report.Created != 0 || report.Updated != 0 || report.Completed != 0 || report.Skipped != 0 {
		t.Fatalf("report = %+v", report)
	}
	ensures := runner.callsWith(ensureListScript)
	if len(ensures) != 1 || ensures[0].args[0] != "微信待办" {
		t.Fatalf("ensure calls = %+v", ensures)
	}
}

func TestSyncInvalidResponsesAndStoreLinks(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	runner.ensureResp = "NOPE"
	syn := NewSyncer(st, runner)
	if _, err := syncReminderTasks(context.Background(), t, syn, "列表", nil); err == nil {
		t.Fatal("expected ensure failure for unexpected response")
	}

	// Store reminder link CRUD validation.
	ctx := context.Background()
	if err := st.UpsertReminderLink(ctx, store.ReminderLink{}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("empty link error = %v", err)
	}
	link := store.ReminderLink{TaskID: "t1", ReminderID: "r1", ListName: "L", LastStatus: "", LastHash: "h1"}
	if err := st.UpsertReminderLink(ctx, link); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	link.LastStatus = "done"
	link.ReminderID = "r2"
	if err := st.UpsertReminderLink(ctx, link); err != nil {
		t.Fatalf("upsert update: %v", err)
	}
	links, err := st.ListReminderLinks(ctx)
	if err != nil || len(links) != 1 || links[0].ReminderID != "r2" || links[0].LastStatus != "done" {
		t.Fatalf("links = %+v err=%v", links, err)
	}
	if err := st.DeleteReminderLink(ctx, "t1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	links, _ = st.ListReminderLinks(ctx)
	if len(links) != 0 {
		t.Fatalf("links after delete = %+v", links)
	}
	if err := st.DeleteReminderLink(ctx, ""); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("empty delete error = %v", err)
	}
}
