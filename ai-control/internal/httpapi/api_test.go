package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
)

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
		default:
			w.WriteHeader(404)
		}
	}))
	defer oc.Close()
	token := strings.Repeat("x", 32)
	s := &scheduler.Scheduler{Router: scheduler.Router{Agent: opencode.Client{Base: oc.URL}}}
	h := New(token, s)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", "/v1/providers/opencode/pins", strings.NewReader(`{"model":"qwen4-max-free","pinned":true}`))
	r.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatalf("expected 400 rejecting unserved qwen4-max-free, got %d: %s", w.Code, w.Body.String())
	}
}
