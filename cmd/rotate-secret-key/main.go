// Command rotate-secret-key performs an offline, atomic re-encryption of all
// stored workspace secret versions. Core and Runner must be stopped first.
package main

import (
	"context"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/intervalis/intervalis/internal/store"
)

func main() {
	fromID := flag.String("from-id", "", "current encryption key ID")
	toID := flag.String("to-id", "", "new encryption key ID")
	fromPath := flag.String("from-key-file", "", "file containing the current base64 key")
	toPath := flag.String("to-key-file", "", "file containing the new base64 key")
	flag.Parse()
	if flag.NArg() != 0 || *fromID == "" || *toID == "" || *fromPath == "" || *toPath == "" {
		fatal("provide --from-id, --to-id, --from-key-file, and --to-key-file")
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		fatal("DATABASE_URL is required")
	}
	fromKey := readKey(*fromPath)
	toKey := readKey(*toPath)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	st, err := store.Open(ctx, databaseURL, 1)
	if err != nil {
		fatal("database connection failed")
	}
	defer st.Pool.Close()
	count, err := st.RotateSecretEncryptionKey(ctx, *fromID, *toID, fromKey, toKey)
	clear(fromKey)
	clear(toKey)
	if err != nil {
		fatal("key rotation failed: " + err.Error())
	}
	fmt.Printf("Re-encrypted %d secret versions from key ID %q to %q.\n", count, *fromID, *toID)
}

func readKey(path string) []byte {
	info, err := os.Lstat(path)
	if err != nil {
		fatal("cannot inspect encryption key file")
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 1024 {
		fatal("encryption key files must be regular files with permissions no broader than 0600")
	}
	file, err := os.Open(path)
	if err != nil {
		fatal("cannot read encryption key file")
	}
	defer file.Close()
	encoded, err := io.ReadAll(io.LimitReader(file, 1025))
	if err != nil {
		fatal("cannot read encryption key file")
	}
	if len(encoded) > 1024 {
		clear(encoded)
		fatal("encryption key file is too large")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
	clear(encoded)
	if err != nil || len(key) != 32 {
		fatal("encryption key files must contain base64 encoding of exactly 32 bytes")
	}
	return key
}

func fatal(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}
