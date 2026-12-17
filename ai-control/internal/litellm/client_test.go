package litellm

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if json.NewDecoder(r.Body).Decode(&in) != nil || r.Method != "POST" || r.Header.Get("Authorization") == "" {
			t.Error("bad request")
		}
		switch r.URL.Path {
		case "/credentials":
			if in["credential_values"] == nil {
				t.Error("missing credential")
			}
		case "/config/update":
			w.WriteHeader(403)
			w.Write([]byte("sensitive upstream response"))
		case "/v1/chat/completions":
			if in["model"] == "busy" {
				http.Error(w, "private diagnostic", 429)
				return
			}
			w.Write([]byte(`{"model":"actual","choices":[{"message":{"content":"ok"}}]}`))
		default:
			t.Error("wrong path")
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := Client{Base: srv.URL, Key: "mock"}
	a := Admin{Base: srv.URL, Key: "mock"}
	if got, model, err := c.Chat(ctx, "hybrid-general", "hello"); err != nil || got != "ok" || model != "actual" {
		t.Error("chat failed")
	}
	if _, _, err := c.Chat(ctx, "busy", "hello"); err == nil || err.Error() != "Upstream HTTP 429 (Too Many Requests)." {
		t.Error("unsafe or missing status")
	}
	if err := a.CreateCredential(ctx, "test", "openrouter", "mock"); err != nil {
		t.Error(err)
	}
	if err := a.UpdateConfig(ctx, map[string]any{}); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Error("unsafe error handling")
	}
}
