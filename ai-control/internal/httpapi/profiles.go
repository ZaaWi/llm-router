package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/runtimecfg"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
	"github.com/zaawi/llm-router/ai-control/internal/sources"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

var profileName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func profileMetadata(name, description string) bool {
	return name != "none" && profileName.MatchString(name) && len(description) <= 512 && db.Clean(description) == description
}

func profileDBError(w http.ResponseWriter, err error) {
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) {
		switch constraint.Code {
		case "23503":
			failure(w, 409, "Profile is still bound to a task.")
			return
		case "23505":
			failure(w, 409, "A profile with that name already exists.")
			return
		}
	}
	reply(w, 0, nil, err)
}

type toolDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func profileRoutes(mux *http.ServeMux, s *scheduler.Scheduler, changes *sync.Mutex) {
	catalog := func(r *http.Request) ([]toolDefinition, error) {
		url := strings.TrimSuffix(strings.TrimRight(os.Getenv("OPENCODE_MCP_READONLY_URL"), "/"), "/mcp")
		token := os.Getenv("MCP_READONLY_TOKEN")
		if url == "" || token == "" {
			return nil, transport.ErrUpstream
		}
		var tools []toolDefinition
		err := (transport.Auth{Bearer: token}).Do(r.Context(), "GET", url+"/internal/tools", nil, &tools)
		return tools, err
	}
	mux.HandleFunc("GET /v1/profiles/mcp/tools", func(w http.ResponseWriter, r *http.Request) {
		tools, err := catalog(r)
		reply(w, 200, tools, err)
	})
	handle := func(w http.ResponseWriter, r *http.Request, id int64) {
		ctx := r.Context()
		mcp := r.PathValue("kind") == "mcp"
		if !mcp && r.PathValue("kind") != "context" {
			http.NotFound(w, r)
			return
		}
		if r.Method == "GET" {
			if mcp {
				list, err := s.Store.MCPProfiles(ctx, id)
				profileResult(w, id, list, err)
			} else {
				list, err := s.Store.ContextProfiles(ctx, id)
				profileResult(w, id, list, err)
			}
			return
		}
		changes.Lock()
		defer changes.Unlock()
		var err error
		switch {
		case r.Method == "DELETE":
			err = s.Store.DeleteProfile(ctx, r.PathValue("kind"), id)
		case mcp:
			var p db.MCPProfile
			if !decode(w, r, &p) || p.ID != 0 && p.ID != id || !profileMetadata(p.Name, p.Description) ||
				len(p.SystemInstructions) > 512 || strings.Contains(p.SystemInstructions, "{env:") || strings.Contains(p.SystemInstructions, "{file:") ||
				db.Clean(p.SystemInstructions) != p.SystemInstructions || p.MaxPodLogLines < 0 || p.MaxPodLogLines > 100 ||
				slices.Contains(p.AllowedTools, "get_pod_logs") != (p.MaxPodLogLines > 0) {
				failure(w, 400, "Invalid profile name, metadata or pod log limit.")
				return
			}
			tools, e := catalog(r)
			if e != nil {
				failure(w, 503, "MCP tool catalog unavailable.")
				return
			}
			allowed := map[string]bool{}
			for _, tool := range tools {
				allowed[tool.Name] = true
			}
			if !validMembers(p.AllowedTools, allowed) {
				failure(w, 400, "Select known MCP tools without duplicates.")
				return
			}
			p.ID = id
			id, err = s.Store.SaveMCPProfile(ctx, p)
		default:
			var p db.ContextProfile
			allowed := map[string]bool{}
			for id := range sources.Registry {
				allowed[id] = true
			}
			if !decode(w, r, &p) || p.ID != 0 && p.ID != id || !profileMetadata(p.Name, p.Description) || !validMembers(p.Sources, allowed) {
				failure(w, 400, "Invalid profile metadata or context sources.")
				return
			}
			if id != 0 {
				tasks, e := s.Store.AllTasks(ctx)
				if e != nil {
					reply(w, 0, nil, e)
					return
				}
				for _, t := range tasks {
					if t.ContextProfileID == nil || *t.ContextProfileID != id {
						continue
					}
					for _, source := range p.Sources {
						if sources.Registry[source].DataClass() < t.Class {
							failure(w, 409, "A bound task cannot use these context sources under its data class.")
							return
						}
					}
				}
			}
			p.ID = id
			id, err = s.Store.SaveContextProfile(ctx, p)
		}
		if err != nil && !(mcp && r.Method == "DELETE" && errors.Is(err, sql.ErrNoRows)) {
			profileDBError(w, err)
			return
		}
		if mcp && os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
			if err = reconcileProfiles(r, s); err != nil {
				failure(w, 503, "Profile change saved. Retry to reconcile the OpenCode configuration.")
				return
			}
		}
		status := http.StatusOK
		if r.Method == "POST" {
			status = http.StatusCreated
		}
		reply(w, status, map[string]int64{"id": id}, nil)
	}
	for _, pattern := range []string{"GET /v1/profiles/{kind}", "POST /v1/profiles/{kind}"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { handle(w, r, 0) })
	}
	for _, pattern := range []string{"GET /v1/profiles/{kind}/{id}", "PUT /v1/profiles/{kind}/{id}", "DELETE /v1/profiles/{kind}/{id}"} {
		mux.HandleFunc(pattern, withID(handle))
	}
}

func validMembers(list []string, available map[string]bool) bool {
	if list == nil {
		return false
	}
	for _, name := range list {
		if !available[name] {
			return false
		}
		delete(available, name)
	}
	return true
}

func profileResult[T any](w http.ResponseWriter, id int64, list []T, err error) {
	if err != nil {
		reply(w, 0, nil, err)
		return
	}
	if id == 0 {
		reply(w, 200, list, nil)
		return
	}
	if len(list) == 0 {
		reply(w, 0, nil, sql.ErrNoRows)
		return
	}
	reply(w, 200, list[0], nil)
}

func reconcileProfiles(r *http.Request, s *scheduler.Scheduler) error {
	ctx := r.Context()
	models, err := s.Store.Models(ctx)
	if err != nil {
		return err
	}
	free, err := s.Store.Pins(ctx, "opencode")
	if err != nil {
		return err
	}
	profiles, err := s.Store.MCPProfiles(ctx, 0)
	if err != nil {
		return err
	}
	return runtimecfg.ApplyOpenCode(ctx, models, free, profiles)
}

func resolveProfiles(w http.ResponseWriter, r *http.Request, s *scheduler.Scheduler, t *db.Task) bool {
	ctx := r.Context()
	if t.MCPProfileID != nil {
		if *t.MCPProfileID <= 0 {
			failure(w, 400, "Invalid tool profile.")
			return false
		}
		rows, err := s.Store.MCPProfiles(ctx, *t.MCPProfileID)
		if err != nil {
			reply(w, 0, nil, err)
			return false
		}
		if len(rows) == 0 {
			failure(w, 400, "Unknown tool profile.")
			return false
		}
		t.MCP = &rows[0]
	}
	if t.ContextProfileID != nil {
		if *t.ContextProfileID <= 0 {
			failure(w, 400, "Invalid context profile.")
			return false
		}
		rows, err := s.Store.ContextProfiles(ctx, *t.ContextProfileID)
		if err != nil {
			reply(w, 0, nil, err)
			return false
		}
		if len(rows) == 0 {
			failure(w, 400, "Unknown context profile.")
			return false
		}
		t.Context = &rows[0]
	}
	return true
}
