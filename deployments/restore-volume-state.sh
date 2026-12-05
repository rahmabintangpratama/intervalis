#!/bin/sh
# Durable marker and exact-hash cleanup for empty-target artifact restores.
set -eu

fail() { echo "restore-volume-state: $*" >&2; exit 1; }
[ "$#" -ge 4 ] || fail "usage: $0 IMAGE VOLUME OPERATION FINGERPRINT [STAGED_FILES]"
image=$1 volume=$2 operation=$3 fingerprint=$4 staged=${5:-}
command -v docker >/dev/null 2>&1 || fail "docker is required"
case "$fingerprint" in *[!0-9a-f]*|'') fail "invalid bundle fingerprint" ;; esac
[ "${#fingerprint}" -eq 64 ] || fail "invalid bundle fingerprint"

case "$operation" in
  begin)
    docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
      --mount "type=volume,source=$volume,target=/data" "$image" -eu -c '
        [ -z "$(find /data -mindepth 1 -print -quit)" ] || exit 20
        mkdir /data/.intervalis-restore-state || exit 21
        printf "%s\n" "$1" > /data/.intervalis-restore-state/fingerprint
        chmod 0700 /data/.intervalis-restore-state
        chmod 0600 /data/.intervalis-restore-state/fingerprint
      ' sh "$fingerprint" || fail "artifact volume is not empty or another restore already claimed it"
    ;;
  rollback|recover-empty)
    [ -n "$staged" ] && [ -d "$staged" ] || fail "staged files are required"
    docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
      --mount "type=volume,source=$volume,target=/data" \
      --mount "type=bind,source=$staged,target=/source,readonly" "$image" -eu -c '
        marker=/data/.intervalis-restore-state
        [ -d "$marker" ] && [ ! -L "$marker" ] && [ -f "$marker/fingerprint" ] && [ ! -L "$marker/fingerprint" ] || exit 30
        [ "$(find "$marker" -mindepth 1 -maxdepth 1 -print | wc -l)" -eq 1 ] || exit 30
        [ "$(cat "$marker/fingerprint")" = "$1" ] || exit 30
        for target in /data/* /data/.[!.]* /data/..?*; do
          [ -e "$target" ] || continue
          [ "$target" = "$marker" ] && continue
          [ -f "$target" ] && [ ! -L "$target" ] || exit 31
          name=${target##*/}
          source="/source/$name"
          [ -f "$source" ] || exit 31
          source_hash=$(sha256sum "$source"); source_hash=${source_hash%% *}
          target_hash=$(sha256sum "$target"); target_hash=${target_hash%% *}
          [ "$source_hash" = "$target_hash" ] || exit 32
        done
        for target in /data/* /data/.[!.]* /data/..?*; do
          [ -e "$target" ] || continue
          [ "$target" = "$marker" ] && continue
          rm -f "$target"
        done
        for entry in /data/* /data/.[!.]* /data/..?*; do
          [ -e "$entry" ] || continue
          [ "$entry" = "$marker" ] || exit 33
        done
        rm -rf "$marker"
      ' sh "$fingerprint" || fail "volume contains unexpected or mismatched data; preserve it and discard this target"
    ;;
  finalize)
    docker run --rm --network none --cpus=0.25 --memory=128m --pids-limit=32 --user 0:0 --entrypoint sh \
      --mount "type=volume,source=$volume,target=/data" "$image" -eu -c '
        marker=/data/.intervalis-restore-state
        [ -d "$marker" ] && [ ! -L "$marker" ] && [ -f "$marker/fingerprint" ] && [ ! -L "$marker/fingerprint" ] || exit 30
        [ "$(find "$marker" -mindepth 1 -maxdepth 1 -print | wc -l)" -eq 1 ] || exit 30
        [ "$(cat "$marker/fingerprint")" = "$1" ] || exit 30
        rm -rf "$marker"
      ' sh "$fingerprint" || fail "could not finalize matching restore marker"
    ;;
  *) fail "unsupported operation: $operation" ;;
esac
