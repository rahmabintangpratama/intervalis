#!/bin/sh
set -eu

fail() { echo "restore-compose-preflight: $*" >&2; exit 1; }
[ "$#" -eq 1 ] || { echo "Usage: $0 BACKUP_BUNDLE_DIRECTORY" >&2; exit 2; }
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"

[ -d "$1" ] || fail "backup bundle does not exist or is not a directory"
bundle=$(CDPATH= cd "$1" && pwd -P) || fail "could not resolve backup bundle"
case "$bundle" in *,*) fail "backup path must not contain commas (Docker mount syntax uses commas)" ;; esac
for file in database.dump artifacts.tar.gz core-secret-key manifest.txt SHA256SUMS; do
  [ -f "$bundle/$file" ] || fail "backup is missing $file"
done
format=$(sed -n 's/^format=//p' "$bundle/manifest.txt")
case "$format" in
  intervalis-compose-backup-v1) ;;
  intervalis-compose-backup-v2)
    [ -f "$bundle/core-secret-key-id" ] || fail "backup is missing core-secret-key-id"
    key_id=$(cat "$bundle/core-secret-key-id")
    manifest_key_id=$(sed -n 's/^core_secret_key_id=//p' "$bundle/manifest.txt")
    [ "$manifest_key_id" = "$key_id" ] || fail "backup manifest key ID does not match its sidecar"
    case "$key_id" in ''|*[!A-Za-z0-9_-]*) fail "backup contains an invalid Core secret key ID" ;; esac
    [ "${#key_id}" -le 32 ] || fail "backup Core secret key ID is too long"
    ;;
  *) fail "unsupported backup format" ;;
esac
(cd "$bundle" && sha256sum --status -c SHA256SUMS) || fail "backup checksum verification failed"

postgres_id=$(docker compose ps -q postgres 2>/dev/null || true)
[ -n "$postgres_id" ] || fail "the bundled PostgreSQL service must be running for archive validation"
postgres_running=$(docker inspect --format '{{.State.Running}}' "$postgres_id")
[ "$postgres_running" = true ] || fail "PostgreSQL must be running"
postgres_image=$(docker inspect --format '{{.Image}}' "$postgres_id")

# Use the local PostgreSQL image's own pg_restore to inspect the custom dump.
docker run --rm --network none --entrypoint pg_restore \
  --mount "type=bind,source=$bundle,target=/bundle,readonly" \
  "$postgres_image" --list /bundle/database.dump >/dev/null || fail "database archive is not readable by pg_restore"

# Artifact storage names are generated UUIDs. Reject paths, links and special
# entries before any restore implementation is allowed to extract this archive.
docker run --rm --network none --entrypoint sh \
  --mount "type=bind,source=$bundle,target=/bundle,readonly" \
  "$postgres_image" -eu -c '
    tar -tvzf /bundle/artifacts.tar.gz | awk '\''
      {
        kind = substr($0, 1, 1)
        name = $NF
        if (kind == "d" && name == "./") next
        if (kind != "-") exit 1
        size = $3 + 0
        if (size < 1 || size > 16777216) exit 1
        if (substr(name, 1, 2) != "./") exit 1
        id = substr(name, 3)
        if (length(id) != 36) exit 1
        if (substr(id, 9, 1) != "-" || substr(id, 14, 1) != "-" || substr(id, 19, 1) != "-" || substr(id, 24, 1) != "-") exit 1
        compact = id
        gsub(/-/, "", compact)
        if (length(compact) != 32 || compact ~ /[^0-9a-f]/) exit 1
        if (seen[name]++) exit 1
      }
    '\''
  ' || fail "artifact archive contains an unsupported path or non-regular entry"

echo "Backup preflight passed: checksums, PostgreSQL archive, and artifact member names/types are valid."
echo "No database, volume, service, or key was modified."
echo "Preflight does not apply the restore. Use restore-compose-empty.sh only against a newly initialized empty Compose stack."
