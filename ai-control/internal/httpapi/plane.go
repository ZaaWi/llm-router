package httpapi

import (
	"errors"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/providers"
	"github.com/zaawi/llm-router/ai-control/internal/runtimecfg"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
	"github.com/zaawi/llm-router/ai-control/internal/sources"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

func failure(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg}, nil)
}
func upstream(w http.ResponseWriter, err error) {
	var response transport.HTTPResponseError
	if errors.As(err, &response) {
		response.Detail = db.Clean(response.Detail)
		log.Printf("upstream HTTP status=%d detail=%q", response.Status, response.Detail)
		failure(w, http.StatusBadGateway, response.Error())
		return
	}
	var status transport.HTTPError
	if errors.As(err, &status) {
		log.Printf("upstream HTTP status=%d", status)
		failure(w, 502, status.Error())
		return
	}
	failure(w, 502, err.Error())
}

func decodeModel(w http.ResponseWriter, r *http.Request, m *db.Model) bool {
	if !decode(w, r, m) {
		return false
	}
	m.Alias = strings.TrimSpace(m.Alias)
	if m.Fallback != nil && strings.TrimSpace(*m.Fallback) == "" {
		m.Fallback = nil
	}
	return true
}

func rejectModel(w http.ResponseWriter, reason string) {
	log.Printf("model alias rejected: %s", reason)
	failure(w, http.StatusBadRequest, reason)
}

func plane(mux *http.ServeMux, s *scheduler.Scheduler, zenCatalogURL string) {
	var changes sync.Mutex
	profileRoutes(mux, s, &changes)
	provider := func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := r.PathValue("provider")
		if strings.HasSuffix(r.URL.Path, "/stats") {
			id = "openrouter"
		}
		if id != "" && providers.Env[id] == "" && id != "ollama" && id != "opencode" {
			w.WriteHeader(404)
			return
		}
		client := providers.Client{Store: s.Store, Local: s.Router.Local.Base, Agent: s.Router.Agent, ZenCatalogURL: zenCatalogURL}
		save := r.Method == "PUT"
		if save {
			changes.Lock()
			defer changes.Unlock()
		}
		if (providers.Env[id] != "" || id == "" || strings.HasSuffix(r.URL.Path, "/stats")) && !strings.HasSuffix(r.URL.Path, "/pins") {
			keys, e := runtimecfg.Keys(ctx)
			if e != nil {
				upstream(w, e)
				return
			}
			client.Keys = keys
		}
		if label := r.URL.Query().Get("profile"); label != "" {
			var ok bool
			client, ok = client.Use(id, label)
			if !ok {
				failure(w, 400, "invalid profile")
				return
			}
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/pins"):
			if providers.Env[id] == "" && id != "opencode" {
				w.WriteHeader(404)
				return
			}
			if save {
				var in struct {
					Model  string
					Pinned bool
				}
				if !decode(w, r, &in) || !db.ValidID(in.Model) || id == "opencode" && !db.NativeModel(in.Model) {
					failure(w, 400, "invalid model")
					return
				}
				if id != "opencode" {
					reply(w, 200, true, s.Store.Pin(ctx, id, in.Model, in.Pinned))
					return
				}
				if in.Pinned {
					ok, err := client.OpenCodeAllowed(ctx, in.Model)
					if err != nil {
						upstream(w, err)
						return
					}
					if !ok {
						failure(w, 400, "Model is not served by OpenCode.")
						return
					}
				}
				rows, err := s.Store.Models(ctx)
				if err != nil {
					reply(w, 0, nil, err)
					return
				}
				for _, m := range rows {
					if !in.Pinned && m.Enabled && m.Runtime == id && m.Upstream == in.Model {
						failure(w, 409, "Disable the routing aliases for this model first.")
						return
					}
				}
				if err = s.Store.Pin(ctx, id, in.Model, in.Pinned); err != nil {
					reply(w, 0, nil, err)
					return
				}
				err = reconcileProfiles(r, s)
				if err != nil {
					failure(w, 503, "Model access saved but OpenCode reconciliation failed. Re-save to retry.")
					return
				}
				reply(w, 200, true, nil)
				return
			}
			list, e := s.Store.Pins(ctx, id)
			reply(w, 200, list, e)
		case save:
			var in providers.Change
			if providers.Env[id] == "" || !decode(w, r, &in) {
				failure(w, 400, "invalid provider or key")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/key") {
				in.Label = client.Default(id)
				in.Action = "rotate"
				if in.Label == "" {
					in.Label = "Original"
					in.Action = "add"
				}
			}
			rows, e := s.Store.Models(ctx)
			if e != nil {
				reply(w, 0, nil, e)
				return
			}
			if e = client.Change(id, in, rows); e != nil {
				failure(w, 409, e.Error())
				return
			}
			if e = runtimecfg.Save(ctx, client.Keys); e != nil {
				upstream(w, e)
				return
			}
			reply(w, 200, true, nil)
		case strings.HasSuffix(r.URL.Path, "/profiles"):
			if providers.Env[id] == "" {
				w.WriteHeader(404)
				return
			}
			list, e := client.Profiles(ctx, id)
			reply(w, 200, list, e)
		case strings.HasSuffix(r.URL.Path, "/stats"):
			v, e := client.Stats(ctx)
			if e != nil {
				upstream(w, e)
				return
			}
			reply(w, 200, v, nil)
		case strings.HasSuffix(r.URL.Path, "/models"):
			v, e := client.Browse(ctx, id, r.URL.Query().Get("filter"))
			if e != nil {
				upstream(w, e)
				return
			}
			reply(w, 200, v, nil)
		case id != "":
			v, e := client.Status(ctx, id, true)
			if e != nil {
				upstream(w, e)
				return
			}
			reply(w, 200, v, nil)
		default:
			ids := []string{"openrouter", "nvidia", "gemini", "ollama", "opencode"}
			list := make([]providers.Status, len(ids))
			var wg sync.WaitGroup
			for i, p := range ids {
				wg.Go(func() { list[i], _ = client.Status(ctx, p, true) })
			}
			wg.Wait()
			reply(w, 200, list, nil)
		}
	}
	for _, pattern := range []string{"GET /v1/providers/{provider}/profiles", "PUT /v1/providers/{provider}/profiles", "GET /v1/providers/{provider}/pins", "PUT /v1/providers/{provider}/pins", "GET /v1/providers", "PUT /v1/providers/{provider}/key", "POST /v1/providers/{provider}/check", "GET /v1/providers/openrouter/stats", "GET /v1/providers/{provider}/models"} {
		mux.HandleFunc(pattern, provider)
	}
	mux.HandleFunc("GET /v1/context-sources", func(w http.ResponseWriter, r *http.Request) {
		list := []map[string]string{}
		for _, a := range sources.Registry {
			list = append(list, map[string]string{"id": a.ID(), "name": a.Name(), "description": a.Description(), "data_class": a.DataClass()})
		}
		reply(w, 200, list, nil)
	})
	models := func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		alias := r.PathValue("alias")
		m := db.Model{Alias: alias, Enabled: true, Timeout: 60}
		if r.Method != "GET" {
			changes.Lock()
			defer changes.Unlock()
			write := r.Method != "DELETE"
			if write && !decodeModel(w, r, &m) {
				rejectModel(w, "Invalid model JSON or field type.")
				return
			}
			if write && alias != "" && alias != m.Alias {
				rejectModel(w, "Alias must match the alias in the URL.")
				return
			}
			name := m.Alias
			if m.Runtime == "opencode" || !write {
				name = strings.TrimPrefix(name, "opencode/")
			}
			if !scheduler.Event.MatchString(name) || write && !scheduler.ModelAliasOK(m.Alias) {
				rejectModel(w, "Invalid alias format.")
				return
			}
		}
		rows, e := s.Store.Models(ctx)
		if e != nil {
			reply(w, 0, nil, e)
			return
		}
		free, e := s.Store.Pins(ctx, "opencode")
		if e != nil {
			reply(w, 0, nil, e)
			return
		}
		if r.Method == "GET" {
			if strings.HasSuffix(r.URL.Path, ".json") {
				profiles, e := s.Store.MCPProfiles(ctx, 0)
				if e != nil {
					reply(w, 0, nil, e)
					return
				}
				_, o := runtimecfg.Render(rows, free, profiles...)
				reply(w, 200, o, nil)
				return
			}
			aliases := []string{}
			for _, m := range rows {
				if m.Enabled && m.Runtime != "opencode" {
					aliases = append(aliases, m.Alias)
				}
			}
			reply(w, 200, map[string]any{"aliases": aliases, "native_free": free, "models": rows}, nil)
			return
		}
		if r.Method != "DELETE" {
			if reason := scheduler.ModelRejection(m, rows); reason != "" {
				rejectModel(w, reason)
				return
			}
		}
		if r.Method != "DELETE" && m.Enabled && m.Runtime == "opencode" {
			if !slices.Contains(free, m.Upstream) {
				failure(w, 409, "Enable this model in the OpenCode connector first.")
				return
			}
			client := providers.Client{Store: s.Store, Local: s.Router.Local.Base, Agent: s.Router.Agent}
			served, err := client.OpenCodeServed(ctx, m.Upstream)
			if err != nil {
				upstream(w, err)
				return
			}
			if !served {
				failure(w, 409, "Model is not served by the active OpenCode provider.")
				return
			}
		}
		if m.Profile != "" {
			keys, err := runtimecfg.Keys(ctx)
			if err != nil {
				upstream(w, err)
				return
			}
			if _, ok := (providers.Client{Keys: keys}).Use(m.Provider, m.Profile); !ok {
				failure(w, 400, "invalid key profile")
				return
			}
		}
		if e = s.Store.Change(ctx, r.Method, m); e != nil {
			failure(w, 409, "alias missing, duplicated or referenced")
			return
		}
		next, e := s.Store.Models(ctx)
		if e == nil {
			var profiles []db.MCPProfile
			profiles, e = s.Store.MCPProfiles(ctx, 0)
			if e == nil {
				e = runtimecfg.Apply(ctx, next, free, profiles)
			}
		}
		if e != nil {
			failure(w, 503, "Alias saved but runtime reconciliation failed. Re-save to retry.")
			return
		}
		reply(w, 200, true, nil)
	}
	for _, p := range []string{"GET /v1/models", "GET /v1/opencode.json", "POST /v1/models", "PUT /v1/models/{alias...}", "DELETE /v1/models/{alias...}"} {
		mux.HandleFunc(p, models)
	}
	task := func(w http.ResponseWriter, r *http.Request, id int64) {
		changes.Lock()
		defer changes.Unlock()
		var t db.Task
		if !decode(w, r, &t) || t.ID != 0 && t.ID != id || t.Mode != "" && t.Runner != "" && t.Mode != t.Runner {
			w.WriteHeader(400)
			return
		}
		if t.Mode != "" {
			t.Runner = t.Mode
		}
		if t.Delivery == "" {
			t.Delivery = "history"
		}
		if utf8.RuneCountInString(t.SystemInstructions) > 512 || db.Clean(t.SystemInstructions) != t.SystemInstructions {
			failure(w, 400, "Invalid system instructions. Use up to 512 characters of clean text.")
			return
		}
		rows, e := s.Store.Models(r.Context())
		if e != nil {
			reply(w, 0, nil, e)
			return
		}
		if !resolveProfiles(w, r, s, &t) {
			return
		}
		if !scheduler.Valid(t, rows) || db.Clean(t.Prompt) != t.Prompt || db.Clean(t.Name) != t.Name {
			failure(w, 400, "invalid or sensitive prompt, schedule, context, delivery or model policy")
			return
		}
		if id != 0 {
			t.ID = id
			reply(w, 200, true, s.Store.Update(r.Context(), t))
			return
		}
		id, e = s.Store.Create(r.Context(), t)
		reply(w, 201, map[string]int64{"id": id}, e)
	}
	mux.HandleFunc("POST /v1/tasks", func(w http.ResponseWriter, r *http.Request) { task(w, r, 0) })
	mux.HandleFunc("PUT /v1/tasks/{id}", withID(task))
}
