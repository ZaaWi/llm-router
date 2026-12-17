package providers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestValidate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("no bearer")
		}
		switch r.URL.Path {
		case "/api/v1/key":
			w.Write([]byte(`{"data":{"limit":1}}`))
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"demo"}]}`))
		default:
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	for _, p := range []string{"openrouter", "nvidia"} {
		if validate(t.Context(), p, "mock", srv.URL+"/api/v1/key", srv.URL+"/v1/models") != nil {
			t.Error(p)
		}
		if validate(t.Context(), p, "mock", srv.URL, srv.URL) == nil {
			t.Error("accepted rejection")
		}
	}
}
