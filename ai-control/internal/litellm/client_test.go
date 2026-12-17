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
			w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		default:
			t.Error("wrong path")
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := Client{Base: srv.URL, Key: "mock"}
	a := Admin{Base: srv.URL, Key: "mock"}
	if got, err := c.Chat(ctx, "hybrid-general", "hello"); err != nil || got != "ok" {
		t.Error("chat failed")
	}
	if err := a.CreateCredential(ctx, "test", "openrouter", "mock"); err != nil {
		t.Error(err)
	}
	if err := a.UpdateConfig(ctx, map[string]any{}); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Error("unsafe error handling")
	}
}
