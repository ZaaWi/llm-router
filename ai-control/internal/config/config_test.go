package config

import (
	"strings"
	"testing"
	"time"
)

func TestConfig(t *testing.T) {
	for _, k := range []string{"DATABASE_URL", "OPENCODE_SERVER_USERNAME", "OPENCODE_SERVER_PASSWORD", "LITELLM_INFERENCE_KEY"} {
		t.Setenv(k, "mock")
	}
	t.Setenv("AI_CONTROL_TOKEN", strings.Repeat("x", 32))
	t.Setenv("LITELLM_MASTER_KEY", "")
	t.Setenv("OPENCODE_FREE_MODELS", "one-free, two-free")
	t.Setenv("OPENCODE_MAX_CONCURRENT_RUNS", "")
	t.Setenv("OPENCODE_STALL_TIMEOUT", "")
	if c, err := Load(); err != nil || len(c.Free) != 2 || c.MaxAgentRuns != 1 || c.OpenCodeStallTimeout != 90*time.Second {
		t.Fatal("valid config rejected")
	}
	t.Setenv("OPENCODE_STALL_TIMEOUT", "15s")
	if c, err := Load(); err != nil || c.OpenCodeStallTimeout != 15*time.Second {
		t.Fatal("configured stall timeout rejected")
	}
	t.Setenv("OPENCODE_STALL_TIMEOUT", "-1s")
	if _, err := Load(); err == nil {
		t.Fatal("negative stall timeout accepted")
	}
	t.Setenv("OPENCODE_STALL_TIMEOUT", "")
	t.Setenv("OPENCODE_MAX_CONCURRENT_RUNS", "2")
	if c, err := Load(); err != nil || c.MaxAgentRuns != 2 {
		t.Fatal("configured agent concurrency rejected")
	}
	t.Setenv("OPENCODE_MAX_CONCURRENT_RUNS", "5")
	if _, err := Load(); err == nil {
		t.Fatal("accepted agent concurrency above total worker capacity")
	}
	t.Setenv("OPENCODE_MAX_CONCURRENT_RUNS", "")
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
