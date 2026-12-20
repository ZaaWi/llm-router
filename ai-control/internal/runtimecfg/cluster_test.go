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
	if router := l["router_settings"].(obj); router["num_retries"] != 0 || router["routing_strategy"] != "simple-shuffle" {
		t.Fatalf("unexpected router settings: %v", router)
	}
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

func TestGeminiRoutes(t *testing.T) {
	for _, tc := range []struct{ profile, env string }{
		{"", "GEMINI_API_KEY"},
		{"Ops", "GEMINI_API_KEY_PROFILE_4f7073"},
	} {
		model := db.Model{Alias: "studio", Enabled: true, Provider: "gemini", Runtime: "litellm", Upstream: "gemini-2.5-flash", Profile: tc.profile}
		config, _ := Render([]db.Model{model}, nil)
		rows := config["model_list"].([]obj)
		if len(rows) != 2 || rows[0]["model_name"] != "studio" || rows[1]["model_name"] != "studio--direct" {
			t.Fatal("Gemini must have a public and direct route")
		}
		for _, row := range rows {
			params := row["litellm_params"].(obj)
			if params["model"] != "gemini/gemini-2.5-flash" || params["api_key"] != "os.environ/"+tc.env {
				t.Fatal("unexpected Gemini model or key reference")
			}
		}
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
