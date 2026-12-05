#!/bin/sh
set -eu

usage() {
  echo "Usage: DATABASE_URL=... $0 EXISTING_BACKUP_DIRECTORY" >&2
  echo "Create a consistent backup for an external PostgreSQL database and the current Compose artifact volume." >&2
}

fail() { echo "backup-external-postgres: $*" >&2; exit 1; }

[ "$#" -eq 1 ] || { usage; exit 2; }
[ -n "${DATABASE_URL:-}" ] || fail "DATABASE_URL must be provided through the environment"
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v python3 >/dev/null 2>&1 || fail "python3 is required to protect database connection parameters"
command -v psql >/dev/null 2>&1 || fail "PostgreSQL client tools (psql and pg_dump) are required"
command -v pg_dump >/dev/null 2>&1 || fail "PostgreSQL client tools (psql and pg_dump) are required"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"

output_root=$1
[ -d "$output_root" ] || fail "backup directory must already exist"
output_root=$(CDPATH= cd "$output_root" && pwd -P) || fail "could not resolve backup directory"
[ "$output_root" != / ] || fail "refusing to write a backup at filesystem root"
case "$output_root" in *,*) fail "backup path must not contain commas (Docker mount syntax uses commas)" ;; esac

compose() { docker compose "$@"; }
core_id=$(compose ps -q core 2>/dev/null || true)
[ -n "$core_id" ] || fail "Core must be running in the current Compose project"
core_was_running=$(docker inspect --format '{{.State.Running}}' "$core_id")
[ "$core_was_running" = true ] || fail "Core must be running to identify its artifact volume and secret key"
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
core_image=$(docker inspect --format '{{.Image}}' "$core_id")
core_database_url=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$core_id" | sed -n 's/^DATABASE_URL=//p')
[ -n "$core_database_url" ] || fail "Core container does not expose its configured DATABASE_URL"

stamp=$(date -u '+%Y%m%dT%H%M%SZ')
bundle="$output_root/intervalis-$stamp"
[ ! -e "$bundle" ] || fail "backup destination already exists: $bundle"
stage="$output_root/.intervalis-external-backup-$stamp-$$"
umask 077
mkdir -m 700 "$stage" || fail "could not create private staging directory"
services_stopped=false
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ "$services_stopped" = true ]; then
    [ "$core_was_running" != true ] || compose start core >/dev/null 2>&1 || echo "backup-external-postgres: WARNING: could not restart Core" >&2
    if [ "$runner_was_running" = true ]; then
      for runner_id in $runner_was_running_ids; do
        docker start "$runner_id" >/dev/null 2>&1 || echo "backup-external-postgres: WARNING: could not restart Runner $runner_id" >&2
      done
    fi
  fi
  if [ "$result" -ne 0 ]; then rm -rf "$stage"; fi
  exit "$result"
}
trap cleanup EXIT HUP INT TERM

# Convert the URL into a private libpq service file and password file. Tools
# receive only a service name in argv; the original URL is removed from the
# environment before invoking Docker or PostgreSQL client programs.
export DATABASE_URL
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
host = url.hostname
core_host = core_url.hostname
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
params = dict(parse_qsl(url.query, keep_blank_values=True, strict_parsing=True))
allowed = {
    "application_name", "channel_binding", "connect_timeout", "gssencmode",
    "keepalives", "keepalives_count", "keepalives_idle", "keepalives_interval",
    "load_balance_hosts", "options", "requirepeer", "sslcert", "sslcrl",
    "sslcrldir", "sslkey", "sslmode", "sslpassword", "sslrootcert",
    "target_session_attrs", "tcp_user_timeout",
}
if len(params) != len(parse_qsl(url.query, keep_blank_values=True, strict_parsing=True)) or set(params) - allowed:
    raise SystemExit("DATABASE_URL contains duplicate or unsupported query parameters")

def validate(value):
    if any(ch in value for ch in "\x00\r\n"):
        raise SystemExit("DATABASE_URL contains a control character")
    return value

def quote(value):
    return validate(value)

values = {"host": host, "port": str(port), "dbname": database, "user": user}
values.update(params)
with open(service_path, "x", encoding="utf-8") as service:
    service.write("[intervalis-backup]\n")
    for key, value in values.items():
        service.write(f"{key}={quote(value)}\n")
os.chmod(service_path, 0o600)
if url.password is not None:
    escaped_password = validate(password).replace("\\", "\\\\").replace(":", "\\:")
    escaped_host = validate(host).replace("\\", "\\\\").replace(":", "\\:")
    with open(pass_path, "x", encoding="utf-8") as pgpass:
        pgpass.write(f"{escaped_host}:{port}:{database}:{user}:{escaped_password}\n")
    os.chmod(pass_path, 0o600)
PY
unset DATABASE_URL
unset INTERVALIS_CORE_DATABASE_URL
unset PGPASSWORD PGHOST PGHOSTADDR PGPORT PGDATABASE PGUSER PGOPTIONS PGSSLMODE PGSSLROOTCERT PGSSLCERT PGSSLKEY PGSSLCRL PGSSLCRLDIR PGCHANNELBINDING PGTARGETSESSIONATTRS PGCONNECT_TIMEOUT 2>/dev/null || true
export PGSERVICEFILE="$stage/pg_service.conf"
if [ -f "$stage/pgpass" ]; then export PGPASSFILE="$stage/pgpass"; else unset PGPASSFILE 2>/dev/null || true; fi
export PGSERVICE=intervalis-backup

server_version_num=$(psql -X -At -c 'SHOW server_version_num' 2>/dev/null) || fail "could not connect to external PostgreSQL or inspect its version"
case "$server_version_num" in ''|*[!0-9]*) fail "external PostgreSQL returned an invalid server version" ;; esac
server_major=$((server_version_num / 10000))
dump_version=$(pg_dump --version | sed -n 's/.*) \([0-9][0-9]*\)\(\.[0-9][0-9]*\)\{0,1\}.*/\1/p')
case "$dump_version" in ''|*[!0-9]*) fail "could not determine pg_dump version" ;; esac
[ "$dump_version" -ge "$server_major" ] || fail "pg_dump major version must be at least the PostgreSQL server major version"

active_before=$(psql -X -At -c "SELECT count(*) FROM execution_attempts WHERE state IN ('running','cancel_requested')" 2>/dev/null) || fail "could not verify active attempts in external PostgreSQL"
case "$active_before" in ''|*[!0-9]*) fail "could not verify active attempt state" ;; esac
[ "$active_before" -eq 0 ] || fail "active attempts exist; wait for them to reach terminal states before backup"

services_stopped=true
compose stop runner core >/dev/null

active_after=$(psql -X -At -c "SELECT count(*) FROM execution_attempts WHERE state IN ('running','cancel_requested')" 2>/dev/null) || fail "could not verify active attempts after stopping services"
case "$active_after" in ''|*[!0-9]*) fail "could not verify active attempt state after stopping services" ;; esac
[ "$active_after" -eq 0 ] || fail "an attempt became active during shutdown; backup aborted"

pg_dump --format=custom --no-owner --file="$stage/database.dump" || fail "pg_dump failed"
[ -s "$stage/database.dump" ] || fail "PostgreSQL produced an empty dump"
chmod 600 "$stage/database.dump"

docker run --rm --network none --entrypoint tar \
  --mount "type=volume,source=$artifact_volume,target=/data,readonly" \
  --mount "type=bind,source=$stage,target=/backup" \
  "$core_image" -czf /backup/artifacts.tar.gz -C /data .
chmod 600 "$stage/artifacts.tar.gz"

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

database_version=$(psql -X -At -c "SELECT coalesce(max(version), 'none') FROM intervalis_schema_migrations" 2>/dev/null) || fail "could not read the Intervalis schema migration version"
rm -f "$stage/pg_service.conf" "$stage/pgpass"
unset PGSERVICEFILE PGPASSFILE PGSERVICE
cat > "$stage/manifest.txt" <<EOF
format=intervalis-compose-backup-v2
created_at_utc=$stamp
database=external-postgresql
database_server_version=$server_version_num
schema_migration=$database_version
artifact_volume=$artifact_volume
contains_core_secret_key=$(if [ -s "$stage/core-secret-key" ]; then echo yes; else echo no; fi)
core_secret_key_id=$core_secret_key_id
EOF
chmod 600 "$stage/manifest.txt"
(cd "$stage" && sha256sum database.dump artifacts.tar.gz core-secret-key core-secret-key-id manifest.txt > SHA256SUMS)
chmod 600 "$stage/SHA256SUMS"
mv "$stage" "$bundle"
echo "Created private external-PostgreSQL backup bundle: $bundle"
echo "The bundle contains the Core secret key in plaintext; move it to encrypted, access-controlled storage."
