package opencode

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/config"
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

func (c Client) Run(ctx context.Context, provider, model, prompt string) (string, error) {
	var s struct{ ID string }
	if err := c.Auth.Do(ctx, "POST", c.Base+"/session", map[string]string{"title": "AI task"}, &s); err != nil {
		return "", err
	}
	if !sessionID.MatchString(s.ID) {
		return "", transport.ErrUpstream
	}
	base := c.Base + "/session/" + s.ID
	var reply struct {
		Info struct {
			Tokens *struct{ Input, Output int64 }
			Error  *struct {
				Name string
				Data struct {
					Message    string
					StatusCode int
				}
			}
		}
		Parts []struct{ Type, Text string }
	}
	err := c.Auth.Do(ctx, "POST", base+"/message", map[string]any{
		"model": map[string]string{"providerID": provider, "modelID": model},
		"parts": []map[string]string{{"type": "text", "text": prompt}},
	}, &reply)
	if err != nil {
		abort, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = c.Auth.Do(abort, "POST", base+"/abort", nil, nil)
		return "", err
	}
	if t := reply.Info.Tokens; t != nil && c.Usage != nil {
		c.Usage(t.Input, t.Output)
	}
	if e := reply.Info.Error; e != nil {
		msg := c.Auth.Redact(e.Name + " " + e.Data.Message)
		if e.Data.StatusCode != 0 {
			return "", fmt.Errorf("%w %s", transport.HTTPError(e.Data.StatusCode), msg)
		}
		return "", errors.New(msg)
	}
	var text string
	for _, p := range reply.Parts {
		if p.Type == "text" {
			text += p.Text
		}
	}
	if text == "" {
		return "", transport.ErrUpstream
	}
	return c.Auth.Redact(text), nil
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
