package db

import (
	"context"
	"database/sql"
	_ "embed"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed 001_init.sql
var schema string

type Store struct{ *sql.DB }

type Task struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Class   string `json:"class"`
	Model   string `json:"model"`
	Runner  string `json:"runner"`
	Prompt  string `json:"prompt,omitempty"`
	Cron    string `json:"cron,omitempty"`
	Event   string `json:"event,omitempty"`
	Timeout int    `json:"timeout_seconds"`
}

type Run struct {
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
	if _, err = tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	for _, model := range free {
		if _, err = tx.ExecContext(ctx, "INSERT INTO ai_models VALUES ($1,'opencode') ON CONFLICT DO NOTHING", "opencode/"+model); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s Store) Create(ctx context.Context, t Task) (int64, error) {
	var id int64
	err := s.QueryRowContext(ctx, `INSERT INTO ai_tasks(name,class,model,runner,prompt,cron,event,timeout_seconds)
VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`, t.Name, t.Class, t.Model, t.Runner, t.Prompt, t.Cron, t.Event, t.Timeout).Scan(&id)
	return id, err
}

func (s Store) Tasks(ctx context.Context, scheduled bool) ([]Task, error) {
	rows, err := s.QueryContext(ctx, `SELECT id,name,class,model,runner,cron,event,timeout_seconds FROM ai_tasks WHERE enabled AND (NOT $1::boolean OR cron<>'') ORDER BY id`, scheduled)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Task{}
	for rows.Next() {
		var t Task
		if err := rows.Scan(&t.ID, &t.Name, &t.Class, &t.Model, &t.Runner, &t.Cron, &t.Event, &t.Timeout); err != nil {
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
	rows, err := s.QueryContext(ctx, `INSERT INTO ai_task_runs(task_id,trigger_type,scheduled_at)
SELECT id,$1,$2 FROM ai_tasks WHERE enabled AND (id=$3 OR ($4<>'' AND event=$4))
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

func (s Store) Claim(ctx context.Context) (int64, Task, error) {
	var t Task
	var id int64
	err := s.QueryRowContext(ctx, `UPDATE ai_task_runs r SET status='running',started_at=now()
FROM ai_tasks t WHERE t.id=r.task_id AND r.id=(
 SELECT id FROM ai_task_runs WHERE status='queued' ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
RETURNING r.id,t.id,t.name,t.class,t.model,t.runner,t.prompt,t.cron,t.event,t.timeout_seconds`).Scan(&id, &t.ID, &t.Name, &t.Class, &t.Model, &t.Runner, &t.Prompt, &t.Cron, &t.Event, &t.Timeout)
	return id, t, err
}

func (s Store) Finish(ctx context.Context, id int64, status string) error {
	return s.QueryRowContext(ctx, `UPDATE ai_task_runs SET status=$2,finished_at=now()
WHERE id=$1 AND status IN ('queued','running') RETURNING id`, id, status).Scan(&id)
}

func (s Store) Runs(ctx context.Context, id int64) ([]Run, error) {
	rows, err := s.QueryContext(ctx, `SELECT id,task_id,trigger_type,status,created_at,started_at,finished_at
FROM ai_task_runs WHERE $1::bigint=0 OR id=$1 ORDER BY id DESC LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Run{}
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.TaskID, &r.Trigger, &r.Status, &r.Created, &r.Started, &r.Finished); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// SeededAliases returns only approved gateway and local aliases present in PostgreSQL.
func (s Store) SeededAliases(ctx context.Context, approved []string) ([]string, error) {
	rows, err := s.QueryContext(ctx, `SELECT alias FROM ai_models
 WHERE alias = ANY($1::text[]) ORDER BY array_position($1::text[], alias)`, approved)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var aliases []string
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			return nil, err
		}
		aliases = append(aliases, alias)
	}
	return aliases, rows.Err()
}
