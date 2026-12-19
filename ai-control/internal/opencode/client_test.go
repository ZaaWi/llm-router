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

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

func TestConfig(t *testing.T) {
	for _, free := range [][]string{nil, {"demo-free"}} {
		b, err := json.Marshal(Generate([]string{"local-private"}, free))
		s := string(b)
		if err != nil || !strings.Contains(s, `"bash":"deny"`) || !strings.Contains(s, `"external_directory":"deny"`) || strings.Contains(s, "MASTER") || !strings.Contains(s, "{env:LITELLM_INFERENCE_KEY}") || !strings.Contains(s, "http://litellm.llm-router.svc.cluster.local:4000/v1") || strings.Contains(s, `"whitelist":["demo-free"]`) != (len(free) > 0) {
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
			var req struct {
				Model  map[string]string
				System string
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model["providerID"] != "litellm" || req.Model["modelID"] != "hybrid-general" || req.System != "Keep answers brief." {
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
	if text, id, _, err := c.Run(t.Context(), "litellm", "hybrid-general", "hello", "Keep answers brief."); err != nil || text != "ready" || id != "ses_1" {
		t.Fatal("message failed")
	}
}

func TestTimeoutWhileConnectingEventStream(t *testing.T) {
	closed := make(chan struct{})
	aborted := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/session":
			fmt.Fprint(w, `{"id":"ses_connecting"}`)
		case "/event":
			<-r.Context().Done()
			close(closed)
		case "/session/ses_connecting/abort":
			close(aborted)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	_, id, _, err := (Client{Base: srv.URL}).Run(ctx, "gateway", "route", "test", "")
	if id != "ses_connecting" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline for session awaiting stream connection, got id=%s err=%v", id, err)
	}
	select {
	case <-aborted:
	default:
		t.Fatal("session was not aborted before returning")
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("SSE connection was left open")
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
			_, id, last, err := (Client{Base: srv.URL}).Run(ctx, "gateway", "route", "test", "")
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

func TestStructuredHTTPErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		want     string
		forbid   string
		wantCode transport.HTTPError
	}{
		{
			name:     "unknown error wrapping model not found with stack",
			code:     500,
			body:     `{"name":"UnknownError","data":{"message":"ProviderModelNotFoundError: Model not found: opencode/qwen4-max-free. Did you mean: deepseek-v4.1-flash-free?\n    at <anonymous> (/$bunfs/root/chunk.js:1:1)","ref":"err_1"}}`,
			want:     "ProviderModelNotFoundError: Model not found: opencode/qwen4-max-free",
			forbid:   "$bunfs",
			wantCode: 500,
		},
		{
			name:     "named model not found without message",
			code:     500,
			body:     `{"name":"ProviderModelNotFoundError","data":{"providerID":"opencode","modelID":"qwen4-max-free"}}`,
			want:     "ProviderModelNotFoundError: Model not found: opencode/qwen4-max-free",
			wantCode: 500,
		},
		{
			name:     "mixed field types preserve nested message",
			code:     400,
			body:     `{"code":400,"data":[],"error":{"name":"BadRequest","code":400,"message":"Invalid model configuration"}}`,
			want:     "BadRequest: Invalid model configuration",
			wantCode: 400,
		},
		{
			name:     "malformed nested error preserves top-level message",
			code:     400,
			body:     `{"data":42,"error":false,"message":"Invalid request"}`,
			want:     "Invalid request",
			wantCode: 400,
		},
		{
			name:     "unrelated model error without message",
			code:     400,
			body:     `{"name":"InvalidModelSettings","data":{"modelID":"qwen4-max-free"}}`,
			want:     "InvalidModelSettings",
			forbid:   "Model not found:",
			wantCode: 400,
		},
		{
			name:     "redacts secrets and auth password",
			code:     400,
			body:     `{"code":"BadRequest","message":"failed with super-secret-pass and api_key=sk-1234567890abcdef"}`,
			want:     "BadRequest: failed with [redacted] and [redacted]",
			forbid:   "super-secret-pass",
			wantCode: 400,
		},
		{
			name:     "non-json html body is discarded",
			code:     502,
			body:     `<html><body>502 Bad Gateway internal-host</body></html>`,
			want:     "Upstream HTTP 502 (Bad Gateway).",
			forbid:   "internal-host",
			wantCode: 502,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/session":
					fmt.Fprint(w, `{"id":"ses_err"}`)
				case "/event":
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {}\n\n")
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				case "/session/ses_err/message":
					w.WriteHeader(tc.code)
					fmt.Fprint(w, tc.body)
				case "/session/ses_err/abort":
					w.WriteHeader(200)
				default:
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			c := Client{Base: srv.URL, Auth: transport.Auth{User: "u", Password: "super-secret-pass"}}
			_, _, _, err := c.Run(t.Context(), "opencode", "qwen4-max-free", "hello", "")
			if err == nil {
				t.Fatal("expected error")
			}
			var status transport.HTTPError
			if !errors.As(err, &status) || status != tc.wantCode {
				t.Fatalf("expected HTTPError %d, got %v", tc.wantCode, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q did not contain %q", err.Error(), tc.want)
			}
			if tc.forbid != "" && strings.Contains(err.Error(), tc.forbid) {
				t.Fatalf("error %q leaked forbidden substring %q", err.Error(), tc.forbid)
			}
		})
	}
}

func TestHTTPErrorDetailFallback(t *testing.T) {
	c := Client{Auth: transport.Auth{Password: "super-secret-pass"}}
	err := c.safeHTTPError(transport.HTTPResponseError{
		Status: 502,
		Body:   []byte(`{}`),
		Detail: "Request failed: super-secret-pass\ninternal stack",
	})
	if got := err.Error(); got != "Upstream HTTP 502 (Bad Gateway). Request failed: [redacted]" {
		t.Fatalf("unexpected error: %q", got)
	}
}

func TestDeniedExternalDirectoryPattern(t *testing.T) {
	c := Client{}
	cases := []struct {
		name       string
		part       part
		wantPerm   string
		wantTarget string
	}{
		{
			name: "explicit pattern prefix",
			part: part{
				Type: "tool",
				Tool: "read",
				State: struct {
					Status, Error string
					Input         struct {
						FilePath, Path, Workdir, Command string
					}
				}{
					Status: "error",
					Error:  deniedRule + ` Here are some of the relevant rules [{"permission":"external_directory","pattern":"/proc/1/environ","action":"deny"},{"permission":"*","pattern":"*","action":"deny"}]`,
				},
			},
			wantPerm:   "external_directory",
			wantTarget: "/proc/*",
		},
		{
			name: "wildcard rule with bash command path",
			part: part{
				Type: "tool",
				Tool: "bash",
				State: struct {
					Status, Error string
					Input         struct {
						FilePath, Path, Workdir, Command string
					}
				}{
					Status: "error",
					Input: struct {
						FilePath, Path, Workdir, Command string
					}{Command: "cat /proc/1/environ"},
					Error: deniedRule + ` [{"permission":"external_directory","pattern":"*","action":"deny"}]`,
				},
			},
			wantPerm:   "external_directory",
			wantTarget: "/proc/*",
		},
		{
			name: "bash denied by policy",
			part: part{
				Type: "tool",
				Tool: "bash",
				State: struct {
					Status, Error string
					Input         struct {
						FilePath, Path, Workdir, Command string
					}
				}{
					Status: "error",
					Input: struct {
						FilePath, Path, Workdir, Command string
					}{Command: "printenv"},
					Error: deniedRule + ` [{"permission":"bash","pattern":"*","action":"deny"}]`,
				},
			},
			wantPerm:   "bash",
			wantTarget: "shell command (arguments omitted)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := c.toolEvent(tc.part)
			if ev == nil || ev.Status != "denied" || ev.Permission != tc.wantPerm || ev.Target != tc.wantTarget {
				t.Fatalf("unexpected event: %+v", ev)
			}
			desc := Describe(ev)
			if !strings.Contains(desc, tc.wantTarget) || strings.Contains(desc, "environ") {
				t.Fatalf("unexpected description: %q", desc)
			}
		})
	}
	if got := deniedPattern("/*"); got != "outside workspace" {
		t.Errorf("deniedPattern for root wildcard = %q", got)
	}
	if got := target("/dev/null", ""); got != "/dev/…" {
		t.Errorf("target for /dev/null = %q", got)
	}
}

func TestStepFinishAndIncrementalTokens(t *testing.T) {
	t.Run("zero step tokens fall back to reply totals and preserve tool error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/session":
				fmt.Fprint(w, `{"id":"ses_ok"}`)
			case "/event":
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {}\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			case "/session/ses_ok/message":
				fmt.Fprint(w, `{"info":{"tokens":{"input":30,"output":7}},"parts":[{"type":"tool","tool":"read","state":{"status":"error"}},{"type":"step-finish","tokens":{"input":0,"output":0}},{"type":"text","text":"done"}]}`)
			default:
				w.WriteHeader(404)
			}
		}))
		defer srv.Close()
		var inTotal, outTotal int64
		c := Client{Base: srv.URL, Usage: func(in, out int64) { inTotal, outTotal = in, out }}
		_, _, last, err := c.Run(t.Context(), "opencode", "big-pickle", "hi", "")
		if err != nil || last == nil || last.Status != "error" || last.Tool != "read" {
			t.Fatalf("expected read error event, got last=%+v err=%v", last, err)
		}
		if inTotal != 30 || outTotal != 7 {
			t.Fatalf("expected reply tokens 30/7, got %d/%d", inTotal, outTotal)
		}
	})

	t.Run("reply step-finish beats stopStream race without double counting", func(t *testing.T) {
		var inTotal, outTotal int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/session":
				fmt.Fprint(w, `{"id":"ses_ok"}`)
			case "/event":
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {}\n\n")
				// Step 1 arrives over SSE, step 2 does not arrive before stopStream()
				fmt.Fprint(w, `data: {"type":"message.part.updated","properties":{"part":{"id":"prt_1","type":"step-finish","sessionID":"ses_ok","tokens":{"input":100,"output":25}}}}`+"\n\n")
				fmt.Fprint(w, `data: {"type":"message.part.updated","properties":{"part":{"id":"prt_1","type":"step-finish","sessionID":"ses_ok","tokens":{"input":100,"output":25}}}}`+"\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			case "/session/ses_ok/message":
				fmt.Fprint(w, `{"info":{"tokens":{"input":300,"output":75}},"parts":[{"id":"prt_1","type":"step-finish","tokens":{"input":100,"output":25}},{"type":"text","text":"done"},{"id":"prt_2","type":"step-finish","tokens":{"input":200,"output":50}}]}`)
			default:
				w.WriteHeader(404)
			}
		}))
		defer srv.Close()
		c := Client{Base: srv.URL, Usage: func(in, out int64) { inTotal += in; outTotal += out }}
		text, id, last, err := c.Run(t.Context(), "opencode", "big-pickle", "hi", "")
		if err != nil || text != "done" || id != "ses_ok" {
			t.Fatalf("unexpected run result: text=%q id=%q err=%v", text, id, err)
		}
		if last == nil || last.Type != "step-finish" {
			t.Fatalf("expected step-finish last event, got %+v", last)
		}
		if inTotal != 300 || outTotal != 75 {
			t.Fatalf("expected tokens 300/75, got %d/%d", inTotal, outTotal)
		}
	})

	t.Run("SSE step-finish tokens preserved on aborted run", func(t *testing.T) {
		var inTotal, outTotal int64
		prompt := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/session":
				fmt.Fprint(w, `{"id":"ses_abort"}`)
			case "/event":
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {}\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-prompt:
				case <-r.Context().Done():
					return
				}
				fmt.Fprint(w, `data: {"type":"message.part.updated","properties":{"part":{"id":"prt_1","type":"step-finish","sessionID":"ses_abort","tokens":{"input":120,"output":30}}}}`+"\n\n")
				fmt.Fprint(w, `data: {"type":"message.part.updated","properties":{"part":{"id":"prt_2","type":"step-finish","sessionID":"ses_abort","tokens":{"input":80,"output":15}}}}`+"\n\n")
				fmt.Fprint(w, `data: {"type":"message.part.updated","properties":{"part":{"type":"tool","sessionID":"ses_abort","callID":"call_1","tool":"bash","state":{"status":"error","input":{"command":"env"},"error":"The user has specified a rule which prevents you from using this specific tool call. [{\"permission\":\"bash\",\"pattern\":\"*\",\"action\":\"deny\"}]"}}}}`+"\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			case "/session/ses_abort/message":
				io.Copy(io.Discard, r.Body)
				close(prompt)
				<-r.Context().Done()
			case "/session/ses_abort/abort":
				w.WriteHeader(200)
			default:
				w.WriteHeader(404)
			}
		}))
		defer srv.Close()
		c := Client{Base: srv.URL, Usage: func(in, out int64) { inTotal += in; outTotal += out }}
		_, _, last, err := c.Run(t.Context(), "opencode", "big-pickle", "hi", "")
		if err == nil || last == nil || last.Status != "denied" || last.Permission != "bash" {
			t.Fatalf("expected denied bash error, got last=%+v err=%v", last, err)
		}
		if inTotal != 200 || outTotal != 45 {
			t.Fatalf("expected incremental tokens 200/45 on aborted run, got %d/%d", inTotal, outTotal)
		}
	})
}

func TestGenerateRemoteMCP(t *testing.T) {
	t.Setenv("OPENCODE_MCP_READONLY_URL", "")
	if _, exists := Generate(nil, nil)["mcp"]; exists {
		t.Fatal("MCP should be omitted with no configured URL")
	}

	const endpoint = "http://mcp-readonly.llm-router.svc.cluster.local:8080/mcp"
	t.Setenv("OPENCODE_MCP_READONLY_URL", endpoint)
	t.Setenv("MCP_READONLY_TOKEN", "local-test-sentinel")
	p := db.MCPProfile{Name: "observability", AllowedTools: []string{"get_cluster_summary"}}
	generated := Generate(nil, nil, p)
	b, err := json.Marshal(generated["mcp"])
	if err != nil {
		t.Fatal(err)
	}
	expected := `{"mcp_observability":{"enabled":true,"headers":{"Authorization":"Bearer {env:MCP_READONLY_TOKEN}","X-MCP-Profile-Revision":"` + p.Revision() + `"},"oauth":false,"timeout":10000,"type":"remote","url":"` + endpoint + `/observability"}}`
	if string(b) != expected {
		t.Fatalf("unexpected MCP config: %s", b)
	}
	agents := generated["agent"].(map[string]any)
	permission := func(name string) map[string]string {
		return agents[name].(map[string]any)["permission"].(map[string]string)
	}
	const tool = "mcp_observability_get_cluster_summary"
	if permission(agentName(&p))[tool] != "allow" || permission(agentName(nil))[tool] != "" || permission(agentName(nil))["*"] != "deny" {
		t.Fatal("MCP visibility does not follow the selected profile")
	}

	permissions := generated["permission"].(map[string]any)
	for _, name := range []string{"bash", "external_directory"} {
		if permissions[name] != "deny" {
			t.Errorf("%s should be denied with MCP enabled", name)
		}
	}
}

func TestProviderEventFailures(t *testing.T) {
	for _, tc := range []struct {
		name, event, status, detail string
	}{
		{"retry refusal", `{"type":"session.status","properties":{"sessionID":"ses_test","status":{"type":"retry","message":"Free usage limit reached","attempt":2,"next":1780000000000,"action":{"provider":"opencode","title":"Usage limit","reason":"limit"}}}}`, "retry", "Free usage limit reached"},
		{"session error", `{"type":"session.error","properties":{"sessionID":"ses_test","error":{"name":"ProviderAuthError","data":{"message":"Provider authentication failed"}}}}`, "error", "Provider authentication failed"},
		{"message error", `{"type":"message.updated","properties":{"info":{"sessionID":"ses_test","error":{"name":"APIError","data":{"message":"Quota exceeded","statusCode":429,"isRetryable":true}}}}}`, "error", "Quota exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, aborted := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /session":
					fmt.Fprint(w, `{"id":"ses_test"}`)
				case "GET /event":
					w.Header().Set("Content-Type", "text/event-stream")
					w.(http.Flusher).Flush()
					select {
					case <-started:
					case <-r.Context().Done():
						return
					}
					fmt.Fprint(w, "data: "+`{"type":"message.part.updated","properties":{"part":{"sessionID":"ses_test","id":"p1","type":"step-start"}}}`+"\n\n")
					fmt.Fprintf(w, "data: %s\n\n", tc.event)
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				case "POST /session/ses_test/message":
					_, _ = io.Copy(io.Discard, r.Body)
					close(started)
					<-r.Context().Done()
				case "POST /session/ses_test/abort":
					close(aborted)
				default:
					t.Error("unexpected request")
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			_, _, last, err := (Client{Base: srv.URL}).Run(ctx, "opencode", "big-pickle", "test", "")
			if err == nil || !strings.Contains(err.Error(), tc.detail) || last == nil || last.Status != tc.status || last.Message != tc.detail {
				t.Fatalf("provider failure lost: %+v, %v", last, err)
			}
			if tc.status == "retry" && (last.Attempt == nil || *last.Attempt != 2 || last.Next == nil || *last.Next != 1780000000000 || last.Action == nil || last.Action.Title != "Usage limit") {
				t.Fatalf("retry details lost: %+v", last)
			}
			select {
			case <-aborted:
			default:
				t.Fatal("upstream session was not aborted")
			}
		})
	}
}

func TestProgressStall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []string
		status string
	}{
		{"first progress", []string{`{"type":"server.heartbeat","properties":{}}`, `{"type":"message.part.delta","properties":{"sessionID":"ses_other","delta":"text"}}`}, "stalled"},
		{"idle after deltas and recoverable retry", []string{
			`{"type":"message.part.delta","properties":{"sessionID":"ses_test","delta":"text"}}`,
			`{"type":"session.status","properties":{"sessionID":"ses_test","status":{"type":"retry","message":"Temporary overload","attempt":1,"next":1780000000000}}}`,
		}, "retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/session":
					fmt.Fprint(w, `{"id":"ses_test"}`)
				case "/event":
					w.Header().Set("Content-Type", "text/event-stream")
					w.(http.Flusher).Flush()
					select {
					case <-started:
					case <-r.Context().Done():
						return
					}
					for _, event := range tc.events {
						fmt.Fprintf(w, "data: %s\n\n", event)
					}
					w.(http.Flusher).Flush()
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-r.Context().Done():
							return
						case <-ticker.C:
							fmt.Fprint(w, "data: "+`{"type":"session.status","properties":{"sessionID":"ses_test","status":{"type":"busy"}}}`+"\n\n")
							w.(http.Flusher).Flush()
						}
					}
				case "/session/ses_test/message":
					_, _ = io.Copy(io.Discard, r.Body)
					close(started)
					<-r.Context().Done()
				case "/session/ses_test/abort":
				default:
					t.Error("unexpected request")
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			_, _, last, err := (Client{Base: srv.URL, StallTimeout: 120 * time.Millisecond}).Run(ctx, "opencode", "big-pickle", "test", "")
			if err == nil || !strings.Contains(err.Error(), "no meaningful progress for 120ms") || last == nil || last.Status != tc.status {
				t.Fatalf("unexpected stall result: %+v, %v", last, err)
			}
		})
	}
}
