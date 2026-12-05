package config

import (
	"strings"
	"testing"
)

func TestLoadRunnerDoesNotRequireCoreSecretsOrDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("INTERVALIS_API_TOKEN", "")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	c, err := LoadRunner()
	if err != nil {
		t.Fatal(err)
	}
	if c.DatabaseURL != "" || c.PublicToken != "" {
		t.Fatal("runner unexpectedly loaded Core credentials")
	}
	if c.PollInterval.Seconds() != 2 {
		t.Fatalf("unexpected default polling interval: %s", c.PollInterval)
	}
}

func TestLoadCoreRequiresSeparateTokens(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://intervalis:secret@localhost/intervalis")
	t.Setenv("INTERVALIS_API_TOKEN", "api-secret")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_ALLOWED_IMAGES", "python:3.12-alpine@sha256:"+strings.Repeat("a", 64))
	t.Setenv("DEV_ALLOW_MUTABLE_IMAGES", "")
	t.Setenv("INTERVALIS_EXECUTION_ENABLED", "")
	c, err := LoadCore()
	if err != nil {
		t.Fatal(err)
	}
	if c.ExecutionEnabled {
		t.Fatal("execution must default to disabled")
	}
	t.Setenv("INTERVALIS_EXECUTION_ENABLED", "true")
	c, err = LoadCore()
	if err != nil || !c.ExecutionEnabled {
		t.Fatalf("explicit execution opt-in was not loaded: config=%+v err=%v", c, err)
	}
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "")
	if _, err := LoadCore(); err == nil {
		t.Fatal("expected runner token validation error")
	}
}

func TestDigestPinnedImageValidation(t *testing.T) {
	valid := "registry.example/task@sha256:" + strings.Repeat("0123456789abcdef", 4)
	if !ImagePinned(valid) {
		t.Fatal("valid SHA-256 digest was rejected")
	}
	for _, v := range []string{"python:3.12-alpine", "repo@sha256:short", "repo@sha256:" + strings.Repeat("z", 64)} {
		if ImagePinned(v) {
			t.Fatalf("mutable or malformed image was accepted: %s", v)
		}
	}
}

func TestMutableImagesRequireExplicitDevelopmentFlag(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://intervalis:secret@localhost/intervalis")
	t.Setenv("INTERVALIS_API_TOKEN", "api-secret")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_ALLOWED_IMAGES", "python:3.12-alpine")
	t.Setenv("DEV_ALLOW_MUTABLE_IMAGES", "")
	if _, err := LoadCore(); err == nil {
		t.Fatal("mutable image was accepted in default configuration")
	}
	t.Setenv("DEV_ALLOW_MUTABLE_IMAGES", "true")
	if _, err := LoadCore(); err != nil {
		t.Fatalf("explicit development mode rejected mutable image: %v", err)
	}
}
