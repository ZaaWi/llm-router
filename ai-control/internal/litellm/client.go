package litellm

import (
	"context"

	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

type Client struct{ Base, Key string }

func (c Client) Chat(ctx context.Context, model, prompt string) (string, error) {
	var reply struct {
		Choices []struct{ Message struct{ Content string } }
	}
	err := (transport.Auth{Bearer: c.Key}).Do(ctx, "POST", c.Base+"/v1/chat/completions", map[string]any{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": prompt}},
	}, &reply)
	if err != nil || len(reply.Choices) == 0 || reply.Choices[0].Message.Content == "" {
		return "", transport.ErrUpstream
	}
	return reply.Choices[0].Message.Content, nil
}

// Management operations require separately provisioned credentials.
type Admin struct{ Base, Key string }

func (a Admin) CreateCredential(ctx context.Context, name, provider, key string) error {
	return (transport.Auth{Bearer: a.Key}).Do(ctx, "POST", a.Base+"/credentials", map[string]any{
		"credential_name":   name,
		"credential_values": map[string]string{"api_key": key},
		"credential_info":   map[string]string{"custom_llm_provider": provider},
	}, nil)
}

func (a Admin) UpdateConfig(ctx context.Context, settings map[string]any) error {
	return (transport.Auth{Bearer: a.Key}).Do(ctx, "POST", a.Base+"/config/update", settings, nil)
}
