// goproxy — a minimal OpenAI-compatible LLM gateway written in Go.
//
// Current stage: reverse proxy + model routing + fallback + runtime config
// (Redis/PG-backed, see config.go).
//   - POST /v1/chat/completions  → routed to one of N upstreams based on the
//     `model` field in the request body.
//   - Model groups and fallback order come from the config store, not code enums.
//   - Admin API (in-cluster only): GET/PUT /v1/admin/config, dual edit paths
//     (persist=true → PG then Redis, persist=false → Redis only).
//   - SIGHUP reloads the config from Redis (picks up external edits).
//
// Staged learning path (README): streaming, budgets, caching, metrics are
// deliberately NOT here yet — add them as you go.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// route describes one upstream model deployment.
type route struct {
	name      string // group name, e.g. "nemotron-ultra"
	upstream  string // base URL, e.g. "https://integrate.api.nvidia.com/v1"
	model     string // actual model id sent upstream, e.g. "nvidia/nemotron-3-ultra-550b-a55b"
	apiKeyEnv string // name of env var holding the API key
	timeout   time.Duration
}

// runtimeCfg is the immutable, atomically-swapped routing snapshot.
type runtimeCfg struct {
	groups  map[string][]*route // group name -> ordered candidates (fallback order)
	aliases map[string]string
}

type proxy struct {
	cfg        atomic.Pointer[runtimeCfg] // readers grab a consistent snapshot
	curVersion atomic.Int64               // version of the snapshot requests use
	store      *configStore
	upstream   *http.Client
	adminKey   string
}

func main() {
	port := env("PORT", "8080")
	p := newProxy()

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go p.watchReload()

	log.Printf("goproxy listening on :%s (config source: %s)", port, p.store.currentSource())
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// newProxy boots the config chain (Redis -> PG -> defaults), builds the first
// routing snapshot, and returns a ready proxy.
func newProxy() *proxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 10
	transport.IdleConnTimeout = 90 * time.Second
	p := &proxy{
		store:    newConfigStore(),
		upstream: &http.Client{Transport: transport},
		adminKey: os.Getenv("ADMIN_KEY"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if cfg, src, err := p.store.load(ctx); err != nil {
		// The store already logs individual failures; never hard-fail at boot.
		log.Printf("config boot: %v", err)
	} else if err := validateConfig(cfg); err != nil {
		log.Printf("config boot: rejecting invalid %s config: %v", src, err)
	} else {
		log.Printf("config boot: version=%d source=%s", cfg.Version, src)
		p.rebuild(cfg)
	}
	if p.cfg.Load() == nil {
		p.rebuild(defaultConfig()) // last-resort safety net
	}
	return p
}

// rebuild converts a Config document into the immutable snapshot requests use.
func (p *proxy) rebuild(cfg *Config) {
	groups := make(map[string][]*route)
	for _, rc := range cfg.Routes {
		rt := &route{
			name:      rc.Name,
			upstream:  rc.Upstream,
			model:     rc.Model,
			apiKeyEnv: rc.APIKeyEnv,
			timeout:   time.Duration(rc.TimeoutMS) * time.Millisecond,
		}
		if rt.timeout <= 0 {
			rt.timeout = 90 * time.Second
		}
		groups[rt.name] = append(groups[rt.name], rt)
	}
	aliases := cfg.Aliases
	if aliases == nil {
		aliases = map[string]string{}
	}
	p.curVersion.Store(cfg.Version)
	p.cfg.Store(&runtimeCfg{groups: groups, aliases: aliases})
}

func (p *proxy) snapshot() *runtimeCfg { return p.cfg.Load() }

// watchReload triggers a Redis-first reload on SIGHUP (e.g. from kubectl exec
// `kill -HUP 1`), so edits made outside the admin API take effect too.
func (p *proxy) watchReload() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)
	for range ch {
		log.Println("SIGHUP: reloading config")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		cfg, src, err := p.store.load(ctx)
		cancel()
		if err != nil {
			log.Printf("reload failed: %v", err)
			continue
		}
		if err := validateConfig(cfg); err != nil {
			log.Printf("reload rejected invalid %s config: %v", src, err)
			continue
		}
		p.rebuild(cfg)
		log.Printf("reload done: version=%d source=%s", cfg.Version, src)
	}
}

func (p *proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "/healthz"):
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"status":"ok"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		p.handleChat(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		p.handleModels(w)
	case r.URL.Path == "/v1/admin/config":
		p.handleAdmin(w, r)
	default:
		http.NotFound(w, r)
	}
}

// reqBody is the subset of the OpenAI ChatCompletion request we care about.
type reqBody struct {
	Model string `json:"model"`
}

// handleChat routes a chat completion to the first working upstream for the
// resolved model group.
func (p *proxy) handleChat(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<22)) // 4 MiB cap
	if err != nil {
		writeErr(w, 400, "read body: "+err.Error())
		return
	}
	group, err := p.resolveModel(body)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	snap := p.snapshot()
	upstreams := snap.groups[group]
	if len(upstreams) == 0 {
		writeErr(w, 404, fmt.Sprintf("unknown model group: %q", group))
		return
	}
	for i, rt := range upstreams {
		if i > 0 {
			log.Printf("fallback[%s]: trying %s", group, rt.upstream)
		}
		if err := p.forward(w, r, rt, body); err == nil {
			return // response fully written to client
		} else {
			log.Printf("upstream fail[%s]: %v", rt.upstream, err)
		}
	}
	writeErr(w, 502, "all upstreams failed for group "+group)
}

// forward sends body to one upstream and copies the response back. For non-error
// answers it returns nil; on retryable failures it returns an error so
// handleChat tries the next candidate.
func (p *proxy) forward(w http.ResponseWriter, r *http.Request, rt *route, body []byte) error {
	sent, err := rewriteModel(body, rt.model)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), rt.timeout)
	defer cancel()

	target := strings.TrimRight(rt.upstream, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(sent))
	if err != nil {
		return fmt.Errorf("build upstream request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+os.Getenv(rt.apiKeyEnv))

	resp, err := p.upstream.Do(req)
	if err != nil {
		return err // network/timeout -> fallback
	}
	defer func() {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}()
	if isRetryable(resp.StatusCode) {
		return fmt.Errorf("upstream returned status %d", resp.StatusCode)
	}
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, err = io.Copy(w, resp.Body)
	return err
}

// resolveModel maps the user-supplied model string to a group name.
// Order: alias -> exact group -> token-match against group names.
func (p *proxy) resolveModel(body []byte) (string, error) {
	var req reqBody
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		return "", fmt.Errorf("invalid JSON: %w", err)
	}
	if req.Model == "" {
		return "", errors.New("missing 'model' field")
	}
	snap := p.snapshot()
	if group, ok := snap.aliases[req.Model]; ok {
		return group, nil
	}
	if _, ok := snap.groups[req.Model]; ok {
		return req.Model, nil
	}
	lower := strings.ToLower(req.Model)
	var groups []string
	for g := range snap.groups {
		if strings.Contains(lower, strings.ToLower(g)) || strings.Contains(strings.ToLower(g), lower) {
			groups = append(groups, g)
		}
	}
	sort.Strings(groups)
	if len(groups) > 0 {
		return groups[0], nil
	}
	return "", fmt.Errorf("no route for model %q", req.Model)
}

func (p *proxy) handleModels(w http.ResponseWriter) {
	snap := p.snapshot()
	var groups []string
	for g := range snap.groups {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	w.Header().Set("Content-Type", "application/json")
	models := make([]map[string]any, 0, len(groups))
	for _, group := range groups {
		models = append(models, map[string]any{
			"id": group, "object": "model", "created": 0, "owned_by": "goproxy",
		})
	}
	data, _ := json.Marshal(map[string]any{
		"object": "list",
		"data":   models,
	})
	w.Write(data)
}

// --- Admin API (in-cluster only) ---

type adminPutReq struct {
	Persist bool    `json:"persist"`
	Config  *Config `json:"config"`
}

func (p *proxy) handleAdmin(w http.ResponseWriter, r *http.Request) {
	if p.adminKey == "" {
		writeErr(w, http.StatusServiceUnavailable, "admin api disabled")
		return
	}
	want := "Bearer " + p.adminKey
	got := r.Header.Get("Authorization")
	if len(got) != len(want) || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		writeErr(w, 401, "unauthorized")
		return
	}

	switch r.Method {
	case http.MethodGet:
		cur := p.currentConfigDoc()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"scope":   p.store.scope,
			"source":  p.store.currentSource(),
			"version": cur.Version,
			"config":  cur,
		})
	case http.MethodPut:
		var req adminPutReq
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeErr(w, 400, "bad json: "+err.Error())
			return
		}
		if req.Config == nil {
			writeErr(w, 400, "missing config body")
			return
		}
		if err := validateConfig(req.Config); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		next := *req.Config
		next.Version = p.curVersion.Load() + 1

		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if err := p.store.save(ctx, &next, req.Persist); err != nil {
			log.Printf("admin config rejected: version=%d persist=%v storeErr=%v",
				next.Version, req.Persist, err)
			writeErr(w, http.StatusServiceUnavailable, "config store unavailable")
			return
		}
		p.rebuild(&next)
		log.Printf("admin config updated: version=%d persist=%v source=%s",
			next.Version, req.Persist, p.store.currentSource())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]any{
			"result":  "applied",
			"version": next.Version,
			"persist": req.Persist,
		})
	default:
		writeErr(w, 405, "method not allowed")
	}
}

// currentConfigDoc rebuilds a Config from the live snapshot (what requests are
// actually using), so edits are always based on reality, not a stale copy.
func (p *proxy) currentConfigDoc() *Config {
	snap := p.snapshot()
	cfg := &Config{
		Version: p.curVersion.Load(),
		Aliases: snap.aliases,
	}
	for _, routes := range snap.groups {
		for _, rt := range routes {
			cfg.Routes = append(cfg.Routes, RouteCfg{
				Name:      rt.name,
				Upstream:  rt.upstream,
				Model:     rt.model,
				APIKeyEnv: rt.apiKeyEnv,
				TimeoutMS: int(rt.timeout / time.Millisecond),
			})
		}
	}
	return cfg
}

func validateConfig(c *Config) error {
	if len(c.Routes) == 0 {
		return errors.New("config must contain at least one route")
	}
	seen := map[string]bool{}
	for _, rc := range c.Routes {
		if rc.Name == "" {
			return errors.New("each route needs a name")
		}
		endpoint, err := url.Parse(rc.Upstream)
		if err != nil || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
			return fmt.Errorf("route %q has an invalid upstream URL", rc.Name)
		}
		base := strings.TrimRight(endpoint.String(), "/")
		allowed := map[string]string{
			"https://integrate.api.nvidia.com/v1":           "NVIDIA_NIM_API_KEY",
			"https://openrouter.ai/api/v1":                  "OPENROUTER_API_KEY",
			"http://ollama.llms.svc.cluster.local:11434/v1": "OLLAMA_FAKE_KEY",
		}
		expectedKey, ok := allowed[base]
		if !ok {
			return fmt.Errorf("route %q upstream is not allowlisted", rc.Name)
		}
		if rc.APIKeyEnv != expectedKey {
			return fmt.Errorf("route %q must use API key environment %q", rc.Name, expectedKey)
		}
		if rc.Model == "" {
			return fmt.Errorf("route %q needs a model id", rc.Name)
		}
		if seen[rc.Name+"|"+rc.Upstream+"|"+rc.Model] {
			return fmt.Errorf("duplicate route %q %s %s", rc.Name, rc.Upstream, rc.Model)
		}
		seen[rc.Name+"|"+rc.Upstream+"|"+rc.Model] = true
	}
	groups := make(map[string]bool)
	for _, rc := range c.Routes {
		groups[rc.Name] = true
	}
	for alias, target := range c.Aliases {
		if alias == "" || target == "" {
			return errors.New("aliases and their targets must not be empty")
		}
		if !groups[target] {
			return fmt.Errorf("alias %q targets unknown model group %q", alias, target)
		}
	}
	return nil
}

// --- helpers ---

func isRetryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// rewriteModel parses the request body and swaps the `model` field for the
// upstream model id, keeping every other field untouched.
func rewriteModel(body []byte, model string) ([]byte, error) {
	if model == "" {
		return body, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	out, _ := json.Marshal(model)
	m["model"] = json.RawMessage(out)
	return json.Marshal(m)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	data, _ := json.Marshal(map[string]string{"error": msg})
	w.Write(data)
}

func env(k, fallback string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return fallback
}
