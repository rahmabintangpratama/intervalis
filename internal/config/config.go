package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL         string
	ListenAddr          string
	UIDir               string
	RunnerAddr          string
	RunnerToken         string
	RunnerID            string
	SetupToken          string
	AllowedOrigins      []string
	SessionCookieSecure bool
	AllowedImages       []string
	AllowMutableImages  bool
	PollInterval        time.Duration
	LeaseDuration       time.Duration
	MaxLogBytes         int
	DBMaxConns          int32
	ExecutionEnabled    bool
}

func LoadCore() (Config, error) {
	c := Config{
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		ListenAddr:          env("CORE_LISTEN_ADDR", ":8080"),
		UIDir:               os.Getenv("UI_DIR"),
		RunnerAddr:          env("CORE_URL", "http://core:8080"),
		RunnerToken:         os.Getenv("INTERVALIS_RUNNER_TOKEN"),
		RunnerID:            env("RUNNER_ID", "runner-1"),
		SetupToken:          os.Getenv("INTERVALIS_SETUP_TOKEN"),
		AllowedOrigins:      split(os.Getenv("INTERVALIS_ALLOWED_ORIGINS")),
		SessionCookieSecure: env("INTERVALIS_COOKIE_SECURE", "true") != "false",
		AllowedImages:       split(os.Getenv("INTERVALIS_ALLOWED_IMAGES")),
		AllowMutableImages:  os.Getenv("DEV_ALLOW_MUTABLE_IMAGES") == "true",
		PollInterval:        2 * time.Second,
		LeaseDuration:       30 * time.Second,
		MaxLogBytes:         64 * 1024,
		DBMaxConns:          4,
		ExecutionEnabled:    os.Getenv("INTERVALIS_EXECUTION_ENABLED") == "true",
	}
	if c.DatabaseURL == "" {
		return c, fmt.Errorf("DATABASE_URL is required")
	}
	if c.RunnerToken == "" {
		return c, fmt.Errorf("INTERVALIS_RUNNER_TOKEN is required")
	}
	if len(c.AllowedImages) == 0 {
		return c, fmt.Errorf("at least one INTERVALIS_ALLOWED_IMAGES entry is required")
	}
	for _, image := range c.AllowedImages {
		if !ImagePinned(image) && !c.AllowMutableImages {
			return c, fmt.Errorf("image %q is not digest-pinned; use name@sha256:<64 hex> or set DEV_ALLOW_MUTABLE_IMAGES=true for development only", image)
		}
	}
	return c, nil
}

func LoadRunner() (Config, error) {
	c := Config{RunnerAddr: env("CORE_URL", "http://core:8080"), RunnerToken: os.Getenv("INTERVALIS_RUNNER_TOKEN"), RunnerID: env("RUNNER_ID", "runner-1"), PollInterval: 2 * time.Second, LeaseDuration: 30 * time.Second, MaxLogBytes: 64 * 1024}
	if c.RunnerToken == "" {
		return c, fmt.Errorf("INTERVALIS_RUNNER_TOKEN is required")
	}
	return c, nil
}

func env(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}
func split(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func ImagePinned(ref string) bool {
	parts := strings.Split(ref, "@sha256:")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) != 64 {
		return false
	}
	for _, r := range parts[1] {
		if !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'f') && !(r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}
