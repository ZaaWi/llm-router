package runtimecfg

import (
	"encoding/json"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	m := db.Model{Alias: "route", Enabled: true, Provider: "openrouter", Runtime: "litellm", Upstream: "vendor/name"}
	l, _ := Render([]db.Model{m}, nil)
	if _, ok := l["router_settings"].(obj)["fallbacks"]; ok {
		t.Fatal("implicit fallback")
	}
	target := "local"
	m.Fallback = &target
	l, o := Render([]db.Model{m, {Alias: target, Provider: "ollama", Runtime: "ollama", Enabled: true}, {Runtime: "opencode", Upstream: "big-pickle", Enabled: true}}, []string{"big-pickle"})
	b, _ := json.Marshal(o)
	if l["router_settings"].(obj)["fallbacks"] == nil || !strings.Contains(string(b), "route--direct") || !strings.Contains(string(b), "big-pickle") || strings.Contains(string(b), "MASTER") {
		t.Fatal("bad runtime configuration")
	}
}

func TestProfileRouting(t *testing.T) {
	m := db.Model{Alias: "route", Enabled: true, Provider: "openrouter", Runtime: "litellm", Upstream: "vendor/name", Profile: "Ops"}
	l, o := Render([]db.Model{m}, nil)
	for _, row := range l["model_list"].([]obj) {
		if row["litellm_params"].(obj)["api_key"] != "os.environ/OPENROUTER_API_KEY_PROFILE_4f7073" {
			t.Fatal("profile missing from public or direct route")
		}
	}
	if o["small_model"] != nil || !o["agent"].(map[string]any)["title"].(map[string]bool)["disable"] {
		t.Fatal("background routing enabled")
	}
}
