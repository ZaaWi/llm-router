package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/robfig/cron/v3"

	"github.com/zaawi/llm-router/ai-control/internal/config"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/litellm"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
)

var Event = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

type Router struct {
	Local, Gateway litellm.Client
	Agent          opencode.Client
	Token          string
}

func Valid(t db.Task, models []db.Model) bool {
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
	return allowed(t, models)
}

type Scheduler struct {
	Store        db.Store
	Router       Router
	MaxAgentRuns int
	mu           sync.Mutex
	active       map[int64]activeRun
}

type activeRun struct {
	cancel context.CancelFunc
	agent  bool
}

func (s *Scheduler) Cancel(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run, ok := s.active[id]; ok {
		run.cancel()
		return nil
	}
	return s.Store.CancelQueued(ctx, id)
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
	agentLimit := min(max(1, s.MaxAgentRuns), config.MaxConcurrentRuns)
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
			if len(s.active) >= config.MaxConcurrentRuns {
				s.mu.Unlock()
				break
			}
			agents := 0
			for _, run := range s.active {
				if run.agent {
					agents++
				}
			}
			id, t, err := s.Store.Claim(tick, agents < agentLimit)
			if err != nil {
				s.mu.Unlock()
				if !errors.Is(err, sql.ErrNoRows) {
					log.Print("queue claim failed")
				}
				break
			}
			run, cancel := context.WithTimeout(ctx, time.Duration(t.Timeout)*time.Second)
			if s.active == nil {
				s.active = make(map[int64]activeRun)
			}
			s.active[id] = activeRun{cancel: cancel, agent: t.Runner == "agent"}
			s.mu.Unlock()
			wg.Go(func() {
				defer cancel()
				output, model, trace, err := s.execute(run, id, t)
				s.mu.Lock()
				defer s.mu.Unlock()
				defer delete(s.active, id)
				status := outcome(run, err)
				var message string
				switch status {
				case "failed":
					message = err.Error()
				case "timed_out":
					message = "Model deadline exceeded."
					if run.Err() != nil {
						message = fmt.Sprintf("Task deadline exceeded after %d seconds.", t.Timeout)
					}
				case "cancelled":
					message = "Run cancelled."
					if t.Runner == "agent" {
						status, message = "aborted", "Run aborted."
					}
				}
				if status == "failed" || status == "timed_out" {
					if details := opencode.Describe(trace.OpenCodeEvent); details != "" {
						message += "\n" + details
					}
				}
				fields := fmt.Sprintf("run=%d runner=%s status=%s model=%s timeout_seconds=%d", id, t.Runner, status, model, t.Timeout)
				if trace.OpenCodeSession != "" {
					fields += " opencode_session_id=" + trace.OpenCodeSession
				}
				if summary := safeLogSummary(message); summary != "" {
					fields += fmt.Sprintf(" error=%q", summary)
				}
				log.Print(fields)
				record, end := context.WithTimeout(context.Background(), 5*time.Second)
				defer end()
				if err := s.Store.Finish(record, id, status, output, model, message, trace); err != nil && !errors.Is(err, sql.ErrNoRows) {
					log.Printf("run %d recording failed", id)
				}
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

func safeLogSummary(message string) string {
	if strings.TrimSpace(message) == "" {
		return ""
	}
	cleaned := db.Clean(message)
	lines := strings.Split(strings.ReplaceAll(cleaned, "\r\n", "\n"), "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		if trimmed := strings.Join(strings.Fields(line), " "); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	summary := strings.Join(parts, " | ")
	if len(summary) <= 240 {
		return summary
	}
	end := 237
	for end > 0 && !utf8.RuneStart(summary[end]) {
		end--
	}
	return summary[:end] + "..."
}

func outcome(ctx context.Context, err error) string {
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return "timed_out"
	case context.Canceled:
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed_out"
	}
	if err != nil {
		return "failed"
	}
	return "succeeded"
}
