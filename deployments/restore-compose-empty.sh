#!/bin/sh
set -eu

fail() { echo "restore-compose-empty: $*" >&2; exit 1; }
script_dir=$(CDPATH= cd "$(dirname "$0")" && pwd -P)
[ "$#" -eq 2 ] && { [ "$1" = "--into-empty-stack" ] || [ "$1" = "--recover-interrupted" ]; } || {
  echo "Usage: $0 --into-empty-stack|--recover-interrupted BACKUP_BUNDLE_DIRECTORY" >&2
  echo "The target must be an empty standalone Compose database and artifact volume." >&2
  exit 2
}
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v python3 >/dev/null 2>&1 || fail "python3 is required to safely stage the artifact archive"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"

bundle=$(CDPATH= cd "$2" 2>/dev/null && pwd -P) || fail "backup bundle does not exist"
case "$bundle" in *,*) fail "backup path must not contain commas (Docker mount syntax uses commas)" ;; esac
"$script_dir/restore-compose-preflight.sh" "$bundle"
bundle_fingerprint=$(cd "$bundle" && sha256sum SHA256SUMS | awk '{print $1}')

postgres_id=$(docker compose ps -q postgres 2>/dev/null || true)
core_id=$(docker compose ps -aq core 2>/dev/null || true)
runner_id=$(docker compose ps -aq runner 2>/dev/null || true)
[ -n "$postgres_id" ] || fail "start only the bundled postgres service in the target Compose project first"
[ -n "$core_id" ] || fail "create Core and Runner containers first so the target artifact volume exists"
[ "$(docker inspect --format '{{.State.Running}}' "$postgres_id")" = true ] || fail "target PostgreSQL must be running"
[ "$(docker inspect --format '{{.State.Running}}' "$core_id")" = false ] || fail "target Core must be stopped"
if [ -n "$runner_id" ]; then
  [ "$(docker inspect --format '{{.State.Running}}' "$runner_id")" = false ] || fail "target Runner must be stopped"
fi

execution_enabled=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id" | sed -n 's/^INTERVALIS_EXECUTION_ENABLED=//p')
[ "$execution_enabled" = false ] || fail "configure INTERVALIS_EXECUTION_ENABLED=false before creating the target Core container"

artifact_volume=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/var/lib/intervalis/artifacts"}}{{.Name}}{{end}}{{end}}' "$core_id")
[ -n "$artifact_volume" ] || fail "target Core has no persistent artifact volume"
if [ "${INTERVALIS_RESTORE_LOCKED:-}" != 1 ]; then
  export INTERVALIS_RESTORE_LOCKED=1
  exec python3 "$script_dir/restore-volume-lock.py" "$artifact_volume" "$script_dir/restore-compose-empty.sh" "$@"
fi
postgres_image=$(docker inspect --format '{{.Config.Image}}' "$postgres_id")
core_image=$(docker inspect --format '{{.Config.Image}}' "$core_id")
core_uid=$(docker run --rm --network none --entrypoint id "$core_image" -u intervalis 2>/dev/null) || fail "could not resolve the intervalis UID from the target Core image"
core_gid=$(docker run --rm --network none --entrypoint id "$core_image" -g intervalis 2>/dev/null) || fail "could not resolve the intervalis GID from the target Core image"
case "$core_uid:$core_gid" in *[!0-9:]*) fail "target Core identity is not numeric" ;; esac

expected_key=$(mktemp "${TMPDIR:-/tmp}/intervalis-key-expected.XXXXXX")
target_key=$(mktemp "${TMPDIR:-/tmp}/intervalis-key-target.XXXXXX")
expected_key_id=$(mktemp "${TMPDIR:-/tmp}/intervalis-key-id-expected.XXXXXX")
expected_artifacts=$(mktemp "${TMPDIR:-/tmp}/intervalis-artifacts-expected.XXXXXX")
actual_artifacts=$(mktemp "${TMPDIR:-/tmp}/intervalis-artifacts-actual.XXXXXX")
artifact_stage=$(mktemp -d "${TMPDIR:-/tmp}/intervalis-restore-artifacts.XXXXXX")
umask 077
chmod 700 "$artifact_stage"
rollback_artifacts=false
database_restore_started=false
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ "$rollback_artifacts" = true ] && [ "$database_restore_started" = false ]; then
    "$script_dir/restore-volume-state.sh" "$postgres_image" "$artifact_volume" rollback "$bundle_fingerprint" "$artifact_stage/files" >/dev/null 2>&1 \
      || echo "restore-compose-empty: artifact rollback could not be confirmed; keep Core stopped and discard this target" >&2
  fi
  rm -f "$expected_key" "$target_key" "$expected_key_id" "$expected_artifacts" "$actual_artifacts"
  rm -rf "$artifact_stage"
  exit "$result"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

# The key is intentionally never displayed. Restore only proceeds when the
# stopped Core container already has the exact key from this backup bundle.
docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id" \
  | sed -n 's/^INTERVALIS_SECRET_KEY=//p' > "$target_key"
cp "$bundle/core-secret-key" "$expected_key"
cmp -s "$expected_key" "$target_key" || fail "configure the backed-up INTERVALIS_SECRET_KEY in the target Core environment before creating its container"
if [ -f "$bundle/core-secret-key-id" ]; then
  cp "$bundle/core-secret-key-id" "$expected_key_id"
else
  printf 'v1\n' > "$expected_key_id"
fi
target_key_id=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id" | sed -n 's/^INTERVALIS_SECRET_KEY_ID=//p')
[ -n "$target_key_id" ] || target_key_id=v1
[ "$(cat "$expected_key_id")" = "$target_key_id" ] || fail "configure the backed-up INTERVALIS_SECRET_KEY_ID in the target Core environment before creating its container"

# Refuse a non-empty database. This path only populates a fresh target; it does
# not drop or clean any database objects.
if [ "$1" = "--into-empty-stack" ]; then
  table_count=$(docker compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d intervalis -At' < "$script_dir/restore-empty-target.sql")
  case "$table_count" in ''|*[!0-9]*) fail "could not verify target database emptiness" ;; esac
  [ "$table_count" -eq 0 ] || fail "target database is not empty; restore into a newly initialized Compose project"
fi

# The target artifact volume must also be empty. It is mounted read-only here.
if [ "$1" = "--into-empty-stack" ]; then
  docker run --rm --network none --entrypoint sh \
    --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
    "$postgres_image" -eu -c '[ -z "$(find /data -mindepth 1 -print -quit)" ]' \
    || fail "target artifact volume is not empty; matching interrupted restores require --recover-interrupted"
fi

# Validate and stage under shared file-count and expanded-size limits before
# writing any files into the target volume.
python3 "$script_dir/restore_artifacts.py" extract "$bundle/artifacts.tar.gz" "$artifact_stage/files" \
  || fail "artifact archive could not be extracted within the configured limits"

if [ "$1" = "--recover-interrupted" ]; then
  table_count=$(docker compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d intervalis -At' < "$script_dir/restore-empty-target.sql") || fail "could not inspect interrupted restore database"
  case "$table_count" in ''|*[!0-9]*) fail "could not inspect interrupted restore database" ;; esac
  if [ "$table_count" -eq 0 ]; then
    "$script_dir/restore-volume-state.sh" "$postgres_image" "$artifact_volume" recover-empty "$bundle_fingerprint" "$artifact_stage/files"
    echo "Removed only matching staged artifacts and the interrupted restore marker. The empty target is ready for a new restore."
    exit 0
  fi
  docker compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U postgres -d intervalis -AtF " " -c "SELECT id::text,sha256,size_bytes FROM execution_artifacts ORDER BY id"' > "$expected_artifacts" || fail "could not inspect interrupted restore metadata"
  LC_ALL=C sort "$expected_artifacts" -o "$expected_artifacts"
  docker run --rm --network none --entrypoint sh \
    --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
    "$postgres_image" -eu -c '
      for path in /data/* /data/.[!.]* /data/..?*; do
        [ -e "$path" ] || continue
        [ "$path" = /data/.intervalis-restore-state ] && continue
        [ -f "$path" ] && [ ! -L "$path" ] || exit 40
        name=${path##*/}; hash=$(sha256sum "$path"); hash=${hash%% *}
        size=$(wc -c < "$path"); set -- $size; size=$1
        printf "%s %s %s\n" "$name" "$hash" "$size"
      done
    ' > "$actual_artifacts" || fail "could not inspect interrupted restore files"
  LC_ALL=C sort "$actual_artifacts" -o "$actual_artifacts"
  cmp -s "$expected_artifacts" "$actual_artifacts" || fail "database and artifacts do not exactly match; preserve this target and discard it"
  "$script_dir/restore-volume-state.sh" "$postgres_image" "$artifact_volume" finalize "$bundle_fingerprint"
  echo "The database and artifact files match the interrupted bundle; restore finalization is complete."
  exit 0
fi

# Atomically claim the pristine volume before its first write. This marker is
# retained across an uncatchable interruption so a matching bundle can recover it.
"$script_dir/restore-volume-state.sh" "$postgres_image" "$artifact_volume" begin "$bundle_fingerprint"

# Copy artifacts first. If the following transactional database restore fails,
# the exit handler removes only files matching the validated staged bundle.
rollback_artifacts=true
docker run --rm --network none --entrypoint sh \
  --mount "type=volume,source=$artifact_volume,target=/data" \
  --mount "type=bind,source=$artifact_stage/files,target=/source" \
  "$postgres_image" -eu -c "chown $core_uid:$core_gid /data; chmod 0700 /data; for path in /source/*; do [ -f \"\$path\" ] || continue; name=\${path##*/}; cp \"\$path\" \"/data/\$name\"; chown $core_uid:$core_gid \"/data/\$name\"; chmod 0600 \"/data/\$name\"; done"

database_restore_started=true
cat "$bundle/database.dump" | docker compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" pg_restore --exit-on-error --single-transaction --no-owner --no-acl --role=intervalis -h 127.0.0.1 -U postgres -d intervalis'

docker compose exec -T postgres sh -eu -c 'PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U postgres -d intervalis -AtF " " -c "SELECT id::text,sha256,size_bytes FROM execution_artifacts ORDER BY id"' > "$expected_artifacts"
LC_ALL=C sort "$expected_artifacts" -o "$expected_artifacts"
docker run --rm --network none --entrypoint sh \
  --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
  "$postgres_image" -eu -c '
    for path in /data/* /data/.[!.]* /data/..?*; do
      [ -e "$path" ] || continue
      [ "$path" = /data/.intervalis-restore-state ] && continue
      [ -f "$path" ] && [ ! -L "$path" ] || exit 40
      name=${path##*/}
      hash=$(sha256sum "$path"); hash=${hash%% *}
      size=$(wc -c < "$path"); set -- $size; size=$1
      printf "%s %s %s\n" "$name" "$hash" "$size"
    done
  ' > "$actual_artifacts"
LC_ALL=C sort "$actual_artifacts" -o "$actual_artifacts"
cmp -s "$expected_artifacts" "$actual_artifacts" || fail "restored artifact files do not match PostgreSQL metadata; leave Core stopped and discard this incomplete target"
"$script_dir/restore-volume-state.sh" "$postgres_image" "$artifact_volume" finalize "$bundle_fingerprint"
rollback_artifacts=false

echo "Restored database and artifact files into the empty target. Core and Runner remain stopped."
echo "Review the target configuration, then start Core and Runner with execution still disabled and verify application health before enabling work."
