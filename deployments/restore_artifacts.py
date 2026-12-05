#!/usr/bin/env python3
"""Validate or safely stage a bounded Intervalis artifact archive."""

from __future__ import annotations

import argparse
import os
import re
import shutil
import stat
import sys
import tarfile
from pathlib import Path

MAX_FILE_BYTES = 16 * 1024 * 1024
DEFAULT_MAX_FILES = 20_000
DEFAULT_MAX_BYTES = 1024 * 1024 * 1024
HARD_MAX_FILES = 250_000
HARD_MAX_BYTES = 1024 * 1024 * 1024 * 1024
ARTIFACT_NAME = re.compile(
    r"^\./[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"
)


class ArchiveError(ValueError):
    pass


class BoundedTarInfo(tarfile.TarInfo):
    """Reject extension headers before tarfile buffers their declared payload."""

    def _proc_member(self, archive: tarfile.TarFile) -> tarfile.TarInfo:
        if self.type in {
            tarfile.GNUTYPE_LONGNAME,
            tarfile.GNUTYPE_LONGLINK,
            tarfile.GNUTYPE_SPARSE,
            tarfile.XHDTYPE,
            tarfile.XGLTYPE,
            tarfile.SOLARIS_XHDTYPE,
        }:
            raise ArchiveError("artifact archive extension headers are unsupported")
        return super()._proc_member(archive)


def positive_limit(value: str, label: str, hard_max: int) -> int:
    if not value or not value.isascii() or not value.isdecimal() or len(value) > len(str(hard_max)):
        raise ArchiveError(f"{label} must be a positive decimal integer")
    result = int(value)
    if result < 1 or result > hard_max:
        raise ArchiveError(f"{label} must be between 1 and {hard_max}")
    return result


def process_archive(
    archive_path: str | Path,
    output_path: str | Path | None,
    max_files: int,
    max_bytes: int,
) -> tuple[int, int]:
    archive_file = Path(archive_path)
    output: Path | None = None
    output_created = False
    if output_path is not None:
        output = Path(output_path)

    seen: set[str] = set()
    root_seen = False
    file_count = 0
    declared_bytes = 0
    actual_bytes = 0
    try:
        archive_stat = archive_file.lstat()
        if not stat.S_ISREG(archive_stat.st_mode) or archive_stat.st_nlink != 1:
            raise ArchiveError("artifact archive must be a singly linked regular file")
        if output is not None:
            output.mkdir(mode=0o700, parents=False, exist_ok=False)
            output_created = True

        with tarfile.open(archive_file, mode="r|gz", tarinfo=BoundedTarInfo) as archive:
            for member in archive:
                if member.name in (".", "./") and member.isdir() and not root_seen:
                    root_seen = True
                    continue
                if (
                    not ARTIFACT_NAME.fullmatch(member.name)
                    or not member.isfile()
                    or getattr(member, "issparse", lambda: False)()
                    or member.size < 1
                    or member.size > MAX_FILE_BYTES
                    or member.name in seen
                ):
                    raise ArchiveError("artifact archive contains an unsupported path or entry")

                file_count += 1
                declared_bytes += member.size
                if file_count > max_files:
                    raise ArchiveError("artifact archive exceeds the configured file-count limit")
                if declared_bytes > max_bytes:
                    raise ArchiveError("artifact archive exceeds the configured expanded-size limit")
                seen.add(member.name)

                source = archive.extractfile(member)
                if source is None:
                    raise ArchiveError("artifact archive contains an unreadable file")
                destination = None
                if output is not None:
                    destination = (output / member.name[2:]).open("xb")
                file_bytes = 0
                try:
                    while True:
                        block = source.read(64 * 1024)
                        if not block:
                            break
                        file_bytes += len(block)
                        actual_bytes += len(block)
                        if file_bytes > member.size or actual_bytes > max_bytes:
                            raise ArchiveError("artifact archive exceeds its declared or configured byte limit")
                        if destination is not None:
                            destination.write(block)
                finally:
                    source.close()
                    if destination is not None:
                        destination.close()
                if file_bytes != member.size:
                    raise ArchiveError("artifact archive file size does not match its header")
                if destination is not None:
                    os.chmod(output / member.name[2:], 0o600)
        return file_count, actual_bytes
    except Exception as error:
        if output is not None and output_created:
            shutil.rmtree(output, ignore_errors=True)
        if isinstance(error, ArchiveError):
            raise
        raise ArchiveError(f"artifact archive could not be read: {error}") from error


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("validate", "extract"))
    parser.add_argument("archive")
    parser.add_argument("output", nargs="?")
    parser.add_argument(
        "--max-files",
        default=os.environ.get("INTERVALIS_RESTORE_MAX_ARTIFACT_FILES", str(DEFAULT_MAX_FILES)),
    )
    parser.add_argument(
        "--max-bytes",
        default=os.environ.get("INTERVALIS_RESTORE_MAX_ARTIFACT_BYTES", str(DEFAULT_MAX_BYTES)),
    )
    args = parser.parse_args(argv)
    if (args.mode == "extract") != (args.output is not None):
        parser.error("extract requires an output directory; validate does not accept one")
    try:
        max_files = positive_limit(args.max_files, "maximum artifact file count", HARD_MAX_FILES)
        max_bytes = positive_limit(args.max_bytes, "maximum expanded artifact bytes", HARD_MAX_BYTES)
        count, total = process_archive(
            args.archive,
            args.output if args.mode == "extract" else None,
            max_files,
            max_bytes,
        )
    except ArchiveError as error:
        print(f"restore-artifacts: {error}", file=sys.stderr)
        return 1
    print(
        f"Artifact archive accepted: {count} files, {total} bytes "
        f"(limits: {max_files} files, {max_bytes} bytes)."
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
