#!/bin/sh
set -eu

fail() { echo "test-restore-empty-guard: $*" >&2; exit 1; }
command -v docker >/dev/null 2>&1 || fail "docker is required"

script_dir=$(CDPATH= cd "$(dirname "$0")" && pwd -P)
container=
password="synthetic-restore-guard-$$"
created=false
cleanup() { [ "$created" = true ] && docker rm -f "$container" >/dev/null 2>&1 || true; }
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

run_guard_checks() {
  image=$1
  tag=${image#postgres:}
  container="intervalis-restore-empty-guard-$tag-$$"
  docker run -d --name "$container" --network none --cpus=0.50 --memory=256m \
    -e POSTGRES_USER=intervalis_test -e "POSTGRES_PASSWORD=$password" \
    -e POSTGRES_DB=restore_guard "$image" >/dev/null || fail "could not start disposable PostgreSQL $tag"
  created=true

  ready=false
  attempt=0
  while [ "$attempt" -lt 60 ]; do
    if docker exec "$container" sh -c 'psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc "SELECT 1"' >/dev/null 2>&1; then
      ready=true
      break
    fi
    sleep 1
    attempt=$((attempt + 1))
  done
  [ "$ready" = true ] || fail "disposable PostgreSQL $tag did not become ready"

  count_objects() {
    docker exec -i "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard -At \
      < "$script_dir/restore-empty-target.sql"
  }

  assert_nonempty() {
    count=$(count_objects) || fail "could not inspect disposable database $tag"
    case "$count" in ''|*[!0-9]*) fail "database guard returned an invalid count" ;; esac
    [ "$count" -gt 0 ] || fail "$1 was not detected on PostgreSQL $tag"
  }

  count=$(count_objects) || fail "could not inspect fresh disposable database $tag"
  [ "$count" = 0 ] || fail "fresh PostgreSQL $tag database was rejected as nonempty (count=$count)"

  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c 'CREATE SCHEMA restore_guard_probe' >/dev/null
  assert_nonempty "a user schema"
  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c 'DROP SCHEMA restore_guard_probe' >/dev/null

  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c 'CREATE FUNCTION public.restore_guard_probe() RETURNS integer LANGUAGE sql IMMUTABLE AS $$ SELECT 1 $$' >/dev/null
  assert_nonempty "a function in public"
  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c 'DROP FUNCTION public.restore_guard_probe()' >/dev/null

  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c "CREATE TYPE public.restore_guard_probe AS ENUM ('synthetic')" >/dev/null
  assert_nonempty "a type in public"
  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c 'DROP TYPE public.restore_guard_probe' >/dev/null

  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c 'CREATE EXTENSION pgcrypto' >/dev/null
  assert_nonempty "an installed extension"
  docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U intervalis_test -d restore_guard \
    -c 'DROP EXTENSION pgcrypto' >/dev/null

  count=$(count_objects) || fail "could not inspect reset disposable database $tag"
  [ "$count" = 0 ] || fail "PostgreSQL $tag remained nonempty after removing probes (count=$count)"
  docker rm -f "$container" >/dev/null
  created=false
}

run_guard_checks postgres:10-alpine
run_guard_checks postgres:17-alpine
echo "Restore empty-target guard passed on PostgreSQL 10 and 17: fresh database accepted; schema, function, type, and extension rejected."
