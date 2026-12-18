package opencode

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/config"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

type Client struct {
	Usage func(int64, int64)
	Base  string
	Auth  transport.Auth
}

func (c Client) Health(ctx context.Context) error {
	var h struct{ Healthy bool }
	if c.Auth.Do(ctx, "GET", c.Base+"/global/health", nil, &h) != nil || !h.Healthy {
		return transport.ErrUpstream
	}
	return nil
}

var sessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func (c Client) Run(ctx context.Context, provider, model, prompt string) (string, string, *db.OpenCodeEvent, error) {
	var s struct{ ID string }
	if err := c.Auth.Do(ctx, "POST", c.Base+"/session", map[string]string{"title": "AI task"}, &s); err != nil {
		return "", "", nil, fmt.Errorf("OpenCode session creation: %w", safeHTTPError(err))
	}
	if len(s.ID) > 128 || !sessionID.MatchString(s.ID) || c.Auth.Redact(s.ID) != s.ID {
		return "", "", nil, transport.ErrUpstream
	}
	base := c.Base + "/session/" + s.ID
	promptCtx, cancelPrompt := context.WithCancel(ctx)
	defer cancelPrompt()
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	ready := make(chan error, 1)
	done := make(chan *db.OpenCodeEvent, 1)
	go func() { done <- c.watch(streamCtx, cancelPrompt, s.ID, ready) }()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case err := <-ready:
		if err != nil {
			return "", s.ID, nil, fmt.Errorf("OpenCode event stream: %w", err)
		}
	case <-ctx.Done():
		return "", s.ID, nil, ctx.Err()
	case <-timer.C:
		return "", s.ID, nil, errors.New("OpenCode event stream did not connect")
	}
	var reply struct {
		Info struct {
			Tokens *struct{ Input, Output int64 }
			Error  *struct {
				Name string
				Data struct {
					StatusCode int
				}
			}
		}
		Parts []part
	}
	err := c.Auth.Do(promptCtx, "POST", base+"/message", map[string]any{
		"model": map[string]string{"providerID": provider, "modelID": model},
		"parts": []map[string]string{{"type": "text", "text": prompt}},
	}, &reply)
	stopStream()
	last := <-done
	for _, p := range reply.Parts {
		if d := c.toolEvent(p); blocked(d) || d != nil && (last == nil || last.Type == "step-finish" && d.Status == "error") {
			last = d
		}
	}
	if err != nil || blocked(last) {
		abort, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = c.Auth.Do(abort, "POST", base+"/abort", nil, nil)
		if blocked(last) {
			return "", s.ID, last, errors.New("OpenCode tool blocked by headless permission policy")
		}
		if last == nil {
			last = &db.OpenCodeEvent{Type: "session.message", Status: "pending"}
		}
		return "", s.ID, last, safeHTTPError(err)
	}
	if t := reply.Info.Tokens; t != nil && c.Usage != nil {
		c.Usage(t.Input, t.Output)
	}
	if e := reply.Info.Error; e != nil {
		msg := "OpenCode assistant error"
		if name := c.name(e.Name); name != "" {
			msg += " (" + name + ")"
		}
		if e.Data.StatusCode != 0 {
			return "", s.ID, last, fmt.Errorf("%w %s", transport.HTTPError(e.Data.StatusCode), msg)
		}
		return "", s.ID, last, errors.New(msg)
	}
	var text string
	for _, p := range reply.Parts {
		if p.Type == "text" {
			text += p.Text
		}
	}
	if text == "" {
		return "", s.ID, last, transport.ErrUpstream
	}
	return c.Auth.Redact(text), s.ID, last, nil
}

func safeHTTPError(err error) error {
	var status transport.HTTPError
	if errors.As(err, &status) {
		return status
	}
	return err
}

func Generate(aliases, free []string) map[string]any {
	models := map[string]any{}
	for _, name := range aliases {
		models[name] = map[string]string{"name": name}
	}
	providers := map[string]any{
		"gateway": map[string]any{
			"npm":  "@ai-sdk/openai-compatible",
			"name": "LiteLLM",
			"options": map[string]string{
				"baseURL": config.Gateway + "/v1",
				"apiKey":  "{env:LITELLM_INFERENCE_KEY}",
			},
			"models": models,
		},
	}
	enabled := []string{"gateway"}
	if len(free) > 0 {
		providers["opencode"] = map[string]any{"whitelist": free}
		enabled = append(enabled, "opencode")
	}
	result := map[string]any{"$schema": "https://opencode.ai/config.json", "enabled_providers": enabled, "provider": providers}
	result["permission"] = map[string]any{
		"*": "allow", "external_directory": "deny", "doom_loop": "deny",
		"question": "deny", "plan_enter": "deny", "plan_exit": "deny",
		"read": map[string]string{"*.env": "deny", "*.env.*": "deny", "*.env.example": "allow"},
	}
	if len(aliases) > 0 {
		preferred := aliases[0]
		for _, alias := range aliases {
			if alias == "local-fast" {
				preferred = alias
			}
		}
		result["model"] = "gateway/" + preferred
	}
	// Background model calls would escape task deadlines and routing policy.
	result["agent"] = map[string]any{"title": map[string]bool{"disable": true}, "summary": map[string]bool{"disable": true}}
	return result
}
