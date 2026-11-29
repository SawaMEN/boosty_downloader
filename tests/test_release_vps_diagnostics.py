import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "tools"))
import vps_diagnostics as diag


class VPSDiagnosticsTests(unittest.TestCase):
    def test_port_parser_does_not_evaluate_config(self):
        self.assertEqual(diag.parse_port('BD_SECRET_KEY="private"\nBD_PORT="8443"\n'), 8443)
        for value in ("", "BD_PORT=0", "BD_PORT=65536", "BD_PORT=$(id)", "BD_PORT=443\nBD_PORT=444"):
            with self.subTest(value=value), self.assertRaises(ValueError):
                diag.parse_port(value)

    def test_read_only_report_excludes_secrets_and_never_attests(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            etc, data = root / "etc", root / "data"
            etc.mkdir()
            data.mkdir()
            (etc / "mode").write_text("native\n")
            (etc / "installed-release").write_text("dev-" + "a" * 40)
            (etc / "environment").write_text('BD_PORT="8443"\nBD_SECRET_KEY="PRIVATE_KEY"\nBD_ADMIN_PASSWORD="PRIVATE_PASSWORD"\n')
            accounts = data / "accounts.json"
            accounts.write_text('{"secret":"PRIVATE_ACCOUNT"}')
            accounts.chmod(0o600)
            binary = root / "server"
            binary.write_bytes(b"fixture")
            binary.chmod(0o700)
            with patch.object(diag, "run", return_value=subprocess.CompletedProcess([], 0, b"PUBLIC", b"")), \
                 patch.object(diag, "probe", return_value={"loopback_health": True, "anonymous_jobs_denied": True}):
                report = diag.inspect_host(etc, data, binary)
                self.assertEqual(report["status"], "ok")
                self.assertFalse(report["real_acceptance_confirmed"])
                self.assertEqual(len(report["manual_checks_remaining"]), 9)
                self.assertNotIn("PRIVATE_", json.dumps(report))
                self.assertEqual(report["observations"]["native_binary_sha256"], diag.sha_file(binary))
                (etc / "native-update-pending").mkdir()
                self.assertEqual(diag.inspect_host(etc, data, binary)["status"], "attention")
                self.assertEqual(accounts.read_text(), '{"secret":"PRIVATE_ACCOUNT"}')

    def test_small_text_rejects_symlink_and_oversized_input(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "file"
            path.write_text("abc")
            with self.assertRaises(ValueError):
                diag.small_text(path, 2)
            link = path.with_name("link")
            link.symlink_to(path)
            with self.assertRaises(OSError):
                diag.small_text(link)

    def test_missing_installation_reports_attention(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with patch.object(diag, "run", return_value=None):
                report = diag.inspect_host(root / "etc", root / "data", root / "binary")
            self.assertEqual(report["status"], "attention")
            self.assertFalse(report["checks"]["installation_mode"])
            self.assertFalse(report["checks"]["loopback_health"])

    def test_redirects_refused(self):
        self.assertIsNone(diag.NoRedirect().redirect_request(None, None, 302, "", {}, "https://external.invalid"))


if __name__ == "__main__":
    unittest.main()
