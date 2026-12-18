package sources

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
	"regexp"
	"time"
)

type ContextSource interface {
	ID() string
	Name() string
	Description() string
	DataClass() string
	Fetch(context.Context, map[string]string) (string, error)
}
type source struct {
	id, name, description, class, base string
	paths                              []string
}

func (s source) ID() string          { return s.id }
func (s source) Name() string        { return s.name }
func (s source) Description() string { return s.description }
func (s source) DataClass() string   { return s.class }

const Lab = "http://labops.backops.svc.cluster.local:8080/api"
const mix = "http://api-server.pi-mix.svc.cluster.local:8080/api"

var Registry = map[string]ContextSource{}

func init() {
	for _, s := range []source{
		{"labops.cluster_summary", "Cluster summary", "LabOps service health", "B", Lab, []string{"/status/summary"}},
		{"labops.watchdog_alerts", "Watchdog alerts", "Current LabOps alerts", "B", Lab, []string{"/alerts"}},
		{"pimix.cudy_status", "Cudy status", "Router telemetry and usage", "B", mix, []string{"/cudy/usage", "/state"}},
		{"pimix.sensors", "Sensors", "DHT11 and LDR readings", "B", mix, []string{"/state"}},
	} {
		Registry[s.id] = s
	}
}

var sensitive = regexp.MustCompile("(?i)secret|token|key|auth|cookie|password|passwd|credential|session|private|signature|dsn|connection.string")

func scrub(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if sensitive.MatchString(k) || db.Clean(k) != k {
				delete(x, k)
			} else {
				x[k] = scrub(val)
			}
		}
	case []any:
		for i, val := range x {
			x[i] = scrub(val)
		}
	case string:
		return db.Clean(x)
	}
	return v
}
func (s source) Fetch(ctx context.Context, _ map[string]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	snapshot := map[string]any{}
	for _, path := range s.paths {
		var data any
		if err := (transport.Auth{}).Do(ctx, "GET", s.base+path, nil, &data); err != nil {
			return "", err
		}
		if path == "/alerts" {
			payload, _ := data.(map[string]any)
			alerts, ok := payload["alerts"].([]any)
			if !ok {
				return "", errors.New("invalid alerts snapshot")
			}
			// LabOps appends events oldest first. Exclude client inventories and policy.
			recent := []map[string]any{}
			remaining := 3 << 10
			for i := len(alerts) - 1; i >= 0; i-- {
				event, ok := alerts[i].(map[string]any)
				if !ok {
					return "", errors.New("invalid watchdog event")
				}
				row := map[string]any{}
				for _, field := range []string{"timestamp", "rule_name", "severity", "subject", "summary", "message"} {
					if v, ok := event[field]; ok {
						row[field] = v
					}
				}
				encoded, err := json.Marshal(row)
				if err != nil {
					return "", err
				}
				remaining -= len(encoded) + 1
				if remaining < 0 {
					break
				}
				recent = append(recent, row)
			}
			if len(alerts) > 0 && len(recent) == 0 {
				return "", errors.New("latest alert exceeds context budget")
			}
			data = map[string]any{"latest_first": recent, "omitted": len(alerts) - len(recent), "sampled_at": payload["sampled_at"]}
		}
		// Keep rolled-up telemetry. Device inventories, IPs, ARP tables and duplicate
		// per-day billing history are unnecessary for these adapters.
		if path == "/status/summary" {
			data = selectFields(data, "sampled_at", "age_sec", "nodes", "watchdog", "sensors")
		}
		if path == "/cudy/usage" {
			data = selectFields(data, "ts", "burn", "usage", "forecast_status", "drift", "enforced")
		}
		if path == "/state" {
			state, _ := data.(map[string]any)
			keys := []string{"cudy"}
			if s.id == "pimix.sensors" {
				keys = []string{"dht11", "ldr"}
			}
			selected := map[string]any{}
			for _, key := range keys {
				if state[key] != nil {
					selected[key] = state[key]
				}
			}
			if len(selected) == 0 {
				return "", errors.New("no telemetry available")
			}
			if s.id == "pimix.cudy_status" {
				router, _ := selected["cudy"].(map[string]any)
				summary := selectFields(router, "system", "wan", "usage")
				summary["clients"] = selectFields(router["clients"], "count", "ts")
				summary["cellular"] = selectFields(router["cellular"], "connected", "network_type", "band", "rsrp", "rsrq", "rssi", "sinr", "connected_seconds", "download_bytes", "upload_bytes", "ts")
				selected["cudy"] = summary
			}
			data = selected
		}
		snapshot[path] = scrub(data)
	}
	b, e := json.Marshal(snapshot)
	if len(b) > 32768 {
		return "", errors.New("snapshot exceeds 32 KiB")
	}
	return string(b), e
}

func selectFields(data any, keys ...string) map[string]any {
	m, _ := data.(map[string]any)
	fields := map[string]any{}
	for _, key := range keys {
		if v, ok := m[key]; ok {
			fields[key] = v
		}
	}
	return fields
}
