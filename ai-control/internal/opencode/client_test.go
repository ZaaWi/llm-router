package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

func TestConfig(t *testing.T) {
	for _, free := range [][]string{nil, {"demo-free"}} {
		b, err := json.Marshal(Generate([]string{"local-private"}, free))
		s := string(b)
		if err != nil || !strings.Contains(s, `"external_directory":"deny"`) || strings.Contains(s, "MASTER") || !strings.Contains(s, "{env:LITELLM_INFERENCE_KEY}") || !strings.Contains(s, "http://litellm.llm-router.svc.cluster.local:4000/v1") || strings.Contains(s, `"whitelist":["demo-free"]`) != (len(free) > 0) {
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
		case "GET /event":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte("data: {}\n\n"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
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
	if text, id, _, err := c.Run(t.Context(), "litellm", "hybrid-general", "hello"); err != nil || text != "ready" || id != "ses_1" {
		t.Fatal("message failed")
	}
}

func TestSessionFailureDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, next, status, permission string
	}{
		{
			name:   "denied",
			next:   `{"type":"message.part.updated","properties":{"part":{"type":"tool","sessionID":"ses_test","callID":"call_1","tool":"read","state":{"status":"error","input":{"filePath":"/etc/opaque-value"},"error":"The user has specified a rule which prevents you from using this specific tool call. Here are some of the relevant rules [{\"permission\":\"external_directory\",\"pattern\":\"*\",\"action\":\"deny\"}]"}}}}`,
			status: "denied", permission: "external_directory",
		},
		{
			name:   "unanswered prompt",
			next:   `{"type":"permission.asked","properties":{"sessionID":"ses_test","permission":"external_directory","patterns":["/etc/*"],"tool":{"callID":"call_1"}}}`,
			status: "pending", permission: "external_directory",
		},
		{name: "timeout", status: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := make(chan struct{})
			aborted := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/session":
					fmt.Fprint(w, `{"id":"ses_test"}`)
				case "/event":
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {}\n\n")
					w.(http.Flusher).Flush()
					select {
					case <-prompt:
					case <-r.Context().Done():
						return
					}
					fmt.Fprint(w, "data: "+`{"type":"permission.asked","properties":{"sessionID":"ses_other","permission":"read"}}`+"\n\n")
					fmt.Fprint(w, "data: "+`{"type":"message.part.updated","properties":{"part":{"type":"tool","sessionID":"ses_test","callID":"call_1","tool":"read","state":{"status":"running","input":{"filePath":"/etc/opaque-value"}}}}}`+"\n\n")
					if tc.next != "" {
						fmt.Fprint(w, "data: "+tc.next+"\n\n")
					}
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				case "/session/ses_test/message":
					io.Copy(io.Discard, r.Body)
					close(prompt)
					<-r.Context().Done()
				case "/session/ses_test/abort":
					aborted <- struct{}{}
				default:
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			timeout := 5 * time.Second
			if tc.next == "" {
				timeout = 500 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			_, id, last, err := (Client{Base: srv.URL}).Run(ctx, "gateway", "route", "test")
			if err == nil || id != "ses_test" || last == nil || last.Tool != "read" ||
				last.Status != tc.status || last.Permission != tc.permission || last.Target != "/etc/…" {
				t.Fatalf("missing or unsafe diagnostics: id=%s last=%+v err=%v", id, last, err)
			}
			if errors.Is(err, context.DeadlineExceeded) != (tc.next == "") {
				t.Fatal("unexpected deadline result")
			}
			select {
			case <-aborted:
			default:
				t.Fatal("session was not aborted")
			}
		})
	}
}
