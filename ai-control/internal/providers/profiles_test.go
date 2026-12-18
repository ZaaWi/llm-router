package providers

import (
	"crypto/rand"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"testing"
)

func TestProfiles(t *testing.T) {
	c := Client{Keys: map[string][]byte{}}
	id := "openrouter"
	a, b := rand.Text(), rand.Text()
	for _, in := range []Change{{"add", "Main", a}, {"add", "Ops", b}, {"default", "Ops", ""}} {
		if c.Change(id, in, nil) != nil {
			t.Fatal("profile mutation")
		}
	}
	p, ok := c.Use(id, "Main")
	if !ok || p.auth(id).Bearer != a || c.auth(id).Bearer != b {
		t.Fatal("wrong profile")
	}
	if c.Change(id, Change{"delete", "Main", ""}, []db.Model{{Provider: id, Profile: "Main"}}) == nil {
		t.Fatal("deleted referenced key")
	}
	if c.Change(id, Change{"delete", "Main", ""}, nil) != nil || len(c.Keys[Reference(id, "Main")]) != 0 {
		t.Fatal("delete failed")
	}
	if c.Change(id, Change{"rotate", "Ops", a}, nil) != nil || c.auth(id).Bearer != a {
		t.Fatal("default rotation")
	}
}
