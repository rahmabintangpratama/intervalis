#!/bin/sh
set -eu

usage() {
  echo "Usage: DATABASE_URL=... $0 --into-empty-stack|--recover-interrupted BACKUP_BUNDLE_DIRECTORY" >&2
  echo "Restore an external-PostgreSQL backup only into an empty database and artifact volume." >&2
}

fail() { echo "restore-external-postgres-empty: $*" >&2; exit 1; }
script_dir=$(CDPATH= cd "$(dirname "$0")" && pwd -P)

[ "$#" -eq 2 ] && { [ "$1" = "--into-empty-stack" ] || [ "$1" = "--recover-interrupted" ]; } || { usage; exit 2; }
[ -n "${DATABASE_URL:-}" ] || fail "DATABASE_URL must be provided through the environment"
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v python3 >/dev/null 2>&1 || fail "python3 is required to protect database connection parameters"
command -v psql >/dev/null 2>&1 || fail "PostgreSQL client tools (psql and pg_restore) are required"
command -v pg_restore >/dev/null 2>&1 || fail "PostgreSQL client tools (psql and pg_restore) are required"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"
command -v sort >/dev/null 2>&1 || fail "sort is required"
command -v cmp >/dev/null 2>&1 || fail "cmp is required"

bundle=$(CDPATH= cd "$2" 2>/dev/null && pwd -P) || fail "backup bundle does not exist"
case "$bundle" in *,*) fail "backup path must not contain commas (Docker mount syntax uses commas)" ;; esac
for file in database.dump artifacts.tar.gz core-secret-key manifest.txt SHA256SUMS; do
  [ -f "$bundle/$file" ] || fail "backup is missing $file"
done
format=$(sed -n 's/^format=//p' "$bundle/manifest.txt")
source_server_version=$(sed -n 's/^database_server_version=//p' "$bundle/manifest.txt")
case "$source_server_version" in ''|*[!0-9]*) fail "backup manifest is missing a valid PostgreSQL server version" ;; esac
[ "${#source_server_version}" -le 6 ] || fail "backup manifest contains an invalid PostgreSQL server version"
[ "$source_server_version" -gt 0 ] || fail "backup manifest contains an invalid PostgreSQL server version"
source_server_major=$((source_server_version / 10000))
[ "$source_server_major" -ge 10 ] || fail "empty-target restore requires PostgreSQL 10 or newer"
case "$format" in
  intervalis-compose-backup-v1) ;;
  intervalis-compose-backup-v2)
    [ -f "$bundle/core-secret-key-id" ] || fail "backup is missing core-secret-key-id"
    manifest_key_id=$(sed -n 's/^core_secret_key_id=//p' "$bundle/manifest.txt")
    [ "$manifest_key_id" = "$(cat "$bundle/core-secret-key-id")" ] || fail "backup manifest key ID does not match its sidecar"
    ;;
  *) fail "unsupported backup format" ;;
esac
(cd "$bundle" && sha256sum --status -c SHA256SUMS) || fail "backup checksum verification failed"
bundle_fingerprint=$(cd "$bundle" && sha256sum SHA256SUMS | awk '{print $1}')

core_id=$(docker compose ps -aq core 2>/dev/null || true)
[ -n "$core_id" ] || fail "create the target Core container before restoring"
[ "$(docker inspect --format '{{.State.Running}}' "$core_id")" = false ] || fail "target Core must be stopped"
runner_ids=$(docker compose ps -aq runner 2>/dev/null || true)
for runner_id in $runner_ids; do
  [ "$(docker inspect --format '{{.State.Running}}' "$runner_id")" = false ] || fail "target Runner must be stopped"
done
execution_enabled=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id" | sed -n 's/^INTERVALIS_EXECUTION_ENABLED=//p')
[ "$execution_enabled" = false ] || fail "configure INTERVALIS_EXECUTION_ENABLED=false before creating the target Core container"

expected_key_id=v1
if [ -f "$bundle/core-secret-key-id" ]; then expected_key_id=$(cat "$bundle/core-secret-key-id"); fi
case "$expected_key_id" in ''|*[!A-Za-z0-9_-]*) fail "backup contains an invalid Core secret key ID" ;; esac
[ "${#expected_key_id}" -le 32 ] || fail "backup Core secret key ID is too long"
target_env=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id")
core_database_url=$(printf '%s\n' "$target_env" | sed -n 's/^DATABASE_URL=//p')
[ -n "$core_database_url" ] || fail "target Core container does not expose its configured DATABASE_URL"
target_key=$(printf '%s\n' "$target_env" | sed -n 's/^INTERVALIS_SECRET_KEY=//p')
target_key_id=$(printf '%s\n' "$target_env" | sed -n 's/^INTERVALIS_SECRET_KEY_ID=//p')
[ "$target_key_id" = "$expected_key_id" ] || { [ -z "$target_key_id" ] && [ "$expected_key_id" = v1 ]; } || fail "configure the backed-up INTERVALIS_SECRET_KEY_ID before creating the target Core container"
expected_key=$(cat "$bundle/core-secret-key")
[ "$target_key" = "$expected_key" ] || fail "configure the backed-up INTERVALIS_SECRET_KEY before creating the target Core container"

artifact_volume=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/var/lib/intervalis/artifacts"}}{{.Name}}{{end}}{{end}}' "$core_id")
[ -n "$artifact_volume" ] || fail "target Core has no persistent artifact volume"
if [ "${INTERVALIS_RESTORE_LOCKED:-}" != 1 ]; then
  export INTERVALIS_RESTORE_LOCKED=1
  exec python3 "$script_dir/restore-volume-lock.py" "$artifact_volume" "$script_dir/restore-external-postgres-empty.sh" "$@"
fi
core_image=$(docker inspect --format '{{.Config.Image}}' "$core_id")
core_uid=$(docker run --rm --network none --entrypoint id "$core_image" -u intervalis 2>/dev/null) || fail "could not resolve the intervalis UID from the target Core image"
core_gid=$(docker run --rm --network none --entrypoint id "$core_image" -g intervalis 2>/dev/null) || fail "could not resolve the intervalis GID from the target Core image"
case "$core_uid:$core_gid" in *[!0-9:]*) fail "target Core identity is not numeric" ;; esac
if [ "$1" = "--into-empty-stack" ]; then
  docker run --rm --network none --entrypoint sh \
    --user 0:0 \
    --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
    "$core_image" -eu -c '[ -z "$(find /data -mindepth 1 -print -quit)" ]' \
    || fail "target artifact volume is not empty; matching interrupted restores require --recover-interrupted"
fi

stage=$(mktemp -d "${TMPDIR:-/tmp}/intervalis-external-restore.XXXXXX") || fail "could not create private restore staging directory"
umask 077
chmod 700 "$stage"
rollback_artifacts=false
database_restore_started=false
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ "$rollback_artifacts" = true ] && [ "$database_restore_started" = false ]; then
    "$script_dir/restore-volume-state.sh" "$core_image" "$artifact_volume" rollback "$bundle_fingerprint" "$stage/artifacts" >/dev/null 2>&1 \
      || echo "restore-external-postgres-empty: artifact rollback could not be confirmed; keep Core stopped and discard this target" >&2
  fi
  rm -rf "$stage"
  exit "$result"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

export INTERVALIS_CORE_DATABASE_URL="$core_database_url"
python3 - "$stage/pg_service.conf" "$stage/pgpass" <<'PY'
import os
import sys
import ipaddress
from urllib.parse import parse_qsl, unquote, urlsplit

service_path, pass_path = sys.argv[1:]
url = urlsplit(os.environ["DATABASE_URL"])
core_url = urlsplit(os.environ["INTERVALIS_CORE_DATABASE_URL"])
if url.scheme not in ("postgres", "postgresql") or not url.hostname or not url.path.strip("/"):
    raise SystemExit("DATABASE_URL must be a PostgreSQL URI with a host and database name")
if core_url.scheme not in ("postgres", "postgresql") or not core_url.hostname or not core_url.path.strip("/"):
    raise SystemExit("Core must use a PostgreSQL DATABASE_URL with a host and database name")
try:
    port = url.port or 5432
    core_port = core_url.port or 5432
except ValueError:
    raise SystemExit("a PostgreSQL URL has an invalid port")
host = unquote(url.hostname)
core_host = unquote(core_url.hostname)
user = unquote(url.username or "")
database = unquote(url.path.lstrip("/"))
core_database = unquote(core_url.path.lstrip("/"))
password = unquote(url.password or "")
if not user or not database:
    raise SystemExit("DATABASE_URL must include a username and database name")
if database != core_database or port != core_port:
    raise SystemExit("DATABASE_URL must identify the same database name and port configured in Core")
core_query = parse_qsl(core_url.query, keep_blank_values=True, strict_parsing=True)
if any(key in {"host", "port", "dbname"} for key, _ in core_query):
    raise SystemExit("Core DATABASE_URL must encode its host, port, and database in the URI authority/path")
query = parse_qsl(url.query, keep_blank_values=True, strict_parsing=True)
params = dict(query)
allowed = {
    "application_name", "channel_binding", "connect_timeout", "gssencmode",
    "keepalives", "keepalives_count", "keepalives_idle", "keepalives_interval",
    "load_balance_hosts", "options", "requirepeer", "sslcert", "sslcrl",
    "sslcrldir", "sslkey", "sslmode", "sslpassword", "sslrootcert",
    "target_session_attrs", "tcp_user_timeout",
}
if len(params) != len(query) or set(params) - allowed:
    raise SystemExit("DATABASE_URL contains duplicate or unsupported query parameters")

def loopback(value):
    if value.lower() == "localhost":
        return True
    try:
        return ipaddress.ip_address(value).is_loopback
    except ValueError:
        return False

host_aliases = {"host.docker.internal", "gateway.docker.internal"}
if host.lower() != core_host.lower() and not (
    (loopback(host) and core_host.lower() in host_aliases)
    or (loopback(core_host) and host.lower() in host_aliases)
):
    raise SystemExit("DATABASE_URL and Core DATABASE_URL must identify the same PostgreSQL host")

def validate(value):
    if any(ch in value for ch in "\x00\r\n"):
        raise SystemExit("DATABASE_URL contains a control character")
    return value

def quote(value):
	return validate(value)

values = {"host": host, "port": str(port), "dbname": database, "user": user}
values.update(params)
with open(service_path, "x", encoding="utf-8") as service:
    service.write("[intervalis-restore]\n")
    for key, value in values.items():
        service.write(f"{key}={quote(value)}\n")
os.chmod(service_path, 0o600)
escaped_password = validate(password).replace("\\", "\\\\").replace(":", "\\:")
escaped_host = validate(host).replace("\\", "\\\\").replace(":", "\\:")
with open(pass_path, "x", encoding="utf-8") as pgpass:
    pgpass.write(f"{escaped_host}:{port}:{database}:{user}:{escaped_password}\n")
os.chmod(pass_path, 0o600)
PY
unset DATABASE_URL
unset INTERVALIS_CORE_DATABASE_URL
for pg_env_name in $(env | sed -n 's/^\(PG[A-Za-z0-9_]*\)=.*/\1/p'); do
	case "$pg_env_name" in PG*[!A-Za-z0-9_]*) continue ;; esac
	unset "$pg_env_name"
done
export PGSERVICEFILE="$stage/pg_service.conf"
export PGPASSFILE="$stage/pgpass"
export PGSERVICE=intervalis-restore

archive_list=$(pg_restore --list "$bundle/database.dump" 2>/dev/null) || fail "PostgreSQL archive is not readable by pg_restore"
printf '%s\n' "$archive_list" | grep -q 'TABLE DATA .*execution_artifacts' || fail "PostgreSQL archive is missing artifact metadata"
restore_version=$(pg_restore --version | sed -n 's/.*) \([0-9][0-9]*\)\(\.[0-9][0-9]*\)\{0,1\}.*/\1/p')
case "$restore_version" in ''|*[!0-9]*) fail "could not determine pg_restore version" ;; esac
[ "$restore_version" -ge "$source_server_major" ] || fail "pg_restore major version must be at least the source PostgreSQL major version"
python3 "$script_dir/restore_artifacts.py" extract "$bundle/artifacts.tar.gz" "$stage/artifacts" \
  || fail "artifact archive could not be extracted within the configured limits"

table_count=$(psql -X -v ON_ERROR_STOP=1 -At < "$(dirname "$0")/restore-empty-target.sql") || fail "could not verify target database emptiness"
case "$table_count" in ''|*[!0-9]*) fail "could not verify target database emptiness" ;; esac
if [ "$1" = "--into-empty-stack" ]; then
  [ "$table_count" -eq 0 ] || fail "target PostgreSQL database is not empty; restore only into a newly initialized database"
else
  if [ "$table_count" -eq 0 ]; then
    "$script_dir/restore-volume-state.sh" "$core_image" "$artifact_volume" recover-empty "$bundle_fingerprint" "$stage/artifacts"
    echo "Removed only matching staged artifacts and the interrupted restore marker. The empty target is ready for a new restore."
    exit 0
  fi
  psql -X -AtF ' ' -c 'SELECT id::text,sha256,size_bytes FROM execution_artifacts ORDER BY id' > "$stage/expected-artifacts" 2>/dev/null || fail "could not inspect interrupted restore metadata"
  LC_ALL=C sort "$stage/expected-artifacts" -o "$stage/expected-artifacts"
  docker run --rm --network none --entrypoint sh \
    --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
    "$core_image" -eu -c '
      for path in /data/* /data/.[!.]* /data/..?*; do
        [ -e "$path" ] || continue
        [ "$path" = /data/.intervalis-restore-state ] && continue
        [ -f "$path" ] && [ ! -L "$path" ] || exit 40
        name=${path##*/}; hash=$(sha256sum "$path"); hash=${hash%% *}
        size=$(wc -c < "$path"); set -- $size; size=$1
        printf "%s %s %s\n" "$name" "$hash" "$size"
      done
    ' > "$stage/actual-artifacts" || fail "could not inspect interrupted restore files"
  LC_ALL=C sort "$stage/actual-artifacts" -o "$stage/actual-artifacts"
  cmp -s "$stage/expected-artifacts" "$stage/actual-artifacts" || fail "database and artifacts do not exactly match; preserve this target and discard it"
  "$script_dir/restore-volume-state.sh" "$core_image" "$artifact_volume" finalize "$bundle_fingerprint"
  echo "The database and artifact files match the interrupted bundle; restore finalization is complete."
  exit 0
fi
target_server_version=$(psql -X -At -c 'SHOW server_version_num' 2>/dev/null) || fail "could not determine target PostgreSQL server version"
case "$target_server_version" in ''|*[!0-9]*) fail "target PostgreSQL returned an invalid server version" ;; esac
target_server_major=$((target_server_version / 10000))
[ "$target_server_major" -ge "$source_server_major" ] || fail "target PostgreSQL major version is older than the backup source"

# Atomically claim the pristine artifact volume before its first write.
"$script_dir/restore-volume-state.sh" "$core_image" "$artifact_volume" begin "$bundle_fingerprint"

# Copy artifacts first. If the transactional database restore fails, the exit
# handler removes only files matching the validated staged bundle.
rollback_artifacts=true
docker run --rm --network none --entrypoint sh \
  --user 0:0 \
  --mount "type=volume,source=$artifact_volume,target=/data" \
  --mount "type=bind,source=$stage/artifacts,target=/source,readonly" \
  "$core_image" -eu -c "chown $core_uid:$core_gid /data; chmod 0700 /data; for path in /source/*; do [ -f \"\$path\" ] || continue; name=\${path##*/}; cp \"\$path\" \"/data/\$name\"; chown $core_uid:$core_gid \"/data/\$name\"; chmod 0600 \"/data/\$name\"; done" \
  || fail "artifact restore failed; keep Core stopped and discard this target if rollback cannot be confirmed"

# pg_restore runs as one transaction and creates objects owned by the supplied
# database role. It does not drop, recreate, or overwrite any target database.
database_restore_started=true
pg_restore --exit-on-error --single-transaction --no-owner --no-acl --dbname='service=intervalis-restore' "$bundle/database.dump" || fail "database restore failed; inspect the empty target with --recover-interrupted before retrying"

psql -X -AtF ' ' -c 'SELECT id::text,sha256,size_bytes FROM execution_artifacts ORDER BY id' > "$stage/expected-artifacts" 2>/dev/null || fail "could not read restored artifact metadata"
LC_ALL=C sort "$stage/expected-artifacts" -o "$stage/expected-artifacts"
docker run --rm --network none --entrypoint sh \
  --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
  "$core_image" -eu -c '
    for path in /data/* /data/.[!.]* /data/..?*; do
      [ -e "$path" ] || continue
      [ "$path" = /data/.intervalis-restore-state ] && continue
      [ -f "$path" ] && [ ! -L "$path" ] || exit 40
      name=${path##*/}
      hash=$(sha256sum "$path"); hash=${hash%% *}
      size=$(wc -c < "$path"); set -- $size; size=$1
      printf "%s %s %s\n" "$name" "$hash" "$size"
    done
  ' > "$stage/actual-artifacts" || fail "could not verify restored artifact files"
LC_ALL=C sort "$stage/actual-artifacts" -o "$stage/actual-artifacts"
cmp -s "$stage/expected-artifacts" "$stage/actual-artifacts" || fail "restored artifact files do not match PostgreSQL metadata; leave Core stopped and discard this new target"
"$script_dir/restore-volume-state.sh" "$core_image" "$artifact_volume" finalize "$bundle_fingerprint"
rollback_artifacts=false

rm -f "$stage/pg_service.conf" "$stage/pgpass"
unset PGSERVICEFILE PGPASSFILE PGSERVICE
echo "Restored the external PostgreSQL database and artifact files into the empty target. Core and Runner remain stopped."
echo "Review the target configuration, then start Core with execution still disabled and verify application health before enabling work."
