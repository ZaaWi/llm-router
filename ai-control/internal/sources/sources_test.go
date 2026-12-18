package sources

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSensorBoundary(t *testing.T) {
	secret := rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/state" {
			t.Error("wrong source")
		}
		json.NewEncoder(w).Encode(map[string]any{"dht11": map[string]any{"temperature": 25, "apiKey": secret, "nested": []string{"Bearer " + secret}}, "other": secret})
	}))
	defer srv.Close()
	s := Registry["pimix.sensors"].(source)
	s.base = srv.URL
	data, e := s.Fetch(t.Context(), nil)
	if e != nil || !strings.Contains(data, "temperature") || strings.Contains(data, secret) {
		t.Fatal("unsafe context")
	}
}
