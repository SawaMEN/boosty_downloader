#!/usr/bin/env python3
"""Read-only host diagnostics. Output contains no host addresses or credentials.

Run on the installed Linux host, not inside its application container.
This report is not a real acceptance attestation.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import ssl
import stat
import subprocess
import sys
import urllib.error
import urllib.request

ETC = Path("/etc/boosty-downloader")
DATA = Path("/var/lib/boosty-downloader")
BIN = Path("/usr/local/boosty-downloader/boosty-downloader")
VERSION = re.compile(r"(?:dev-[0-9a-f]{40}|edge-[0-9a-f]{12}|v[0-9]+\.[0-9]+\.[0-9]+)")
PENDING = ("native-update-pending", "docker-update-pending", "tls/.renew-pending")


def small_text(path, limit=65536):
    # Read only small regular files, not symlinks or blocking special files.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > limit:
            raise ValueError("invalid local file")
        raw = stream.read(limit + 1)
        if len(raw) != info.st_size or len(raw) > limit:
            raise ValueError("local file changed")
        return raw.decode("utf-8")


def parse_port(config):
    values = [line for line in config.splitlines() if line.startswith("BD_PORT=")]
    if len(values) != 1:
        raise ValueError("missing or ambiguous port")
    match = re.fullmatch(r'BD_PORT=(?:"([0-9]{1,5})"|([0-9]{1,5}))', values[0])
    if match is None:
        raise ValueError("invalid port")
    port = int(match[1] or match[2])
    if not 1 <= port <= 65535:
        raise ValueError("invalid port")
    return port


def run(args, data=None):
    try:
        return subprocess.run(args, input=data, stdout=subprocess.PIPE,
                              stderr=subprocess.DEVNULL, timeout=10, check=False)
    except (OSError, subprocess.SubprocessError):
        return None


def succeeded(result):
    return result is not None and result.returncode == 0


def cert_checks(etc):
    cert = str(etc / "tls/fullchain.pem")
    key = str(etc / "tls/privkey.pem")
    valid = run(["openssl", "x509", "-in", cert, "-noout", "-checkend", "0"])
    expires = run(["openssl", "x509", "-in", cert, "-noout", "-checkend", "604800"])
    public = run(["openssl", "x509", "-in", cert, "-pubkey", "-noout"])
    private = run(["openssl", "pkey", "-in", key, "-pubout", "-passin", "pass:"])
    return {"certificate_not_expired": succeeded(valid),
            "certificate_valid_for_7_days": succeeded(expires),
            "certificate_key_match": succeeded(public) and succeeded(private)
            and bool(public.stdout) and public.stdout == private.stdout}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def probe(port):
    # Deliberately only loopback, no proxy, no redirects, no cookies.
    # Certificate trust and public DNS/ACME are separate manual checks.
    context = ssl._create_unverified_context()
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}),
                                        NoRedirect(), urllib.request.HTTPSHandler(context=context))
    for host in ("127.0.0.1", "[::1]"):
        base = f"https://{host}:{port}"
        try:
            with opener.open(base + "/healthz", timeout=5) as response:
                healthy = response.status == 200 and json.loads(response.read(4097)) == {"status": "ok"}
            try:
                with opener.open(base + "/api/jobs", timeout=5) as response:
                    unauthorized = response.status == 401
            except urllib.error.HTTPError as error:
                unauthorized = error.code == 401
                error.close()
            return {"loopback_health": healthy, "anonymous_jobs_denied": unauthorized}
        except (OSError, ValueError):
            continue
    return {"loopback_health": False, "anonymous_jobs_denied": False}


def sha_file(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def private_regular(path):
    try:
        info = path.lstat()
        return stat.S_ISREG(info.st_mode) and info.st_mode & 0o077 == 0
    except OSError:
        return False


def inspect_host(etc=ETC, data=DATA, binary=BIN):
    report = {"schema": 1, "scope": "read-only-host-diagnostics",
              "real_acceptance_confirmed": False, "checks": {}, "observations": {}}
    checks, observations = report["checks"], report["observations"]
    try:
        info = platform.freedesktop_os_release()
        observations["distribution"] = "debian" if info.get("ID") == "debian" else "other"
        observations["debian_version"] = info.get("VERSION_ID") if info.get("ID") == "debian" and info.get("VERSION_ID") in ("12", "13") else "other"
    except OSError:
        observations["distribution"] = "unknown"
    arch = platform.machine()
    observations["architecture"] = {"x86_64": "amd64", "aarch64": "arm64"}.get(arch, "other")
    try:
        mode = small_text(etc / "mode", 64).strip()
    except (OSError, ValueError):
        mode = ""
    observations["mode"] = mode if mode in ("native", "docker") else "unknown"
    checks["installation_mode"] = mode in ("native", "docker")
    try:
        version = small_text(etc / "installed-release", 128).strip()
    except (OSError, ValueError):
        version = ""
    observations["installed_release_marker"] = version if VERSION.fullmatch(version) else "unknown"
    checks["release_marker_recognized"] = bool(VERSION.fullmatch(version))
    checks["no_pending_host_transaction"] = not any(os.path.lexists(etc / name) for name in PENDING)
    if mode == "native":
        checks["service_running"] = succeeded(run(["systemctl", "is-active", "--quiet", "boosty-downloader.service"]))
        try:
            checks["native_binary_present"] = binary.is_file() and os.access(binary, os.X_OK)
            if checks["native_binary_present"]:
                observations["native_binary_sha256"] = sha_file(binary)
        except OSError:
            checks["native_binary_present"] = False
    elif mode == "docker":
        result = run(["docker", "ps", "--filter", "label=com.docker.compose.project=boosty-downloader",
                      "--filter", "label=com.docker.compose.service=boosty-downloader", "--format", "{{.ID}}"])
        checks["service_running"] = succeeded(result) and bool(re.fullmatch(rb"[0-9a-f]{12,64}\n?", result.stdout))
    else:
        checks["service_running"] = False
    try:
        port = parse_port(small_text(etc / "environment"))
    except (OSError, ValueError):
        port = None
    checks["configured_port_valid"] = port is not None
    checks.update(probe(port) if port is not None else {"loopback_health": False, "anonymous_jobs_denied": False})
    checks.update(cert_checks(etc))
    checks["accounts_file_private"] = private_regular(data / "accounts.json")
    try:
        usage = shutil.disk_usage(data)
        observations["disk_free_bytes"] = usage.free
        observations["disk_total_bytes"] = usage.total
        checks["disk_space_observed"] = True
    except OSError:
        checks["disk_space_observed"] = False
    report["passed"] = sum(value is True for value in checks.values())
    report["total"] = len(checks)
    report["status"] = "ok" if report["passed"] == report["total"] else "attention"
    report["manual_checks_remaining"] = [
        "VPS_NATIVE_DOCKER", "UPDATE_ROLLBACK_TLS", "LIVE_BOOSTY", "CDN_HLS_DASH",
        "CONCURRENT_ENOSPC", "BACKUP_RESTORE_ACL", "LARGE_LIBRARY", "SQLITE_PILOT", "BINARY_CHECKSUMS"]
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.parse_args()
    report = inspect_host()
    print(json.dumps(report, indent=2))
    return 0 if report["status"] == "ok" else 1


if __name__ == "__main__":
    sys.exit(main())
