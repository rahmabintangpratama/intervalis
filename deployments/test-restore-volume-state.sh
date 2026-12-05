#!/bin/sh
set -eu

fail() { echo "test-restore-volume-state: $*" >&2; exit 1; }
script_dir=$(CDPATH= cd "$(dirname "$0")" && pwd -P)
image=${1:-alpine:3.21}
command -v docker >/dev/null 2>&1 || fail "docker is required"
command -v python3 >/dev/null 2>&1 || fail "python3 is required"
docker image inspect "$image" >/dev/null 2>&1 || fail "test image is not present locally: $image"

token=$(python3 -c 'import secrets; print(secrets.token_hex(12))') || fail "could not create a unique test token"
volume="intervalis-restore-state-test-$token"
label_value="intervalis-restore-volume-state:$token"
volume_label='io.intervalis.test-run'
stage=$(mktemp -d "${TMPDIR:-/tmp}/intervalis-restore-volume-state.XXXXXX") || fail "could not create a private staging directory"
umask 077
chmod 700 "$stage"
volume_created=false
cleanup() {
  result=$?
  trap - EXIT HUP INT TERM
  if [ "$volume_created" = true ]; then
    current_label=$(docker volume inspect --format "{{index .Labels \"$volume_label\"}}" "$volume" 2>/dev/null || true)
    if [ "$current_label" = "$label_value" ]; then
      docker volume rm "$volume" >/dev/null 2>&1 || echo "test-restore-volume-state: could not remove test volume $volume" >&2
    else
      echo "test-restore-volume-state: label changed; preserving volume $volume" >&2
    fi
  fi
  rm -rf "$stage"
  exit "$result"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM

fingerprint=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
wrong_fingerprint=abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789
mkdir "$stage/files"
printf 'synthetic artifact\n' > "$stage/files/attempt.bin"

docker volume create --label "$volume_label=$label_value" "$volume" >/dev/null || fail "could not create disposable volume"
created_label=$(docker volume inspect --format "{{index .Labels \"$volume_label\"}}" "$volume" 2>/dev/null || true)
[ "$created_label" = "$label_value" ] || fail "generated volume name already belongs to another test run"
volume_created=true
"$script_dir/restore-volume-state.sh" "$image" "$volume" begin "$fingerprint"
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data" \
  --mount "type=bind,source=$stage/files,target=/source,readonly" \
  "$image" -eu -c 'cp /source/attempt.bin /data/attempt.bin; printf unexpected > /data/unexpected'

if "$script_dir/restore-volume-state.sh" "$image" "$volume" recover-empty "$fingerprint" "$stage/files" >/dev/null 2>&1; then
  fail "recovery accepted an unexpected volume file"
fi
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data,readonly" \
  "$image" -eu -c '[ -f /data/attempt.bin ] && [ -f /data/unexpected ]' \
  || fail "rejected recovery changed volume contents"

docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data" \
  "$image" -eu -c 'rm -f /data/unexpected'
if "$script_dir/restore-volume-state.sh" "$image" "$volume" recover-empty "$wrong_fingerprint" "$stage/files" >/dev/null 2>&1; then
  fail "recovery accepted a different bundle fingerprint"
fi
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data,readonly" \
  "$image" -eu -c '[ -f /data/attempt.bin ] && [ -f /data/.intervalis-restore-state/fingerprint ]' \
  || fail "wrong-bundle recovery changed volume contents"

"$script_dir/restore-volume-state.sh" "$image" "$volume" recover-empty "$fingerprint" "$stage/files"
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data,readonly" \
  "$image" -eu -c '[ -z "$(find /data -mindepth 1 -print -quit)" ]' \
  || fail "matching recovery did not empty the target volume"

"$script_dir/restore-volume-state.sh" "$image" "$volume" begin "$fingerprint"
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data" \
  --mount "type=bind,source=$stage/files,target=/source,readonly" \
  "$image" -eu -c 'cp /source/attempt.bin /data/attempt.bin'
"$script_dir/restore-volume-state.sh" "$image" "$volume" finalize "$fingerprint"
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data,readonly" \
  "$image" -eu -c '[ -f /data/attempt.bin ] && [ ! -e /data/.intervalis-restore-state ]' \
  || fail "successful finalization did not preserve files and remove the marker"

docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data" \
  "$image" -eu -c 'rm -f /data/attempt.bin'
"$script_dir/restore-volume-state.sh" "$image" "$volume" begin "$fingerprint"
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data" \
  "$image" -eu -c 'printf unexpected > /data/.intervalis-restore-state/extra'
if "$script_dir/restore-volume-state.sh" "$image" "$volume" finalize "$fingerprint" >/dev/null 2>&1; then
  fail "finalization accepted unexpected marker contents"
fi
docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
  --mount "type=volume,source=$volume,target=/data,readonly" \
  "$image" -eu -c '[ ! -e /data/attempt.bin ] && [ -f /data/.intervalis-restore-state/extra ] && [ -f /data/.intervalis-restore-state/fingerprint ]' \
  || fail "rejected finalization changed volume contents"

python3 - "$script_dir/restore-volume-lock.py" <<'PY'
import os
import shutil
import subprocess
import sys
import tempfile
import time

lock_script = sys.argv[1]
scratch = tempfile.mkdtemp(prefix="intervalis-restore-lock-test-")
env = os.environ.copy()
env["TMPDIR"] = scratch
output = os.path.join(scratch, "order")
try:
    first = subprocess.Popen([
        sys.executable, lock_script, "test-volume", "sh", "-c",
        'sleep 0.5; printf "first\\n" >> "$1"', "sh", output,
    ], env=env)
    time.sleep(0.15)
    second = subprocess.Popen([
        sys.executable, lock_script, "test-volume", "sh", "-c",
        'printf "second\\n" >> "$1"', "sh", output,
    ], env=env)
    if first.wait(timeout=10) != 0 or second.wait(timeout=10) != 0:
        raise SystemExit("host restore lock subprocess failed")
    with open(output, encoding="utf-8") as result:
        order = result.read().splitlines()
    if order != ["first", "second"]:
        raise SystemExit(f"restore lock did not serialize operations: {order!r}")
finally:
    shutil.rmtree(scratch)
PY

echo "Restore volume-state checks passed using $image; disposable volume removed on exit."
