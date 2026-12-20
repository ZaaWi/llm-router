package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zaawi/llm-router/mcp-readonly/internal/sanitize"
	"github.com/zaawi/llm-router/mcp-readonly/internal/tools"
	"github.com/zaawi/llm-router/mcp-readonly/internal/upstream"
)

var testToken = strings.Repeat("x", 32)

func newService(t *testing.T, handler http.HandlerFunc, logs io.Writer) *Server {
	t.Helper()
	source := httptest.NewServer(handler)
	t.Cleanup(source.Close)
	server, err := New(testToken, tools.Set{Labops: source.URL, PiMix: source.URL, Client: upstream.New(time.Second)},
		slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func requestRPC(h http.Handler, method, body, auth, media, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", media)
	req.Header.Set("Accept", "application/json, text/event-stream")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func post(h http.Handler, body string) *httptest.ResponseRecorder {
	return requestRPC(h, "POST", body, "Bearer "+testToken, "application/json", "")
}

func call(h http.Handler, name, args string) *httptest.ResponseRecorder {
	if args != "" {
		args = `,"arguments":` + args
	}
	return post(h, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q%s}}`, name, args))
}

func result(t *testing.T, res *httptest.ResponseRecorder) (string, bool, int) {
	t.Helper()
	var payload struct {
		Result json.RawMessage
		Error  *rpcError
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || payload.Error != nil || res.Code != 200 {
		t.Fatalf("unexpected response: %d %s", res.Code, res.Body.String())
	}
	var tool toolResult
	if err := json.Unmarshal(payload.Result, &tool); err != nil || len(tool.Content) != 1 || tool.Content[0].Type != "text" {
		t.Fatalf("invalid tool result: %s", payload.Result)
	}
	return tool.Content[0].Text, tool.IsError, len(payload.Result)
}

func TestTransportAndDiscovery(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("discovery or rejected request reached upstream")
	}, io.Discard)
	h := server.Handler()
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	cases := []struct {
		method, auth, media, origin, body string
		status                            int
	}{
		{"POST", "", "application/json", "", list, 401},
		{"POST", "Bearer " + strings.Repeat("y", 32), "application/json", "", list, 401},
		{"POST", "Basic " + testToken, "application/json", "", list, 401},
		{"GET", "Bearer " + testToken, "", "", "", 405},
		{"POST", "Bearer " + testToken, "text/plain", "", list, 415},
		{"POST", "Bearer " + testToken, "application/json", "https://example.org", list, 403},
		{"POST", "Bearer " + testToken, "application/json", "", strings.Repeat(" ", maxRequest+1), 413},
		{"POST", "Bearer " + testToken, "application/json", "", "{", 400},
	}
	for _, tt := range cases {
		res := requestRPC(h, tt.method, tt.body, tt.auth, tt.media, tt.origin)
		if res.Code != tt.status || !strings.Contains(res.Body.String(), `"jsonrpc":"2.0"`) {
			t.Errorf("%s: wanted %d, got %d %s", tt.method, tt.status, res.Code, res.Body.String())
		}
	}
	res := post(h, `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize: %d %s", res.Code, res.Body.String())
	}
	res = post(h, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if res.Code != 202 || res.Body.Len() != 0 {
		t.Fatalf("notification: %d %s", res.Code, res.Body.String())
	}
	res = post(h, list)
	var discovery struct {
		Result struct {
			Tools []tools.Definition
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &discovery); err != nil || len(discovery.Result.Tools) != 6 {
		t.Fatalf("tools/list: %s", res.Body.String())
	}
	validName := regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,63}$`)
	for _, tool := range discovery.Result.Tools {
		if !validName.MatchString(tool.Name) || !tool.Annotations.ReadOnly || tool.Annotations.Destructive ||
			!tool.Annotations.Idempotent || tool.InputSchema.Type != "object" || tool.InputSchema.AdditionalProperties {
			t.Errorf("invalid definition: %+v", tool)
		}
	}

	for _, tt := range []struct {
		path string
		want int
	}{{"/healthz", 200}, {"/readyz", 200}} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", tt.path, nil))
		if rec.Code != tt.want {
			t.Errorf("%s: got %d", tt.path, rec.Code)
		}
	}
	server.Drain()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != 503 {
		t.Errorf("readiness during shutdown returned %d", rec.Code)
	}
}

func TestToolProjections(t *testing.T) {
	var logs bytes.Buffer
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected upstream request headers or method: %s", r.Method)
		}
		switch r.URL.RequestURI() {
		case "/api/status/summary":
			fmt.Fprint(w, `{"sampled_at":123,"nodes":[{"name":"worker","cpu_pct":22,"errors":["password=hidden-value"]}],"cudy":{"clients":[{"hostname":"hidden-client"}]}}`)
		case "/api/alerts?since=42":
			fmt.Fprintf(w, `{"sampled_at":123,"alerts":[{"rule_id":"cudy","timestamp":42,"message":"host 192.168.1.10 aa:bb:cc:dd:ee:ff Bearer fake-secret %s","policy":{"x":"private-policy"}}],"clients":[{"hostname":"hidden-client"}],"policy":{"flag":"private-policy"},"config":{"raw":"private-config"}}`, testToken)
		case "/api/state":
			fmt.Fprint(w, `{"dht11":{"temp_c":23.3,"ts":100,"ir":{"ts":456}},"ldr":{"analog":17},"scale":{"weight_kg":987,"ts":999},"ir":{"bits":654,"ts":456},"cudy":{"cellular":{"band":7,"rsrp":-90,"connected":true,"public_ip":"203.0.113.3","hostname":"hidden-client"},"lan":{"mac":"aa:bb:cc:dd:ee:ff","hostname":"hidden-client"}}}`)
		case "/api/status":
			fmt.Fprint(w, `{"mqtt_connected":true,"sensors":{"dht11":{"last_seen":100,"stale":false},"ldr":{"last_seen":101},"scale":{"last_seen":999},"ir":{"last_seen":456}}}`)
		case "/api/cudy/usage?days=90", "/api/cudy/usage?days=1", "/api/cudy/usage?days=7":
			fmt.Fprint(w, `{"usage":{"monthly_bytes":1234,"hostname":"hidden-client"},"config":{"raw":"private-config"},"burn":{"available":true,"daily":[{"start_ts":12,"billable_bytes":13,"ip":"203.0.113.3"}]}}`)
		default:
			t.Errorf("unexpected upstream URL %s", r.URL.RequestURI())
			w.WriteHeader(404)
		}
	}, &logs)
	h := server.Handler()
	for _, tt := range []struct {
		name, args     string
		want, excluded []string
	}{
		{tools.Summary, "", []string{`"cpu_pct":22`, "REDACTED"}, []string{"clients", "hidden-client", "hidden-value"}},
		{tools.Alerts, `{"since":42}`, []string{`"timestamp":42`, `"rule_id":"cudy"`, "REDACTED"},
			[]string{"clients", "policy", "config", "hidden-client", "192.168.1.10", "aa:bb:cc:dd:ee:ff", "fake-secret", testToken}},
		{tools.Sensors, `{}`, []string{`"temp_c":23.3`, `"analog":17`, `"last_seen":100`},
			[]string{`"scale"`, `"ir"`, "999", "456", "987", "654", "mqtt_connected", "cudy"}},
		{tools.Cudy, `{"days":99}`, []string{`"days":90`, `"band":7`, `"rsrp":-90`, `"monthly_bytes":1234`, `"billable_bytes":13`},
			[]string{"public_ip", "203.0.113.3", "hostname", "hidden-client", "private-config", "dht11"}},
		{tools.Cudy, `{"days":0}`, []string{`"days":1`}, nil},
		{tools.Cudy, `{}`, []string{`"days":7`}, nil},
	} {
		text, failed, _ := result(t, call(h, tt.name, tt.args))
		if failed || !json.Valid([]byte(text)) {
			t.Fatalf("%s: invalid text: %s", tt.name, text)
		}
		for _, fragment := range tt.want {
			if !strings.Contains(text, fragment) {
				t.Errorf("%s: missing %s in %s", tt.name, fragment, text)
			}
		}
		for _, fragment := range tt.excluded {
			if strings.Contains(text, fragment) {
				t.Errorf("%s: unexpected %s in %s", tt.name, fragment, text)
			}
		}
	}
	for _, fragment := range []string{"request_id", "upstream_status", "duration_ms", "bytes_out", "truncated", "error_code"} {
		if !strings.Contains(logs.String(), fragment) {
			t.Errorf("missing structured log field %s", fragment)
		}
	}
	if strings.Contains(logs.String(), testToken) || strings.Contains(logs.String(), "fake-secret") {
		t.Fatal("credential leaked into logs")
	}
}

func TestInvalidArguments(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid arguments reached upstream")
	}, io.Discard)
	h := server.Handler()
	for _, tt := range [][2]string{
		{tools.Summary, `{"extra":1}`}, {tools.Sensors, `null`}, {tools.Sensors, `[]`},
		{tools.Alerts, `{"since":-1}`}, {tools.Alerts, `{"since":"1"}`}, {tools.Alerts, `{"Since":1}`},
		{tools.Cudy, `{"days":null}`}, {tools.Cudy, `{"days":1.5}`}, {tools.Cudy, `{"days":1,"days":2}`},
		{"get_other", `{}`},
	} {
		rec := call(h, tt[0], tt[1])
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"code":-32602`) {
			t.Errorf("%s %s returned %d %s", tt[0], tt[1], rec.Code, rec.Body.String())
		}
	}
}

func TestWatchdogAlertsPrioritizeChecksAndCapHistory(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		alerts := make([]map[string]any, 0, 25)
		for timestamp := 25; timestamp > 0; timestamp-- {
			alerts = append(alerts, map[string]any{"timestamp": timestamp, "message": "Recorded event"})
		}
		if r.URL.Query().Get("since") == "1" {
			for _, alert := range alerts {
				alert["message"] = strings.Repeat("history ", 250)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"alerts": alerts,
			"checks": []map[string]string{
				{"rule_id": "disk", "status": "firing", "display_value": "98%", "message": "Disk almost full"},
				{"rule_id": "network", "status": "ok"},
			},
		})
	}, io.Discard)
	h := server.Handler()
	text, failed, _ := result(t, call(h, tools.Alerts, "{}"))
	checksPos, alertsPos := strings.Index(text, `"checks":`), strings.Index(text, `"alerts":`)
	var projected struct {
		Checks []struct {
			Status       string  `json:"status"`
			DisplayValue *string `json:"display_value"`
			Message      *string `json:"message"`
		}
		Alerts []struct{ Timestamp int }
	}
	if failed || checksPos < 0 || checksPos >= alertsPos || json.Unmarshal([]byte(text), &projected) != nil {
		t.Fatal("expected a valid projection with checks before alerts")
	}
	if len(projected.Checks) != 2 {
		t.Fatal("incorrect watchdog check projection")
	}
	firing, healthy := projected.Checks[0], projected.Checks[1]
	if firing.Status != "firing" || firing.DisplayValue == nil || *firing.DisplayValue != "98%" ||
		firing.Message == nil || *firing.Message != "Disk almost full" {
		t.Fatal("firing check is missing its display value or message")
	}
	if healthy.DisplayValue != nil || healthy.Message != nil {
		t.Fatal("empty optional fields were serialized")
	}
	if len(projected.Alerts) != 20 {
		t.Fatalf("got %d alerts, want 20", len(projected.Alerts))
	}
	for i, alert := range projected.Alerts {
		if alert.Timestamp != i+6 {
			t.Fatalf("unexpected alert timestamp %d at position %d", alert.Timestamp, i)
		}
	}
	text, failed, size := result(t, call(h, tools.Alerts, `{"since":1}`))
	if failed || size > sanitize.MaxOutput || !strings.HasSuffix(text, "[output truncated]") || !strings.Contains(text, "Disk almost full") {
		t.Fatal("long alert history crowded out watchdog check or exceeded output budget")
	}
}

func TestTruncationFailureAndMetrics(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/alerts" {
			fmt.Fprintf(w, `{"alerts":[{"message":%q}]}`, "sk-secret "+strings.Repeat("界", sanitize.MaxOutput))
			return
		}
		w.WriteHeader(403)
		fmt.Fprint(w, "secret upstream error")
	}, io.Discard)
	h := server.Handler()
	text, failed, size := result(t, call(h, tools.Alerts, ""))
	if failed || size > sanitize.MaxOutput || !strings.HasSuffix(text, "[output truncated]") || strings.Contains(text, "sk-secret") {
		t.Fatalf("invalid truncated result: failed=%v size=%d", failed, size)
	}
	text, failed, _ = result(t, call(h, tools.Summary, ""))
	if !failed || !strings.Contains(text, "upstream_http") || strings.Contains(text, "secret upstream error") {
		t.Fatalf("invalid upstream failure result: %s", text)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	for _, value := range []string{
		`mcp_readonly_tool_calls_total{tool="get_watchdog_alerts"} 1`,
		`mcp_readonly_tool_redactions_total{tool="get_watchdog_alerts"} 1`,
		`mcp_readonly_tool_truncations_total{tool="get_watchdog_alerts"} 1`,
		`mcp_readonly_tool_errors_total{tool="get_cluster_summary"} 1`,
		`mcp_readonly_tool_duration_seconds_bucket{tool="get_cluster_summary",le="+Inf"} 1`,
	} {
		if !strings.Contains(rec.Body.String(), value) {
			t.Errorf("missing metric %s", value)
		}
	}
}

func TestClusterOverview(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/api/overview" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected overview request: %s %s", r.Method, r.URL)
		}
		fmt.Fprint(w, `{"nodes":[{"name":"worker","ready":true}],"workloads":[{"name":"labops","ready":1}],"pods":[{"name":"labops-pod","containers":["labops"],"restarts":3},{"name":"pending"}],"services":[{"name":"labops","ports":[8080]}],"warnings":[{"reason":"Failed","message":"password=hidden-value"}],"runtime":[{"fields":["MODE"],"config":"unexpected-config"}]}`)
	}, io.Discard)
	text, failed, size := result(t, call(server.Handler(), tools.Overview, "{}"))
	for _, fragment := range []string{`"name":"worker"`, `"name":"labops"`, `"name":"labops-pod"`, `"ports":[8080]`, `"reason":"Failed"`, "REDACTED", "MODE"} {
		if !strings.Contains(text, fragment) {
			t.Errorf("overview missing %q", fragment)
		}
	}
	if failed || size > sanitize.MaxOutput || !json.Valid([]byte(text)) || strings.Contains(text, "hidden-value") || strings.Contains(text, "unexpected-config") {
		t.Fatal("invalid overview result")
	}
	var projected struct {
		Pods []struct {
			Name     string
			Restarts *int
		}
	}
	if json.Unmarshal([]byte(text), &projected) != nil || len(projected.Pods) != 2 ||
		projected.Pods[0].Restarts == nil || *projected.Pods[0].Restarts != 3 ||
		projected.Pods[1].Restarts == nil || *projected.Pods[1].Restarts != 0 {
		t.Fatal("active and zero restart counts must be included in the overview")
	}
}

func TestPodLogsArguments(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid arguments reached LabOps")
	}, io.Discard)
	for _, args := range []string{
		"", `null`, `[]`, `{}`, `{"namespace":"backops"}`, `{"pod":"worker"}`,
		`{"namespace":"default","pod":"worker"}`, `{"namespace":"backops","pod":"worker.more"}`,
		`{"namespace":"backops","pod":"Worker"}`, `{"namespace":"backops","pod":"../worker"}`,
		`{"namespace":"backops","pod":"worker","container":""}`, `{"namespace":"backops","pod":"worker","container":null}`,
		`{"namespace":"backops","pod":"worker","tail":0}`, `{"namespace":"backops","pod":"worker","tail":101}`,
		`{"namespace":"backops","pod":"worker","tail":1.0}`, `{"namespace":"backops","pod":"worker","tail":1,"tail":2}`,
		`{"namespace":"backops","pod":"worker","previous":"true"}`, `{"namespace":"backops","pod":"worker","previous":null}`,
		`{"namespace":"backops","pod":"worker","Tail":1}`, `{"namespace":"backops","pod":"worker","follow":true}`,
	} {
		rec := call(server.Handler(), tools.PodLogs, args)
		if !strings.Contains(rec.Body.String(), `"code":-32602`) {
			t.Errorf("arguments %s unexpectedly accepted", args)
		}
	}
}

func TestPodLogsBoundsAndRedaction(t *testing.T) {
	var logs bytes.Buffer
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/internal/pods/logs" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected log request: %s %s", r.Method, r.URL)
		}
		var body string
		switch r.URL.RawQuery {
		case "namespace=backops&pod=worker&tail=50":
			body = "log line\nsk-rawkey Bearer rawtoken password=\"two words\"\n-----BEGIN PRIVATE KEY-----\nrawprivate\n-----END PRIVATE KEY-----\n" + testToken + "\n"
		case "container=app&namespace=llm-router&pod=worker&previous=true&tail=1":
			body = "first line\rsecond line"
		case "namespace=monitoring&pod=worker&tail=100":
			body = "password=rawpassword " + strings.Repeat("界", sanitize.MaxOutput)
		default:
			t.Errorf("unexpected LabOps query: %s", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"logs": body, "debug": "upstream debug value"})
	}, &logs)

	h := server.Handler()
	text, failed, _ := result(t, call(h, tools.PodLogs, `{"namespace":"backops","pod":"worker"}`))
	if failed || !json.Valid([]byte(text)) || !strings.Contains(text, "log line") || !strings.Contains(text, "[REDACTED]") {
		t.Fatal("invalid redacted log result")
	}
	for _, secret := range []string{"sk-rawkey", "rawtoken", "two words", "rawprivate", testToken, "upstream debug value"} {
		if strings.Contains(text, secret) || strings.Contains(logs.String(), secret) {
			t.Error("raw log content leaked")
		}
	}
	text, failed, _ = result(t, call(h, tools.PodLogs, `{"namespace":"llm-router","pod":"worker","container":"app","previous":true,"tail":1}`))
	if failed || !strings.Contains(text, "first line") || !strings.Contains(text, `"truncated":true`) || strings.Contains(text, "second line") {
		t.Fatal("invalid line-limited result")
	}
	text, failed, size := result(t, call(h, tools.PodLogs, `{"namespace":"monitoring","pod":"worker","tail":100}`))
	if failed || size > sanitize.MaxOutput || !strings.Contains(text, "[output truncated]") || strings.Contains(text, "rawpassword") {
		t.Fatal("invalid byte-limited result")
	}
	if !strings.Contains(logs.String(), `"tool":"get_pod_logs"`) || strings.Contains(logs.String(), "first line") {
		t.Fatal("structured logging exposed log body or omitted tool name")
	}
}

func TestPreviousPodLogsUnavailable(t *testing.T) {
	const message = "No previous terminated container logs available (pod may have 0 restarts) (logs_unavailable)."
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var logs bytes.Buffer
			server := newService(t, func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "untrusted upstream detail", status)
			}, &logs)
			h := server.Handler()
			text, failed, _ := result(t, call(h, tools.PodLogs, `{"namespace":"backops","pod":"worker","previous":true}`))
			if !failed || text != message || !strings.Contains(logs.String(), `"error_code":"logs_unavailable"`) {
				t.Fatal("expected the previous logs unavailable error and code")
			}
			text, failed, _ = result(t, call(h, tools.PodLogs, `{"namespace":"backops","pod":"worker","previous":false}`))
			if !failed || text != "Unable to read upstream telemetry (upstream_http)." || strings.Contains(logs.String(), "untrusted upstream detail") {
				t.Fatal("expected a generic error for a current logs request")
			}
		})
	}
}

func TestProfileEndpoints(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/api/status/summary" {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL)
		}
		fmt.Fprint(w, `{"sampled_at":123}`)
	}, io.Discard)
	profile := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.Path = "/mcp/" + name
			server.Handler().ServeHTTP(w, r)
		})
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if res := post(profile("missing"), list); res.Code != 404 {
		t.Fatalf("unknown profile: %d %s", res.Code, res.Body)
	}
	h := profile("observability")
	res := post(h, list)
	var reply struct {
		Result struct{ Tools []tools.Definition }
	}
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &reply) != nil {
		t.Fatalf("discovery: %d %s", res.Code, res.Body)
	}
	want := map[string]bool{tools.Summary: true, tools.Overview: true, tools.Alerts: true, tools.PodLogs: true}
	for _, tool := range reply.Result.Tools {
		if !want[tool.Name] {
			t.Errorf("unexpected tool %s", tool.Name)
		}
		delete(want, tool.Name)
	}
	if len(want) != 0 {
		t.Errorf("missing tools %v", want)
	}

	// A disallowed call must still fail with invalid params when all slots are busy.
	for range cap(server.active) {
		server.active <- struct{}{}
	}
	res = call(h, tools.Cudy, "{}")
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"code":-32602`) {
		t.Fatalf("blocked tool: %d %s", res.Code, res.Body)
	}
	<-server.active
	if _, failed, _ := result(t, call(h, tools.Summary, "{}")); failed {
		t.Fatal("allowed tool failed")
	}
}

func TestReloadedProfileLogLimit(t *testing.T) {
	server := newService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tail") != "2" {
			t.Errorf("unexpected log limit: %s", r.URL)
		}
		fmt.Fprint(w, `{"logs":"first\nsecond\nthird","truncated":false}`)
	}, io.Discard)
	server.profileFile = filepath.Join(t.TempDir(), "profiles.json")
	writeConfig := func(body string) {
		t.Helper()
		if err := os.WriteFile(server.profileFile, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(`{"custom":{"allowed_tools":["get_pod_logs"],"max_pod_log_lines":2,"revision":"one"}}`)
	version := "one"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/mcp/custom"
		r.Header.Set("X-MCP-Profile-Revision", version)
		server.Handler().ServeHTTP(w, r)
	})
	args := `{"namespace":"backops","pod":"demo","tail":50}`
	output, failed, _ := result(t, call(h, tools.PodLogs, args))
	if failed || strings.Contains(output, "third") || !strings.Contains(output, `"truncated":true`) {
		t.Fatal(output)
	}
	writeConfig(`{"custom":{"allowed_tools":[],"max_pod_log_lines":0,"revision":"two"}}`)
	if res := call(h, tools.PodLogs, args); res.Code != 503 {
		t.Fatalf("stale revision: %d %s", res.Code, res.Body)
	}
	version = "two"
	if res := call(h, tools.PodLogs, args); !strings.Contains(res.Body.String(), `"code":-32602`) {
		t.Fatal(res.Body)
	}
}
