#!/bin/sh
set -eu

fail() { echo "upgrade-compose: $*" >&2; exit 1; }

[ "$#" -eq 1 ] || { echo "Usage: $0 EXISTING_BACKUP_DIRECTORY" >&2; exit 2; }
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v curl >/dev/null 2>&1 || fail "curl is required for the local Core health check"
[ -d "$1" ] || fail "backup output directory must already exist"

compose() { docker compose "$@"; }
core_id=$(compose ps -q core 2>/dev/null || true)
runner_id=$(compose ps -q runner 2>/dev/null || true)
postgres_id=$(compose ps -q postgres 2>/dev/null || true)
[ -n "$core_id" ] || fail "Core must exist in the current Compose project"
[ -n "$runner_id" ] || fail "Runner must exist in the current Compose project"
[ -n "$postgres_id" ] || fail "this upgrade helper requires the bundled PostgreSQL service"
[ "$(docker inspect --format '{{.State.Running}}' "$core_id")" = true ] || fail "Core must be running"
[ "$(docker inspect --format '{{.State.Running}}' "$runner_id")" = true ] || fail "Runner must be running"
[ "$(docker inspect --format '{{.State.Running}}' "$postgres_id")" = true ] || fail "PostgreSQL must be running"

# Build before maintenance so compilation failures leave the running release alone.
compose build core runner
"$(dirname "$0")/backup-compose.sh" "$1"

# The consistent backup restarts the previous containers. Stop task claims before
# Core starts the new build and applies its forward-only schema migrations.
maintenance=false
on_exit() {
  result=$?
  trap - EXIT
  if [ "$result" -ne 0 ] && [ "$maintenance" = true ]; then
    compose stop runner core >/dev/null 2>&1 || true
    echo "upgrade-compose: Core and Runner were stopped after the failed upgrade step" >&2
  fi
  exit "$result"
}
trap on_exit EXIT
maintenance=true
compose stop runner core >/dev/null
compose up -d --no-deps --force-recreate core

address=$(compose port core 8080 2>/dev/null | head -n 1)
[ -n "$address" ] || fail "Core has no published health-check port"
core_env=$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$(compose ps -q core)")
scheme=http
tls_cert=$(printf '%s\n' "$core_env" | sed -n 's/^CORE_TLS_CERT_FILE=//p')
if [ -n "$tls_cert" ]; then scheme=https; fi
healthy=false
attempt=0
while [ "$attempt" -lt 60 ]; do
  if curl -kfsS --connect-timeout 2 --max-time 3 "$scheme://$address/healthz" >/dev/null 2>&1; then
    healthy=true
    break
  fi
  attempt=$((attempt + 1))
  sleep 2
done
if [ "$healthy" != true ]; then
  compose stop runner core >/dev/null 2>&1 || true
  fail "Core did not become healthy; both application services remain stopped. Preserve the backup and inspect Core logs before recovery."
fi

compose up -d --no-deps --force-recreate runner
runner_id=$(compose ps -q runner 2>/dev/null || true)
if [ -z "$runner_id" ] || [ "$(docker inspect --format '{{.State.Running}}' "$runner_id")" != true ]; then
  compose stop runner core >/dev/null 2>&1 || true
  fail "upgraded Runner did not stay running; both application services remain stopped"
fi
maintenance=false
trap - EXIT
echo "Compose Core and Runner were upgraded. The Core health endpoint passed and the new Runner was started."
echo "Schema migrations are forward-only. Do not run an older Core against this database; test recovery from the backup in a separate empty target."
