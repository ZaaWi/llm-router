package litellm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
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
			want := []any{map[string]any{"role": "user", "content": "hello"}}
			if in["model"] != "busy" {
				want = append([]any{map[string]any{"role": "system", "content": "Keep answers brief."}}, want...)
			}
			if !reflect.DeepEqual(in["messages"], want) {
				t.Errorf("unexpected messages: %#v", in["messages"])
			}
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
	if got, model, err := c.Chat(ctx, "hybrid-general", "hello", "Keep answers brief."); err != nil || got != "ok" || model != "actual" {
		t.Error("chat failed")
	}
	if _, _, err := c.Chat(ctx, "busy", "hello", ""); err == nil || err.Error() != "Upstream HTTP 429 (Too Many Requests)." {
		t.Error("unsafe or missing status")
	}
	if err := a.CreateCredential(ctx, "test", "openrouter", "mock"); err != nil {
		t.Error(err)
	}
	if err := a.UpdateConfig(ctx, map[string]any{}); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Error("unsafe error handling")
	}
}

func TestOllamaDisconnect(t *testing.T) {
	started, closed := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
			close(closed)
		case <-time.After(3 * time.Second):
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, _, err := (Client{Base: srv.URL}).Chat(ctx, "local", "test", ""); done <- err }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request missing")
	}
	cancel()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("upstream still running")
	}
	if <-done != context.Canceled {
		t.Fatal("lost cancellation")
	}
}
