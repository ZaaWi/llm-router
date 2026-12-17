package opencode

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

func TestConfig(t *testing.T) {
	for _, free := range [][]string{nil, {"demo-free"}} {
		b, err := json.Marshal(Generate([]string{"local-private"}, free))
		s := string(b)
		if err != nil || strings.Contains(s, "MASTER") || !strings.Contains(s, "{env:LITELLM_INFERENCE_KEY}") || !strings.Contains(s, "http://litellm.llm-router.svc.cluster.local:4000/v1") || strings.Contains(s, `"whitelist":["demo-free"]`) != (len(free) > 0) {
			t.Fatal("invalid provider config")
		}
	}
}

func TestSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			t.Error("missing auth")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /global/health":
			w.Write([]byte(`{"healthy":true}`))
		case "POST /session":
			w.Write([]byte(`{"id":"ses_1"}`))
		case "POST /session/ses_1/message":
			var req struct{ Model map[string]string }
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model["providerID"] != "litellm" || req.Model["modelID"] != "hybrid-general" {
				t.Error("wrong route")
			}
			w.Write([]byte(`{"parts":[{"type":"text","text":"ready"}]}`))
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := Client{Base: srv.URL, Auth: transport.Auth{User: "test"}}
	if err := c.Health(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, err := c.Run(t.Context(), "litellm", "hybrid-general", "hello"); err != nil || text != "ready" {
		t.Fatal("message failed")
	}
}
