package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/zaawi/llm-router/mcp-readonly/internal/upstream"
)

const (
	Summary = "get_cluster_summary"
	Alerts  = "get_watchdog_alerts"
	Cudy    = "get_cudy_status"
	Sensors = "get_sensors"
)

var ErrArguments = errors.New("invalid tool arguments")

type Definition struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	InputSchema schema      `json:"inputSchema"`
	Annotations annotations `json:"annotations"`
}

type schema struct {
	Type                 string              `json:"type"`
	Properties           map[string]property `json:"properties"`
	AdditionalProperties bool                `json:"additionalProperties"`
}

type property struct {
	Type        string `json:"type"`
	Description string `json:"description"`
	Minimum     *int   `json:"minimum,omitempty"`
}

type annotations struct {
	ReadOnly    bool `json:"readOnlyHint"`
	Destructive bool `json:"destructiveHint"`
	Idempotent  bool `json:"idempotentHint"`
}

func Definitions() []Definition {
	zero := 0
	return []Definition{
		{Summary, "Read cached cluster health and resource usage.", schema{"object", map[string]property{}, false}, annotations{true, false, true}},
		{Alerts, "Read watchdog alerts without client details or configuration.", schema{"object", map[string]property{
			"since": {Type: "integer", Description: "Include alerts at or after this Unix timestamp in seconds.", Minimum: &zero},
		}, false}, annotations{true, false, true}},
		{Cudy, "Read cellular signal, band, connection status and aggregate usage.", schema{"object", map[string]property{
			"days": {Type: "integer", Description: "Usage lookback in days (default 7, clamped to 1–90)."},
		}, false}, annotations{true, false, true}},
		{Sensors, "Read DHT11 temperature and humidity and LDR light readings and freshness.", schema{"object", map[string]property{}, false}, annotations{true, false, true}},
	}
}

type Set struct {
	Labops string
	PiMix  string
	Client *upstream.Client
}

func (s Set) Call(ctx context.Context, name string, raw json.RawMessage) (any, int, error) {
	switch name {
	case Summary:
		if _, _, err := integerArgument(raw, ""); err != nil {
			return nil, 0, err
		}
		return fetch[clusterSummary](ctx, s.Client, s.Labops+"/api/status/summary")
	case Alerts:
		since, present, err := integerArgument(raw, "since")
		if err != nil || since < 0 {
			return nil, 0, ErrArguments
		}
		path := s.Labops + "/api/alerts"
		if present {
			path += "?since=" + strconv.FormatInt(since, 10)
		}
		return fetch[watchdogAlerts](ctx, s.Client, path)
	case Cudy:
		days, present, err := integerArgument(raw, "days")
		if err != nil {
			return nil, 0, err
		}
		if !present {
			days = 7
		}
		return s.cudy(ctx, min(max(days, 1), 90))
	case Sensors:
		if _, _, err := integerArgument(raw, ""); err != nil {
			return nil, 0, err
		}
		return s.sensors(ctx)
	default:
		return nil, 0, ErrArguments
	}
}

// integerArgument accepts an omitted argument object or a single optional
// integer property, with exact spelling and no duplicate keys.
func integerArgument(raw json.RawMessage, field string) (int64, bool, error) {
	if raw == nil {
		return 0, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return 0, false, ErrArguments
	}
	if !dec.More() {
		return 0, false, nil
	}
	key, err := dec.Token()
	if err != nil || field == "" || key != field {
		return 0, false, ErrArguments
	}
	dec.UseNumber()
	value, err := dec.Token()
	number, ok := value.(json.Number)
	if err != nil || !ok || dec.More() {
		return 0, false, ErrArguments
	}
	n, err := number.Int64()
	if err != nil {
		return 0, false, ErrArguments
	}
	return n, true, nil
}

func fetch[T any](ctx context.Context, client *upstream.Client, url string) (T, int, error) {
	var result T
	status, err := client.Get(ctx, url, &result)
	return result, status, err
}

func (s Set) cudy(ctx context.Context, days int64) (any, int, error) {
	var state struct {
		Cudy struct {
			Cellular *cellular `json:"cellular,omitempty"`
		} `json:"cudy"`
	}
	status, err := s.Client.Get(ctx, s.PiMix+"/api/state", &state)
	if err != nil {
		return nil, status, err
	}
	usage, status, err := fetch[usageResponse](ctx, s.Client, s.PiMix+"/api/cudy/usage?days="+strconv.FormatInt(days, 10))
	return struct {
		Cellular *cellular     `json:"cellular,omitempty"`
		Days     int64         `json:"days"`
		Usage    usageResponse `json:"usage"`
	}{state.Cudy.Cellular, days, usage}, status, err
}

func (s Set) sensors(ctx context.Context) (any, int, error) {
	state, status, err := fetch[sensorState](ctx, s.Client, s.PiMix+"/api/state")
	if err != nil {
		return nil, status, err
	}
	var health struct {
		Sensors struct {
			DHT11 *freshness `json:"dht11,omitempty"`
			LDR   *freshness `json:"ldr,omitempty"`
		} `json:"sensors"`
	}
	status, err = s.Client.Get(ctx, s.PiMix+"/api/status", &health)
	return struct {
		Readings sensorState `json:"readings"`
		Status   any         `json:"status"`
	}{state, health.Sensors}, status, err
}
