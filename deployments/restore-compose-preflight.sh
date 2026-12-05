#!/bin/sh
set -eu

fail() { echo "restore-compose-preflight: $*" >&2; exit 1; }
[ "$#" -eq 1 ] || { echo "Usage: $0 BACKUP_BUNDLE_DIRECTORY" >&2; exit 2; }
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v python3 >/dev/null 2>&1 || fail "python3 is required to validate the artifact archive"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"
script_dir=$(CDPATH= cd "$(dirname "$0")" && pwd -P)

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
postgres_image=$(docker inspect --format '{{.Config.Image}}' "$postgres_id")

# Use the local PostgreSQL image's own pg_restore to inspect the custom dump.
docker run --rm --network none --entrypoint pg_restore \
  --mount "type=bind,source=$bundle,target=/bundle,readonly" \
  "$postgres_image" --list /bundle/database.dump >/dev/null || fail "database archive is not readable by pg_restore"

python3 "$script_dir/restore_artifacts.py" validate "$bundle/artifacts.tar.gz" \
  || fail "artifact archive failed bounded validation"

echo "Backup preflight passed: checksums, PostgreSQL archive, and artifact member names/types are valid."
echo "Artifact limits were enforced by the shared streaming validator; see the accepted archive summary above."
echo "No database, volume, service, or key was modified."
echo "Preflight does not apply the restore. Use --into-empty-stack on a new empty stack, or --recover-interrupted only with a matching restore marker."
