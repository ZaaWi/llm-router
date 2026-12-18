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

func TestWatchdogHistory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alerts := []any{}
		for i := 0; i < 100; i++ {
			alerts = append(alerts, map[string]any{"timestamp": i, "summary": strings.Repeat("x", 1000)})
		}
		json.NewEncoder(w).Encode(map[string]any{"clients": "unrelated", "alerts": alerts})
	}))
	defer srv.Close()
	s := Registry["labops.watchdog_alerts"].(source)
	s.base = srv.URL
	data, err := s.Fetch(t.Context(), nil)
	if err != nil || len(data) > 32768 || !json.Valid([]byte(data)) || strings.Contains(data, "unrelated") || !strings.Contains(data, `"timestamp":99`) || strings.Contains(data, `"omitted":0`) {
		t.Fatal("watchdog snapshot did not retain bounded recent history")
	}
}

func TestRouterProjection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/state" {
			w.Write([]byte(`{"cudy":{"clients":{"count":4,"clients":["sensitive"]},"cellular":{"rsrp":-91,"public_ip":"sensitive"}}}`))
			return
		}
		w.Write([]byte(`{"usage":{"current_bytes":100},"selected_cycle":"sensitive"}`))
	}))
	defer srv.Close()
	s := Registry["pimix.cudy_status"].(source)
	s.base = srv.URL
	data, err := s.Fetch(t.Context(), nil)
	if err != nil || strings.Contains(data, "sensitive") || !strings.Contains(data, "current_bytes") || !strings.Contains(data, "rsrp") || !strings.Contains(data, "count") {
		t.Fatal("incorrect router context")
	}
}
