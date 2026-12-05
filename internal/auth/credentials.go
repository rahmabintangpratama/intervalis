package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonTime      = uint32(3)
	argonMemoryKiB = uint32(64 * 1024)
	argonThreads   = uint8(2)
	argonKeyBytes  = uint32(32)
)

func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyBytes)
	return fmt.Sprintf("argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemoryKiB, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 5 || parts[0] != "argon2id" || parts[1] != "v=19" {
		passwordWork(password)
		return false
	}
	params := map[string]uint32{}
	for _, part := range strings.Split(parts[2], ",") {
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			passwordWork(password)
			return false
		}
		parsed, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			passwordWork(password)
			return false
		}
		params[key] = uint32(parsed)
	}
	memory, timeCost, threads := params["m"], params["t"], params["p"]
	if memory < 8*1024 || memory > 256*1024 || timeCost < 1 || timeCost > 6 || threads < 1 || threads > 8 {
		passwordWork(password)
		return false
	}
	salt, saltErr := base64.RawStdEncoding.DecodeString(parts[3])
	want, keyErr := base64.RawStdEncoding.DecodeString(parts[4])
	if saltErr != nil || keyErr != nil || len(salt) < 16 || len(salt) > 64 || len(want) < 16 || len(want) > 64 {
		passwordWork(password)
		return false
	}
	got := argon2.IDKey([]byte(password), salt, timeCost, memory, uint8(threads), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func passwordWork(password string) {
	_ = argon2.IDKey([]byte(password), []byte("intervalis-password-timing-salt"), argonTime, argonMemoryKiB, argonThreads, argonKeyBytes)
}

func NewOpaqueToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
