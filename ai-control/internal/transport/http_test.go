package transport

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGoogleAPIKeyRedaction(t *testing.T) {
	const key = "test-google-key"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":{"message":"Rejected credential ` + r.Header.Get("x-goog-api-key") + `"}}`))
	}))
	defer srv.Close()

	auth := Auth{GoogleAPIKey: key}
	err := auth.Do(t.Context(), http.MethodGet, srv.URL, nil, nil)
	var upstream HTTPResponseError
	if !errors.As(err, &upstream) || upstream.Detail != "Rejected credential [redacted]" || strings.Contains(err.Error(), key) {
		t.Fatal("expected a sanitized upstream detail and error string")
	}
	if auth.Redact("x-goog-api-key: "+key) != "[redacted]" {
		t.Fatal("expected the header value to be redacted")
	}
}
