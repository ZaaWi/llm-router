package runtimecfg

import (
	"encoding/json"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	m := db.Model{Alias: "route", Enabled: true, Provider: "openrouter", Runtime: "litellm", Upstream: "vendor/name"}
	l, _ := Render([]db.Model{m})
	if _, ok := l["router_settings"].(obj)["fallbacks"]; ok {
		t.Fatal("implicit fallback")
	}
	target := "local"
	m.Fallback = &target
	l, o := Render([]db.Model{m, {Alias: target, Provider: "ollama", Runtime: "ollama", Enabled: true}, {Runtime: "opencode", Upstream: "big-pickle", Enabled: true}})
	b, _ := json.Marshal(o)
	if l["router_settings"].(obj)["fallbacks"] == nil || !strings.Contains(string(b), "route--direct") || !strings.Contains(string(b), "big-pickle") || strings.Contains(string(b), "MASTER") {
		t.Fatal("bad runtime configuration")
	}
}
