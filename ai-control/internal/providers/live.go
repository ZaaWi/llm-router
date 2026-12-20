package providers

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
	"slices"
	"strconv"
	"strings"
	"time"
)

const router = "https://openrouter.ai/api/v1"
const nim = "https://integrate.api.nvidia.com/v1/models"
const gemini = "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000"

var Env = map[string]string{"openrouter": "OPENROUTER_API_KEY", "nvidia": "NVIDIA_NIM_API_KEY", "gemini": "GEMINI_API_KEY"}

type Client struct {
	Profile       string
	Store         db.Store
	Agent         opencode.Client
	Local         string
	Keys          map[string][]byte
	ZenCatalogURL string
}
type Status struct {
	ID          string     `json:"id"`
	Configured  bool       `json:"configured"`
	Fingerprint string     `json:"fingerprint"`
	Verified    *time.Time `json:"last_verified"`
	Health      string     `json:"health"`
	Version     string     `json:"version,omitempty"`
}

func (c Client) auth(id string) transport.Auth {
	return transport.Auth{Bearer: string(c.Keys[Reference(id, c.Profile)])}
}
func (c Client) Status(ctx context.Context, id string, check bool) (Status, error) {
	a := c.auth(id)
	s := Status{ID: id, Configured: Env[id] == "" || a.Bearer != "", Health: "missing"}
	if a.Bearer != "" {
		sum := sha256.Sum256([]byte(a.Bearer))
		s.Fingerprint = fmt.Sprintf("•••• %x", sum[:6])
	}
	if !s.Configured {
		return s, errors.New("provider key missing")
	}
	record := id
	if c.Profile != "" {
		record = Reference(id, c.Profile)
	} else if c.Default(id) != "" {
		record = Reference(id, c.Default(id))
	}
	e := c.Store.QueryRowContext(ctx, "SELECT verified_at FROM ai_verified WHERE provider=$1 AND fingerprint=$2", record, s.Fingerprint).Scan(&s.Verified)
	if e != nil && e != sql.ErrNoRows {
		s.Health = "verification unavailable"
		return s, errors.New(s.Health)
	}
	if !check {
		s.Health = "unverified"
		return s, nil
	}
	s.Health = "unhealthy"
	switch id {
	case "openrouter":
		_, e = c.stats(ctx)
	case "nvidia", "gemini", "ollama":
		_, e = c.Models(ctx, id, "")
	case "opencode":
		var h struct {
			Healthy bool
			Version string
		}
		e = c.Agent.Auth.Do(ctx, "GET", c.Agent.Base+"/global/health", nil, &h)
		if e == nil && !h.Healthy {
			e = transport.ErrUpstream
		}
		if db.ValidID(h.Version) {
			s.Version = h.Version
		}
	default:
		return s, errors.New("unknown provider")
	}
	if e != nil {
		return s, e
	}
	s.Health = "healthy"
	e = c.Store.QueryRowContext(ctx, "INSERT INTO ai_verified VALUES($1,$2,now()) ON CONFLICT(provider) DO UPDATE SET fingerprint=$2,verified_at=now() RETURNING verified_at", record, s.Fingerprint).Scan(&s.Verified)
	if e != nil {
		return s, errors.New("verification record failed")
	}
	return s, nil
}

type Item struct {
	ID       string `json:"id"`
	Context  int    `json:"context_length"`
	Free     bool   `json:"free"`
	Runnable bool   `json:"runnable"`
}

func discoverGemini(ctx context.Context, url, key string, add func(string, int, bool)) error {
	if key == "" {
		return errors.New("provider key missing")
	}
	var r struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			InputTokenLimit            int      `json:"inputTokenLimit"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := (transport.Auth{GoogleAPIKey: key}).Do(ctx, "GET", url, nil, &r); err != nil {
		return err
	}
	if len(r.Models) == 0 {
		return errors.New("empty model catalog")
	}
	for _, m := range r.Models {
		if slices.Contains(m.SupportedGenerationMethods, "generateContent") {
			add(strings.TrimPrefix(m.Name, "models/"), m.InputTokenLimit, false)
		}
	}
	return nil
}

func (c Client) Models(ctx context.Context, id, filter string) ([]Item, error) {
	list := []Item{}
	add := func(m string, n int, free bool) {
		if db.ValidID(m) && (filter == "" || free && filter == "free" || !free && filter == "paid") {
			list = append(list, Item{ID: m, Context: n, Free: free, Runnable: true})
		}
	}
	switch id {
	case "gemini":
		if e := discoverGemini(ctx, gemini, c.auth(id).Bearer, add); e != nil {
			return nil, e
		}
	case "openrouter", "nvidia":
		var r struct {
			Data []struct {
				ID      string
				Context int `json:"context_length"`
				Pricing struct{ Prompt, Completion string }
			}
		}
		url := router + "/models"
		if id == "nvidia" {
			url = nim
		}
		auth := c.auth(id)
		if id != "openrouter" && auth.Bearer == "" {
			return nil, errors.New("provider key missing")
		}
		if e := auth.Do(ctx, "GET", url, nil, &r); e != nil {
			return nil, e
		}
		if len(r.Data) == 0 {
			return nil, errors.New("empty model catalog")
		}
		for _, m := range r.Data {
			p, a := strconv.ParseFloat(m.Pricing.Prompt, 64)
			q, b := strconv.ParseFloat(m.Pricing.Completion, 64)
			add(m.ID, m.Context, a == nil && b == nil && p == 0 && q == 0)
		}
	case "ollama":
		var r struct {
			Models []struct {
				Name       string
				RemoteHost string `json:"remote_host"`
			}
		}
		if e := (transport.Auth{}).Do(ctx, "GET", c.Local+"/api/tags", nil, &r); e != nil {
			return nil, e
		}
		for _, m := range r.Models {
			if m.RemoteHost == "" {
				add(m.Name, 0, true)
			}
		}
	case "opencode":
		type native struct {
			ID, ProviderID, Status string
			Limit                  struct{ Context int }
		}
		var r struct{ Data []native }
		err := c.Agent.Auth.Do(ctx, "GET", c.Agent.Base+"/api/model", nil, &r)
		if err != nil || len(r.Data) == 0 {
			var legacy struct {
				Connected []string
				All       []struct {
					ID     string
					Models map[string]native
				}
			}
			if e := c.Agent.Auth.Do(ctx, "GET", c.Agent.Base+"/provider", nil, &legacy); e != nil {
				return nil, e
			}
			active := legacy.Connected == nil || slices.Contains(legacy.Connected, "opencode")
			if active {
				for _, p := range legacy.All {
					if p.ID == "opencode" {
						for id, m := range p.Models {
							if m.Status == "deprecated" {
								continue
							}
							m.ID = id
							m.ProviderID = p.ID
							r.Data = append(r.Data, m)
						}
					}
				}
			}
		}
		for _, m := range r.Data {
			if m.ProviderID == "opencode" && m.Status != "deprecated" {
				add(m.ID, m.Limit.Context, db.NativeModel(m.ID))
			}
		}
	default:
		return nil, errors.New("unknown provider")
	}
	return list, nil
}

type Stats struct {
	Usage       float64  `json:"usage"`
	Limit       *float64 `json:"limit"`
	Remaining   *float64 `json:"limit_remaining"`
	Credits     *float64 `json:"credits"`
	CreditError string   `json:"credit_error,omitempty"`
	Requests    int64    `json:"requests"`
	Errors      int64    `json:"errors"`
	TokensIn    int64    `json:"tokens_in"`
	TokensOut   int64    `json:"tokens_out"`
}

func (c Client) stats(ctx context.Context) (*Stats, error) {
	var r struct{ Data *Stats }
	a := c.auth("openrouter")
	if a.Bearer == "" {
		return nil, errors.New("provider key missing")
	}
	if e := a.Do(ctx, "GET", router+"/key", nil, &r); e != nil {
		return nil, e
	}
	if r.Data == nil {
		return nil, transport.ErrUpstream
	}
	return r.Data, nil
}
func (c Client) Stats(ctx context.Context) (*Stats, error) {
	s, e := c.stats(ctx)
	if e != nil {
		return nil, e
	}
	var credits struct {
		Data struct {
			Total float64 `json:"total_credits"`
			Used  float64 `json:"total_usage"`
		}
	}
	if e = c.auth("openrouter").Do(ctx, "GET", router+"/credits", nil, &credits); e == nil {
		n := credits.Data.Total - credits.Data.Used
		s.Credits = &n
	} else {
		s.CreditError = "Credit balance unavailable"
		var code transport.HTTPError
		if errors.As(e, &code) {
			s.CreditError = code.Error()
		}
	}
	if c.Profile != "" {
		return s, nil
	}
	e = c.Store.QueryRowContext(ctx, `SELECT count(*) filter(where provider='openrouter')+count(*) filter(where fallback_triggered and initial_provider='openrouter'),
 count(*) filter(where provider='openrouter' and status in ('failed','timed_out'))+count(*) filter(where fallback_triggered and initial_provider='openrouter'),
 coalesce(sum(tokens_in) filter(where provider='openrouter'),0),coalesce(sum(tokens_out) filter(where provider='openrouter'),0) FROM ai_task_runs`).Scan(&s.Requests, &s.Errors, &s.TokensIn, &s.TokensOut)
	if e != nil {
		return nil, errors.New("local stats unavailable")
	}
	return s, nil
}

const zenCatalogURL = "https://opencode.ai/zen/v1/models"

func (c Client) zenFree(ctx context.Context) ([]Item, error) {
	catalog, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var r struct {
		Data []struct {
			ID     string
			Status string
			Limit  struct{ Context int }
			Cost   struct {
				Text *struct {
					Input  struct{ Price float64 }
					Output struct{ Price float64 }
				}
			}
		}
	}
	url := c.ZenCatalogURL
	if url == "" {
		url = zenCatalogURL
	}
	if err := (transport.Auth{}).Do(catalog, "GET", url, nil, &r); err != nil {
		return nil, err
	}
	list := []Item{}
	for _, m := range r.Data {
		if !db.NativeModel(m.ID) || m.Status == "deprecated" {
			continue
		}
		if m.Cost.Text != nil && (m.Cost.Text.Input.Price > 0 || m.Cost.Text.Output.Price > 0) {
			continue
		}
		list = append(list, Item{ID: m.ID, Context: m.Limit.Context, Free: true, Runnable: false})
	}
	return list, nil
}

// OpenCodeServed reports whether model is currently served by OpenCode's active opencode provider.
func (c Client) OpenCodeServed(ctx context.Context, model string) (bool, error) {
	if !db.NativeModel(model) {
		return false, nil
	}
	list, err := c.Models(ctx, "opencode", "free")
	if err != nil {
		return false, err
	}
	for _, m := range list {
		if m.ID == model && m.Runnable {
			return true, nil
		}
	}
	return false, nil
}

// OpenCodeAllowed reports whether model is eligible for the OpenCode free whitelist:
// either already served by OpenCode's active opencode provider or listed as an active
// free model in OpenCode's public Zen catalog.
func (c Client) OpenCodeAllowed(ctx context.Context, model string) (bool, error) {
	if !db.NativeModel(model) {
		return false, nil
	}
	served, err := c.OpenCodeServed(ctx, model)
	if err == nil && served {
		return true, nil
	}
	zen, zenErr := c.zenFree(ctx)
	if zenErr == nil {
		for _, m := range zen {
			if m.ID == model {
				return true, nil
			}
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return false, zenErr
}

// Browse also includes active free Zen models hidden by the running OpenCode whitelist.
// Only models actually served by OpenCode's active opencode provider are marked Runnable.
// Never forward runtime credentials to the public catalog.
func (c Client) Browse(ctx context.Context, id, filter string) ([]Item, error) {
	list, err := c.Models(ctx, id, filter)
	if id != "opencode" || filter == "paid" {
		return list, err
	}
	seen := map[string]bool{}
	for _, m := range list {
		seen[m.ID] = true
	}
	if zen, e := c.zenFree(ctx); e == nil {
		for _, m := range zen {
			if !seen[m.ID] {
				list = append(list, m)
				seen[m.ID] = true
			}
		}
	}
	if len(list) > 0 {
		return list, nil
	}
	return list, err
}
