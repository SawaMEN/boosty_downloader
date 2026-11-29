import unittest

from release_gate import verified_main_attempt
from stable_release_gate import CHECKS, validate_release
from test_release_gate import SHA, REPO, run


def issue(**changes):
    result = {
        "number": 42, "html_url": f"https://github.com/{REPO}/issues/42",
        "state": "closed", "state_reason": "completed", "author_association": "OWNER",
        "body": f"commit: {SHA}\n" + "\n".join(f"- [x] {check}: test evidence description" for check in CHECKS),
    }
    result.update(changes)
    return result


class StableReleaseTests(unittest.TestCase):
    def validate(self, report=None, version="v1.2.3", runs=None):
        return validate_release(version, SHA, REPO, 42,
                                issue() if report is None else report,
                                {"workflow_runs": [run()]} if runs is None else runs)

    def test_accept_exact_sha_and_ci_attempt(self):
        self.assertEqual(self.validate(), (100, 1))
        self.assertEqual(self.validate(runs={"workflow_runs": [run(run_attempt=2)]}), (100, 2))

    def test_reject_invalid_versions(self):
        for version in ("dev", "1.2.3", "v01.2.3", "v1.2.3-rc1", "v1.2.3+build", "v1.2.3\n"):
            with self.subTest(version=version), self.assertRaises(ValueError):
                self.validate(version=version)

    def test_reject_wrong_issue_identity(self):
        for change in ({"number": 43}, {"state": "open"}, {"state_reason": "not_planned"},
                       {"author_association": "NONE"}, {"pull_request": {}},
                       {"html_url": "https://github.com/other/repo/issues/42"}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.validate(issue(**change))

    def test_reject_missing_or_unchecked_evidence(self):
        body = issue()["body"]
        for check in CHECKS:
            with self.subTest(check=check), self.assertRaises(ValueError):
                self.validate(issue(body=body.replace(f"- [x] {check}:", f"- [ ] {check}:")))
        with self.assertRaises(ValueError):
            self.validate(issue(body=body.replace("test evidence description", " ")))

    def test_reject_wrong_or_duplicate_commit_and_checks(self):
        body = issue()["body"]
        for bad in (body.replace(SHA, "b" * 40), body + f"\ncommit: {SHA}",
                    body + f"\n- [ ] {CHECKS[0]}: conflicting evidence"):
            with self.subTest(body=bad), self.assertRaises(ValueError):
                self.validate(issue(body=bad))

    def test_reject_latest_failed_attempt(self):
        with self.assertRaises(ValueError):
            self.validate(runs={"workflow_runs": [run(), run(run_attempt=2, conclusion="failure")]})

    def test_reject_invalid_ci_identity(self):
        for change in ({"id": 0}, {"run_attempt": 0}, {"run_attempt": "1"}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                verified_main_attempt({"workflow_runs": [run(**change)]}, SHA, REPO)


if __name__ == "__main__":
    unittest.main()
