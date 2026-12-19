package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

type Model struct {
	Profile  string  `json:"key_profile"`
	Alias    string  `json:"alias"`
	Runtime  string  `json:"runtime"`
	Provider string  `json:"provider"`
	Upstream string  `json:"upstream_model"`
	Class    string  `json:"data_class"`
	Timeout  int     `json:"timeout_sec"`
	Budget   float64 `json:"daily_budget_usd"`
	Fallback *string `json:"fallback_alias"`
	Enabled  bool    `json:"enabled"`
}

func (s Store) Models(ctx context.Context) ([]Model, error) {
	rows, e := s.QueryContext(ctx, "SELECT row_to_json(m) FROM ai_models m ORDER BY alias")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []Model{}
	for rows.Next() {
		var m Model
		if e = rows.Scan(jsonColumn{&m}); e != nil {
			return nil, e
		}
		list = append(list, m)
	}
	return list, rows.Err()
}
func (s Store) Change(ctx context.Context, method string, m Model) error {
	if method == "DELETE" {
		return s.QueryRowContext(ctx, "DELETE FROM ai_models WHERE alias=$1 RETURNING alias", m.Alias).Scan(&m.Alias)
	}
	q := "INSERT INTO ai_models(alias,runtime,provider,upstream_model,data_class,timeout_sec,daily_budget_usd,fallback_alias,enabled,key_profile) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)"
	if method == "PUT" {
		q = "UPDATE ai_models SET runtime=$2,provider=$3,upstream_model=$4,data_class=$5,timeout_sec=$6,daily_budget_usd=$7,fallback_alias=$8,enabled=$9,key_profile=$10 WHERE alias=$1"
	}
	return s.QueryRowContext(ctx, q+" RETURNING alias", m.Alias, m.Runtime, m.Provider, m.Upstream, m.Class, m.Timeout, m.Budget, m.Fallback, m.Enabled, m.Profile).Scan(&m.Alias)
}
func (s Store) Update(ctx context.Context, t Task) error {
	return s.QueryRowContext(ctx, "UPDATE ai_tasks SET name=$2,class=$3,model=$4,runner=$5,execution_mode=$5,prompt=$6,cron=$7,event=$8,timeout_seconds=$9,context_sources=$10,delivery=$11,mcp_profile_id=$12,context_profile_id=$13,system_instructions=$14 WHERE id=$1 RETURNING id", t.ID, t.Name, t.Class, t.Model, t.Runner, t.Prompt, t.Cron, t.Event, t.Timeout, array(t.Sources), t.Delivery, t.MCPProfileID, t.ContextProfileID, t.SystemInstructions).Scan(&t.ID)
}
func array(v []string) string {
	if v == nil {
		return "[]"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

type OpenCodeRetryAction struct {
	Reason   string `json:"reason,omitempty"`
	Provider string `json:"provider,omitempty"`
	Title    string `json:"title,omitempty"`
	Message  string `json:"message,omitempty"`
	Label    string `json:"label,omitempty"`
}

type OpenCodeEvent struct {
	Message    string               `json:"message,omitempty"`
	ErrorName  string               `json:"error_name,omitempty"`
	StatusCode int                  `json:"status_code,omitempty"`
	Attempt    *int                 `json:"attempt,omitempty"`
	Next       *int64               `json:"next,omitempty"`
	Action     *OpenCodeRetryAction `json:"action,omitempty"`
	Type       string               `json:"type"`
	Status     string               `json:"status,omitempty"`
	Tool       string               `json:"tool,omitempty"`
	Permission string               `json:"permission,omitempty"`
	Target     string               `json:"target,omitempty"`
}

type Trace struct {
	MCPProfileName  string         `json:"mcp_profile_name,omitempty"`
	MCPTools        []string       `json:"mcp_tools_used"`
	OpenCodeSession string         `json:"opencode_session_id,omitempty"`
	OpenCodeEvent   *OpenCodeEvent `json:"opencode_last_event,omitempty"`
	Requested       *string        `json:"requested_model"`
	Triggered       bool           `json:"fallback_triggered"`
	Reason          *string        `json:"fallback_reason"`
	Sources         []string       `json:"context_sources_used"`
	In              *int64         `json:"tokens_in"`
	Out             *int64         `json:"tokens_out"`
	Provider        string         `json:"-"`
	Initial         string         `json:"-"`
}

// pgx through database/sql returns JSON bytes on Go 1.26.
type jsonColumn struct{ dest any }

func (c jsonColumn) Scan(src any) error {
	switch v := src.(type) {
	case []byte:
		return json.Unmarshal(v, c.dest)
	case string:
		return json.Unmarshal([]byte(v), c.dest)
	default:
		return errors.New("invalid JSON column")
	}
}

func NativeModel(name string) bool {
	return ValidID(name) && (name == "big-pickle" || strings.HasSuffix(name, "-free"))
}

func (s Store) Pins(ctx context.Context, id string) ([]string, error) {
	q := "SELECT model FROM ai_shortlist WHERE provider=$1 ORDER BY model"
	if id == "opencode" {
		q = "SELECT model FROM ai_opencode_models WHERE $1='opencode' ORDER BY model"
	}
	rows, e := s.QueryContext(ctx, q, id)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []string{}
	for rows.Next() {
		var name string
		if e = rows.Scan(&name); e != nil {
			return nil, e
		}
		list = append(list, name)
	}
	return list, rows.Err()
}
func (s Store) Pin(ctx context.Context, id, name string, on bool) error {
	if id == "opencode" {
		q := "DELETE FROM ai_opencode_models WHERE model=$1"
		if on {
			q = "INSERT INTO ai_opencode_models(model) VALUES($1) ON CONFLICT DO NOTHING"
		}
		_, err := s.ExecContext(ctx, q, name)
		return err
	}
	q := "DELETE FROM ai_shortlist WHERE provider=$1 AND model=$2"
	if on {
		q = "INSERT INTO ai_shortlist(provider,model) VALUES($1,$2) ON CONFLICT DO NOTHING"
	}
	_, err := s.ExecContext(ctx, q, id, name)
	return err
}
