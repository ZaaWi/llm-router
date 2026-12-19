package db

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed 001_init.sql
var schema string

//go:embed 002_run_results.sql
var runResults string

//go:embed 003_plane.sql
var plane string

//go:embed 004_opencode.sql
var opencodeSchema string

type Store struct{ *sql.DB }

type Task struct {
	Enabled  bool     `json:"enabled"`
	Mode     string   `json:"execution_mode"`
	Sources  []string `json:"context_sources"`
	Delivery string   `json:"delivery"`
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Class    string   `json:"class"`
	Model    string   `json:"model"`
	Runner   string   `json:"runner"`
	Prompt   string   `json:"prompt,omitempty"`
	Cron     string   `json:"cron,omitempty"`
	Event    string   `json:"event,omitempty"`
	Timeout  int      `json:"timeout_seconds"`
}

type Run struct {
	Trace
	Output   *string    `json:"output_text"`
	Error    *string    `json:"error_text"`
	Duration *int64     `json:"duration_ms"`
	Model    *string    `json:"model_used"`
	ID       int64      `json:"id"`
	TaskID   int64      `json:"task_id"`
	Trigger  string     `json:"trigger"`
	Status   string     `json:"status"`
	Created  time.Time  `json:"created_at"`
	Started  *time.Time `json:"started_at,omitempty"`
	Finished *time.Time `json:"finished_at,omitempty"`
}

func (s Store) Migrate(ctx context.Context, free []string) error {
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var fresh, firstNative bool
	if err = tx.QueryRowContext(ctx, "SELECT to_regclass('ai_models') IS NULL").Scan(&fresh); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, "SELECT to_regclass('ai_opencode_models') IS NULL").Scan(&firstNative); err != nil {
		return err
	}
	script := runResults + "\n" + plane + "\n" + opencodeSchema
	if fresh {
		script = schema + "\n" + script
	}
	if _, err = tx.ExecContext(ctx, script); err != nil {
		return err
	}
	if firstNative {
		if _, err = tx.ExecContext(ctx, "INSERT INTO ai_opencode_models SELECT DISTINCT upstream_model FROM ai_models WHERE runtime='opencode' AND enabled"); err != nil {
			return err
		}
		if fresh {
			for _, model := range free {
				if !NativeModel(model) {
					continue
				}
				if _, err = tx.ExecContext(ctx, "INSERT INTO ai_opencode_models VALUES($1) ON CONFLICT DO NOTHING", model); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}

func (s Store) Create(ctx context.Context, t Task) (int64, error) {
	var id int64
	if t.Delivery == "" {
		t.Delivery = "history"
	}
	err := s.QueryRowContext(ctx, `INSERT INTO ai_tasks(name,class,model,runner,prompt,cron,event,timeout_seconds,execution_mode,context_sources,delivery)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$4,$9,$10) RETURNING id`, t.Name, t.Class, t.Model, t.Runner, t.Prompt, t.Cron, t.Event, t.Timeout, array(t.Sources), t.Delivery).Scan(&id)
	return id, err
}

func (s Store) Tasks(ctx context.Context, scheduled bool) ([]Task, error) {
	return s.listTasks(ctx, scheduled, false)
}
func (s Store) AllTasks(ctx context.Context) ([]Task, error) { return s.listTasks(ctx, false, true) }
func (s Store) listTasks(ctx context.Context, scheduled, all bool) ([]Task, error) {
	rows, err := s.QueryContext(ctx, `SELECT id,name,class,model,execution_mode,cron,event,timeout_seconds,prompt,context_sources,delivery,execution_mode,enabled FROM ai_tasks WHERE (enabled OR $2) AND (NOT $1::boolean OR cron<>'') ORDER BY id`, scheduled, all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Task{}
	for rows.Next() {
		var t Task
		if err := rows.Scan(&t.ID, &t.Name, &t.Class, &t.Model, &t.Runner, &t.Cron, &t.Event, &t.Timeout, &t.Prompt, jsonColumn{&t.Sources}, &t.Delivery, &t.Mode, &t.Enabled); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func (s Store) Disable(ctx context.Context, id int64) error {
	return s.QueryRowContext(ctx, "UPDATE ai_tasks SET enabled=false WHERE id=$1 RETURNING id", id).Scan(&id)
}

func (s Store) Enqueue(ctx context.Context, id int64, event string, minute *time.Time) ([]int64, error) {
	trigger := "manual"
	if minute != nil {
		trigger = "cron"
	} else if event != "" {
		trigger = "event"
	}
	rows, err := s.QueryContext(ctx, `INSERT INTO ai_task_runs(task_id,trigger_type,scheduled_at,requested_model)
SELECT id,$1,$2,model FROM ai_tasks WHERE enabled AND (id=$3 OR ($4<>'' AND event=$4))
ON CONFLICT DO NOTHING RETURNING id`, trigger, minute, id, event)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var rid int64
		if err := rows.Scan(&rid); err != nil {
			return nil, err
		}
		ids = append(ids, rid)
	}
	return ids, rows.Err()
}

func (s Store) Claim(ctx context.Context, allowAgent bool) (int64, Task, error) {
	var t Task
	var id int64
	err := s.QueryRowContext(ctx, `UPDATE ai_task_runs r SET status='running',started_at=now(),requested_model=t.model,model_used=t.model
FROM ai_tasks t WHERE t.id=r.task_id AND r.id=(
 SELECT q.id FROM ai_task_runs q JOIN ai_tasks task ON task.id=q.task_id
 WHERE q.status='queued' AND ($1 OR task.execution_mode='chat')
 ORDER BY q.id LIMIT 1 FOR UPDATE OF q SKIP LOCKED)
RETURNING r.id,t.id,t.name,t.class,t.model,t.execution_mode,t.prompt,t.cron,t.event,t.timeout_seconds,t.context_sources,t.delivery`, allowAgent).Scan(&id, &t.ID, &t.Name, &t.Class, &t.Model, &t.Runner, &t.Prompt, &t.Cron, &t.Event, &t.Timeout, jsonColumn{&t.Sources}, &t.Delivery)
	return id, t, err
}

func (s Store) RecoverRuns(ctx context.Context) error {
	_, err := s.ExecContext(ctx, `UPDATE ai_task_runs SET status='aborted',finished_at=now(),
 duration_ms=GREATEST(0, floor(extract(epoch FROM (now()-started_at))*1000)::bigint),
 error_text='Run aborted after AI Control restarted.'
WHERE status IN ('queued','running')`)
	return err
}

func (s Store) CancelQueued(ctx context.Context, id int64) error {
	return s.QueryRowContext(ctx, `UPDATE ai_task_runs r SET finished_at=now(),duration_ms=0,
 status=CASE WHEN t.execution_mode='agent' THEN 'aborted' ELSE 'cancelled' END,
 error_text=CASE WHEN t.execution_mode='agent' THEN 'Run aborted.' ELSE 'Run cancelled.' END
FROM ai_tasks t WHERE r.task_id=t.id AND r.id=$1 AND r.status='queued' RETURNING r.id`, id).Scan(&id)
}

func (s Store) OpenCodeProgress(ctx context.Context, id int64, session string, event *OpenCodeEvent, in, out *int64) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = s.ExecContext(ctx, `UPDATE ai_task_runs SET opencode_session_id=$2,
 opencode_last_event=NULLIF($3::jsonb,'null'::jsonb),tokens_in=$4,tokens_out=$5
WHERE id=$1 AND status='running'`, id, session, data, in, out)
	return err
}

func (s Store) Finish(ctx context.Context, id int64, status, output, model, message string, traces ...Trace) error {
	var v Trace
	if len(traces) > 0 {
		v = traces[0]
	}
	if status != "succeeded" && status != "failed" {
		output = ""
	}
	var event []byte
	if v.OpenCodeEvent != nil {
		event, _ = json.Marshal(v.OpenCodeEvent)
	}
	return s.QueryRowContext(ctx, `UPDATE ai_task_runs SET status=$2,finished_at=now(),
 duration_ms=GREATEST(0, floor(extract(epoch FROM (now()-started_at))*1000)::bigint),
 output_text=NULLIF($3,''),model_used=COALESCE(NULLIF($4,''),model_used),error_text=NULLIF($5,''),fallback_triggered=$6,fallback_reason=$7,context_sources_used=$8,tokens_in=$9,tokens_out=$10,provider=$11,initial_provider=$12,opencode_session_id=NULLIF($13,''),opencode_last_event=$14::jsonb
WHERE id=$1 AND status IN ('queued','running') RETURNING id`, id, status, safeOutput(output), safeModel(model), Clean(message), v.Triggered, v.Reason, array(v.Sources), v.In, v.Out, v.Provider, v.Initial, v.OpenCodeSession, event).Scan(&id)
}

func (s Store) Runs(ctx context.Context, id int64) ([]Run, error) {
	return s.queryRuns(ctx, id, true)
}

func (s Store) RunSummaries(ctx context.Context) ([]Run, error) {
	return s.queryRuns(ctx, 0, false)
}

func (s Store) queryRuns(ctx context.Context, id int64, full bool) ([]Run, error) {
	rows, err := s.QueryContext(ctx, `SELECT id,coalesce(task_id,deleted_task_id),trigger_type,status,created_at,started_at,finished_at,
 CASE WHEN $2 THEN output_text END,error_text,duration_ms,model_used,requested_model,fallback_triggered,fallback_reason,context_sources_used,tokens_in,tokens_out,coalesce(opencode_session_id,''),coalesce(opencode_last_event,'null'::jsonb)
FROM ai_task_runs WHERE $1::bigint=0 OR id=$1 ORDER BY id DESC LIMIT 100`, id, full)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Run{}
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.TaskID, &r.Trigger, &r.Status, &r.Created, &r.Started, &r.Finished, &r.Output, &r.Error, &r.Duration, &r.Model, &r.Requested, &r.Triggered, &r.Reason, jsonColumn{&r.Sources}, &r.In, &r.Out, &r.OpenCodeSession, jsonColumn{&r.OpenCodeEvent}); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s Store) Enable(ctx context.Context, id int64) error {
	return s.QueryRowContext(ctx, "UPDATE ai_tasks SET enabled=true WHERE id=$1 RETURNING id", id).Scan(&id)
}

// Lock the parent before detaching completed history so concurrent enqueues cannot orphan work.
func (s Store) DeleteTask(ctx context.Context, id int64) error {
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, "SELECT id FROM ai_tasks WHERE id=$1 FOR UPDATE", id).Scan(&id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE ai_task_runs SET deleted_task_id=task_id,task_id=NULL WHERE task_id=$1 AND status NOT IN ('running','queued')", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM ai_tasks WHERE id=$1", id); err != nil {
		return err
	}
	return tx.Commit()
}
