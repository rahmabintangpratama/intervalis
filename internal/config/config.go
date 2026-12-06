package config

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/intervalis/intervalis/internal/resource"
)

type Config struct {
	DatabaseURL            string
	ListenAddr             string
	UIDir                  string
	ArtifactDir            string
	CoreTLSCertFile        string
	CoreTLSKeyFile         string
	RunnerAddr             string
	RunnerToken            string
	RunnerID               string
	SetupToken             string
	SecretEncryptionKey    []byte
	SecretEncryptionKeyID  string
	AllowedOrigins         []string
	SessionCookieSecure    bool
	AllowedImages          []string
	TrustedRegistries      []string
	AllowMutableImages     bool
	PollInterval           time.Duration
	LeaseDuration          time.Duration
	MaxLogBytes            int
	DBMaxConns             int32
	ExecutionEnabled       bool
	ResourceProfile        string
	AllowPressureFallback  bool
	DockerDataRoot         string
	DockerRootPath         string
	MinimumDockerFreeBytes int64
}

func LoadCore() (Config, error) {
	var secretKey []byte
	if encoded := strings.TrimSpace(os.Getenv("INTERVALIS_SECRET_KEY")); encoded != "" {
		var err error
		secretKey, err = base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(secretKey) != 32 {
			return Config{}, fmt.Errorf("INTERVALIS_SECRET_KEY must be base64 encoding of exactly 32 random bytes")
		}
	}
	secretKeyID := strings.TrimSpace(env("INTERVALIS_SECRET_KEY_ID", "v1"))
	if !validSecretKeyID(secretKeyID) {
		return Config{}, fmt.Errorf("INTERVALIS_SECRET_KEY_ID must contain 1 to 32 ASCII letters, numbers, hyphens, or underscores")
	}
	c := Config{
		DatabaseURL:           os.Getenv("DATABASE_URL"),
		ListenAddr:            env("CORE_LISTEN_ADDR", ":8080"),
		UIDir:                 os.Getenv("UI_DIR"),
		ArtifactDir:           env("INTERVALIS_ARTIFACT_DIR", "/var/lib/intervalis/artifacts"),
		CoreTLSCertFile:       strings.TrimSpace(os.Getenv("CORE_TLS_CERT_FILE")),
		CoreTLSKeyFile:        strings.TrimSpace(os.Getenv("CORE_TLS_KEY_FILE")),
		RunnerAddr:            env("CORE_URL", "http://core:8080"),
		RunnerToken:           os.Getenv("INTERVALIS_RUNNER_TOKEN"),
		RunnerID:              env("RUNNER_ID", "runner-1"),
		SetupToken:            os.Getenv("INTERVALIS_SETUP_TOKEN"),
		SecretEncryptionKey:   secretKey,
		SecretEncryptionKeyID: secretKeyID,
		AllowedOrigins:        split(os.Getenv("INTERVALIS_ALLOWED_ORIGINS")),
		SessionCookieSecure:   env("INTERVALIS_COOKIE_SECURE", "true") != "false",
		AllowedImages:         split(os.Getenv("INTERVALIS_ALLOWED_IMAGES")),
		TrustedRegistries:     split(os.Getenv("INTERVALIS_TRUSTED_REGISTRIES")),
		AllowMutableImages:    os.Getenv("DEV_ALLOW_MUTABLE_IMAGES") == "true",
		PollInterval:          2 * time.Second,
		LeaseDuration:         30 * time.Second,
		MaxLogBytes:           64 * 1024,
		DBMaxConns:            4,
		ExecutionEnabled:      os.Getenv("INTERVALIS_EXECUTION_ENABLED") == "true",
	}
	if c.DatabaseURL == "" {
		return c, fmt.Errorf("DATABASE_URL is required")
	}
	if c.RunnerToken == "" {
		return c, fmt.Errorf("INTERVALIS_RUNNER_TOKEN is required")
	}
	if (c.CoreTLSCertFile == "") != (c.CoreTLSKeyFile == "") {
		return c, fmt.Errorf("CORE_TLS_CERT_FILE and CORE_TLS_KEY_FILE must be configured together")
	}
	if len(c.AllowedImages) == 0 {
		return c, fmt.Errorf("at least one INTERVALIS_ALLOWED_IMAGES entry is required")
	}
	for _, image := range c.AllowedImages {
		if !ImagePinned(image) && !c.AllowMutableImages {
			return c, fmt.Errorf("image %q is not digest-pinned; use name@sha256:<64 hex> or set DEV_ALLOW_MUTABLE_IMAGES=true for development only", image)
		}
	}
	if len(c.TrustedRegistries) == 0 {
		for _, image := range c.AllowedImages {
			registry := ImageRegistry(image)
			if !contains(c.TrustedRegistries, registry) {
				c.TrustedRegistries = append(c.TrustedRegistries, registry)
			}
		}
	}
	for _, registry := range c.TrustedRegistries {
		if !validRegistry(registry) {
			return Config{}, fmt.Errorf("invalid INTERVALIS_TRUSTED_REGISTRIES entry %q", registry)
		}
	}
	return c, nil
}

func validSecretKeyID(value string) bool {
	if len(value) < 1 || len(value) > 32 {
		return false
	}
	for _, char := range value {
		if char < 'a' || char > 'z' {
			if char < 'A' || char > 'Z' {
				if char < '0' || char > '9' {
					if char != '-' && char != '_' {
						return false
					}
				}
			}
		}
	}
	return true
}

func LoadRunner() (Config, error) {
	profile := env("INTERVALIS_RESOURCE_PROFILE", "shared")
	fallback, err := parseBoolEnv("INTERVALIS_ALLOW_PRESSURE_FALLBACK", false)
	if err != nil {
		return Config{}, err
	}
	if _, err := resource.PolicyForProfile(profile, fallback); err != nil {
		return Config{}, fmt.Errorf("invalid resource policy: %w", err)
	}
	minimumDockerFreeBytes, err := parseNonnegativeBytesEnv("INTERVALIS_MIN_DOCKER_FREE_BYTES")
	if err != nil {
		return Config{}, err
	}
	dockerDataRoot := strings.TrimSpace(os.Getenv("INTERVALIS_DOCKER_DATA_ROOT"))
	dockerRootPath := strings.TrimSpace(os.Getenv("INTERVALIS_DOCKER_ROOT_PATH"))
	if (dockerDataRoot == "") != (dockerRootPath == "") {
		return Config{}, fmt.Errorf("INTERVALIS_DOCKER_DATA_ROOT and INTERVALIS_DOCKER_ROOT_PATH must be configured together")
	}
	if minimumDockerFreeBytes > 0 && (dockerDataRoot == "" || dockerRootPath == "") {
		return Config{}, fmt.Errorf("a positive INTERVALIS_MIN_DOCKER_FREE_BYTES requires both Docker root paths")
	}
	if dockerDataRoot != "" && (!filepath.IsAbs(dockerDataRoot) || filepath.Clean(dockerDataRoot) != dockerDataRoot || dockerDataRoot == string(filepath.Separator)) {
		return Config{}, fmt.Errorf("INTERVALIS_DOCKER_DATA_ROOT must be a clean absolute path other than the host root")
	}
	if dockerRootPath != "" && (!filepath.IsAbs(dockerRootPath) || filepath.Clean(dockerRootPath) != dockerRootPath || dockerRootPath == string(filepath.Separator)) {
		return Config{}, fmt.Errorf("INTERVALIS_DOCKER_ROOT_PATH must be a clean absolute mount path other than the filesystem root")
	}
	c := Config{RunnerAddr: env("CORE_URL", "http://core:8080"), RunnerToken: os.Getenv("INTERVALIS_RUNNER_TOKEN"), RunnerID: env("RUNNER_ID", "runner-1"), PollInterval: 2 * time.Second, LeaseDuration: 30 * time.Second, MaxLogBytes: 64 * 1024, ResourceProfile: profile, AllowPressureFallback: fallback, DockerDataRoot: dockerDataRoot, DockerRootPath: dockerRootPath, MinimumDockerFreeBytes: minimumDockerFreeBytes}
	if c.RunnerToken == "" {
		return c, fmt.Errorf("INTERVALIS_RUNNER_TOKEN is required")
	}
	return c, nil
}

func parseNonnegativeBytesEnv(name string) (int64, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return 0, nil
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return 0, fmt.Errorf("%s must be a nonnegative decimal integer", name)
		}
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a nonnegative decimal integer", name)
	}
	return parsed, nil
}

func parseBoolEnv(name string, fallback bool) (bool, error) {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	if v == "" {
		return fallback, nil
	}
	switch v {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be true or false", name)
	}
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
	if len(parts) != 2 || !validImageName(parts[0]) || len(parts[1]) != 64 {
		return false
	}
	for _, r := range parts[1] {
		if !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'f') && !(r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

var imagePathPattern = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*)*$`)
var imageTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

func validImageName(value string) bool {
	if value == "" || strings.Contains(value, "//") {
		return false
	}
	path := value
	lastSlash := strings.LastIndex(path, "/")
	if colon := strings.LastIndex(path, ":"); colon > lastSlash {
		if !imageTagPattern.MatchString(path[colon+1:]) {
			return false
		}
		path = path[:colon]
	}
	if path == "" {
		return false
	}
	if slash := strings.IndexByte(path, '/'); slash >= 0 {
		first := path[:slash]
		if strings.ContainsAny(first, ".:") || first == "localhost" {
			if !validRegistry(first) || slash == len(path)-1 {
				return false
			}
			path = path[slash+1:]
		}
	}
	return imagePathPattern.MatchString(path)
}

func ImageRegistry(ref string) string {
	name := strings.SplitN(ref, "@", 2)[0]
	if colon := strings.LastIndex(name, ":"); colon > strings.LastIndex(name, "/") {
		name = name[:colon]
	}
	first, _, _ := strings.Cut(name, "/")
	explicitRegistry := strings.Contains(first, ".") || first == "localhost"
	if host, port, hasPort := strings.Cut(first, ":"); hasPort {
		if _, err := strconv.Atoi(port); err == nil && host != "" {
			explicitRegistry = true
		}
	}
	if explicitRegistry {
		return strings.ToLower(first)
	}
	return "docker.io"
}

func ImageInTrustedRegistry(ref string, registries []string) bool {
	if !ImagePinned(ref) {
		return false
	}
	registry := ImageRegistry(ref)
	for _, trusted := range registries {
		if registry == strings.ToLower(strings.TrimSpace(trusted)) {
			return true
		}
	}
	return false
}

var registryPattern = regexp.MustCompile(`^(localhost|[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?)(:[0-9]{1,5})?$`)

func validRegistry(value string) bool {
	if value != strings.ToLower(strings.TrimSpace(value)) || len(value) > 260 || !registryPattern.MatchString(value) {
		return false
	}
	if _, port, found := strings.Cut(value, ":"); found {
		port = strings.TrimPrefix(port, ":")
		number, err := strconv.Atoi(port)
		return err == nil && number >= 1 && number <= 65535
	}
	return true
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
