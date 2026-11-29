import hashlib
from pathlib import Path
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tools"))
from verify_release_assets import BINARIES, CHECKSUMS, compare, prepare


class ReleaseAssetsTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.folder = Path(self.temp.name) / "dist"
        self.folder.mkdir()
        for name, check in zip(BINARIES, CHECKSUMS):
            body = name.encode()
            (self.folder / name).write_bytes(body)
            (self.folder / check).write_text(
                f"{hashlib.sha256(body).hexdigest()}  {name}\n", encoding="ascii")

    def test_verified_assets_and_aliases(self):
        prepare(self.folder, "a" * 40)
        self.assertEqual({p.name for p in self.folder.iterdir()}, set(BINARIES) | {"SHA256SUMS"})
        raw = (self.folder / "SHA256SUMS").read_text()
        self.assertTrue(raw.startswith("# commit " + "a" * 40 + "\n"))
        for name in BINARIES:
            digest = hashlib.sha256(name.encode()).hexdigest()
            self.assertIn(f"{digest}  {name}\n", raw)
            self.assertIn(f"{digest}  {name.replace('boosty-downloader-', 'boosty-dbcheck-', 1)}\n", raw)
        remote = self.folder.parent / "remote"
        shutil.copytree(self.folder, remote)
        compare(self.folder, remote)
        (remote / BINARIES[0]).write_bytes(b"corrupt")
        with self.assertRaises(ValueError):
            compare(self.folder, remote)

    def test_reject_unexpected_asset(self):
        (self.folder / "extra").write_bytes(b"x")
        with self.assertRaises(ValueError):
            prepare(self.folder, "a" * 40)

    def test_reject_wrong_checksum_filename(self):
        name, check = BINARIES[0], CHECKSUMS[0]
        (self.folder / check).write_text(
            f"{hashlib.sha256(name.encode()).hexdigest()}  {BINARIES[1]}\n")
        with self.assertRaises(ValueError):
            prepare(self.folder, "a" * 40)

    def test_reject_modified_binary(self):
        (self.folder / BINARIES[0]).write_bytes(b"wrong")
        with self.assertRaises(ValueError):
            prepare(self.folder, "a" * 40)

    def test_reject_symlink(self):
        file = self.folder / BINARIES[0]
        target = self.folder.parent / "outside"
        file.rename(target)
        file.symlink_to(target)
        with self.assertRaises(ValueError):
            prepare(self.folder, "a" * 40)

    def test_reject_missing_asset(self):
        (self.folder / CHECKSUMS[0]).unlink()
        with self.assertRaises(ValueError):
            prepare(self.folder, "a" * 40)

    def test_reject_extra_checksum_record(self):
        file = self.folder / CHECKSUMS[0]
        file.write_bytes(file.read_bytes() * 2)
        with self.assertRaises(ValueError):
            prepare(self.folder, "a" * 40)

    def test_reject_unexpected_remote_asset(self):
        prepare(self.folder, "a" * 40)
        remote = self.folder.parent / "remote"
        shutil.copytree(self.folder, remote)
        (remote / "extra").write_bytes(b"unexpected")
        with self.assertRaises(ValueError):
            compare(self.folder, remote)


if __name__ == "__main__":
    unittest.main()
