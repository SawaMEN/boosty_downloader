"""Exercise the host updater on a disposable tree with local release fixtures."""

import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class UpdaterRollbackTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix="boosty-updater-")
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.etc = self.root / "etc"
        self.data = self.root / "data"
        self.tools = self.root / "tools"
        self.release = self.root / "release"
        self.systemd = self.root / "systemd"
        for directory in (self.etc, self.data, self.tools, self.release, self.systemd):
            directory.mkdir()

        source = Path(__file__).resolve().parents[1] / "deploy/boosty-auto-update"
        updater = source.read_text()
        for original, replacement in {
            "/etc/boosty-downloader": str(self.etc),
            "/var/lib/boosty-downloader": str(self.data),
            "/opt/boosty-downloader": str(self.root / "project"),
            "/usr/local/boosty-downloader/boosty-downloader": str(self.root / "server"),
            "/usr/local/bin": str(self.tools),
            "/etc/systemd/system": str(self.systemd),
            "/run/lock": str(self.root / "lock"),
            '${EUID:-$(id -u)} -eq 0': "1 -eq 1",
        }.items():
            assert original in updater, original
            updater = updater.replace(original, replacement)
        self.updater = self.tools / "bdy-auto-update"
        self.updater.write_text(updater)

        self.initial = "dev-" + "a" * 40
        (self.etc / "mode").write_text("native\n")
        (self.etc / "environment").write_text("BD_PORT=18443\n")
        (self.etc / "installed-release").write_text(self.initial + "\n")
        self.server = self.root / "server"
        self.server.write_text("original\n")
        (self.tools / "boosty-dbcheck").write_text("original\n")
        (self.data / "accounts.json").write_text(json.dumps({
            "autoUpdatePolicy": {"checkSeconds": 30, "autoApply": True},
        }))
        self.archived = self.data / "archived-media"
        self.archived.write_bytes(b"retained user media")

        self.stub("systemctl", "exit 0")
        self.stub("uname", "echo x86_64")
        self.stub("sleep", "exit 0")
        self.stub("git", """
case "$1" in
  clone) mkdir -p "${@: -1}/deploy"
         for script in boosty-downloader-manager boosty-downloader-cert-renew; do
             printf '#!/bin/sh\nexit 0\n' > "${@: -1}/deploy/$script"
         done
         cp "$FIXTURE/tools/bdy-auto-update" "${@: -1}/deploy/boosty-auto-update" ;;
  -C) cat "$FIXTURE/release/sha" ;;
  *) exit 2 ;;
esac
""")
        self.stub("curl", """
for arg; do
    case "$arg" in
      */healthz) ! grep -qx broken "$FIXTURE/server"; exit $? ;;
      https://github.com/*) asset="${arg##*/}" ;;
    esac
done
cp "$FIXTURE/release/$asset" "${@: -1}"
""")

    def stub(self, name, body):
        path = self.tools / name
        path.write_text("#!/usr/bin/env bash\nset -eu\n" + body + "\n")
        path.chmod(0o755)

    def publish(self, character, payload):
        sha = character * 40
        name = "boosty-downloader-linux-amd64"
        (self.release / "sha").write_text(sha + "\n")
        (self.release / name).write_bytes(payload)
        digest = hashlib.sha256(payload).hexdigest()
        (self.release / "SHA256SUMS").write_text(
            f"# commit {sha}\n{digest}  {name}\n{digest}  boosty-dbcheck-linux-amd64\n"
        )
        return "dev-" + sha

    def run_updater(self, *args, code=0):
        # Make the scheduled invocation due without changing the machine clock.
        (self.etc / "update-last-check").unlink(missing_ok=True)
        env = dict(os.environ, FIXTURE=str(self.root), PATH=f"{self.tools}:{os.environ['PATH']}")
        result = subprocess.run(["bash", str(self.updater), *args], env=env,
                                capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, code, result.stdout + result.stderr)
        self.assertEqual(self.archived.read_bytes(), b"retained user media")
        return json.loads((self.data / "update-status.json").read_text())

    def test_automatic_rollback_holds_only_the_failed_dev(self):
        failed = self.publish("b", b"broken\n")
        result = self.run_updater(code=1)
        self.assertEqual((result["state"], result["installed"]), ("rolled_back", self.initial))
        self.assertEqual(self.server.read_text(), "original\n")
        for args in ((), ("--check",)):
            result = self.run_updater(*args)
            self.assertEqual((result["state"], result["latest"]), ("held", failed))
            self.assertTrue(result["autoApplyHeld"])
            self.assertEqual(self.server.read_text(), "original\n")

        (self.release / "SHA256SUMS").unlink()
        result = self.run_updater()
        self.assertEqual(result["state"], "unavailable")
        self.assertTrue(result["autoApplyHeld"])

        next_release = self.publish("c", b"next\n")
        result = self.run_updater()
        self.assertEqual((result["state"], result["installed"]), ("updated", next_release))
        self.assertEqual(self.server.read_text(), "next\n")
        self.assertFalse(result["autoApplyHeld"])

    def test_manual_rollback_allows_explicit_retry(self):
        release = self.publish("d", b"working\n")
        self.assertEqual(self.run_updater()["installed"], release)
        self.assertEqual(self.run_updater("--rollback")["installed"], self.initial)
        self.assertEqual(self.run_updater()["state"], "held")

        run_id = "0123456789abcdef" * 2
        request = self.data / "update-request.txt"
        request.write_text(f"apply {run_id}\n")
        result = self.run_updater()
        self.assertEqual((result["state"], result["installed"]), ("updated", release))
        self.assertEqual(result["runId"], run_id)
        self.assertFalse(request.exists())
        self.assertFalse((self.etc / "update-held-release").exists())

    def test_docker_rollback_holds_the_failed_build(self):
        (self.etc / "mode").write_text("docker\n")
        project = self.root / "project"
        project.mkdir()
        (project / ".env").write_text("BD_PORT=18443\n")
        (project / "compose.yaml").write_text("original compose\n")
        self.stub("git", """
case "$1" in
  clone) target="${@: -1}"
         mkdir -p "$target/cmd" "$target/internal" "$target/deploy/docker"
         printf 'module fixture\n' > "$target/go.mod"
         for file in Dockerfile compose.yaml compose.gpu-amd.yaml compose.gpu-nvidia.yaml; do
             printf 'candidate\n' > "$target/deploy/docker/$file"
         done
         for script in boosty-downloader-manager boosty-auto-update boosty-downloader-cert-renew; do
             printf '#!/bin/sh\nexit 0\n' > "$target/deploy/$script"
         done ;;
  -C) cat "$FIXTURE/release/sha" ;;
  *) exit 2 ;;
esac
""")
        self.stub("docker", """
case "$1" in
  image|tag) exit 0 ;;
  compose) for arg; do
              if [[ "$arg" == build ]]; then
                  echo build >> "$FIXTURE/docker-builds"
                  exit 1
              fi
          done ;;
  *) exit 2 ;;
esac
""")
        release = self.publish("f", b"unused native binary\n")
        result = self.run_updater(code=1)
        self.assertEqual((result["state"], result["installed"]), ("rolled_back", self.initial))
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")
        self.assertEqual((project / ".env").read_text(), "BD_PORT=18443\n")
        result = self.run_updater()
        self.assertEqual((result["state"], result["latest"]), ("held", release))
        self.assertEqual((self.root / "docker-builds").read_text(), "build\n")

    def test_legacy_edge_release_matches_its_dev_commit(self):
        release = self.publish("e", b"working\n")
        self.run_updater()
        (self.etc / "installed-release").write_text("edge-" + "e" * 12 + "\n")
        self.assertEqual(self.run_updater("--rollback")["state"], "rolled_back")
        result = self.run_updater()
        self.assertEqual((result["state"], result["latest"]), ("held", release))


if __name__ == "__main__":
    unittest.main()
