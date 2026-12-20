package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/litellm"
)

var Aliases = []string{"local-private", "local-fast", "hybrid-general", "hybrid-general--fallback"}

func sample() db.Task {
	return db.Task{Name: "daily", Class: "A", Model: "local-private", Runner: "chat", Timeout: 5, Prompt: "summarize"}
}

func TestGeminiModelOK(t *testing.T) {
	m := db.Model{Alias: "studio", Upstream: "gemini-2.5-flash", Runtime: "litellm", Provider: "gemini", Class: "B", Timeout: 30, Enabled: true}
	if !ModelOK(m, nil) {
		t.Fatal("Gemini is valid for Class B LiteLLM routing")
	}
	m.Class = "A"
	if ModelOK(m, nil) {
		t.Fatal("Gemini must not be allowed for Class A")
	}
}

func TestPolicy(t *testing.T) {
	models := []db.Model{}
	for _, id := range Aliases {
		m := db.Model{Alias: id, Enabled: true, Class: "B", Runtime: "litellm", Provider: "openrouter"}
		if strings.HasPrefix(id, "local") {
			m.Class = "A"
			m.Runtime = "ollama"
			m.Provider = "ollama"
		}
		models = append(models, m)
	}
	models = append(models, db.Model{Alias: "opencode/demo-free", Class: "B", Runtime: "opencode", Provider: "opencode", Enabled: true})
	for _, tc := range []struct {
		class, runner, model string
		ok                   bool
	}{
		{"A", "chat", "local-private", true}, {"A", "chat", "local-fast", true}, {"A", "agent", "local-fast", false},
		{"A", "chat", "hybrid-general", false}, {"A", "chat", "local-private/other", false},
		{"C", "chat", "hybrid-general--fallback", true}, {"B", "agent", "hybrid-general", true},
		{"A", "agent", "opencode/demo-free", false}, {"B", "agent", "opencode/demo-free", true},
		{"B", "agent", "opencode/unknown-free", false}, {"C", "chat", "opencode/demo-free", false},
		{"D", "chat", "local-private", false}, {"B", "chat", "test-1", false},
	} {
		task := sample()
		task.Class, task.Runner, task.Model = tc.class, tc.runner, tc.model
		if Valid(task, models) != tc.ok {
			t.Errorf("unexpected policy for %+v", tc)
		}
	}
	for _, expr := range []string{"* *", "@every 1s", "TZ=UTC", "0 0 40 * *"} {
		task := sample()
		task.Cron = expr
		if Valid(task, models) {
			t.Errorf("accepted %q", expr)
		}
	}
}

func TestPostgresScheduler(t *testing.T) {
	dsn := os.Getenv("AI_CONTROL_TEST_DSN")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL database")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open failed")
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("database operation failed (%T)", err)
		}
	}
	_, err = pool.ExecContext(ctx, "CREATE SCHEMA ai_control_test; SET search_path TO ai_control_test")
	check(err)
	defer pool.ExecContext(context.Background(), "DROP SCHEMA ai_control_test CASCADE")
	store := db.Store{DB: pool}
	for range 2 {
		check(store.Migrate(ctx, nil))
	}
	check(store.Pin(ctx, "openrouter", "vendor/example", true))
	check(store.Pin(ctx, "openrouter", "vendor/example", true))
	pins, err := store.Pins(ctx, "openrouter")
	check(err)
	if len(pins) != 1 {
		t.Fatal("shortlist not idempotent")
	}
	check(store.Pin(ctx, "openrouter", "vendor/example", false))
	models, err := store.Models(ctx)
	check(err)
	if len(models) != len(Aliases) {
		t.Fatal("unexpected model aliases")
	}
	var count int
	check(pool.QueryRowContext(ctx, "SELECT count(*) FROM ai_models").Scan(&count))
	if count != 4 {
		t.Fatal("wrong seed count")
	}
	task := sample()
	task.Model = "hybrid-general"
	if _, err = store.Create(ctx, task); err == nil {
		t.Fatal("database accepted cloud Class A")
	}
	task = sample()
	task.Cron = "* * * * *"
	task.Event = "push"
	id, err := store.Create(ctx, task)
	check(err)
	s := &Scheduler{Store: store}
	minute := time.Now().UTC().Truncate(time.Minute)
	for range 2 {
		check(s.schedule(ctx, minute))
	}
	check(store.Disable(ctx, id))
	runs, err := store.Runs(ctx, 0)
	check(err)
	if len(runs) != 1 || runs[0].Trigger != "cron" {
		t.Fatal("cron deduplication failed")
	}
	all, err := store.AllTasks(ctx)
	check(err)
	if len(all) != 1 || all[0].Enabled || store.DeleteTask(ctx, id) == nil {
		t.Fatal("disabled task lifecycle")
	}
	check(store.Enable(ctx, id))
	check(s.Cancel(ctx, runs[0].ID))
	check(store.DeleteTask(ctx, id))
	history, err := store.Runs(ctx, runs[0].ID)
	check(err)
	if len(history) != 1 || history[0].TaskID != id {
		t.Fatal("lost task history")
	}
	task.Cron = ""
	id, err = store.Create(ctx, task)
	check(err)
	manual, err := store.Enqueue(ctx, id, "", nil)
	check(err)
	events, err := store.Enqueue(ctx, 0, "push", nil)
	check(err)
	task.Timeout = 1
	short, err := store.Create(ctx, task)
	check(err)
	timeouts, err := store.Enqueue(ctx, short, "", nil)
	check(err)
	if len(events) != 1 || len(manual) != 1 || len(timeouts) != 1 {
		t.Fatal("wrong queue size")
	}
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected local request")
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		case <-time.After(6 * time.Second):
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"done"}}]}`))
	}))
	defer server.Close()
	s.Router.Local = litellm.Client{Base: server.URL}
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	wait := func(id int64, want string) {
		t.Helper()
		for ctx.Err() == nil {
			list, err := store.Runs(ctx, id)
			check(err)
			if len(list) == 1 && list[0].Status == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("run %d did not reach %s", id, want)
	}
	wait(manual[0], "running")
	check(s.Cancel(ctx, manual[0]))
	wait(manual[0], "cancelled")
	wait(timeouts[0], "timed_out")
	close(release)
	wait(events[0], "succeeded")
	runs, err = store.Runs(ctx, 0)
	check(err)
	for _, r := range runs {
		if r.Duration == nil {
			t.Error("missing duration")
		}
		if r.Started != nil && r.Model == nil {
			t.Error("missing route")
		}
		if r.Status == "succeeded" {
			if r.Output == nil || *r.Output != "done" || r.Error != nil {
				t.Error("missing completion")
			}
		} else if r.Error == nil || r.Output != nil {
			t.Error("missing failure reason")
		}
	}
	summaries, err := store.RunSummaries(ctx)
	check(err)
	for _, r := range summaries {
		if r.Output != nil {
			t.Error("output in summary")
		}
	}
}

func TestExplicitFallback(t *testing.T) {
	dsn := os.Getenv("AI_CONTROL_TEST_DSN")
	if dsn == "" {
		t.Skip("needs disposable PostgreSQL")
	}
	pool, e := sql.Open("pgx", dsn)
	if e != nil {
		t.Fatal("database")
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	ctx := t.Context()
	store := db.Store{DB: pool}
	if _, e = pool.ExecContext(ctx, "CREATE SCHEMA plane_test;SET search_path TO plane_test"); e != nil {
		t.Fatal("schema")
	}
	defer pool.ExecContext(context.Background(), "DROP SCHEMA plane_test CASCADE")
	if store.Migrate(ctx, []string{"big-pickle"}) != nil || store.Migrate(ctx, nil) != nil {
		t.Fatal("migration")
	}
	pins, e := store.Pins(ctx, "opencode")
	if e != nil || len(pins) != 1 || pins[0] != "big-pickle" {
		t.Fatal("native model was not enabled")
	}
	rows, e := store.Models(ctx)
	if e != nil || Lookup(rows, "opencode/big-pickle").Alias != "" {
		t.Fatal("enabling the native model created an alias")
	}
	if store.Pin(ctx, "opencode", "big-pickle", false) != nil || store.Migrate(ctx, []string{"big-pickle"}) != nil {
		t.Fatal("disable and remigrate")
	}
	if pins, e := store.Pins(ctx, "opencode"); e != nil || len(pins) != 0 {
		t.Fatal("migration re-enabled an unpinned model")
	}
	m := db.Model{Alias: "primary", Runtime: "litellm", Provider: "openrouter", Class: "B", Upstream: "example/model", Timeout: 5, Enabled: true}
	if store.Change(ctx, "POST", m) != nil {
		t.Fatal("create model")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "primary" || req.Model == "primary--direct" {
			w.WriteHeader(429)
			w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		w.Write([]byte(`{"usage":{"prompt_tokens":19,"completion_tokens":3},"choices":[{"message":{"content":"done"}}]}`))
	}))
	defer srv.Close()
	s := Scheduler{Store: store, Router: Router{Local: litellm.Client{Base: srv.URL}, Gateway: litellm.Client{Base: srv.URL}}}
	task := sample()
	task.Model = m.Alias
	task.Class = "B"
	task.Delivery = "history"
	_, used, v, e := s.execute(ctx, 0, task)
	if e == nil || v.Triggered || used != m.Alias || !strings.Contains(e.Error(), "rate limited") {
		t.Fatal("missing original provider error")
	}
	local := "local-private"
	m.Fallback = &local
	if store.Change(ctx, "PUT", m) != nil {
		t.Fatal("update")
	}
	id, e := store.Create(ctx, task)
	if e != nil {
		t.Fatal("task")
	}
	task.ID = id
	if store.Update(ctx, task) != nil {
		t.Fatal("edit task")
	}
	if _, e = store.Enqueue(ctx, id, "", nil); e != nil {
		t.Fatal("enqueue")
	}
	rid, claimed, e := store.Claim(ctx, true)
	if e != nil {
		t.Fatal("claim")
	}
	out, used, v, e := s.execute(ctx, rid, claimed)
	if e != nil || out != "done" || used != local || !v.Triggered || v.Reason == nil || !strings.Contains(*v.Reason, "429") {
		t.Fatal("explicit fallback")
	}
	if store.Finish(ctx, rid, "succeeded", out, used, "", v) != nil {
		t.Fatal("finish")
	}
	runs, e := store.Runs(ctx, rid)
	if e != nil || len(runs) != 1 || *runs[0].Requested != "primary" || *runs[0].Model != local || *runs[0].In != 19 || *runs[0].Out != 3 || !runs[0].Triggered {
		t.Fatal("incorrect trace")
	}
	if _, e = store.Enqueue(ctx, id, "", nil); e != nil {
		t.Fatal("enqueue diagnostic run")
	}
	rid, _, e = store.Claim(ctx, true)
	if e != nil {
		t.Fatal("claim diagnostic run")
	}
	event := db.OpenCodeEvent{Type: "message.part.updated", Status: "denied", Tool: "read", Permission: "external_directory", Target: "/etc/…"}
	trace := db.Trace{OpenCodeSession: "ses_test", OpenCodeEvent: &event}
	message := "OpenCode tool blocked: read · external_directory"
	if e = store.Finish(ctx, rid, "failed", "", used, message, trace); e != nil {
		t.Fatal("finish diagnostic run")
	}
	runs, e = store.Runs(ctx, rid)
	if e != nil || len(runs) != 1 {
		t.Fatal("diagnostic history missing")
	}
	run := runs[0]
	if run.OpenCodeSession != trace.OpenCodeSession || run.OpenCodeEvent == nil || *run.OpenCodeEvent != event ||
		run.Error == nil || *run.Error != message {
		t.Fatal("diagnostic trace did not round-trip")
	}
}
func TestIsolation(t *testing.T) {
	task := sample()
	cloud := "cloud"
	local := db.Model{Alias: task.Model, Runtime: "ollama", Provider: "ollama", Class: "A", Enabled: true, Fallback: &cloud}
	remote := db.Model{Alias: cloud, Runtime: "litellm", Provider: "openrouter", Class: "B", Enabled: true}
	if Valid(task, []db.Model{local, remote}) {
		t.Fatal("Class A cloud fallback")
	}
	remote.Class = "A"
	if Valid(task, []db.Model{local, remote}) {
		t.Fatal("mislabeled provider")
	}
	local.Fallback = nil
	task.Runner = "agent"
	if Valid(task, []db.Model{local}) {
		t.Fatal("Class A agent")
	}
}

func TestSafeLogSummary(t *testing.T) {
	raw := "opencode: Upstream HTTP 500\nOpenCode last event: message.part.updated · api_key=sk-1234567890abcdef"
	got := safeLogSummary(raw)
	if strings.Contains(got, "\n") || strings.Contains(got, "sk-1234567890abcdef") || !strings.Contains(got, "Upstream HTTP 500 | OpenCode last event:") {
		t.Fatalf("unexpected safeLogSummary: %q", got)
	}
	long := strings.Repeat("a", 300)
	if got := safeLogSummary(long); len(got) > 240 || !strings.HasSuffix(got, "...") {
		t.Fatalf("expected truncated summary <= 240 bytes, got len=%d", len(got))
	}
}
