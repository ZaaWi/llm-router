package main

import (
	"context"
	"testing"
	"time"
)

// deadPortEnv points every store at closed localhost ports so the boot chain
// deterministically falls through to compiled-in defaults offline.
func deadPortEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"REDIS_ADDR":     "127.0.0.1:1",
		"REDIS_USERNAME": "pi-mix",
		"REDIS_PASSWORD": "x",
		"PG_HOST":        "127.0.0.1",
		"PG_PORT":        "1",
		"PG_USER":        "appuser",
		"PG_PASSWORD":    "x",
		"PG_DB":          "appdb",
	} {
		t.Setenv(k, v)
	}
}

func TestBootChainDefaults(t *testing.T) {
	deadPortEnv(t)
	s := newConfigStore()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg, source, err := s.load(ctx)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if source != sourceDefault {
		t.Errorf("source = %q, want %q", source, sourceDefault)
	}
	if cfg.Version != 1 {
		t.Errorf("version = %d, want 1", cfg.Version)
	}
	if len(cfg.Routes) != 6 {
		t.Errorf("default routes = %d, want 6", len(cfg.Routes))
	}
}

func TestRebuildGrouping(t *testing.T) {
	deadPortEnv(t)
	p := newProxy()
	snap := p.snapshot()

	if snap == nil {
		t.Fatal("snapshot is nil")
	}
	if len(snap.groups) != 3 {
		t.Fatalf("groups = %d, want 3 (nemotron-ultra, openrouter-free, local-qwen)", len(snap.groups))
	}
	nemotron := snap.groups["nemotron-ultra"]
	if len(nemotron) != 3 {
		t.Fatalf("nemotron-ultra candidates = %d, want 3", len(nemotron))
	}
	// fallback order must be NVIDIA -> OpenRouter -> local
	if !containsURL(nemotron[0].upstream, "nvidia.com") {
		t.Errorf("fallback[0] upstream = %s, want NVIDIA first", nemotron[0].upstream)
	}
	if !containsURL(nemotron[1].upstream, "openrouter") {
		t.Errorf("fallback[1] upstream = %s, want OpenRouter second", nemotron[1].upstream)
	}
	if !containsURL(nemotron[2].upstream, "ollama") {
		t.Errorf("fallback[2] upstream = %s, want local last", nemotron[2].upstream)
	}
}

func containsURL(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestRewriteModelStripsBody(t *testing.T) {
	body := []byte(`{"model":"nemotron-ultra","messages":[{"role":"user","content":"hi"}],"temperature":0.5}`)
	out, err := rewriteModel(body, "nvidia/nemotron-3-ultra-550b-a55b")
	if err != nil {
		t.Fatalf("rewriteModel: %v", err)
	}
	if !containsURL(string(out), "nvidia/nemotron-3-ultra-550b-a55b") {
		t.Errorf("model not rewritten: %s", out)
	}
	if !containsURL(string(out), "temperature") {
		t.Errorf("extraneous field dropped: %s", out)
	}
}

func TestValidateConfig(t *testing.T) {
	cfg := defaultConfig()
	if err := validateConfig(cfg); err != nil {
		t.Fatalf("default config should validate: %v", err)
	}
	bad := *cfg
	bad.Routes = append([]RouteCfg(nil), cfg.Routes...)
	bad.Routes[0].Upstream = "tcp://not-http"
	if err := validateConfig(&bad); err == nil {
		t.Fatal("expected URL validation to fail")
	}
	empty := Config{Routes: nil}
	if err := validateConfig(&empty); err == nil {
		t.Fatal("expected empty config to fail")
	}
	badKey := *cfg
	badKey.Routes = append([]RouteCfg(nil), cfg.Routes...)
	badKey.Routes[0].APIKeyEnv = "OPENROUTER_API_KEY"
	if err := validateConfig(&badKey); err == nil {
		t.Fatal("expected mismatched API key environment to fail")
	}
	badAlias := *cfg
	badAlias.Aliases = map[string]string{"missing": "does-not-exist"}
	if err := validateConfig(&badAlias); err == nil {
		t.Fatal("expected unknown alias target to fail")
	}
}
