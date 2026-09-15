// config.go — runtime configuration store for the gateway.
//
// Layered exactly like your home-lab telemetry design, applied to config:
//
//	boot chain:  Redis (live)  ->  Postgres (durable)  ->  built-in defaults
//
// Two edit paths (chosen by the admin):
//
//	persist=true   PG upsert first (durable, survives restarts), then Redis SET
//	persist=false  Redis SET only (hot/live, lost on Redis restart or eviction)
//
// Redis key: pi-mix:gateway:config:<scope>  — fits the existing `~pi-mix:*`
// ACL pattern of the `pi-mix` user, whose command allowlist already has
// +set +get +expire +exists.
//
// Postgres holds one row per scope: (scope, payload jsonb, version, updated_at).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

const configScope = "goproxy"

// Config is the single document describing routing. Both stores hold this exact
// shape; the version field is bumped on every admin edit (see saveConfig).
type Config struct {
	Version int64             `json:"version"`
	Routes  []RouteCfg        `json:"routes"`
	Aliases map[string]string `json:"aliases,omitempty"`
}

// RouteCfg is one upstream candidate; routes with the same Name form the
// fallback chain for that model group.
type RouteCfg struct {
	Name      string `json:"name"`
	Upstream  string `json:"upstream"`
	Model     string `json:"model"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

const (
	sourceRedis    = "redis"    // live store — fastest, may be volatile
	sourcePostgres = "postgres" // durable mirror
	sourceDefault  = "defaults" // compiled-in seed, used on first boot
)

// configStore owns the two backends and the last-known provenance of the doc.
type configStore struct {
	scope string
	rdb   *redis.Client
	pgDSN string

	mu         sync.Mutex // guards lastSource
	lastSource string
}

func newConfigStore() *configStore {
	redisAddr := env("REDIS_ADDR", "redis.database.svc.cluster.local:6379")
	rdb := redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		Username:     env("REDIS_USERNAME", "pi-mix"),
		Password:     env("REDIS_PASSWORD", ""),
		DialTimeout:  3 * time.Second,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
	})
	return &configStore{
		scope:      configScope,
		rdb:        rdb,
		pgDSN:      pgDSN(),
		lastSource: sourceDefault,
	}
}

func pgDSN() string {
	host := env("PG_HOST", "postgres.database.svc.cluster.local")
	port := env("PG_PORT", "5432")
	user := env("PG_USER", "appuser")
	pass := env("PG_PASSWORD", "")
	db := env("PG_DB", "appdb")
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, pass, host, port, db)
}

func (s *configStore) redisKey() string { return "pi-mix:gateway:config:" + s.scope }

// load implements the boot chain: Redis -> Postgres -> defaults (seeding both
// layers with the defaults when everything is empty).
func (s *configStore) load(ctx context.Context) (*Config, string, error) {
	cfg, err := s.loadRedis(ctx)
	if err == nil {
		s.setSource(sourceRedis)
		return cfg, sourceRedis, nil
	}
	log.Printf("config[redis]: %v", err)

	cfg, err = s.loadPostgres(ctx)
	if err == nil {
		s.setSource(sourcePostgres)
		return cfg, sourcePostgres, nil
	}
	log.Printf("config[postgres]: %v", err)

	seed := defaultConfig()
	if err := s.save(ctx, seed, true); err != nil {
		log.Printf("config[seed]: durable store unavailable: %v", err)
		// Keep a usable live default even when the durable database is not yet
		// migrated. This does not claim persistence; the next boot repeats the
		// fallback until the database is available.
		if redisErr := s.save(ctx, seed, false); redisErr != nil {
			log.Printf("config[seed redis fallback]: %v", redisErr)
		}
	}
	s.setSource(sourceDefault)
	return seed, sourceDefault, nil
}

// loadRedis returns the live doc, or an error if missing/unreadable.
func (s *configStore) loadRedis(ctx context.Context) (*Config, error) {
	raw, err := s.rdb.Get(ctx, s.redisKey()).Result()
	if errors.Is(err, redis.Nil) {
		return nil, errors.New("no config key in redis yet")
	}
	if err != nil {
		return nil, fmt.Errorf("redis get failed: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("redis config json: %w", err)
	}
	return &cfg, nil
}

// loadPostgres reads the durable copy. A missing table (42P01) counts as a miss
// so first boot can still proceed by seeding.
func (s *configStore) loadPostgres(ctx context.Context) (*Config, error) {
	conn, err := pgx.Connect(ctx, s.pgDSN)
	if err != nil {
		return nil, fmt.Errorf("pg connect: %w", err)
	}
	defer conn.Close(ctx)

	var raw []byte
	var version int64
	err = conn.QueryRow(ctx,
		`SELECT payload::text, version FROM gateway_config WHERE scope = $1`,
		s.scope).Scan(&raw, &version)
	if err != nil {
		if isUndefinedTable(err) || errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.New("no config row/table in postgres yet")
		}
		return nil, fmt.Errorf("pg select: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("pg config json: %w", err)
	}
	return &cfg, nil
}

// save persists a doc. persist=true writes Postgres first (durable) and only
// then updates Redis; if the durable write fails, the live document is not
// changed. persist=false writes Redis only (volatile/live).
func (s *configStore) save(ctx context.Context, cfg *Config, persist bool) error {
	if persist {
		if err := s.savePostgres(ctx, cfg); err != nil {
			log.Printf("config[postgres] not updated: %v", err)
			return err
		}
	}
	if err := s.saveRedis(ctx, cfg); err != nil {
		return err
	}
	s.setSource(sourceRedis)
	return nil
}

func (s *configStore) savePostgres(ctx context.Context, cfg *Config) error {
	conn, err := pgx.Connect(ctx, s.pgDSN)
	if err != nil {
		return fmt.Errorf("pg connect: %w", err)
	}
	defer conn.Close(ctx)

	payload, _ := json.Marshal(cfg)
	_, err = conn.Exec(ctx,
		`INSERT INTO gateway_config (scope, payload, version, updated_at)
		 VALUES ($1, $2::jsonb, $3, now())
		 ON CONFLICT (scope) DO UPDATE SET payload = EXCLUDED.payload,
		                                       version = EXCLUDED.version,
		                                       updated_at = now()`,
		s.scope, string(payload), cfg.Version)
	return err
}

func (s *configStore) saveRedis(ctx context.Context, cfg *Config) error {
	payload, _ := json.Marshal(cfg)
	return s.rdb.Set(ctx, s.redisKey(), string(payload), 0).Err()
}

func (s *configStore) setSource(src string) {
	s.mu.Lock()
	s.lastSource = src
	s.mu.Unlock()
}

func (s *configStore) currentSource() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSource
}

// isUndefinedTable matches Postgres SQLSTATE 42P01, e.g. before the
// gateway_config migration has been applied.
func isUndefinedTable(err error) bool {
	var pgErr interface{ Code() string }
	if errors.As(err, &pgErr) {
		return pgErr.Code() == "42P01"
	}
	return false
}

// defaultConfig is the compiled-in seed: the same three lanes as the original
// YAML, so a bare cluster boots into something useful on first start.
func defaultConfig() *Config {
	return &Config{
		Version: 1,
		Routes: []RouteCfg{
			// NVIDIA Build primary lane for the workhorse model
			{Name: "nemotron-ultra", Upstream: "https://integrate.api.nvidia.com/v1", Model: "nvidia/nemotron-3-ultra-550b-a55b", APIKeyEnv: "NVIDIA_NIM_API_KEY", TimeoutMS: 90000},
			{Name: "nemotron-ultra", Upstream: "https://openrouter.ai/api/v1", Model: "nvidia/nemotron-3-ultra-550b-a55b:free", APIKeyEnv: "OPENROUTER_API_KEY", TimeoutMS: 90000},
			{Name: "nemotron-ultra", Upstream: "http://ollama.llms.svc.cluster.local:11434/v1", Model: "qwen2.5-coder:1.5b", APIKeyEnv: "OLLAMA_FAKE_KEY", TimeoutMS: 300000},
			// OpenRouter free lane, then local
			{Name: "openrouter-free", Upstream: "https://openrouter.ai/api/v1", Model: "openrouter/free", APIKeyEnv: "OPENROUTER_API_KEY", TimeoutMS: 90000},
			{Name: "openrouter-free", Upstream: "http://ollama.llms.svc.cluster.local:11434/v1", Model: "qwen2.5-coder:1.5b", APIKeyEnv: "OLLAMA_FAKE_KEY", TimeoutMS: 300000},
			// Local-only privacy lane
			{Name: "local-qwen", Upstream: "http://ollama.llms.svc.cluster.local:11434/v1", Model: "qwen2.5-coder:1.5b", APIKeyEnv: "OLLAMA_FAKE_KEY", TimeoutMS: 300000},
		},
		Aliases: map[string]string{},
	}
}
