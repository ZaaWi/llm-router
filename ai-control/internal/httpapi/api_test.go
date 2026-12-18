package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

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
