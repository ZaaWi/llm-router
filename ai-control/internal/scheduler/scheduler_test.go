package scheduler

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/litellm"
)

func sample() db.Task {
	return db.Task{Name: "daily", Class: "A", Model: "local-private", Runner: "chat", Timeout: 5, Prompt: "summarize"}
}

func TestPolicy(t *testing.T) {
	r := Router{Free: []string{"demo-free"}}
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
		if r.Valid(task) != tc.ok {
			t.Errorf("unexpected policy for %+v", tc)
		}
	}
	for _, expr := range []string{"* *", "@every 1s", "TZ=UTC", "0 0 40 * *"} {
		task := sample()
		task.Cron = expr
		if r.Valid(task) {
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
	aliases, err := store.SeededAliases(ctx, Aliases)
	check(err)
	if !slices.Equal(aliases, Aliases) {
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
	check(s.Cancel(ctx, runs[0].ID))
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
