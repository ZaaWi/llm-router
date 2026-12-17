package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/zaawi/llm-router/ai-control/internal/config"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/litellm"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

var Aliases = []string{"local-private", "local-fast", "hybrid-general", "hybrid-general--fallback"}
var Event = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

type Router struct {
	Local, Gateway litellm.Client
	Agent          opencode.Client
	Free           []string
}

func (r Router) Valid(t db.Task) bool {
	if strings.TrimSpace(t.Name) == "" || len(t.Name) > 128 || strings.TrimSpace(t.Prompt) == "" || t.Timeout < 1 || t.Timeout > 900 {
		return false
	}
	if t.Event != "" && !Event.MatchString(t.Event) {
		return false
	}
	if t.Cron != "" {
		if len(strings.Fields(t.Cron)) != 5 || strings.Contains(t.Cron, "=") {
			return false
		}
		if _, err := parser.Parse(t.Cron); err != nil {
			return false
		}
	}
	if t.Runner != "chat" && t.Runner != "agent" {
		return false
	}
	switch t.Class {
	case "A":
		return t.Runner == "chat" && local(t.Model)
	case "B", "C":
		return slices.Contains(Aliases, t.Model) || (t.Runner == "agent" && strings.HasPrefix(t.Model, "opencode/") && slices.Contains(r.Free, strings.TrimPrefix(t.Model, "opencode/")))
	}
	return false
}

func local(m string) bool { return m == "local-private" || m == "local-fast" }

func (r Router) Execute(ctx context.Context, t db.Task) (string, string, error) {
	if !r.Valid(t) {
		return "", "", errors.New("task denied")
	}
	switch {
	case t.Runner == "agent":
		provider, model, ok := strings.Cut(t.Model, "/")
		if !ok {
			provider, model = "litellm", t.Model
		}
		text, err := r.Agent.Run(ctx, provider, model, t.Prompt)
		return text, t.Model, err
	case local(t.Model):
		return r.Local.Chat(ctx, config.LocalModel, t.Prompt)
	default:
		return r.Gateway.Chat(ctx, t.Model, t.Prompt)
	}
}

type Scheduler struct {
	Store  db.Store
	Router Router
	mu     sync.Mutex
	active map[int64]context.CancelFunc
}

func (s *Scheduler) Cancel(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.Store.Finish(ctx, id, "cancelled", "", "", "Run cancelled."); err != nil {
		return err
	}
	if stop := s.active[id]; stop != nil {
		stop()
	}
	return nil
}

func (s *Scheduler) schedule(ctx context.Context, minute time.Time) error {
	tasks, err := s.Store.Tasks(ctx, true)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		rule, err := parser.Parse(t.Cron)
		if err == nil && rule.Next(minute.Add(-time.Minute)).Equal(minute) {
			if _, err = s.Store.Enqueue(ctx, t.ID, "", &minute); err != nil {
				return err
			}
		}
	}
	return nil
}

// Run owns all active contexts in the singleton Recreate deployment.
func (s *Scheduler) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var last time.Time
	for ctx.Err() == nil {
		tick, stop := context.WithTimeout(ctx, 5*time.Second)
		minute := time.Now().UTC().Truncate(time.Minute)
		if !last.Equal(minute) {
			if s.schedule(tick, minute) == nil {
				last = minute
			} else {
				log.Print("cron scan failed")
			}
		}
		for tick.Err() == nil {
			s.mu.Lock()
			if len(s.active) >= 4 {
				s.mu.Unlock()
				break
			}
			id, t, err := s.Store.Claim(tick)
			if err != nil {
				s.mu.Unlock()
				if !errors.Is(err, sql.ErrNoRows) {
					log.Print("queue claim failed")
				}
				break
			}
			run, cancel := context.WithTimeout(ctx, time.Duration(t.Timeout)*time.Second)
			if s.active == nil {
				s.active = make(map[int64]context.CancelFunc)
			}
			s.active[id] = cancel
			s.mu.Unlock()
			wg.Go(func() {
				defer cancel()
				output, model, err := s.Router.Execute(run, t)
				status := outcome(run, err)
				var message string
				switch status {
				case "failed":
					message = "Upstream request failed or returned no text."
					var upstream transport.HTTPError
					if errors.As(err, &upstream) {
						message = upstream.Error()
					}
				case "timed_out":
					message = fmt.Sprintf("Task deadline exceeded after %d seconds.", t.Timeout)
				case "cancelled":
					message = "Run cancelled."
				}
				log.Printf("run=%d runner=%s route=%s status=%s timeout_seconds=%d", id, t.Runner, t.Model, status, t.Timeout)
				record, end := context.WithTimeout(context.Background(), 5*time.Second)
				defer end()
				if err := s.Store.Finish(record, id, status, output, model, message); err != nil && !errors.Is(err, sql.ErrNoRows) {
					log.Printf("run %d recording failed", id)
				}
				s.mu.Lock()
				delete(s.active, id)
				s.mu.Unlock()
			})
		}
		stop()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func outcome(ctx context.Context, err error) string {
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return "timed_out"
	case context.Canceled:
		return "cancelled"
	}
	if err != nil {
		return "failed"
	}
	return "succeeded"
}
