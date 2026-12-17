package opencode

import (
	"context"
	"regexp"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/config"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

type Client struct {
	Base string
	Auth transport.Auth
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
	if c.Auth.Do(ctx, "POST", c.Base+"/session", struct{}{}, &s) != nil || !sessionID.MatchString(s.ID) {
		return "", transport.ErrUpstream
	}
	base := c.Base + "/session/" + s.ID
	var reply struct {
		Info  struct{ Error any }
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
	if reply.Info.Error != nil {
		return "", transport.ErrUpstream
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
	return text, nil
}

func Generate(aliases, free []string) map[string]any {
	models := map[string]any{}
	for _, name := range aliases {
		models[name] = map[string]string{"name": name}
	}
	providers := map[string]any{
		"litellm": map[string]any{
			"npm":  "@ai-sdk/openai-compatible",
			"name": "LiteLLM",
			"options": map[string]string{
				"baseURL": config.Gateway + "/v1",
				"apiKey":  "{env:LITELLM_INFERENCE_KEY}",
			},
			"models": models,
		},
	}
	enabled := []string{"litellm"}
	if len(free) > 0 {
		providers["opencode"] = map[string]any{"whitelist": free}
		enabled = append(enabled, "opencode")
	}
	return map[string]any{
		"$schema":           "https://opencode.ai/config.json",
		"enabled_providers": enabled,
		"provider":          providers,
		"model":             "litellm/local-private",
		"small_model":       "litellm/local-fast",
	}
}
