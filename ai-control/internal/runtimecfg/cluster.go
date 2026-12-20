package runtimecfg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zaawi/llm-router/ai-control/internal/config"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/providers"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
	"net/http"
	"os"
	"time"
)

const mount = "/var/run/secrets/kubernetes.io/serviceaccount/"
const core = "/api/v1/namespaces/llm-router/"
const keys = core + "secrets/ai-provider-keys"

var unavailable = errors.New("runtime configuration unavailable")

func kube(ctx context.Context, path string, in, out any) error {
	token, e := os.ReadFile(mount + "token")
	if e != nil {
		return unavailable
	}
	ca, e := os.ReadFile(mount + "ca.crt")
	pool := x509.NewCertPool()
	if e != nil || !pool.AppendCertsFromPEM(ca) {
		return unavailable
	}
	client := http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true}, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	method, typ := "GET", "application/merge-patch+json"
	if in != nil {
		method = "PATCH"
		if path == keys || path == core+"configmaps/ai-opencode" {
			path += "?fieldManager=ai-control&force=true"
			typ = "application/apply-patch+yaml"
		}
	}
	b, e := json.Marshal(in)
	if e != nil {
		return unavailable
	}
	if in == nil {
		b = nil
	}
	req, e := http.NewRequestWithContext(ctx, method, "https://kubernetes.default.svc"+path, bytes.NewReader(b))
	if e != nil {
		return unavailable
	}
	req.Header.Set("Authorization", "Bearer "+string(token))
	req.Header.Set("Content-Type", typ)
	res, e := client.Do(req)
	if e != nil {
		return unavailable
	}
	defer res.Body.Close()
	if res.StatusCode == 404 && method == "GET" {
		return os.ErrNotExist
	}
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("runtime configuration HTTP %d", res.StatusCode)
	}
	if out != nil && json.NewDecoder(res.Body).Decode(out) != nil {
		return unavailable
	}
	return nil
}
func Keys(ctx context.Context) (map[string][]byte, error) {
	var s struct{ Data map[string][]byte }
	err := kube(ctx, keys, nil, &s)
	if s.Data == nil {
		return nil, unavailable
	}
	return s.Data, err
}

type obj = map[string]any

func Save(ctx context.Context, data map[string][]byte) error {
	if e := kube(ctx, keys, obj{"apiVersion": "v1", "kind": "Secret", "metadata": obj{"name": "ai-provider-keys", "namespace": "llm-router"}, "data": data}, nil); e != nil {
		return e
	}
	return restart(ctx, "litellm")
}
func restart(ctx context.Context, name string) error {
	return kube(ctx, "/apis/apps/v1/namespaces/llm-router/deployments/"+name, obj{"spec": obj{"template": obj{"metadata": obj{"annotations": obj{"ai-control/reloaded": time.Now().UTC().Format(time.RFC3339Nano)}}}}}, nil)
}
func Render(models []db.Model, free []string, profiles ...db.MCPProfile) (obj, obj) {
	list := []obj{}
	gateway := []string{}
	fallbacks := []map[string][]string{}
	for _, m := range models {
		if !m.Enabled {
			continue
		}
		if m.Runtime == "opencode" {
			continue
		}
		p := obj{"timeout": m.Timeout, "stream_timeout": m.Timeout}
		switch m.Provider {
		case "ollama":
			p["model"] = "ollama/" + m.Upstream
			p["api_base"] = config.Local
		case "openrouter", "gemini":
			p["model"] = m.Provider + "/" + m.Upstream
			p["api_key"] = "os.environ/" + providers.Reference(m.Provider, m.Profile)
		case "nvidia":
			p["model"] = "nvidia_nim/" + m.Upstream
			p["api_key"] = "os.environ/" + providers.Reference(m.Provider, m.Profile)
		}
		if m.Budget > 0 {
			p["max_budget"] = m.Budget
			p["budget_duration"] = "1d"
		}
		names := []string{m.Alias, scheduler.Direct(m)}
		if m.Fallback != nil {
			fallbacks = append(fallbacks, map[string][]string{m.Alias: {*m.Fallback}})

		}
		for _, name := range names {
			gateway = append(gateway, name)
			list = append(list, obj{"model_name": name, "litellm_params": p})
		}
	}
	router := obj{"num_retries": 2, "routing_strategy": "simple-shuffle"}
	if len(fallbacks) > 0 {
		router["fallbacks"] = fallbacks
	}
	return obj{"model_list": list, "router_settings": router, "litellm_settings": obj{"drop_params": true, "set_verbose": false, "turn_off_message_logging": true}, "general_settings": obj{"master_key": "os.environ/LITELLM_MASTER_KEY", "store_model_in_db": true, "allow_client_side_credentials": false, "disable_spend_logs": true, "disable_master_key_return": true}}, opencode.Generate(gateway, free, profiles...)
}
func Apply(ctx context.Context, models []db.Model, free []string, profiles []db.MCPProfile) error {
	l, o := Render(models, free, profiles...)
	lb, _ := json.Marshal(l)
	ob, _ := json.Marshal(o)
	if e := kube(ctx, core+"configmaps/litellm-config", obj{"data": obj{"config.yaml": string(lb)}}, nil); e != nil {
		return e
	}
	if e := restart(ctx, "litellm"); e != nil {
		return e
	}
	return applyOpenCode(ctx, ob, profiles)
}

func ApplyOpenCode(ctx context.Context, models []db.Model, free []string, profiles []db.MCPProfile) error {
	_, o := Render(models, free, profiles...)
	ob, _ := json.Marshal(o)
	return applyOpenCode(ctx, ob, profiles)
}

func profileRegistry(profiles []db.MCPProfile) string {
	registry := map[string]obj{}
	for _, p := range profiles {
		registry[p.Name] = obj{"allowed_tools": p.AllowedTools, "max_pod_log_lines": p.MaxPodLogLines, "revision": p.Revision()}
	}
	raw, _ := json.Marshal(registry)
	return string(raw)
}

func applyOpenCode(ctx context.Context, ob []byte, profiles []db.MCPProfile) error {
	if e := kube(ctx, core+"configmaps/ai-opencode", obj{"apiVersion": "v1", "kind": "ConfigMap", "metadata": obj{"name": "ai-opencode", "namespace": "llm-router"}, "data": obj{"opencode.json": string(ob), "mcp-profiles.json": profileRegistry(profiles)}}, nil); e != nil {
		return e
	}
	// A stable annotation makes reconciliation and metadata-only edits idempotent.
	revision := fmt.Sprintf("%x", sha256.Sum256(ob))
	return kube(ctx, "/apis/apps/v1/namespaces/llm-router/deployments/opencode", obj{
		"spec": obj{"template": obj{"metadata": obj{"annotations": obj{"ai-control/opencode-config": revision}}}},
	}, nil)
}

// Bootstrap existing installations before the first operator mutation.
func Bootstrap(ctx context.Context, s db.Store) error {
	data, err := Keys(ctx)
	if err != nil {
		return err
	}
	changed := false
	for id, env := range providers.Env {
		if len(data[env]) > 0 && len(data[env+"_DEFAULT"]) == 0 {
			data[env+"_DEFAULT"] = []byte("Original")
			data[providers.Reference(id, "Original")] = data[env]
			changed = true
		}
	}
	if changed {
		if err = Save(ctx, data); err != nil {
			return err
		}
	}
	models, e := s.Models(ctx)
	if e != nil {
		return e
	}
	free, e := s.Pins(ctx, "opencode")
	if e != nil {
		return e
	}
	profiles, e := s.MCPProfiles(ctx, 0)
	if e != nil {
		return e
	}
	l, _ := Render(models, free, profiles...)
	var current struct{ Data map[string]string }
	if e = kube(ctx, core+"configmaps/litellm-config", nil, &current); e != nil {
		return e
	}
	desired, _ := json.Marshal(l)
	if current.Data["config.yaml"] != string(desired) {
		return Apply(ctx, models, free, profiles)
	}
	return ApplyOpenCode(ctx, models, free, profiles)
}
