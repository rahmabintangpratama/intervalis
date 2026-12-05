#!/usr/bin/env python3
"""Hold a host advisory lock for one artifact volume while a restore runs."""
import fcntl
import hashlib
import os
import subprocess
import sys
import tempfile


def main() -> int:
    if len(sys.argv) < 3:
        print("usage: restore-volume-lock.py VOLUME COMMAND [ARG ...]", file=sys.stderr)
        return 2
    volume = sys.argv[1]
    digest = hashlib.sha256(volume.encode("utf-8")).hexdigest()
    lock_dir = os.environ.get("TMPDIR") or tempfile.gettempdir()
    flags = os.O_CREAT | os.O_RDWR
    if hasattr(os, "O_NOFOLLOW"):
        flags |= os.O_NOFOLLOW
    fd = os.open(os.path.join(lock_dir, f"intervalis-restore-{digest}.lock"), flags, 0o600)
    try:
        os.fchmod(fd, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        return subprocess.run(sys.argv[2:], check=False).returncode
    finally:
        os.close(fd)


if __name__ == "__main__":
    raise SystemExit(main())
