#!/bin/sh
set -eu

usage() {
  echo "Usage: $0 EXISTING_BACKUP_DIRECTORY" >&2
  echo "Create a consistent standalone-Compose backup beneath the directory." >&2
}

fail() { echo "backup-compose: $*" >&2; exit 1; }

[ "$#" -eq 1 ] || { usage; exit 2; }
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"

output_root=$1
[ -d "$output_root" ] || fail "backup directory must already exist"
output_root=$(CDPATH= cd "$output_root" && pwd -P) || fail "could not resolve backup directory"
[ "$output_root" != / ] || fail "refusing to write a backup at filesystem root"
case "$output_root" in *,*) fail "backup path must not contain commas (Docker mount syntax uses commas)" ;; esac

compose() { docker compose "$@"; }
core_id=$(compose ps -q core 2>/dev/null || true)
postgres_id=$(compose ps -q postgres 2>/dev/null || true)
[ -n "$core_id" ] || fail "Core must be running in the current Compose project"
[ -n "$postgres_id" ] || fail "the bundled postgres service is required; external PostgreSQL is not supported by this helper"

core_was_running=$(docker inspect --format '{{.State.Running}}' "$core_id")
postgres_was_running=$(docker inspect --format '{{.State.Running}}' "$postgres_id")
[ "$core_was_running" = true ] || fail "Core must be running to identify its artifact volume and secret key"
[ "$postgres_was_running" = true ] || fail "PostgreSQL must be running"
runner_ids=$(compose ps -q runner 2>/dev/null || true)
runner_was_running=false
runner_was_running_ids=""
for runner_id in $runner_ids; do
  if [ "$(docker inspect --format '{{.State.Running}}' "$runner_id")" = true ]; then
    runner_was_running=true
    runner_was_running_ids="$runner_was_running_ids $runner_id"
  fi
done

artifact_volume=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/var/lib/intervalis/artifacts"}}{{.Name}}{{end}}{{end}}' "$core_id")
[ -n "$artifact_volume" ] || fail "Core does not have the expected persistent artifact volume"
postgres_image=$(docker inspect --format '{{.Config.Image}}' "$postgres_id")

stamp=$(date -u '+%Y%m%dT%H%M%SZ')
bundle="$output_root/intervalis-$stamp"
[ ! -e "$bundle" ] || fail "backup destination already exists: $bundle"
stage="$output_root/.intervalis-backup-$stamp-$$"
umask 077
mkdir -m 700 "$stage" || fail "could not create private staging directory"
services_stopped=false
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ "$services_stopped" = true ]; then
    [ "$core_was_running" != true ] || compose start core >/dev/null 2>&1 || echo "backup-compose: WARNING: could not restart Core" >&2
    if [ "$runner_was_running" = true ]; then
      for runner_id in $runner_was_running_ids; do
        docker start "$runner_id" >/dev/null 2>&1 || echo "backup-compose: WARNING: could not restart Runner $runner_id" >&2
      done
    fi
  fi
  if [ "$result" -ne 0 ]; then rm -rf "$stage"; fi
  exit "$result"
}
trap cleanup EXIT HUP INT TERM

# Refuse a snapshot of active attempts, where a concurrent task outcome could
# otherwise be uncertain across the maintenance boundary.
active_before=$(compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U postgres -d intervalis -Atc "SELECT count(*) FROM execution_attempts WHERE state IN ('\''running'\'', '\''cancel_requested'\'')"')
case "$active_before" in ''|*[!0-9]*) fail "could not verify active attempt state" ;; esac
[ "$active_before" -eq 0 ] || fail "active attempts exist; wait for them to reach terminal states before backup"

# Stop task admissions and artifact writes before copying either durable store.
services_stopped=true
compose stop runner core >/dev/null

active_after=$(compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U postgres -d intervalis -Atc "SELECT count(*) FROM execution_attempts WHERE state IN ('\''running'\'', '\''cancel_requested'\'')"')
case "$active_after" in ''|*[!0-9]*) fail "could not verify active attempt state after stopping services" ;; esac
[ "$active_after" -eq 0 ] || fail "an attempt became active during shutdown; backup aborted"

compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" pg_dump -h 127.0.0.1 -U postgres -d intervalis --format=custom --no-owner' > "$stage/database.dump"
[ -s "$stage/database.dump" ] || fail "PostgreSQL produced an empty dump"
chmod 600 "$stage/database.dump"

docker run --rm --network none --entrypoint tar \
  --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
  --mount "type=bind,source=$stage,target=/backup" \
  "$postgres_image" -czf /backup/artifacts.tar.gz -C /data .
chmod 600 "$stage/artifacts.tar.gz"

# Preserve the Core-only encryption key in the same private bundle. The bundle
# is plaintext and must be moved to encrypted, access-controlled backup storage.
docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id" \
  | sed -n 's/^INTERVALIS_SECRET_KEY=//p' > "$stage/core-secret-key"
chmod 600 "$stage/core-secret-key"
docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id" \
  | sed -n 's/^INTERVALIS_SECRET_KEY_ID=//p' > "$stage/core-secret-key-id"
if [ ! -s "$stage/core-secret-key-id" ]; then printf 'v1\n' > "$stage/core-secret-key-id"; fi
chmod 600 "$stage/core-secret-key-id"
core_secret_key_id=$(cat "$stage/core-secret-key-id")
case "$core_secret_key_id" in ''|*[!A-Za-z0-9_-]*) fail "Core secret key ID is malformed" ;; esac
[ "${#core_secret_key_id}" -le 32 ] || fail "Core secret key ID is too long"

database_version=$(compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U postgres -d intervalis -Atc "SELECT coalesce(max(version), '\''none'\'') FROM intervalis_schema_migrations"')
database_server_version=$(compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U postgres -d intervalis -Atc "SHOW server_version_num"')
case "$database_server_version" in ''|*[!0-9]*) fail "could not determine PostgreSQL server version" ;; esac
cat > "$stage/manifest.txt" <<EOF
format=intervalis-compose-backup-v2
created_at_utc=$stamp
database=intervalis
database_server_version=$database_server_version
schema_migration=$database_version
artifact_volume=$artifact_volume
contains_core_secret_key=$(if [ -s "$stage/core-secret-key" ]; then echo yes; else echo no; fi)
core_secret_key_id=$core_secret_key_id
EOF
chmod 600 "$stage/manifest.txt"
(cd "$stage" && sha256sum database.dump artifacts.tar.gz core-secret-key core-secret-key-id manifest.txt > SHA256SUMS)
chmod 600 "$stage/SHA256SUMS"
mv "$stage" "$bundle"
echo "Created private backup bundle: $bundle"
echo "The bundle contains the Core secret key in plaintext; move it to encrypted, access-controlled storage."
