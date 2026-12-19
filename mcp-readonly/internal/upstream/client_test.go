package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestGETOnly(t *testing.T) {
	transport := GETOnly{Next: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			t.Fatalf("non-GET reached the wrapped transport: %s", r.Method)
		}
		return &http.Response{StatusCode: 200}, nil
	})}
	for _, method := range []string{"POST", "PUT", "DELETE", "HEAD", "PATCH", "get"} {
		req := httptest.NewRequest(method, "/", nil)
		if _, err := transport.RoundTrip(req); err == nil {
			t.Errorf("accepted %s", method)
		}
	}
	if _, err := transport.RoundTrip(httptest.NewRequest("GET", "/", nil)); err != nil {
		t.Fatal(err)
	}
}

func TestGetFailuresAndRetries(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		code   string
		total  int
	}{
		{"nonretryable", 403, "private upstream error", "upstream_http", 1},
		{"bounded retry", 503, "private upstream error", "upstream_http", 2},
		{"redirect", 307, "", "upstream_http", 1},
		{"invalid JSON", 200, "{", "upstream_invalid_response", 1},
		{"null", 200, "null", "upstream_invalid_response", 1},
		{"oversized", 200, strings.Repeat(" ", maxBody) + "{}", "upstream_invalid_response", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			var result map[string]any
			status, err := New(time.Second).Get(context.Background(), server.URL, &result)
			var failure *Failure
			if !errors.As(err, &failure) || failure.Code != tt.code || status != tt.status || int(calls.Load()) != tt.total {
				t.Fatalf("status=%d error=%v attempts=%d", status, err, calls.Load())
			}
		})
	}
}

func TestTimeoutAndRecovery(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer server.Close()
		var result map[string]any
		_, err := New(50*time.Millisecond).Get(context.Background(), server.URL, &result)
		var failure *Failure
		if !errors.As(err, &failure) || failure.Code != "upstream_timeout" {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("recovery", func(t *testing.T) {
		var attempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			fmt.Fprint(w, `{"ok":true}`)
		}))
		defer server.Close()
		var result map[string]bool
		status, err := New(time.Second).Get(context.Background(), server.URL, &result)
		if err != nil || status != 200 || !result["ok"] || attempts.Load() != 2 {
			t.Fatalf("status=%d error=%v attempts=%d result=%v", status, err, attempts.Load(), result)
		}
	})
}
