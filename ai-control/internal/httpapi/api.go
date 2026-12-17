package httpapi

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/providers"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
)

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func reply(w http.ResponseWriter, status int, value any, err error) {
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(404)
		} else {
			w.WriteHeader(503)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func withID(f func(http.ResponseWriter, *http.Request, int64)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			w.WriteHeader(400)
			return
		}
		f(w, r, id)
	}
}

func New(token string, s *scheduler.Scheduler) http.Handler {
	mux := http.NewServeMux()
	models := func(w http.ResponseWriter, r *http.Request) {
		aliases, err := s.Store.SeededAliases(r.Context(), scheduler.Aliases)
		reply(w, 200, map[string]any{"aliases": aliases, "native_free": s.Router.Free}, err)
	}
	mux.HandleFunc("GET /v1/models", models)
	mux.HandleFunc("GET /v1/opencode.json", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, opencode.Generate(scheduler.Aliases, s.Router.Free), nil)
	})
	mux.HandleFunc("GET /v1/opencode/health", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, true, s.Router.Agent.Health(r.Context()))
	})
	mux.HandleFunc("POST /v1/providers/{provider}/validate", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Key string `json:"key"`
		}
		if !decode(w, r, &in) || in.Key == "" {
			w.WriteHeader(400)
			return
		}
		if providers.Validate(r.Context(), r.PathValue("provider"), in.Key) != nil {
			w.WriteHeader(422)
			return
		}
		reply(w, 200, true, nil)
	})
	mux.HandleFunc("GET /v1/tasks", func(w http.ResponseWriter, r *http.Request) {
		list, err := s.Store.Tasks(r.Context(), false)
		reply(w, 200, list, err)
	})
	mux.HandleFunc("POST /v1/tasks", func(w http.ResponseWriter, r *http.Request) {
		var t db.Task
		if !decode(w, r, &t) || t.ID != 0 || !s.Router.Valid(t) {
			w.WriteHeader(400)
			return
		}
		id, err := s.Store.Create(r.Context(), t)
		reply(w, 201, map[string]int64{"id": id}, err)
	})
	mux.HandleFunc("DELETE /v1/tasks/{id}", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		reply(w, 200, true, s.Store.Disable(r.Context(), id))
	}))
	mux.HandleFunc("POST /v1/tasks/{id}/run", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		ids, err := s.Store.Enqueue(r.Context(), id, "", nil)
		if err == nil && len(ids) == 0 {
			err = sql.ErrNoRows
		}
		reply(w, 202, ids, err)
	}))
	mux.HandleFunc("POST /v1/events/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !scheduler.Event.MatchString(name) {
			w.WriteHeader(400)
			return
		}
		ids, err := s.Store.Enqueue(r.Context(), 0, name, nil)
		reply(w, 202, ids, err)
	})
	mux.HandleFunc("GET /v1/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("summary") == "true" {
			runs, err := s.Store.RunSummaries(r.Context())
			reply(w, 200, runs, err)
			return
		}
		runs, err := s.Store.Runs(r.Context(), 0)
		reply(w, 200, runs, err)
	})
	mux.HandleFunc("GET /v1/runs/{id}", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		runs, err := s.Store.Runs(r.Context(), id)
		if err == nil && len(runs) == 0 {
			err = sql.ErrNoRows
		}
		if err != nil {
			reply(w, 0, nil, err)
			return
		}
		reply(w, 200, runs[0], nil)
	}))
	mux.HandleFunc("POST /v1/runs/{id}/cancel", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		reply(w, 200, true, s.Cancel(r.Context(), id))
	}))
	api := http.StripPrefix("/api", mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/healthz":
				reply(w, 200, true, nil)
				return
			case "/readyz":
				ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
				defer cancel()
				aliases, err := s.Store.SeededAliases(ctx, scheduler.Aliases)
				if err != nil || len(aliases) != len(scheduler.Aliases) {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				reply(w, 200, true, nil)
				return
			}
		}
		if token == "" || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(401)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			api.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}
