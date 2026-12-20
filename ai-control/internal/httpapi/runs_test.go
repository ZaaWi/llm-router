package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/litellm"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
)

func TestRunExecutionModeSnapshot(t *testing.T) {
	dsn := os.Getenv("AI_CONTROL_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL database")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open test database failed")
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = pool.ExecContext(ctx, "CREATE SCHEMA run_mode_test; SET search_path TO run_mode_test")
	check(err)
	defer pool.ExecContext(context.Background(), "DROP SCHEMA run_mode_test CASCADE")
	store := db.Store{DB: pool}
	check(store.Migrate(ctx, nil))
	task := db.Task{Name: "Editable", Class: "B", Model: "local-private", Runner: "agent", Prompt: "summarize", Timeout: 5, Delivery: "history"}
	task.ID, err = store.Create(ctx, task)
	check(err)

	_, err = pool.ExecContext(ctx, "ALTER TABLE ai_task_runs DROP COLUMN execution_mode")
	check(err)
	legacy := func(sessionID *string) int64 {
		t.Helper()
		var id int64
		check(pool.QueryRowContext(ctx, `INSERT INTO ai_task_runs(task_id,trigger_type,status,opencode_session_id)
VALUES($1,'manual','succeeded',$2) RETURNING id`, task.ID, sessionID).Scan(&id))
		return id
	}
	agent, empty := "ses_legacy", ""
	want := map[int64]string{legacy(&agent): "agent", legacy(&empty): "chat", legacy(nil): "chat"}
	check(store.Migrate(ctx, nil))

	queued, err := store.Enqueue(ctx, task.ID, "", nil)
	check(err)
	if len(queued) != 1 {
		t.Fatal("expected one queued run")
	}
	want[queued[0]] = "agent"
	task.Runner = "chat"
	check(store.Update(ctx, task))
	if _, _, err := store.Claim(ctx, false); err != sql.ErrNoRows {
		t.Fatal("chat worker must not claim the queued agent snapshot")
	}
	id, claimed, err := store.Claim(ctx, true)
	check(err)
	if id != queued[0] || claimed.Runner != "agent" {
		t.Fatalf("unexpected claimed run %d with mode %q", id, claimed.Runner)
	}
	check(store.Finish(ctx, id, "failed", "", task.Model, "Failed before creating a session."))
	check(store.Migrate(ctx, nil))

	const token = "test-token"
	api := New(token, &scheduler.Scheduler{Store: store})
	get := func(path string, out any) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d", path, w.Code)
		}
		check(json.NewDecoder(w.Body).Decode(out))
	}
	assertMode := func(run db.Run) {
		t.Helper()
		if want[run.ID] == "" || run.Mode != want[run.ID] {
			t.Fatalf("run %d mode = %q, want %q", run.ID, run.Mode, want[run.ID])
		}
	}
	for _, path := range []string{"/runs", "/runs?summary=true"} {
		var runs []db.Run
		get(path, &runs)
		if len(runs) != len(want) {
			t.Fatalf("GET %s returned %d runs, want %d", path, len(runs), len(want))
		}
		for _, run := range runs {
			assertMode(run)
		}
	}
	var run db.Run
	get(fmt.Sprintf("/runs/%d", id), &run)
	assertMode(run)
}

func TestAsyncAgentRuns(t *testing.T) {
	dsn := os.Getenv("AI_CONTROL_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL database")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = pool.ExecContext(ctx, "CREATE SCHEMA async_runs_test; SET search_path TO async_runs_test")
	check(err)
	defer pool.ExecContext(context.Background(), "DROP SCHEMA async_runs_test CASCADE")
	store := db.Store{DB: pool}
	check(store.Migrate(ctx, nil))
	model := db.Model{
		Alias: "opencode/demo-free", Runtime: "opencode", Provider: "opencode",
		Upstream: "demo-free", Class: "B", Timeout: 30, Enabled: true,
	}
	check(store.Change(ctx, "POST", model))
	task := db.Task{Name: "agent", Class: "B", Model: model.Alias, Runner: "agent", Prompt: "summarize", Timeout: 12}
	taskID, err := store.Create(ctx, task)
	check(err)
	task.Name, task.Event, task.Timeout = "short agent", "short", 2
	shortID, err := store.Create(ctx, task)
	check(err)
	chatID, err := store.Create(ctx, db.Task{
		Name: "chat", Class: "A", Model: "local-private", Runner: "chat", Prompt: "summarize", Timeout: 5,
	})
	check(err)

	const token = "test-token"
	s := &scheduler.Scheduler{Store: store}
	api := New(token, s)
	request := func(method, path string, status int, out any) {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, "/v1"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, status)
		}
		if out != nil {
			check(json.NewDecoder(w.Body).Decode(out))
		}
	}
	enqueue := func(path string) int64 {
		t.Helper()
		var rows []db.Run
		request(http.MethodPost, path, 202, &rows)
		if len(rows) != 1 || rows[0].ID == 0 || rows[0].Status != "queued" {
			t.Fatalf("unexpected enqueue response: %+v", rows)
		}
		return rows[0].ID
	}
	runPath := func(id int64) string { return fmt.Sprintf("/runs/%d", id) }
	taskPath := func(id int64) string { return fmt.Sprintf("/tasks/%d/run", id) }
	read := func(id int64) db.Run {
		t.Helper()
		var run db.Run
		request(http.MethodGet, runPath(id), 200, &run)
		return run
	}
	wait := func(id int64, want string, tokens int64) db.Run {
		t.Helper()
		for ctx.Err() == nil {
			run := read(id)
			if run.Status == want && (tokens == 0 || run.In != nil && *run.In == tokens) {
				return run
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("run %d did not reach %s with %d input tokens", id, want, tokens)
		return db.Run{}
	}
	cancel := func(id int64) { request(http.MethodPost, runPath(id)+"/cancel", 200, nil) }

	orphan := enqueue(taskPath(taskID))
	id, _, err := store.Claim(ctx, true)
	check(err)
	if id != orphan {
		t.Fatalf("claimed %d, want %d", id, orphan)
	}
	progress := db.OpenCodeEvent{Type: "step-finish"}
	in, out := int64(7), int64(3)
	check(store.OpenCodeProgress(ctx, orphan, "ses_orphan", &progress, &in, &out, nil))
	queued := enqueue(taskPath(taskID))
	check(store.RecoverRuns(ctx))
	for _, id := range []int64{orphan, queued} {
		run := read(id)
		if run.Status != "aborted" || run.Finished == nil || run.Error == nil || !strings.Contains(*run.Error, "restarted") {
			t.Fatalf("run %d was not reconciled: %+v", id, run)
		}
	}
	if r := read(orphan); r.OpenCodeSession != "ses_orphan" || r.OpenCodeEvent == nil || r.In == nil || *r.In != in {
		t.Fatalf("recovery lost progress: %+v", r)
	}

	var sessions atomic.Int64
	streamClosed := make(chan int64, 4)
	aborted := make(chan string, 4)
	nextStep := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/session":
			fmt.Fprintf(w, `{"id":"ses_%d"}`, sessions.Add(1))
		case r.URL.Path == "/event":
			session := sessions.Load()
			w.Header().Set("Content-Type", "text/event-stream")
			step := func(part string, in, out int) {
				fmt.Fprintf(w, "data: "+`{"type":"message.part.updated","properties":{"part":{"sessionID":"ses_%d","type":"step-finish","id":%q,"tokens":{"input":%d,"output":%d}}}}`+"\n\n", session, part, in, out)
				w.(http.Flusher).Flush()
			}
			step("step_a", 10, 2)
			step("step_a", 10, 2)
			if session == 1 {
				select {
				case <-nextStep:
					step("step_b", 5, 1)
				case <-r.Context().Done():
				}
			}
			<-r.Context().Done()
			streamClosed <- session
		case strings.HasSuffix(r.URL.Path, "/message"):
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/abort"):
			aborted <- r.URL.Path
		case r.URL.Path == "/v1/chat/completions":
			fmt.Fprint(w, `{"choices":[{"message":{"content":"done"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	s.Router.Agent = opencode.Client{Base: upstream.URL}
	s.Router.Local = litellm.Client{Base: upstream.URL}

	first := enqueue(taskPath(taskID))
	second := enqueue("/events/short")
	chat := enqueue(taskPath(chatID))
	worker, stopWorker := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { s.Run(worker); close(done) }()
	defer func() { stopWorker(); <-done }()

	r := wait(first, "running", 10)
	if r.OpenCodeSession != "ses_1" || r.OpenCodeEvent == nil || r.OpenCodeEvent.Type != "step-finish" || r.Out == nil || *r.Out != 2 {
		t.Fatalf("missing live progress: %+v", r)
	}
	third := enqueue(taskPath(shortID))
	close(nextStep)
	wait(first, "running", 15)
	wait(chat, "succeeded", 0)
	var summaries []db.Run
	r = db.Run{}
	request(http.MethodGet, "/runs?summary=true", 200, &summaries)
	for _, summary := range summaries {
		if summary.ID == first {
			r = summary
		}
	}
	if r.In == nil || *r.In != 15 || r.OpenCodeEvent == nil {
		t.Fatalf("summary missed incremental progress: %+v", r)
	}
	if r := read(second); r.Status != "queued" || sessions.Load() != 1 {
		t.Fatalf("agent concurrency limit exceeded: %+v", r)
	}
	cancel(third)
	if r := read(third); r.Status != "aborted" || r.Started != nil {
		t.Fatalf("queued cancellation failed: %+v", r)
	}
	cancel(first)
	firstRun := wait(first, "aborted", 15)
	secondRun := wait(second, "timed_out", 10)
	for _, run := range []db.Run{firstRun, secondRun} {
		if run.OpenCodeSession == "" || run.OpenCodeEvent == nil || run.Error == nil || run.Finished == nil {
			t.Fatalf("missing terminal trace: %+v", run)
		}
		select {
		case path := <-aborted:
			if path != "/session/"+run.OpenCodeSession+"/abort" {
				t.Fatalf("unexpected abort: %s", path)
			}
		default:
			t.Fatalf("no session abort before terminal state for %s", run.OpenCodeSession)
		}
	}
	for _, want := range []int64{1, 2} {
		select {
		case got := <-streamClosed:
			if got != want {
				t.Fatalf("closed stream for session %d, want %d", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("stream for session %d did not close", want)
		}
	}
}
