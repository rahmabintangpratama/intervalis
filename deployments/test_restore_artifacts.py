import importlib.util
import gzip
import io
import tarfile
import tempfile
import unittest
from pathlib import Path


HELPER_PATH = Path(__file__).with_name("restore_artifacts.py")
SPEC = importlib.util.spec_from_file_location("intervalis_restore_artifacts", HELPER_PATH)
assert SPEC is not None and SPEC.loader is not None
restore_artifacts = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(restore_artifacts)


class RestoreArtifactsTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.root = Path(self.temporary.name)
        self.archive_path = self.root / "artifacts.tar.gz"

    def tearDown(self):
        self.temporary.cleanup()

    def write_archive(self, entries):
        with tarfile.open(self.archive_path, "w:gz") as archive:
            root = tarfile.TarInfo("./")
            root.type = tarfile.DIRTYPE
            archive.addfile(root)
            for name, kind, data in entries:
                member = tarfile.TarInfo(name)
                member.type = kind
                if kind == tarfile.REGTYPE:
                    member.size = len(data)
                    archive.addfile(member, io.BytesIO(data))
                else:
                    member.linkname = data.decode() if data else ""
                    archive.addfile(member)

    def test_valid_uuid_file_validates_and_extracts_with_private_mode(self):
        data = b"synthetic artifact"
        self.write_archive(
            [("./123e4567-e89b-12d3-a456-426614174000", tarfile.REGTYPE, data)]
        )
        self.assertEqual(
            restore_artifacts.process_archive(self.archive_path, None, 10, 1024),
            (1, len(data)),
        )
        output = self.root / "staged"
        self.assertEqual(
            restore_artifacts.process_archive(self.archive_path, output, 10, 1024),
            (1, len(data)),
        )
        staged = output / "123e4567-e89b-12d3-a456-426614174000"
        self.assertEqual(staged.read_bytes(), data)
        self.assertEqual(staged.stat().st_mode & 0o777, 0o600)
        self.assertEqual(output.stat().st_mode & 0o777, 0o700)

    def test_file_count_limit_is_enforced_before_staging_completes(self):
        self.write_archive(
            [
                ("./123e4567-e89b-12d3-a456-426614174000", tarfile.REGTYPE, b"one"),
                ("./123e4567-e89b-12d3-a456-426614174001", tarfile.REGTYPE, b"two"),
            ]
        )
        output = self.root / "staged"
        with self.assertRaisesRegex(restore_artifacts.ArchiveError, "file-count limit"):
            restore_artifacts.process_archive(self.archive_path, output, 1, 1024)
        self.assertFalse(output.exists())

    def test_total_expanded_size_limit_is_enforced_and_staging_removed(self):
        self.write_archive(
            [
                ("./123e4567-e89b-12d3-a456-426614174000", tarfile.REGTYPE, b"123"),
                ("./123e4567-e89b-12d3-a456-426614174001", tarfile.REGTYPE, b"456"),
            ]
        )
        output = self.root / "staged"
        with self.assertRaisesRegex(restore_artifacts.ArchiveError, "expanded-size limit"):
            restore_artifacts.process_archive(self.archive_path, output, 10, 5)
        self.assertFalse(output.exists())

    def test_rejects_traversal_symlinks_duplicates_and_non_uuid_names(self):
        cases = [
            [("./../escape", tarfile.REGTYPE, b"x")],
            [("./123e4567-e89b-12d3-a456-426614174000", tarfile.SYMTYPE, b"../../escape")],
            [
                ("./123e4567-e89b-12d3-a456-426614174000", tarfile.REGTYPE, b"one"),
                ("./123e4567-e89b-12d3-a456-426614174000", tarfile.REGTYPE, b"two"),
            ],
            [("./not-a-uuid", tarfile.REGTYPE, b"x")],
        ]
        for entries in cases:
            with self.subTest(entries=entries):
                self.write_archive(entries)
                with self.assertRaises(restore_artifacts.ArchiveError):
                    restore_artifacts.process_archive(self.archive_path, None, 10, 1024)

    def test_rejects_invalid_limits(self):
        for value in ("", "0", "-1", "1.5", str(restore_artifacts.HARD_MAX_FILES + 1)):
            with self.subTest(value=value), self.assertRaises(restore_artifacts.ArchiveError):
                restore_artifacts.positive_limit(value, "file limit", restore_artifacts.HARD_MAX_FILES)

    def test_rejects_large_pax_header_before_reading_its_declared_payload(self):
        extension = tarfile.TarInfo("PaxHeader")
        extension.type = tarfile.XHDTYPE
        extension.size = 512 * 1024 * 1024
        self.archive_path.write_bytes(gzip.compress(extension.tobuf() + bytes(1024)))
        output = self.root / "staged"
        with self.assertRaisesRegex(restore_artifacts.ArchiveError, "extension headers"):
            restore_artifacts.process_archive(self.archive_path, output, 10, 1024)
        self.assertFalse(output.exists())

    def test_missing_archive_returns_controlled_error(self):
        with self.assertRaisesRegex(restore_artifacts.ArchiveError, "could not be read"):
            restore_artifacts.process_archive(self.root / "missing.tar.gz", None, 10, 1024)


if __name__ == "__main__":
    unittest.main()
