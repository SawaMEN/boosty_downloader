"""Exercise the host updater on a disposable tree with local release fixtures."""

import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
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
        self.stub("uname", 'case "$1" in -s) echo Linux ;; -m) echo x86_64 ;; *) exit 2 ;; esac')
        self.stub("sleep", "exit 0")
        self.stub("git", """
stage_source() {
    mkdir -p "$1/deploy"
    for script in boosty-downloader-manager boosty-downloader-cert-renew; do
        printf '#!/bin/sh\\nexit 0\\n' > "$1/deploy/$script"
    done
    cp "$FIXTURE/tools/bdy-auto-update" "$1/deploy/boosty-auto-update"
    printf '\\n# fixture candidate\\n' >> "$1/deploy/boosty-auto-update"
}
case "$1" in
  -c) shift 2 ;;
esac
case "$1" in
  clone) stage_source "${@: -1}"
         cp "$FIXTURE/release/sha" "${@: -1}/fixture-head" ;;
  init) mkdir -p "${@: -1}" ;;
  -C) dir="$2"; shift 2
      case "$1" in
        fetch) printf '%s\\n' "${@: -1}" > "$FIXTURE/requested-source"
               if [[ -f "$FIXTURE/release/fetch-fails" ]]; then exit 1; fi
               stage_source "$dir"
               if [[ -f "$FIXTURE/release/wrong-fetch-sha" ]]; then
                 cp "$FIXTURE/release/wrong-fetch-sha" "$dir/fixture-head"
               else printf '%s\\n' "${@: -1}" > "$dir/fixture-head"; fi ;;
        checkout) test -f "$dir/fixture-head" ;;
        rev-parse) cat "$dir/fixture-head" ;;
        *) exit 2 ;;
      esac ;;
  *) exit 2 ;;
esac
""")
        self.stub("curl", """
for arg; do
    case "$arg" in
      */healthz) ! grep -qx broken "$FIXTURE/server"; exit $? ;;
      https://api.github.com/*/releases/latest) asset=stable.json ;;
      https://github.com/*) asset="${arg##*/}" ;;
    esac
done
cp "$FIXTURE/release/$asset" "${@: -1}"
""")

    def stub(self, name, body):
        path = self.tools / name
        path.write_text("#!/usr/bin/env bash\nset -eu\n" + body + "\n")
        path.chmod(0o755)

    def publish(self, character, payload, legacy_alias=False):
        sha = character * 40
        name = "boosty-downloader-linux-amd64"
        (self.release / "sha").write_text(sha + "\n")
        (self.release / name).write_bytes(payload)
        digest = hashlib.sha256(payload).hexdigest()
        (self.release / "SHA256SUMS").write_text(
            f"# commit {sha}\n{digest}  {name}\n"
            + (f"{digest}  boosty-dbcheck-linux-amd64\n" if legacy_alias else "")
        )
        return "dev-" + sha

    def run_updater(self, *args, code=0):
        # Make the scheduled invocation due without changing the machine clock.
        (self.etc / "update-last-check").unlink(missing_ok=True)
        env = dict(os.environ, FIXTURE=str(self.root), PATH=f"{self.tools}:{os.environ['PATH']}")
        result = subprocess.run(["bash", str(self.updater), *args], env=env,
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, code, result.stdout + result.stderr)
        self.assertEqual(self.archived.read_bytes(), b"retained user media")
        return json.loads((self.data / "update-status.json").read_text())

    def stable_policy(self, explicit=True):
        (self.data / "accounts.json").write_text(json.dumps({
            "autoUpdatePolicy": {"channel": "stable", "channelVersion": int(explicit),
                                 "checkSeconds": 30, "autoApply": True},
        }))

    def stable_release(self, version, character="b", payload=b"stable\n", **changes):
        self.publish(character, payload)
        meta = {"tag_name": version, "draft": False, "prerelease": False}
        meta.update(changes)
        (self.release / "stable.json").write_text(json.dumps(meta))

    def test_stable_explicit_switch_and_rollback_hold(self):
        self.stable_policy()
        self.stable_release("v1.0.0")
        result = self.run_updater()
        self.assertEqual((result["channel"], result["state"], result["latest"]),
                         ("stable", "available", "v1.0.0"))
        self.assertEqual(self.server.read_text(), "original\n")
        self.assertEqual(self.run_updater("--apply")["installed"], "v1.0.0")
        self.assertEqual(self.run_updater("--rollback")["installed"], self.initial)
        self.assertEqual(self.run_updater()["state"], "held")

    def test_stable_upgrade_and_no_automatic_downgrade(self):
        self.stable_policy()
        (self.etc / "installed-release").write_text("v1.9.0\n")
        self.stable_release("v1.10.0")
        self.assertEqual(self.run_updater()["installed"], "v1.10.0")
        self.stable_release("v1.2.0", "c", b"old\n")
        self.assertEqual(self.run_updater()["state"], "available")
        self.assertEqual(self.server.read_bytes(), b"stable\n")
        self.assertEqual(self.run_updater("--apply")["installed"], "v1.2.0")

    def test_stable_unavailable_and_prerelease_never_fall_back(self):
        self.stable_policy()
        self.publish("b", b"dev\n")
        self.assertEqual(self.run_updater()["state"], "unavailable")
        self.stable_release("v1.0.0", prerelease=True)
        self.assertEqual(self.run_updater("--apply")["state"], "unavailable")
        self.assertEqual(self.server.read_text(), "original\n")

    def test_legacy_stable_stays_dev_and_stable_to_dev_is_manual(self):
        self.stable_policy(explicit=False)
        release = self.publish("b", b"dev\n")
        self.assertEqual(self.run_updater()["installed"], release)
        (self.etc / "installed-release").write_text("v1.0.0\n")
        self.publish("c", b"next\n")
        self.assertEqual(self.run_updater()["state"], "available")
        self.assertEqual(self.server.read_bytes(), b"dev\n")

    def test_dev_tag_movement_does_not_change_pinned_source(self):
        release = self.publish("b", b"candidate\n")
        # Simulate the rolling tag advancing after reading SHA256SUMS.
        (self.release / "sha").write_text("c" * 40 + "\n")
        result = self.run_updater("--apply")
        self.assertEqual(result["installed"], release)
        self.assertEqual((self.root / "requested-source").read_text().strip(), "b" * 40)
        self.assertEqual(self.server.read_bytes(), b"candidate\n")

    def test_dev_wrong_pinned_checkout_preserves_previous_installation(self):
        self.publish("b", b"candidate\n")
        (self.release / "wrong-fetch-sha").write_text("c" * 40 + "\n")
        result = self.run_updater("--apply", code=1)
        self.assertEqual(result["state"], "failed")
        self.assertEqual(result["installed"], self.initial)
        self.assertEqual(self.server.read_bytes(), b"original\n")
        self.assertFalse((self.etc / "native-update-pending").exists())

    def test_dev_missing_pinned_commit_preserves_previous_installation(self):
        self.publish("b", b"candidate\n")
        (self.release / "fetch-fails").touch()
        result = self.run_updater("--apply", code=1)
        self.assertEqual(result["state"], "failed")
        self.assertEqual(result["installed"], self.initial)
        self.assertEqual(self.server.read_bytes(), b"original\n")

    def test_stable_source_sha_mismatch_preserves_previous_installation(self):
        self.stable_policy()
        self.stable_release("v1.0.0")
        (self.release / "sha").write_text("c" * 40 + "\n")
        result = self.run_updater("--apply", code=1)
        self.assertEqual(result["state"], "failed")
        self.assertEqual(result["installed"], self.initial)
        self.assertEqual(self.server.read_bytes(), b"original\n")
        self.assertFalse((self.etc / "native-update-pending").exists())

    def test_stable_native_sigkill_recovers_after_channel_change(self):
        self.stable_policy()
        self.stable_release("v1.0.0", payload=b"candidate\n")
        self.crash_after_native_rename("etc/installed-release.tmp")
        self.assertEqual((self.etc / "installed-release").read_text().strip(), "v1.0.0")
        (self.release / "SHA256SUMS").unlink()
        (self.release / "stable.json").unlink()
        self.stable_policy(explicit=False)
        result = self.run_updater("--check")
        self.assertEqual((result["channel"], result["state"], result["installed"], result["latest"]),
                         ("stable", "rolled_back", self.initial, "v1.0.0"))
        self.assertEqual(self.server.read_bytes(), b"original\n")
        self.assertEqual((self.tools / "boosty-dbcheck").read_bytes(), b"original\n")
        self.assertEqual((self.etc / "update-held-release").read_text().strip(), "v1.0.0")
        self.assertFalse((self.etc / "native-update-pending").exists())

    def test_stable_docker_sigkill_restores_offline(self):
        project = self.setup_docker_fixture()
        self.stable_policy()
        self.stable_release("v1.0.0")
        (self.root / "crash-build").touch()
        self.run_updater("--apply", code=-9)
        (self.root / "crash-build").unlink()
        self.assertTrue((self.etc / "docker-update-pending").is_dir())
        (self.release / "SHA256SUMS").unlink()
        (self.release / "stable.json").unlink()
        result = self.run_updater("--check")
        self.assertEqual((result["channel"], result["state"], result["installed"], result["latest"]),
                         ("stable", "rolled_back", self.initial, "v1.0.0"))
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")
        self.assertFalse((self.etc / "docker-update-pending").exists())
        self.assertEqual((self.root / "docker-builds").read_text(), "build\n")

    def test_channel_change_clears_old_candidate_if_release_unavailable(self):
        self.stable_policy()
        self.stable_release("v1.0.0")
        self.assertEqual(self.run_updater("--check")["latest"], "v1.0.0")
        self.stable_policy(explicit=False)
        (self.release / "SHA256SUMS").unlink()
        result = self.run_updater("--check")
        self.assertEqual((result["channel"], result["state"], result["latest"]),
                         ("dev", "unavailable", ""))
        self.assertFalse((self.etc / "update-latest-release").exists())
        self.assertEqual(self.server.read_text(), "original\n")

    def queue_confirmed(self, status):
        run_id = "0123456789abcdef" * 2
        (self.data / "update-request.txt").write_text(
            f"apply {run_id} {status['channel']} {status['latest']} {status['latestSha']} {status['manifestSha']}\n")

    def test_confirmed_dev_refuses_new_commit(self):
        self.publish("b", b"candidate\n")
        self.queue_confirmed(self.run_updater("--check"))
        self.publish("c", b"new candidate\n")
        self.assertEqual(self.run_updater(code=1)["state"], "failed")
        self.assertEqual(self.server.read_bytes(), b"original\n")
        self.assertFalse((self.etc / "native-update-pending").exists())

    def test_confirmed_stable_refuses_rebuilt_manifest(self):
        self.stable_policy()
        self.stable_release("v1.0.0")
        self.queue_confirmed(self.run_updater("--check"))
        self.stable_release("v1.0.0", payload=b"rebuilt\n")
        self.assertEqual(self.run_updater(code=1)["state"], "failed")
        self.assertEqual(self.server.read_bytes(), b"original\n")

    def test_confirmed_channel_change_refuses_install(self):
        self.publish("b", b"candidate\n")
        self.queue_confirmed(self.run_updater("--check"))
        self.stable_policy()
        self.assertEqual(self.run_updater(code=1)["state"], "failed")
        self.assertEqual(self.server.read_bytes(), b"original\n")

    def test_legacy_apply_cannot_trigger_auto_update(self):
        self.publish("b", b"candidate\n")
        (self.data / "update-request.txt").write_text("apply " + "a" * 32 + "\n")
        self.assertEqual(self.run_updater(code=1)["state"], "failed")
        self.assertEqual(self.server.read_bytes(), b"original\n")

    def test_unified_release_with_legacy_checksum_alias(self):
        release = self.publish("b", b"unified\n", legacy_alias=True)
        self.assertFalse((self.release / "boosty-dbcheck-linux-amd64").exists())
        self.assertEqual(self.run_updater()["installed"], release)
        self.assertEqual(self.server.read_bytes(), b"unified\n")
        self.assertEqual((self.tools / "boosty-dbcheck").read_bytes(), self.server.read_bytes())
        self.assertEqual(self.run_updater("--rollback")["installed"], self.initial)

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
        checked = self.run_updater("--check")
        request.write_text(f"apply {run_id} dev {checked['latest']} {checked['latestSha']} {checked['manifestSha']}\n")
        result = self.run_updater()
        self.assertEqual((result["state"], result["installed"]), ("updated", release))
        self.assertEqual(result["runId"], run_id)
        self.assertFalse(request.exists())
        self.assertFalse((self.etc / "update-held-release").exists())

    def setup_docker_fixture(self):
        (self.etc / "mode").write_text("docker\n")
        project = self.root / "project"
        project.mkdir()
        (project / ".env").write_text("BD_PORT=18443\n")
        (project / "compose.yaml").write_text("original compose\n")
        self.stub("git", """
stage_source() {
    local target="$1"
    mkdir -p "$target/cmd" "$target/internal" "$target/deploy/docker"
    printf 'module fixture\\n' > "$target/go.mod"
    for file in Dockerfile compose.yaml compose.gpu-amd.yaml compose.gpu-nvidia.yaml; do
        printf 'candidate\\n' > "$target/deploy/docker/$file"
    done
    for script in boosty-downloader-manager boosty-downloader-cert-renew; do
        printf '#!/bin/sh\\nexit 0\\n' > "$target/deploy/$script"
    done
    cp "$FIXTURE/tools/bdy-auto-update" "$target/deploy/boosty-auto-update"
    printf '\\n# fixture candidate\\n' >> "$target/deploy/boosty-auto-update"
}
case "$1" in
  -c) shift 2 ;;
esac
case "$1" in
  clone) stage_source "${@: -1}"
         cp "$FIXTURE/release/sha" "${@: -1}/fixture-head" ;;
  init) mkdir -p "${@: -1}" ;;
  -C) dir="$2"; shift 2
      case "$1" in
        fetch) stage_source "$dir"
               printf '%s\\n' "${@: -1}" > "$dir/fixture-head" ;;
        checkout) test -f "$dir/fixture-head" ;;
        rev-parse) cat "$dir/fixture-head" ;;
        *) exit 2 ;;
      esac ;;
  *) exit 2 ;;
esac
""")
        self.stub("docker", """
image="sha256:$(printf '%064d' 1)"
case "$1" in
  image)
    if [[ "$2" == inspect ]]; then
        [[ ! -e "$FIXTURE/missing-image" ]] || exit 1
        printf '%s\n' "$image"
    fi ;;
  tag) printf '%s\n' "$*" >> "$FIXTURE/docker-tags" ;;
  compose)
    for arg; do
      case "$arg" in
        build)
          echo build >> "$FIXTURE/docker-builds"
          if [[ -e "$FIXTURE/crash-build" ]]; then kill -KILL "$PPID"; exit 0; fi
          [[ ! -e "$FIXTURE/fail-build" ]] || exit 1 ;;
        up)
          echo "$*" >> "$FIXTURE/docker-starts"
          [[ ! -e "$FIXTURE/fail-up" ]] || exit 1 ;;
      esac
    done ;;
  *) exit 2 ;;
esac
""")
        return project

    def test_docker_rollback_holds_the_failed_build(self):
        project = self.setup_docker_fixture()
        (self.root / "fail-build").touch()
        release = self.publish("f", b"unused native binary\n")
        result = self.run_updater(code=1)
        self.assertEqual((result["state"], result["installed"]), ("rolled_back", self.initial))
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")
        self.assertEqual((project / ".env").read_text(), "BD_PORT=18443\n")
        result = self.run_updater()
        self.assertEqual((result["state"], result["latest"]), ("held", release))
        self.assertEqual((self.root / "docker-builds").read_text(), "build\n")



    def crash_docker_build(self):
        project = self.setup_docker_fixture()
        candidate = self.publish("b", b"candidate\n")
        (self.root / "crash-build").touch()
        self.run_updater("--apply", code=-9)
        (self.root / "crash-build").unlink()
        self.assertTrue((self.etc / "docker-update-pending").is_dir())
        self.assertEqual((project / "compose.yaml").read_text(), "candidate\n")
        return project, candidate

    def test_docker_sigkill_restores_project_offline(self):
        project, candidate = self.crash_docker_build()
        (self.release / "SHA256SUMS").unlink()
        (self.etc / "update-last-check").write_text(f"{int(time.time())}\n")
        (self.data / "accounts.json").write_text(json.dumps({
            "autoUpdatePolicy": {"checkSeconds": 86400, "autoApply": False},
        }))
        env = dict(os.environ, FIXTURE=str(self.root), PATH=f"{self.tools}:{os.environ['PATH']}")
        result = subprocess.run(["bash", str(self.updater)], env=env,
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        status = json.loads((self.data / "update-status.json").read_text())
        self.assertEqual((status["state"], status["installed"], status["latest"]),
                         ("rolled_back", self.initial, candidate))
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")
        self.assertEqual((project / ".env").read_text(), "BD_PORT=18443\n")
        self.assertFalse((self.etc / "docker-update-pending").exists())
        self.assertEqual((self.root / "docker-builds").read_text(), "build\n")
        self.assertIn("--no-build", (self.root / "docker-starts").read_text())
        self.assertIn("sha256:" + "0" * 63 + "1 boosty-downloader:rollback",
                      (self.root / "docker-tags").read_text())

    def test_docker_corrupt_project_snapshot_blocks_update(self):
        project, _ = self.crash_docker_build()
        journal = self.etc / "docker-update-pending"
        (journal / "project.tar").write_bytes(b"corrupt")
        self.publish("c", b"next\n")
        result = self.run_updater("--apply", code=1)
        self.assertEqual(result["state"], "failed")
        self.assertTrue(journal.is_dir())
        self.assertEqual((project / "compose.yaml").read_text(), "candidate\n")

    def test_docker_missing_previous_image_blocks_then_recovers(self):
        project, _ = self.crash_docker_build()
        (self.root / "missing-image").touch()
        self.assertEqual(self.run_updater("--check", code=1)["state"], "failed")
        self.assertTrue((self.etc / "docker-update-pending").is_dir())
        (self.root / "missing-image").unlink()
        self.assertEqual(self.run_updater()["state"], "rolled_back")
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")

    def test_docker_failed_recovery_retries_without_build(self):
        project, _ = self.crash_docker_build()
        (self.root / "fail-up").touch()
        self.assertEqual(self.run_updater(code=1)["state"], "failed")
        self.assertTrue((self.etc / "docker-update-pending").is_dir())
        (self.root / "fail-up").unlink()
        self.assertEqual(self.run_updater()["state"], "rolled_back")
        self.assertFalse((self.etc / "docker-update-pending").exists())
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")
        self.assertEqual((self.root / "docker-builds").read_text(), "build\n")

    def test_docker_sigkill_after_release_marker(self):
        project = self.setup_docker_fixture()
        candidate = self.publish("b", b"candidate\n")
        self.crash_after_native_rename("etc/installed-release.tmp")
        self.assertEqual((self.etc / "installed-release").read_text().strip(), candidate)
        result = self.run_updater("--check")
        self.assertEqual((result["state"], result["installed"]), ("rolled_back", self.initial))
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")
        self.assertEqual(self.run_updater()["state"], "held")


    def seed_host_scripts(self):
        self.stub("bdy", "echo previous-manager")
        self.stub("bdy-cert-renew", "echo previous-cert-renew")
        return {name: (self.tools / name).read_bytes()
                for name in ("bdy", "bdy-cert-renew", "bdy-auto-update")}

    def assert_host_scripts(self, before):
        for name, content in before.items():
            self.assertEqual((self.tools / name).read_bytes(), content, name)
            self.assertFalse((self.tools / (name + ".new")).exists(), name)

    def test_host_script_publication_failure_restores_native(self):
        before = self.seed_host_scripts()
        candidate = self.publish("b", b"candidate\n")
        self.stub("mv", """
for arg in "$@"; do
    if [[ "$arg" == "$FIXTURE/tools/bdy-cert-renew.new" ]]; then exit 1; fi
done
exec /usr/bin/mv "$@"
""")
        result = self.run_updater(code=1)
        self.assertEqual((result["state"], result["installed"], result["latest"]),
                         ("rolled_back", self.initial, candidate))
        self.assertEqual(self.server.read_text(), "original\n")
        self.assert_host_scripts(before)

    def test_host_script_sigkill_after_updater_replacement_recovers_native(self):
        before = self.seed_host_scripts()
        self.publish("b", b"candidate\n")
        self.crash_after_native_rename("tools/bdy-auto-update.new")
        self.assertNotEqual(self.updater.read_bytes(), before["bdy-auto-update"])
        self.assertEqual(self.server.read_text(), "candidate\n")
        (self.release / "SHA256SUMS").unlink()
        self.assertEqual(self.run_updater("--check")["state"], "rolled_back")
        self.assertEqual(self.server.read_text(), "original\n")
        self.assert_host_scripts(before)

    def test_host_script_sigkill_recovers_docker(self):
        project = self.setup_docker_fixture()
        before = self.seed_host_scripts()
        self.publish("b", b"candidate\n")
        self.crash_after_native_rename("tools/bdy.new")
        self.assertNotEqual((self.tools / "bdy").read_bytes(), before["bdy"])
        self.assertEqual(self.run_updater("--check")["state"], "rolled_back")
        self.assertEqual((project / "compose.yaml").read_text(), "original compose\n")
        self.assert_host_scripts(before)

    def test_corrupt_host_snapshot_blocks_runtime_recovery(self):
        before = self.seed_host_scripts()
        self.publish("b", b"candidate\n")
        self.crash_after_native_rename("tools/bdy.new")
        journal = self.etc / "native-update-pending"
        (journal / "host/bdy").write_bytes(b"corrupt")
        self.assertEqual(self.run_updater("--check", code=1)["state"], "failed")
        self.assertTrue(journal.exists())
        self.assertEqual(self.server.read_text(), "candidate\n")
        self.assertEqual(self.updater.read_bytes(), before["bdy-auto-update"])

    def test_absent_manager_restored_as_absent(self):
        self.assertFalse((self.tools / "bdy").exists())
        self.publish("b", b"candidate\n")
        self.crash_after_native_rename("tools/bdy.new")
        self.assertTrue((self.tools / "bdy").exists())
        self.assertEqual(self.run_updater("--check")["state"], "rolled_back")
        self.assertFalse((self.tools / "bdy").exists())
        self.assertFalse((self.tools / "bdy-cert-renew").exists())

    def test_host_scripts_success_and_optional_renewal(self):
        before = self.seed_host_scripts()
        self.publish("b", b"candidate\n")
        self.assertEqual(self.run_updater()["state"], "updated")
        for name, content in before.items():
            self.assertNotEqual((self.tools / name).read_bytes(), content, name)
            self.assertFalse((self.tools / (name + ".new")).exists())
        self.assertFalse((self.etc / "native-update-pending").exists())


    def isolated_maintenance_script(self, relative):
        source = Path(__file__).resolve().parents[1] / relative
        script = source.read_text()
        replacements = {
            "/etc/boosty-downloader": str(self.etc),
            "/var/lib/boosty-downloader": str(self.data),
            "/opt/boosty-downloader": str(self.root / "project"),
            "/usr/local/boosty-downloader/boosty-downloader": str(self.server),
            "/usr/local/bin": str(self.tools),
            "/run/lock": str(self.root / "lock"),
            "/run/systemd/system": str(self.systemd),
            '${EUID:-$(id -u)} -eq 0': "1 -eq 1",
            "$EUID -eq 0": "1 -eq 1",
        }
        for original, replacement in replacements.items():
            script = script.replace(original, replacement)
        dest = self.root / "maintenance-under-test"
        dest.write_text(script)
        return dest

    def assert_maintenance_blocked(self, relative, *args):
        script = self.isolated_maintenance_script(relative)
        env = dict(os.environ, FIXTURE=str(self.root), PATH=f"{self.tools}:{os.environ['PATH']}")
        result = subprocess.run(["bash", str(script), *args], env=env,
                                capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("незавершён", (result.stdout + result.stderr).lower())
        self.assertEqual(self.archived.read_bytes(), b"retained user media")

    def test_pending_runtime_blocks_installer_and_mutating_manager_actions(self):
        self.stub("systemctl", 'echo invoked >> "$FIXTURE/service-touched"; exit 1')
        for journal in ("native-update-pending", "docker-update-pending", "tls/.renew-pending"):
            with self.subTest(journal=journal):
                pending = self.etc / journal
                pending.mkdir(parents=True)
                self.assert_maintenance_blocked("install.sh", "--mode", "native")
                for args in (("start",), ("restart",), ("reset-password",),
                             ("uninstall", "--yes"), ("uninstall", "--purge", "--yes")):
                    self.assert_maintenance_blocked("deploy/boosty-downloader-manager", *args)
                self.assertTrue(pending.is_dir())
                self.assertFalse((self.root / "service-touched").exists())
                pending.rmdir()

    def test_dangling_journal_symlink_blocks_install_and_manager(self):
        pending = self.etc / "native-update-pending"
        pending.symlink_to(self.root / "missing")
        self.assert_maintenance_blocked("install.sh", "--mode", "native")
        self.assert_maintenance_blocked("deploy/boosty-downloader-manager", "restart")
        self.assertTrue(pending.is_symlink())

    def test_tls_pending_blocks_native_and_docker_update(self):
        pending = self.etc / "tls/.renew-pending"
        pending.mkdir(parents=True)
        self.publish("b", b"candidate\n")
        for mode in ("native", "docker"):
            with self.subTest(mode=mode):
                (self.etc / "mode").write_text(mode + "\n")
                result = self.run_updater("--apply", code=1)
                self.assertEqual(result["state"], "failed")
                self.assertIn("TLS", result["detail"])
                self.assertEqual(self.server.read_text(), "original\n")
                self.assertFalse((self.etc / "native-update-pending").exists())
                self.assertFalse((self.etc / "docker-update-pending").exists())

    def test_runtime_pending_blocks_certbot_before_renewal(self):
        tls = self.etc / "tls"
        tls.mkdir()
        (tls / "mode").write_text("letsencrypt\n")
        self.stub("certbot", 'touch "$FIXTURE/certbot-touched"; exit 1')
        for journal in ("native-update-pending", "docker-update-pending"):
            with self.subTest(journal=journal):
                pending = self.etc / journal
                pending.mkdir()
                self.assert_maintenance_blocked("deploy/boosty-downloader-cert-renew")
                self.assertFalse((self.root / "certbot-touched").exists())
                pending.rmdir()

    def test_conflicting_tls_runtime_journals_are_preserved(self):
        tls = self.etc / "tls/.renew-pending"
        tls.mkdir(parents=True)
        runtime = self.etc / "native-update-pending"
        runtime.mkdir()
        result = self.run_updater("--check", code=1)
        self.assertIn("Конфликт", result["detail"])
        self.assertTrue(tls.is_dir())
        self.assertTrue(runtime.is_dir())

    def test_native_staging_failure_preserves_existing_rollback(self):
        release = self.publish("b", b"first release\n")
        self.assertEqual(self.run_updater()["installed"], release)
        next_release = self.publish("c", b"second release\n")
        self.stub("install", """
if [[ "$*" == *"$FIXTURE/tools/boosty-dbcheck.new"* ]]; then exit 28; fi
exec /usr/bin/install "$@"
""")
        result = self.run_updater(code=1)
        self.assertEqual((result["state"], result["installed"], result["latest"]),
                         ("failed", release, next_release))
        self.assertEqual(self.server.read_bytes(), b"first release\n")
        self.assertEqual((self.tools / "boosty-dbcheck").read_bytes(), b"first release\n")
        self.assertEqual((self.root / "server.prev").read_text(), "original\n")
        self.assertEqual((self.tools / "boosty-dbcheck.prev").read_text(), "original\n")
        self.assertEqual((self.etc / "installed-release.prev").read_text().strip(), self.initial)
        self.assertFalse((self.root / "server.new").exists())
        self.assertFalse((self.tools / "boosty-dbcheck.new").exists())

    def test_native_publication_failure_rolls_back_both_binaries(self):
        for target in ("server.new", "tools/boosty-dbcheck.new"):
            with self.subTest(target=target):
                failed = self.publish("b", b"candidate\n")
                self.stub("mv", """
for arg in "$@"; do
    if [[ "$arg" == "$FIXTURE/%s" ]]; then
        if [[ ! -e "$FIXTURE/rename-failed" ]]; then
            touch "$FIXTURE/rename-failed"
            exit 1
        fi
    fi
done
exec /usr/bin/mv "$@"
""" % target)
                (self.root / "rename-failed").unlink(missing_ok=True)
                result = self.run_updater("--apply", code=1)
                self.assertEqual((result["state"], result["installed"], result["latest"]),
                                 ("rolled_back", self.initial, failed))
                self.assertEqual(self.server.read_text(), "original\n")
                self.assertEqual((self.tools / "boosty-dbcheck").read_text(), "original\n")
                self.assertFalse((self.root / "server.new").exists())
                self.assertFalse((self.tools / "boosty-dbcheck.new").exists())
                self.assertEqual(self.run_updater()["state"], "held")

    def test_legacy_native_rollback_removes_new_helper(self):
        (self.tools / "boosty-dbcheck").unlink()
        self.publish("b", b"broken\n")
        result = self.run_updater(code=1)
        self.assertEqual((result["state"], result["installed"]), ("rolled_back", self.initial))
        self.assertEqual(self.server.read_text(), "original\n")
        self.assertFalse((self.tools / "boosty-dbcheck").exists())
        self.assertTrue((self.tools / "boosty-dbcheck.prev-absent").exists())
        self.publish("c", b"next\n")
        self.assertEqual(self.run_updater()["state"], "updated")
        self.assertEqual((self.tools / "boosty-dbcheck").read_text(), "next\n")
        self.assertEqual(self.run_updater("--rollback")["state"], "rolled_back")
        self.assertFalse((self.tools / "boosty-dbcheck").exists())


    def crash_after_native_rename(self, source):
        self.stub("mv", """
for arg in "$@"; do
    if [[ "$arg" == "$FIXTURE/%s" ]]; then
        /usr/bin/mv "$@"
        kill -KILL "$PPID"
        exit 0
    fi
done
exec /usr/bin/mv "$@"
""" % source)
        self.run_updater("--apply", code=-9)
        self.stub("mv", 'exec /usr/bin/mv "$@"')

    def test_native_sigkill_between_binary_renames_recovers_without_release(self):
        candidate = self.publish("b", b"candidate\n")
        self.crash_after_native_rename("tools/boosty-dbcheck.new")
        self.assertEqual(self.server.read_text(), "original\n")
        self.assertEqual((self.tools / "boosty-dbcheck").read_text(), "candidate\n")
        self.assertTrue((self.etc / "native-update-pending").is_dir())
        (self.release / "SHA256SUMS").unlink()
        # Do not use run_updater: it resets the last-check timestamp.
        (self.etc / "update-last-check").write_text(f"{int(time.time())}\n")
        policy = {"autoUpdatePolicy": {"checkSeconds": 86400, "autoApply": False}}
        (self.data / "accounts.json").write_text(json.dumps(policy))
        env = dict(os.environ, FIXTURE=str(self.root), PATH=f"{self.tools}:{os.environ['PATH']}")
        result = subprocess.run(["bash", str(self.updater)], env=env,
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        status = json.loads((self.data / "update-status.json").read_text())
        self.assertEqual((status["state"], status["installed"], status["latest"]),
                         ("rolled_back", self.initial, candidate))
        self.assertEqual(self.server.read_text(), "original\n")
        self.assertEqual((self.tools / "boosty-dbcheck").read_text(), "original\n")
        self.assertEqual(self.archived.read_bytes(), b"retained user media")
        self.assertFalse((self.etc / "native-update-pending").exists())

    def test_native_sigkill_after_release_marker_still_rolls_back(self):
        candidate = self.publish("b", b"candidate\n")
        self.crash_after_native_rename("etc/installed-release.tmp")
        self.assertEqual((self.etc / "installed-release").read_text().strip(), candidate)
        self.assertEqual(self.server.read_text(), "candidate\n")
        result = self.run_updater("--check")
        self.assertEqual((result["state"], result["installed"]), ("rolled_back", self.initial))
        self.assertEqual((self.etc / "installed-release").read_text().strip(), self.initial)
        self.assertEqual(self.server.read_text(), "original\n")
        self.assertEqual((self.tools / "boosty-dbcheck").read_text(), "original\n")
        self.assertEqual(self.run_updater()["state"], "held")

    def test_native_damaged_journal_blocks_new_publication(self):
        self.publish("b", b"candidate\n")
        self.crash_after_native_rename("tools/boosty-dbcheck.new")
        journal = self.etc / "native-update-pending"
        (journal / "server").write_text("corrupt\n")
        self.publish("c", b"next\n")
        result = self.run_updater("--apply", code=1)
        self.assertEqual(result["state"], "failed")
        self.assertTrue(journal.is_dir())
        self.assertEqual(self.server.read_text(), "original\n")
        self.assertEqual((self.tools / "boosty-dbcheck").read_text(), "candidate\n")

    def test_native_recovery_retries_failed_restart(self):
        self.publish("b", b"candidate\n")
        self.crash_after_native_rename("server.new")
        self.stub("systemctl", "exit 1")
        result = self.run_updater(code=1)
        self.assertEqual(result["state"], "failed")
        self.assertTrue((self.etc / "native-update-pending").is_dir())
        self.stub("systemctl", "exit 0")
        self.assertEqual(self.run_updater()["state"], "rolled_back")
        self.assertFalse((self.etc / "native-update-pending").exists())
        self.assertEqual(self.server.read_text(), "original\n")

    def test_legacy_edge_release_matches_its_dev_commit(self):
        release = self.publish("e", b"working\n")
        self.run_updater()
        (self.etc / "installed-release").write_text("edge-" + "e" * 12 + "\n")
        self.assertEqual(self.run_updater("--rollback")["state"], "rolled_back")
        result = self.run_updater()
        self.assertEqual((result["state"], result["latest"]), ("held", release))



class CertRenewalTest(unittest.TestCase):
    """Exercise TLS publication with real PEMs and isolated service stubs."""

    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix="boosty-renew-")
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.etc = self.root / "etc"
        self.tls = self.etc / "tls"
        self.acme = self.etc / "acme/live/boosty-downloader"
        self.bin = self.root / "bin"
        for path in (self.tls, self.acme, self.bin):
            path.mkdir(parents=True)
        (self.tls / "mode").write_text("letsencrypt\n")
        (self.etc / "mode").write_text("native\n")
        (self.etc / "environment").write_text("BD_PORT=18443\n")
        for path, cn in ((self.tls, "old"), (self.acme, "new")):
            subprocess.run(["openssl", "req", "-x509", "-newkey", "ec",
                            "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
                            "-days", "2", "-subj", f"/CN={cn}",
                            "-keyout", str(path / "privkey.pem"),
                            "-out", str(path / "fullchain.pem")],
                           check=True, capture_output=True)
        self.old = self.pair(self.tls)
        self.new = self.pair(self.acme)
        source = Path(__file__).resolve().parents[1] / "deploy/boosty-downloader-cert-renew"
        script = source.read_text()
        for original, replacement in {
            "/etc/boosty-downloader": str(self.etc),
            "/var/lib/boosty-downloader": str(self.root / "data"),
            "/opt/boosty-downloader": str(self.root / "project"),
            "/run/lock": str(self.root / "lock"),
            "-o root -g boosty-downloader ": "",
        }.items():
            self.assertIn(original, script)
            script = script.replace(original, replacement)
        self.script = self.root / "renew"
        self.script.write_text(script)
        self.stub("certbot", 'exit 0')
        self.stub("curl", '[[ ! -e "$FIXTURE/unhealthy" ]] || ! cmp -s "$FIXTURE/etc/tls/fullchain.pem" "$FIXTURE/etc/acme/live/boosty-downloader/fullchain.pem"')
        self.stub("sleep", 'exit 0')
        self.stub("systemctl", 'echo native >> "$FIXTURE/restarts"; [[ ! -e "$FIXTURE/fail-once" ]] || { rm "$FIXTURE/fail-once"; exit 1; }')
        self.stub("docker", 'echo "$*" >> "$FIXTURE/restarts"')

    def stub(self, name, body):
        path = self.bin / name
        path.write_text("#!/usr/bin/env bash\nset -eu\n" + body + "\n")
        path.chmod(0o755)

    @staticmethod
    def pair(path):
        return tuple((path / name).read_bytes() for name in ("fullchain.pem", "privkey.pem"))

    def run_renew(self, code=0):
        result = subprocess.run(["bash", str(self.script)], capture_output=True,
                                text=True, timeout=15, env=dict(os.environ,
                                PATH=f"{self.bin}:{os.environ['PATH']}", FIXTURE=str(self.root)))
        self.assertEqual(result.returncode, code, result.stdout + result.stderr)

    def test_success_and_noop(self):
        self.run_renew()
        self.assertEqual(self.pair(self.tls), self.new)
        self.run_renew()
        self.assertEqual((self.root / "restarts").read_text(), "native\n")
        self.assertFalse((self.tls / ".renew-pending").exists())

    def test_mismatched_key_rejected_before_restart(self):
        (self.acme / "privkey.pem").write_bytes(self.old[1])
        self.run_renew(1)
        self.assertEqual(self.pair(self.tls), self.old)
        self.assertFalse((self.root / "restarts").exists())
        self.assertFalse((self.tls / ".renew-pending").exists())

    def test_restart_failure_rolls_back_and_retries(self):
        (self.root / "fail-once").touch()
        self.run_renew(1)
        self.assertEqual(self.pair(self.tls), self.old)
        self.assertFalse((self.tls / ".renew-pending").exists())
        self.run_renew()
        self.assertEqual(self.pair(self.tls), self.new)

    def test_unhealthy_new_service_rolls_back(self):
        (self.root / "unhealthy").touch()
        self.run_renew(1)
        self.assertEqual(self.pair(self.tls), self.old)
        self.assertEqual((self.root / "restarts").read_text(), "native\nnative\n")

    def test_interrupted_pair_recovers_before_renewal(self):
        pending = self.tls / ".renew-pending/old"
        pending.mkdir(parents=True)
        for name, content in zip(("fullchain.pem", "privkey.pem"), self.old):
            (pending / name).write_bytes(content)
        (self.tls / "fullchain.pem").write_bytes(self.new[0])
        self.stub("certbot", 'exit 1')
        self.run_renew(1)
        self.assertEqual(self.pair(self.tls), self.old)
        self.assertFalse(pending.parent.exists())

    def test_docker_gpu_restart(self):
        (self.etc / "mode").write_text("docker\n")
        (self.etc / "video-mode").write_text("nvidia\n")
        self.run_renew()
        self.assertEqual(self.pair(self.tls), self.new)
        command = (self.root / "restarts").read_text()
        self.assertIn("compose.gpu-nvidia.yaml", command)
        self.assertTrue(command.rstrip().endswith("restart"))

    def test_failed_recovery_retains_journal(self):
        self.stub("systemctl", 'exit 1')
        self.run_renew(1)
        self.assertEqual(self.pair(self.tls), self.old)
        self.assertTrue((self.tls / ".renew-pending/old/privkey.pem").exists())
        self.stub("systemctl", 'exit 0')
        self.run_renew()
        self.assertEqual(self.pair(self.tls), self.new)
        self.assertFalse((self.tls / ".renew-pending").exists())


if __name__ == "__main__":
    unittest.main()
