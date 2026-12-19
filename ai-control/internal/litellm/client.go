package litellm

import (
	"context"

	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

type Client struct {
	Base, Key string
	Usage     func(int64, int64)
}

func (c Client) Chat(ctx context.Context, model, prompt, system string) (string, string, error) {
	var reply struct {
		Usage *struct {
			In  int64 `json:"prompt_tokens"`
			Out int64 `json:"completion_tokens"`
		}
		Model   string
		Choices []struct{ Message struct{ Content string } }
	}
	messages := make([]map[string]string, 0, 2)
	if system != "" {
		messages = append(messages, map[string]string{"role": "system", "content": system})
	}
	messages = append(messages, map[string]string{"role": "user", "content": prompt})
	err := (transport.Auth{Bearer: c.Key}).Do(ctx, "POST", c.Base+"/v1/chat/completions", map[string]any{
		"model":    model,
		"messages": messages,
	}, &reply)
	if err != nil {
		return "", model, err
	}
	if len(reply.Choices) == 0 || reply.Choices[0].Message.Content == "" {
		return "", model, transport.ErrUpstream
	}
	if reply.Usage != nil && c.Usage != nil {
		c.Usage(reply.Usage.In, reply.Usage.Out)
	}
	if reply.Model != "" {
		model = reply.Model
	}
	return (transport.Auth{Bearer: c.Key}).Redact(reply.Choices[0].Message.Content), model, nil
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
