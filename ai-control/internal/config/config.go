package config

import (
	"errors"
	"os"
	"regexp"
	"strings"
)

const (
	Gateway    = "http://litellm.llm-router.svc.cluster.local:4000"
	Local      = "http://ollama.llm-router.svc.cluster.local:11434"
	Agent      = "http://opencode.llm-router.svc.cluster.local:4096"
	LocalModel = "qwen2.5-coder:1.5b"
)

type Config struct {
	Database, Token, Inference, Username, Password string
	Free                                           []string
}

func Load() (Config, error) {
	c := Config{
		Database:  os.Getenv("DATABASE_URL"),
		Token:     os.Getenv("AI_CONTROL_TOKEN"),
		Inference: os.Getenv("LITELLM_INFERENCE_KEY"),
		Username:  os.Getenv("OPENCODE_SERVER_USERNAME"),
		Password:  os.Getenv("OPENCODE_SERVER_PASSWORD"),
	}
	if c.Database == "" || len(c.Token) < 32 || c.Inference == "" ||
		c.Username == "" || c.Password == "" || c.Inference == c.Token ||
		c.Inference == os.Getenv("LITELLM_MASTER_KEY") {
		return Config{}, errors.New("missing or invalid service credentials")
	}
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*-free$`)
	for _, s := range strings.Split(os.Getenv("OPENCODE_FREE_MODELS"), ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !valid.MatchString(s) {
			return Config{}, errors.New("invalid free model")
		}
		c.Free = append(c.Free, s)
	}
	return c, nil
}
