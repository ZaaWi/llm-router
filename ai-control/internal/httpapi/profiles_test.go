package httpapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
)

func TestProfileLifecycle(t *testing.T) {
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
	ctx := t.Context()
	if _, err = pool.ExecContext(ctx, "CREATE SCHEMA profiles_test; SET search_path TO profiles_test"); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec("DROP SCHEMA profiles_test CASCADE")
	store := db.Store{DB: pool}
	if err := store.Migrate(ctx, nil); err != nil {
		t.Fatal(err)
	}
	control := New("control-token", &scheduler.Scheduler{Store: store})
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("MCP_READONLY_TOKEN", "catalog-token")
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/internal/tools" || r.Header.Get("Authorization") != "Bearer catalog-token" {
			t.Errorf("unexpected MCP catalog request %s %s", r.Method, r.URL)
			w.WriteHeader(403)
			return
		}
		fmt.Fprint(w, `[{"name":"get_cluster_summary","annotations":{"readOnlyHint":true,"destructiveHint":false}}]`)
	}))
	defer mcp.Close()
	t.Setenv("OPENCODE_MCP_READONLY_URL", mcp.URL+"/mcp")
	request := func(method, path string, body, out any, want int) {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, method, "/api/v1"+path, bytes.NewReader(payload))
		r.Header.Set("Authorization", "Bearer control-token")
		w := httptest.NewRecorder()
		control.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		if out != nil {
			if err := json.NewDecoder(w.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	var catalog []toolDefinition
	request("GET", "/profiles/mcp/tools", nil, &catalog, 200)
	if len(catalog) != 1 || string(catalog[0].Annotations) != `{"readOnlyHint":true,"destructiveHint":false}` {
		t.Fatalf("catalog annotations missing: %+v", catalog)
	}
	var seed []db.MCPProfile
	request("GET", "/profiles/mcp", nil, &seed, 200)
	if len(seed) != 3 {
		t.Fatalf("expected 3 default profiles, got %d", len(seed))
	}
	p := db.MCPProfile{Name: "daily", AllowedTools: []string{"missing"}}
	request("POST", "/profiles/mcp", p, nil, 400)
	p.AllowedTools = []string{"get_cluster_summary"}
	request("POST", "/profiles/mcp", p, &p, 201)
	path := fmt.Sprintf("/profiles/mcp/%d", p.ID)
	var contextProfile db.ContextProfile
	request("POST", "/profiles/context", db.ContextProfile{Name: "summary", Sources: []string{"labops.cluster_summary"}}, &contextProfile, 201)
	cp := fmt.Sprintf("/profiles/context/%d", contextProfile.ID)

	task := db.Task{Name: "Daily summary", Mode: "agent", Class: "C", Model: "local-fast", Prompt: "Summarize", Timeout: 30, SystemInstructions: "Use short sentences.",
		MCPProfileID: &p.ID, ContextProfileID: &contextProfile.ID}
	request("POST", "/tasks", task, nil, 400)
	task.Class = "B"
	var taskID struct{ ID int64 }
	request("POST", "/tasks", task, &taskID, 201)
	taskPath := fmt.Sprintf("/tasks/%d", taskID.ID)
	// Recreate the pre-migration schema and verify that the legacy text is copied once.
	if _, err := pool.ExecContext(ctx, `ALTER TABLE ai_tasks DROP COLUMN system_instructions;
		UPDATE ai_mcp_profiles SET system_instructions='Legacy instructions' WHERE name='daily'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, nil); err != nil {
		t.Fatal(err)
	}
	tasks, err := store.AllTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].SystemInstructions != "Legacy instructions" {
		t.Fatalf("migration did not copy instructions: %+v %v", tasks, err)
	}
	task.SystemInstructions = ""
	request("PUT", taskPath, task, nil, 200)
	if err := store.Migrate(ctx, nil); err != nil {
		t.Fatal(err)
	}
	tasks, err = store.AllTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].SystemInstructions != "" {
		t.Fatalf("migration restored cleared instructions: %+v %v", tasks, err)
	}
	task.SystemInstructions = "Use short sentences."
	request("PUT", taskPath, task, nil, 200)
	request("DELETE", taskPath, nil, nil, 200)
	request("GET", path, nil, &p, 200)
	if p.UsedByCount != 1 {
		t.Fatalf("disabled binding missing: %+v", p)
	}
	request("DELETE", path, nil, nil, 409)
	request("DELETE", cp, nil, nil, 409)
	request("POST", taskPath+"/enable", nil, nil, 200)
	request("POST", taskPath+"/run", nil, nil, 202)
	runID, claimed, err := store.Claim(ctx, true)
	if err != nil || claimed.MCP == nil || claimed.Context == nil || claimed.MCP.Name != "daily" || claimed.SystemInstructions != task.SystemInstructions {
		t.Fatalf("missing claim snapshot: %+v %v", claimed, err)
	}
	if err := store.Finish(ctx, runID, "succeeded", "done", task.Model, "", db.Trace{MCPTools: p.AllowedTools, Provider: "ollama"}); err != nil {
		t.Fatal(err)
	}
	p.Name = "renamed"
	request("PUT", path, p, nil, 200)
	request("DELETE", taskPath+"/permanent", nil, nil, 200)
	request("DELETE", path, nil, nil, 200)
	request("DELETE", cp, nil, nil, 200)
	var run db.Run
	request("GET", fmt.Sprintf("/runs/%d", runID), nil, &run, 200)
	if run.Provider != "ollama" || run.MCPProfileName != "daily" || len(run.MCPTools) != 1 || run.MCPTools[0] != "get_cluster_summary" {
		t.Fatalf("audit changed after deletion: %+v", run)
	}
	if err := store.Migrate(ctx, nil); err != nil {
		t.Fatal(err)
	}
}
