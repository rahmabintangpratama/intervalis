package store

import (
	"bytes"
	"testing"

	"github.com/google/uuid"
)

func TestSecretCiphertextIsAuthenticatedAndContextBound(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	workspace, secret, connection := uuid.New(), uuid.New(), uuid.New()
	aad := secretAAD(workspace, secret, connection, "API_TOKEN", 3)
	nonce, ciphertext, err := encryptSecret(key, []byte("synthetic-secret"), aad)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte("synthetic-secret")) {
		t.Fatal("secret value appeared in ciphertext")
	}
	decrypted, err := decryptSecretVersion(key, nonce, ciphertext, aad)
	if err != nil || string(decrypted) != "synthetic-secret" {
		t.Fatalf("secret round trip failed: value=%q err=%v", decrypted, err)
	}
	if _, err := decryptSecretVersion(key, nonce, ciphertext, secretAAD(workspace, secret, connection, "OTHER", 3)); err == nil {
		t.Fatal("ciphertext decrypted under a different secret name")
	}
	if _, err := decryptSecretVersion(bytes.Repeat([]byte{8}, 32), nonce, ciphertext, aad); err == nil {
		t.Fatal("ciphertext decrypted with an incorrect key")
	}
}

func TestSecretCipherRejectsInvalidKeyLengths(t *testing.T) {
	for _, key := range [][]byte{nil, []byte("short"), bytes.Repeat([]byte{1}, 31), bytes.Repeat([]byte{1}, 33)} {
		if _, _, err := encryptSecret(key, []byte("x"), nil); err == nil {
			t.Fatalf("accepted key with length %d", len(key))
		}
	}
}
