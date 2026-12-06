package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestLoadRunnerDoesNotRequireCoreSecretsOrDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_RESOURCE_PROFILE", "")
	t.Setenv("INTERVALIS_ALLOW_PRESSURE_FALLBACK", "")
	t.Setenv("INTERVALIS_DOCKER_DATA_ROOT", "")
	t.Setenv("INTERVALIS_DOCKER_ROOT_PATH", "")
	t.Setenv("INTERVALIS_MIN_DOCKER_FREE_BYTES", "")
	c, err := LoadRunner()
	if err != nil {
		t.Fatal(err)
	}
	if c.DatabaseURL != "" {
		t.Fatal("runner unexpectedly loaded Core credentials")
	}
	if c.PollInterval.Seconds() != 2 {
		t.Fatalf("unexpected default polling interval: %s", c.PollInterval)
	}
	if c.ResourceProfile != "shared" || c.AllowPressureFallback {
		t.Fatalf("runner must default to strict shared admission: %+v", c)
	}
}

func TestRunnerDockerStorageReserveConfiguration(t *testing.T) {
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_DOCKER_DATA_ROOT", "/var/lib/docker")
	t.Setenv("INTERVALIS_DOCKER_ROOT_PATH", "/run/intervalis/docker-root")
	t.Setenv("INTERVALIS_MIN_DOCKER_FREE_BYTES", "1073741824")
	c, err := LoadRunner()
	if err != nil || c.DockerDataRoot != "/var/lib/docker" || c.DockerRootPath != "/run/intervalis/docker-root" || c.MinimumDockerFreeBytes != 1073741824 {
		t.Fatalf("explicit Docker storage reserve was not loaded: %+v err=%v", c, err)
	}

	t.Setenv("INTERVALIS_DOCKER_ROOT_PATH", "")
	if _, err := LoadRunner(); err == nil {
		t.Fatal("positive Docker reserve accepted a missing read-only mount path")
	}
	t.Setenv("INTERVALIS_DOCKER_DATA_ROOT", "")
	t.Setenv("INTERVALIS_DOCKER_ROOT_PATH", "/run/intervalis/docker-root")
	t.Setenv("INTERVALIS_MIN_DOCKER_FREE_BYTES", "0")
	if _, err := LoadRunner(); err == nil {
		t.Fatal("partial Docker storage path configuration was accepted")
	}
}

func TestRunnerDockerStorageConfigurationRejectsInvalidValues(t *testing.T) {
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_DOCKER_DATA_ROOT", "")
	t.Setenv("INTERVALIS_DOCKER_ROOT_PATH", "")
	for _, value := range []string{"-1", "+1", "1.5", "1GiB", "9223372036854775808"} {
		t.Setenv("INTERVALIS_MIN_DOCKER_FREE_BYTES", value)
		if _, err := LoadRunner(); err == nil {
			t.Fatalf("invalid minimum free bytes %q was accepted", value)
		}
	}
	t.Setenv("INTERVALIS_MIN_DOCKER_FREE_BYTES", "1")
	for _, invalidPath := range []string{"relative/docker", "/", "/var/lib/../docker"} {
		t.Setenv("INTERVALIS_DOCKER_DATA_ROOT", invalidPath)
		t.Setenv("INTERVALIS_DOCKER_ROOT_PATH", "/run/intervalis/docker-root")
		if _, err := LoadRunner(); err == nil {
			t.Fatalf("invalid Docker data root %q was accepted", invalidPath)
		}
	}
}

func TestRunnerPressureFallbackRequiresExplicitNonSharedProfile(t *testing.T) {
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_RESOURCE_PROFILE", "development")
	t.Setenv("INTERVALIS_ALLOW_PRESSURE_FALLBACK", "true")
	c, err := LoadRunner()
	if err != nil || c.ResourceProfile != "development" || !c.AllowPressureFallback {
		t.Fatalf("explicit development fallback was not loaded: %+v err=%v", c, err)
	}
	t.Setenv("INTERVALIS_RESOURCE_PROFILE", "shared")
	if _, err := LoadRunner(); err == nil {
		t.Fatal("shared profile accepted optional-pressure fallback")
	}
	t.Setenv("INTERVALIS_RESOURCE_PROFILE", "productionish")
	t.Setenv("INTERVALIS_ALLOW_PRESSURE_FALLBACK", "false")
	if _, err := LoadRunner(); err == nil {
		t.Fatal("unknown resource profile was accepted")
	}
	t.Setenv("INTERVALIS_RESOURCE_PROFILE", "development")
	t.Setenv("INTERVALIS_ALLOW_PRESSURE_FALLBACK", "yes")
	if _, err := LoadRunner(); err == nil {
		t.Fatal("ambiguous fallback boolean was accepted")
	}
}

func TestLoadCoreRequiresRunnerCredentialAndDefaultsCookieSecurity(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://intervalis:secret@localhost/intervalis")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_ALLOWED_IMAGES", "python:3.12-alpine@sha256:"+strings.Repeat("a", 64))
	t.Setenv("DEV_ALLOW_MUTABLE_IMAGES", "")
	t.Setenv("INTERVALIS_EXECUTION_ENABLED", "")
	t.Setenv("INTERVALIS_SECRET_KEY", "")
	t.Setenv("INTERVALIS_SECRET_KEY_ID", "")
	t.Setenv("CORE_TLS_CERT_FILE", "")
	t.Setenv("CORE_TLS_KEY_FILE", "")
	c, err := LoadCore()
	if err != nil {
		t.Fatal(err)
	}
	if c.ExecutionEnabled {
		t.Fatal("execution must default to disabled")
	}
	if !c.SessionCookieSecure {
		t.Fatal("session cookies must default to Secure")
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

func TestTrustedRegistryImagePolicy(t *testing.T) {
	images := []string{
		"python:3.12-alpine@sha256:" + strings.Repeat("a", 64),
		"docker.io/library/node:22-alpine@sha256:" + strings.Repeat("b", 64),
		"registry.example:5443/team/runtime:v1@sha256:" + strings.Repeat("c", 64),
	}
	want := []string{"docker.io", "docker.io", "registry.example:5443"}
	for i, image := range images {
		if !ImagePinned(image) || ImageRegistry(image) != want[i] {
			t.Fatalf("image registry parse: %q => pinned=%t registry=%q", image, ImagePinned(image), ImageRegistry(image))
		}
	}
	if !ImageInTrustedRegistry(images[0], []string{"docker.io"}) || ImageInTrustedRegistry(images[2], []string{"docker.io"}) {
		t.Fatal("trusted registry matching accepted or rejected an unexpected image")
	}
	for _, invalid := range []string{
		"--help@sha256:" + strings.Repeat("a", 64),
		"docker.io/team/../image@sha256:" + strings.Repeat("a", 64),
		"docker.io/team image@sha256:" + strings.Repeat("a", 64),
		"registry.example:70000/team/runtime@sha256:" + strings.Repeat("a", 64),
	} {
		if ImagePinned(invalid) {
			t.Fatalf("invalid OCI reference accepted: %q", invalid)
		}
	}
	t.Setenv("DATABASE_URL", "postgres://intervalis:secret@localhost/intervalis")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_ALLOWED_IMAGES", images[0])
	t.Setenv("INTERVALIS_TRUSTED_REGISTRIES", "docker.io,registry.example:5443")
	t.Setenv("INTERVALIS_SECRET_KEY", "")
	t.Setenv("CORE_TLS_CERT_FILE", "")
	t.Setenv("CORE_TLS_KEY_FILE", "")
	c, err := LoadCore()
	if err != nil || len(c.TrustedRegistries) != 2 {
		t.Fatalf("trusted registries not loaded: %+v err=%v", c.TrustedRegistries, err)
	}
	t.Setenv("INTERVALIS_TRUSTED_REGISTRIES", "https://docker.io")
	if _, err := LoadCore(); err == nil {
		t.Fatal("registry URL accepted as a registry host")
	}
}

func TestLoadCoreSecretEncryptionKeyID(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://intervalis:secret@localhost/intervalis")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_ALLOWED_IMAGES", "python:3.12-alpine@sha256:"+strings.Repeat("a", 64))
	t.Setenv("INTERVALIS_SECRET_KEY_ID", "key_2026-01")
	c, err := LoadCore()
	if err != nil || c.SecretEncryptionKeyID != "key_2026-01" {
		t.Fatalf("key ID config=%q err=%v", c.SecretEncryptionKeyID, err)
	}
	for _, invalid := range []string{"bad key", strings.Repeat("x", 33), "é"} {
		t.Setenv("INTERVALIS_SECRET_KEY_ID", invalid)
		if _, err := LoadCore(); err == nil {
			t.Fatalf("invalid key ID %q was accepted", invalid)
		}
	}
}

func TestCoreTLSCertificateAndKeyMustBeConfiguredTogether(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://intervalis:secret@localhost/intervalis")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_ALLOWED_IMAGES", "python:3.12-alpine@sha256:"+strings.Repeat("a", 64))
	t.Setenv("CORE_TLS_CERT_FILE", "/run/intervalis/tls/cert.pem")
	t.Setenv("CORE_TLS_KEY_FILE", "")
	if _, err := LoadCore(); err == nil || !strings.Contains(err.Error(), "must be configured together") {
		t.Fatalf("a certificate without its key was accepted: %v", err)
	}
	t.Setenv("CORE_TLS_CERT_FILE", "")
	t.Setenv("CORE_TLS_KEY_FILE", "/run/intervalis/tls/key.pem")
	if _, err := LoadCore(); err == nil || !strings.Contains(err.Error(), "must be configured together") {
		t.Fatalf("a key without its certificate was accepted: %v", err)
	}
	t.Setenv("CORE_TLS_CERT_FILE", "/run/intervalis/tls/cert.pem")
	if c, err := LoadCore(); err != nil || c.CoreTLSCertFile == "" || c.CoreTLSKeyFile == "" {
		t.Fatalf("configured Core TLS paths were not loaded: %+v err=%v", c, err)
	}
}

func TestLoadCoreLoadsOnlyAValidSecretEncryptionKey(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://intervalis:secret@localhost/intervalis")
	t.Setenv("INTERVALIS_RUNNER_TOKEN", "runner-secret")
	t.Setenv("INTERVALIS_ALLOWED_IMAGES", "python:3.12-alpine@sha256:"+strings.Repeat("a", 64))
	key := []byte(strings.Repeat("k", 32))
	t.Setenv("INTERVALIS_SECRET_KEY", base64.StdEncoding.EncodeToString(key))
	c, err := LoadCore()
	if err != nil || string(c.SecretEncryptionKey) != string(key) {
		t.Fatalf("valid secret encryption key was not loaded: %v", err)
	}
	t.Setenv("INTERVALIS_SECRET_KEY", "plain-text-is-not-a-key")
	if _, err := LoadCore(); err == nil {
		t.Fatal("invalid secret encryption key was accepted")
	}
	t.Setenv("INTERVALIS_SECRET_KEY", base64.StdEncoding.EncodeToString([]byte("short")))
	if _, err := LoadCore(); err == nil {
		t.Fatal("short secret encryption key was accepted")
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
