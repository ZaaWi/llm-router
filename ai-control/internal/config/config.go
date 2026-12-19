package config

import (
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	Gateway                     = "http://litellm.llm-router.svc.cluster.local:4000"
	Local                       = "http://ollama.llm-router.svc.cluster.local:11434"
	Agent                       = "http://opencode.llm-router.svc.cluster.local:4096"
	MaxConcurrentRuns           = 4
	DefaultOpenCodeStallTimeout = 90 * time.Second
)

type Config struct {
	Database, Token, Inference, Username, Password string
	Free                                           []string
	MaxAgentRuns                                   int
	OpenCodeStallTimeout                           time.Duration
}

func Load() (Config, error) {
	c := Config{
		Database:             os.Getenv("DATABASE_URL"),
		Token:                os.Getenv("AI_CONTROL_TOKEN"),
		Inference:            os.Getenv("LITELLM_INFERENCE_KEY"),
		Username:             os.Getenv("OPENCODE_SERVER_USERNAME"),
		Password:             os.Getenv("OPENCODE_SERVER_PASSWORD"),
		MaxAgentRuns:         1,
		OpenCodeStallTimeout: DefaultOpenCodeStallTimeout,
	}
	if c.Database == "" || len(c.Token) < 32 || c.Inference == "" ||
		c.Username == "" || c.Password == "" || c.Inference == c.Token ||
		c.Inference == os.Getenv("LITELLM_MASTER_KEY") {
		return Config{}, errors.New("missing or invalid service credentials")
	}
	if raw := os.Getenv("OPENCODE_MAX_CONCURRENT_RUNS"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > MaxConcurrentRuns {
			return Config{}, errors.New("OPENCODE_MAX_CONCURRENT_RUNS must be between 1 and 4")
		}
		c.MaxAgentRuns = n
	}
	if raw := os.Getenv("OPENCODE_STALL_TIMEOUT"); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout <= 0 {
			return Config{}, errors.New("OPENCODE_STALL_TIMEOUT must be a positive Go duration")
		}
		c.OpenCodeStallTimeout = timeout
	}
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*-free$`)
	for _, s := range strings.Split(os.Getenv("OPENCODE_FREE_MODELS"), ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !valid.MatchString(s) && s != "big-pickle" {
			return Config{}, errors.New("invalid free model")
		}
		c.Free = append(c.Free, s)
	}
	return c, nil
}
