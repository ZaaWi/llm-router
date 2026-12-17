package config

import (
	"strings"
	"testing"
)

func TestConfig(t *testing.T) {
	for _, k := range []string{"DATABASE_URL", "OPENCODE_SERVER_USERNAME", "OPENCODE_SERVER_PASSWORD", "LITELLM_INFERENCE_KEY"} {
		t.Setenv(k, "mock")
	}
	t.Setenv("AI_CONTROL_TOKEN", strings.Repeat("x", 32))
	t.Setenv("LITELLM_MASTER_KEY", "")
	t.Setenv("OPENCODE_FREE_MODELS", "one-free, two-free")
	if c, err := Load(); err != nil || len(c.Free) != 2 {
		t.Fatal("valid config rejected")
	}
	t.Setenv("OPENCODE_FREE_MODELS", "paid")
	if _, err := Load(); err == nil {
		t.Error("accepted non-free model")
	}
	t.Setenv("OPENCODE_FREE_MODELS", "")
	t.Setenv("LITELLM_MASTER_KEY", "mock")
	if _, err := Load(); err == nil {
		t.Error("accepted master key")
	}
}
