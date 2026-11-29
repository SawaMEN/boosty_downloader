#!/usr/bin/env python3
"""Validate explicit human acceptance and exact CI attempt for stable release.

A checked issue is an operator attestation, not independently verified VPS
evidence. Never infer production readiness from synthetic test runs.
"""
import argparse
import json
import re

from release_gate import verified_main_attempt

CHECKS = (
    "VPS_NATIVE_DOCKER",
    "UPDATE_ROLLBACK_TLS",
    "LIVE_BOOSTY",
    "CDN_HLS_DASH",
    "CONCURRENT_ENOSPC",
    "BACKUP_RESTORE_ACL",
    "LARGE_LIBRARY",
    "SQLITE_PILOT",
    "BINARY_CHECKSUMS",
)


def validate_acceptance(issue, sha, repository, number):
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise ValueError("invalid SHA")
    if type(number) is not int or number <= 0 or issue.get("number") != number:
        raise ValueError("incorrect acceptance issue")
    if issue.get("html_url") != f"https://github.com/{repository}/issues/{number}":
        raise ValueError("acceptance report is not in this repository")
    if "pull_request" in issue or issue.get("state") != "closed" or issue.get("state_reason") != "completed":
        raise ValueError("acceptance report must be a completed closed issue")
    if issue.get("author_association") not in {"OWNER", "MEMBER", "COLLABORATOR"}:
        raise ValueError("acceptance report must be authored by a repository maintainer")
    body = issue.get("body")
    if not isinstance(body, str):
        raise ValueError("missing acceptance report")
    lines = body.splitlines()
    commits = [line for line in lines if line.startswith("commit:")]
    if commits != [f"commit: {sha}"]:
        raise ValueError("acceptance report is not for this exact SHA")
    for check in CHECKS:
        matches = [line for line in lines if re.match(r"^- \[[ xX]\] " + check + r"(?::|\s|$)", line)]
        if len(matches) != 1 or not matches[0].startswith(f"- [x] {check}: "):
            raise ValueError(f"missing explicit acceptance: {check}")
        if len(matches[0].split(": ", 1)[1].strip()) < 8:
            raise ValueError(f"missing evidence description: {check}")
    return True


def validate_release(version, sha, repository, number, issue, runs):
    if len(version) > 64 or not re.fullmatch(r"v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)", version):
        raise ValueError("stable version must be vX.Y.Z without leading zeros")
    validate_acceptance(issue, sha, repository, number)
    return verified_main_attempt(runs, sha, repository)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--version", required=True)
    p.add_argument("--sha", required=True)
    p.add_argument("--repository", required=True)
    p.add_argument("--issue-number", required=True, type=int)
    p.add_argument("--issue", required=True)
    p.add_argument("--runs", required=True)
    args = p.parse_args()
    try:
        with open(args.issue, encoding="utf-8") as stream:
            issue = json.load(stream)
        with open(args.runs, encoding="utf-8") as stream:
            runs = json.load(stream)
        run, attempt = validate_release(args.version, args.sha, args.repository, args.issue_number, issue, runs)
        print(f"{run}:{attempt}")
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as exc:
        p.exit(1, f"Stable release refused: {exc}\n")


if __name__ == "__main__":
    main()
