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

func acceptedRuns(w http.ResponseWriter, ids []int64, err error) {
	type acceptedRun struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	}
	runs := make([]acceptedRun, 0, len(ids))
	for _, id := range ids {
		runs = append(runs, acceptedRun{ID: id, Status: "queued"})
	}
	reply(w, http.StatusAccepted, runs, err)
}

func New(token string, s *scheduler.Scheduler) http.Handler {
	mux := http.NewServeMux()
	plane(mux, s, "")
	mux.HandleFunc("GET /v1/opencode/health", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, true, s.Router.Agent.Health(r.Context()))
	})
	mux.HandleFunc("GET /v1/tasks", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("scope") == "all" {
			list, err := s.Store.AllTasks(r.Context())
			reply(w, 200, list, err)
			return
		}
		list, err := s.Store.Tasks(r.Context(), false)
		reply(w, 200, list, err)
	})
	mux.HandleFunc("DELETE /v1/tasks/{id}", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		reply(w, 200, true, s.Store.Disable(r.Context(), id))
	}))
	mux.HandleFunc("POST /v1/tasks/{id}/enable", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		reply(w, 200, true, s.Store.Enable(r.Context(), id))
	}))
	mux.HandleFunc("DELETE /v1/tasks/{id}/permanent", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		if s.Store.DeleteTask(r.Context(), id) != nil {
			failure(w, 409, "Task missing or has queued or running work")
			return
		}
		reply(w, 200, true, nil)
	}))
	mux.HandleFunc("POST /v1/tasks/{id}/run", withID(func(w http.ResponseWriter, r *http.Request, id int64) {
		ids, err := s.Store.Enqueue(r.Context(), id, "", nil)
		if err == nil && len(ids) == 0 {
			err = sql.ErrNoRows
		}
		acceptedRuns(w, ids, err)
	}))
	mux.HandleFunc("POST /v1/events/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !scheduler.Event.MatchString(name) {
			w.WriteHeader(400)
			return
		}
		ids, err := s.Store.Enqueue(r.Context(), 0, name, nil)
		acceptedRuns(w, ids, err)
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
				err := s.Store.PingContext(ctx)
				if err != nil {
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
