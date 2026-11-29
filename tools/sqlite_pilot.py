#!/usr/bin/env python3
"""Offline SQLite pilot on a newly restored, verified full snapshot.

No service startup, network requests, live data paths, or automatic cleanup.
The workspace contains private archive copies and must be protected.
"""
import argparse
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import time

from sqlite_migrate import digest_file

ROOT = Path(__file__).resolve().parents[1]
SELECTOR = ".metadata-backend.json"
DB = "metadata.db"
MUTABLE = {"jobs.json", "imports.json", SELECTOR, DB, DB + "-wal", DB + "-shm"}
MANIFEST = "snapshot-manifest.json"


def read_json(path):
    with path.open("rb") as source:
        return json.load(source)


def overlap(a, b):
    return a == b or a in b.parents or b in a.parents


def write_report(work, report):
    tmp = work / "report.tmp"
    # Work is new, private and never shared with the server.
    with tmp.open("w", encoding="utf-8") as out:
        json.dump(report, out, ensure_ascii=False, indent=2)
        out.write("\n")
        out.flush()
        os.fsync(out.fileno())
    os.replace(tmp, work / "report.json")
    fd = os.open(work, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def verify_final_tree(root, manifest, retired, old_jobs, old_imports):
    if read_json(root / SELECTOR) != {"version": 1, "active": "json"}:
        raise RuntimeError("final backend is not JSON")
    if read_json(root / "jobs.json") != old_jobs or read_json(root / "imports.json") != old_imports:
        raise RuntimeError("JSON metadata differs after roundtrip")
    if (root / DB).exists() or (root / DB).is_symlink():
        raise RuntimeError("active SQLite database remains after rollback")
    expected = {entry["path"]: entry for entry in manifest["entries"] if entry["path"] not in MUTABLE}
    seen = set()
    for directory, dirs, files in os.walk(root, followlinks=False):
        for name in dirs + files:
            path = Path(directory) / name
            rel = path.relative_to(root).as_posix()
            info = path.lstat()
            if not (stat.S_ISREG(info.st_mode) or stat.S_ISDIR(info.st_mode)):
                raise RuntimeError("non-regular entry in restored tree")
            if rel in MUTABLE:
                if rel in {DB, DB + "-wal", DB + "-shm"} or not stat.S_ISREG(info.st_mode):
                    raise RuntimeError("unexpected active SQLite file or sidecar")
                continue
            if rel == retired:
                if not stat.S_ISREG(info.st_mode) or digest_file(path)[0] != retired[len("metadata.retired-"):-len(".db")]:
                    raise RuntimeError("retired SQLite checksum mismatch")
                seen.add(rel)
                continue
            entry = expected.get(rel)
            if entry is None:
                raise RuntimeError("unexpected new file in restored tree")
            if entry["type"] == "dir":
                if not stat.S_ISDIR(info.st_mode):
                    raise RuntimeError("restored directory replaced")
            elif not stat.S_ISREG(info.st_mode) or digest_file(path) != (entry["sha256"], entry.get("size", 0)):
                raise RuntimeError("restored file checksum mismatch")
            seen.add(rel)
    if seen != set(expected) | {retired}:
        raise RuntimeError("restored file inventory differs")
    return len(expected)


def pilot(snapshot, work, binary, timeout):
    # Reject existing targets, including dangling symlinks, before creating
    # anything. Resolve ancestors to catch aliases into the source snapshot.
    if snapshot.is_symlink() or not snapshot.is_dir():
        raise ValueError("snapshot must be an existing real directory")
    snapshot = snapshot.resolve(strict=True)
    if work.exists() or work.is_symlink():
        raise ValueError("workspace must not exist")
    work = work.parent.resolve(strict=True) / work.name
    if overlap(snapshot, work):
        raise ValueError("snapshot and workspace must not overlap")
    binary = binary.resolve(strict=True)
    if not binary.is_file() or not os.access(binary, os.X_OK):
        raise ValueError("binary must be an executable regular file")
    os.umask(0o077)
    work.mkdir(mode=0o700)
    root = work / "restored"
    bundle = work / "cutover"
    rollback = work / "rollback"
    report = {"status": "running", "scope": "offline-copy-only", "steps": [],
              "live_vps_confirmed": False}
    write_report(work, report)

    def step(name, callback):
        started = time.monotonic()
        try:
            callback()
        except Exception:
            report["steps"].append({"name": name, "status": "failed",
                                    "seconds": round(time.monotonic() - started, 3)})
            write_report(work, report)
            raise
        report["steps"].append({"name": name, "status": "ok",
                                "seconds": round(time.monotonic() - started, 3)})
        write_report(work, report)

    def command(*args):
        # Diagnostics may contain paths from private archives. Keep them
        # only in the private workspace, never in the summary or stdout.
        with (work / "commands.log").open("ab") as log:
            subprocess.run(args, check=True, timeout=timeout, stdout=log, stderr=log,
                           stdin=subprocess.DEVNULL)

    def dbcheck(*args):
        command(str(binary), "dbcheck", *map(str, args))

    try:
        step("verify_source", lambda: dbcheck("--verify-full-snapshot-dir", snapshot))
        manifest = read_json(snapshot / MANIFEST)
        source_manifest_hash = digest_file(snapshot / MANIFEST)[0]
        size = sum(entry.get("size", 0) for entry in manifest["entries"] if entry["type"] == "file")
        # Restore + two full recovery snapshots. This lower bound does
        # not include SQL export, extra metadata backups or filesystem
        # overhead; ENOSPC must still be handled by the underlying tools.
        report["source_logical_bytes"] = size
        report["minimum_workspace_bytes"] = 3 * size
        write_report(work, report)
        if shutil.disk_usage(work).free < 3 * size:
            raise RuntimeError("insufficient space for three full copies")
        step("restore_detached", lambda: dbcheck("--restore-full-snapshot-dir", snapshot, "--restore-to", root))
        step("pin_json", lambda: dbcheck("--data-dir", root, "--pin-json-backend"))
        old_jobs = read_json(root / "jobs.json")
        old_imports = read_json(root / "imports.json")

        def export():
            if not (root / DB).exists():
                command(sys.executable, str(ROOT / "tools/sqlite_migrate.py"), "--data-dir", str(root),
                        "--output", str(root / DB))
            # Existing divergent SQLite is rejected by pin_json, not
            # overwritten or renamed here.
        step("export_sqlite", export)
        step("prepare_bundle", lambda: dbcheck("--data-dir", root, "--prepare-sqlite-bundle-dir", bundle))
        backup, full = bundle / "metadata", bundle / "full"
        step("activate_sqlite", lambda: dbcheck("--data-dir", root, "--activate-sqlite-primary",
             "--confirm-experimental-sqlite", "--recovery-dir", backup, "--cutover-full-snapshot-dir", full))
        if read_json(root / SELECTOR) != {"version": 1, "active": "sqlite"}:
            raise RuntimeError("SQLite activation did not persist its selector")
        step("audit_sqlite", lambda: dbcheck("--data-dir", root, "--audit-media"))
        step("snapshot_for_rollback", lambda: dbcheck("--data-dir", root, "--full-snapshot-dir", rollback))
        sql_hash = digest_file(root / DB)[0]
        step("rollback_json", lambda: dbcheck("--data-dir", root, "--rollback-sqlite-to-json",
             "--rollback-full-snapshot-dir", rollback))
        step("recover_idempotently", lambda: dbcheck("--data-dir", root, "--recover-sqlite-rollback"))

        def verify():
            report["unchanged_entries"] = verify_final_tree(root, manifest,
                "metadata.retired-" + sql_hash + ".db", old_jobs, old_imports)
            for path in (snapshot, full, rollback):
                dbcheck("--verify-full-snapshot-dir", path)
            dbcheck("--verify-backup-dir", backup)
            if digest_file(snapshot / MANIFEST)[0] != source_manifest_hash:
                raise RuntimeError("original snapshot manifest changed")
        step("verify_final_integrity", verify)
        report["status"] = "ok"
        write_report(work, report)
        print("Offline SQLite roundtrip passed. Private report:", work / "report.json")
        return 0
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, KeyError) as exc:
        report["status"] = "failed"
        report["error_type"] = type(exc).__name__
        write_report(work, report)
        print("Pilot stopped; workspace retained. Inspect private report and commands.log.", file=sys.stderr)
        return 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--snapshot", type=Path, required=True, help="verified full snapshot, not live data")
    parser.add_argument("--workspace", type=Path, required=True, help="new private directory outside the snapshot")
    parser.add_argument("--binary", type=Path, required=True, help="current boosty-downloader executable")
    parser.add_argument("--timeout", type=int, default=3600, help="per-command timeout in seconds")
    args = parser.parse_args()
    if args.timeout < 1:
        parser.error("timeout must be positive")
    try:
        return pilot(args.snapshot, args.workspace, args.binary, args.timeout)
    except (OSError, ValueError) as exc:
        print("Pilot refused:", type(exc).__name__, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
