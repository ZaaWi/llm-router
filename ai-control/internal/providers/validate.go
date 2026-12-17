package providers

import (
	"context"

	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

func Validate(ctx context.Context, provider, key string) error {
	return validate(ctx, provider, key, "https://openrouter.ai/api/v1/key", "https://integrate.api.nvidia.com/v1/models")
}

func validate(ctx context.Context, provider, key, router, nim string) error {
	if key == "" {
		return transport.ErrUpstream
	}
	auth := transport.Auth{Bearer: key}
	switch provider {
	case "openrouter":
		var r struct{ Data map[string]any }
		if auth.Do(ctx, "GET", router, nil, &r) == nil && len(r.Data) > 0 {
			return nil
		}
	case "nvidia":
		var r struct{ Data []struct{ ID string } }
		if auth.Do(ctx, "GET", nim, nil, &r) == nil && len(r.Data) > 0 && r.Data[0].ID != "" {
			return nil
		}
	}
	return transport.ErrUpstream
}
