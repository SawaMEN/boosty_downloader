#!/usr/bin/env python3
"""Validate the exact CI artifacts before publishing the mutable dev release."""
import argparse
import hashlib
from pathlib import Path
import re
import stat

ARCHES = ("amd64", "arm64")
BINARIES = tuple(f"boosty-downloader-linux-{arch}" for arch in ARCHES)
CHECKSUMS = tuple(f"SHA256SUMS-{arch}" for arch in ARCHES)


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def require_inventory(folder, expected):
    if not stat.S_ISDIR(folder.lstat().st_mode):
        raise ValueError("artifact directory must be a real directory")
    if {p.name for p in folder.iterdir()} != set(expected):
        raise ValueError("unexpected or missing release artifacts")
    for name in expected:
        info = (folder / name).lstat()
        if not stat.S_ISREG(info.st_mode) or info.st_size == 0:
            raise ValueError(f"invalid artifact: {name}")


def prepare(folder, sha):
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise ValueError("invalid commit SHA")
    require_inventory(folder, BINARIES + CHECKSUMS)
    checks = []
    for name, check in zip(BINARIES, CHECKSUMS):
        path = folder / check
        if path.stat().st_size > 256:
            raise ValueError("oversized checksum record")
        raw = path.read_bytes()
        match = re.fullmatch(rb"([0-9a-f]{64})  " + re.escape(name.encode()) + rb"\n", raw)
        if match is None or digest(folder / name) != match[1].decode():
            raise ValueError(f"CI checksum mismatch: {name}")
        checks.append((name, match[1].decode()))
    # Compatibility aliases are checksum records only, not uploaded files.
    lines = [f"# commit {sha}"]
    lines += [f"{value}  {name}" for name, value in checks]
    lines.append("# compatibility aliases (not downloadable files); use --ignore-missing")
    lines += [f"{value}  {name.replace('boosty-downloader-', 'boosty-dbcheck-', 1)}"
              for name, value in checks]
    with (folder / "SHA256SUMS").open("x", encoding="ascii", newline="\n") as output:
        output.write("\n".join(lines) + "\n")
    for name in CHECKSUMS:
        (folder / name).unlink()


def compare(local, remote):
    expected = BINARIES + ("SHA256SUMS",)
    require_inventory(local, expected)
    require_inventory(remote, expected)
    for name in expected:
        if digest(local / name) != digest(remote / name):
            raise ValueError(f"published asset differs: {name}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("prepare")
    p.add_argument("folder", type=Path)
    p.add_argument("sha")
    p = sub.add_parser("compare")
    p.add_argument("local", type=Path)
    p.add_argument("remote", type=Path)
    args = parser.parse_args()
    try:
        if args.command == "prepare":
            prepare(args.folder, args.sha)
        else:
            compare(args.local, args.remote)
    except (OSError, ValueError) as exc:
        parser.exit(1, f"Release verification refused: {exc}\n")


if __name__ == "__main__":
    main()
