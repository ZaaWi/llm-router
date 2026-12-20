package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

func TestDecodeModelNormalizesAliasAndFallback(t *testing.T) {
	for _, fallback := range []string{`""`, `"  \t "`, `null`, `"backup"`} {
		body := `{"alias":"  gemini-main\t","fallback_alias":` + fallback + `}`
		r := httptest.NewRequest(http.MethodPost, "/v1/models", strings.NewReader(body))
		var m db.Model
		if !decodeModel(httptest.NewRecorder(), r, &m) || m.Alias != "gemini-main" {
			t.Fatal("expected a trimmed alias")
		}
		if fallback == `"backup"` {
			if m.Fallback == nil || *m.Fallback != "backup" {
				t.Fatal("expected the selected fallback to be preserved")
			}
		} else if m.Fallback != nil {
			t.Fatal("expected no fallback")
		}
	}
}

func TestUpstreamPreservesRedactedDetail(t *testing.T) {
	w := httptest.NewRecorder()
	upstream(w, transport.HTTPResponseError{
		Status: http.StatusForbidden,
		Detail: "Credential [redacted] was rejected.",
		Body:   []byte("private response body"),
	})
	if w.Code != http.StatusBadGateway ||
		!strings.Contains(w.Body.String(), "Credential [redacted] was rejected.") ||
		strings.Contains(w.Body.String(), "private response body") {
		t.Fatal("expected a 502 with the upstream status and sanitized detail")
	}
}

func TestAuthAndValidation(t *testing.T) {
	token := strings.Repeat("x", 32)
	h := New(token, &scheduler.Scheduler{})
	for _, test := range []struct {
		method, path, auth, body string
		status                   int
	}{
		{"GET", "/healthz", "", "", 200},
		{"GET", "/api/v1/models", "", "", 401},
		{"POST", "/api/v1/tasks", "Bearer " + token, "{", 400},
		{"GET", "/v1/models", "", "", 401},
		{"GET", "/v1/models", "Bearer wrong", "", 401},
		{"GET", "/v1/opencode.json", "", "", 401},
		{"POST", "/v1/tasks", "Bearer " + token, `{"name":"x","class":"A","runner":"chat","execution_mode":"agent","model":"hybrid-general","prompt":"x","timeout_seconds":1}`, 400},
		{"POST", "/v1/tasks", "Bearer " + token, `{"extra":1}`, 400},
		{"POST", "/v1/tasks/0/run", "Bearer " + token, "", 400},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
		r.Header.Set("Authorization", test.auth)
		h.ServeHTTP(w, r)
		if w.Code != test.status || strings.Contains(w.Body.String(), token) {
			t.Errorf("%s returned %d", test.path, w.Code)
		}
	}
}

func TestOpenCodePinRejectsUnservedModel(t *testing.T) {
	oc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/model":
			w.Write([]byte(`{"data":[]}`))
		case "/provider":
			w.Write([]byte(`{"connected":["opencode"],"all":[{"id":"opencode","models":{"big-pickle":{"id":"big-pickle","status":"active"}}}]}`))
		case "/zen":
			w.Write([]byte(`{"data":[{"id":"qwen4-max-free","status":"deprecated"}]}`))
		case "/zen-unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(404)
		}
	}))
	defer oc.Close()
	s := &scheduler.Scheduler{Router: scheduler.Router{Agent: opencode.Client{Base: oc.URL}}}
	for _, tc := range []struct {
		catalog string
		status  int
	}{
		{"/zen", http.StatusBadRequest},
		{"/zen-unavailable", http.StatusBadGateway},
	} {
		t.Run(tc.catalog, func(t *testing.T) {
			h := http.NewServeMux()
			plane(h, s, oc.URL+tc.catalog)
			w := httptest.NewRecorder()
			r := httptest.NewRequest("PUT", "/v1/providers/opencode/pins", strings.NewReader(`{"model":"qwen4-max-free","pinned":true}`))
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("expected %d, got %d: %s", tc.status, w.Code, w.Body.String())
			}
		})
	}
}
