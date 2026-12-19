package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

type MCPProfile struct {
	ID                 int64     `json:"id"`
	Name               string    `json:"name"`
	Description        string    `json:"description"`
	AllowedTools       []string  `json:"allowed_tools"`
	MaxPodLogLines     int       `json:"max_pod_log_lines"`
	SystemInstructions string    `json:"system_instructions"`
	UsedByCount        int64     `json:"used_by_count"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

func (p MCPProfile) Revision() string {
	names := slices.Clone(p.AllowedTools)
	slices.Sort(names)
	wire, _ := json.Marshal([]any{p.Name, names, p.MaxPodLogLines, p.SystemInstructions})
	return fmt.Sprintf("%x", sha256.Sum256(wire))[:16]
}

type ContextProfile struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Sources     []string  `json:"sources"`
	UsedByCount int64     `json:"used_by_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (s Store) MCPProfiles(ctx context.Context, id int64) ([]MCPProfile, error) {
	rows, err := s.QueryContext(ctx, `SELECT id,name,description,allowed_tools,max_pod_log_lines,system_instructions,created_at,updated_at,
 (SELECT count(*) FROM ai_tasks WHERE mcp_profile_id=p.id)
 FROM ai_mcp_profiles p WHERE $1::bigint=0 OR id=$1 ORDER BY name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []MCPProfile{}
	for rows.Next() {
		var p MCPProfile
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, jsonColumn{&p.AllowedTools}, &p.MaxPodLogLines, &p.SystemInstructions, &p.CreatedAt, &p.UpdatedAt, &p.UsedByCount); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s Store) ContextProfiles(ctx context.Context, id int64) ([]ContextProfile, error) {
	rows, err := s.QueryContext(ctx, `SELECT id,name,description,sources,created_at,updated_at,
 (SELECT count(*) FROM ai_tasks WHERE context_profile_id=p.id)
 FROM ai_context_profiles p WHERE $1::bigint=0 OR id=$1 ORDER BY name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []ContextProfile{}
	for rows.Next() {
		var p ContextProfile
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, jsonColumn{&p.Sources}, &p.CreatedAt, &p.UpdatedAt, &p.UsedByCount); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s Store) SaveMCPProfile(ctx context.Context, p MCPProfile) (int64, error) {
	if p.ID == 0 {
		var id int64
		err := s.QueryRowContext(ctx, `INSERT INTO ai_mcp_profiles(name,description,allowed_tools,max_pod_log_lines,system_instructions)
 VALUES($1,$2,$3,$4,$5) RETURNING id`, p.Name, p.Description, array(p.AllowedTools), p.MaxPodLogLines, p.SystemInstructions).Scan(&id)
		return id, err
	}
	q := `UPDATE ai_mcp_profiles SET name=$2,description=$3,allowed_tools=$4,max_pod_log_lines=$5,system_instructions=$6,updated_at=now() WHERE id=$1 RETURNING id`
	err := s.QueryRowContext(ctx, q, p.ID, p.Name, p.Description, array(p.AllowedTools), p.MaxPodLogLines, p.SystemInstructions).Scan(&p.ID)
	return p.ID, err
}

func (s Store) SaveContextProfile(ctx context.Context, p ContextProfile) (int64, error) {
	if p.ID == 0 {
		var id int64
		err := s.QueryRowContext(ctx, `INSERT INTO ai_context_profiles(name,description,sources) VALUES($1,$2,$3) RETURNING id`, p.Name, p.Description, array(p.Sources)).Scan(&id)
		return id, err
	}
	err := s.QueryRowContext(ctx, `UPDATE ai_context_profiles SET name=$2,description=$3,sources=$4,updated_at=now() WHERE id=$1 RETURNING id`, p.ID, p.Name, p.Description, array(p.Sources)).Scan(&p.ID)
	return p.ID, err
}

func (s Store) DeleteProfile(ctx context.Context, kind string, id int64) error {
	q := "DELETE FROM ai_context_profiles WHERE id=$1 RETURNING id"
	if kind == "mcp" {
		q = "DELETE FROM ai_mcp_profiles WHERE id=$1 RETURNING id"
	}
	return s.QueryRowContext(ctx, q, id).Scan(&id)
}
