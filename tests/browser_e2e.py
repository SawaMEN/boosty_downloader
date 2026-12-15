#!/usr/bin/env python3
"""Offline browser E2E against the real HTTPS app, with only Boosty API fixtures.

The server uses an isolated temporary data directory. No credentials, post
contents or network requests are sent to a real Boosty account or VPS.
"""

import base64
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import socket
import ssl
import subprocess
import tempfile
import time
import unittest
import zipfile
from urllib.error import URLError
from urllib.parse import parse_qs, urlsplit
from urllib.request import urlopen

from playwright.sync_api import expect, sync_playwright

ADMIN_USER = "e2e-admin"
ADMIN_PASSWORD = "test-browser-password-123"

ARCHIVE_JOB_ID = "d1d2d3d4d5d6d7d8d9dadbdc"
ARCHIVE_REVISION_ID = "a1a2a3a4a5a6a7a8a9aaabac"
SECURITY_JOB_ID = "c1c2c3c4c5c6c7c8c9cacbcc"
ARCHIVE_MEMBER = "browser-member"
ARCHIVE_MEMBER_PASSWORD = "browser-member-password-123"


def seed_browser_archive(state):
    """Seed a finished, private archive and an older revision before startup.

    These files are local test data, not mocked responses from the archive API.
    The browser exercises real permissions, storage, ZIP generation and restore.
    """
    state.mkdir(mode=0o700, parents=True, exist_ok=True)

    def write(path, content):
        path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        path.write_bytes(content if isinstance(content, bytes) else content.encode("utf-8"))
        path.chmod(0o600)

    created = "2026-11-13T10:00:00Z"
    updated = "2026-11-14T10:00:00Z"
    job = {
        "id": ARCHIVE_JOB_ID, "ownerId": "admin",
        "author": "browserfixture", "postId": "archive-test",
        "url": "https://boosty.to/browserfixture/posts/archive-test",
        "title": "Latest browser fixture", "state": "done",
        "createdAt": created, "updatedAt": updated,
        "archiveUpdatedAt": updated, "doneFiles": 1, "totalFiles": 1,
    }
    security_job = dict(job, id=SECURITY_JOB_ID, postId="security-test",
                        title="Security fixture", doneFiles=2, totalFiles=2,
                        url="https://boosty.to/browserfixture/posts/security-test")
    write(state / "jobs.json", json.dumps({
        ARCHIVE_JOB_ID: job, SECURITY_JOB_ID: security_job,
    }).encode())
    base = state / "library" / "admin" / "browserfixture" / "archive-test"
    older = state / "revisions" / "admin" / "browserfixture" / "archive-test" / ARCHIVE_REVISION_ID

    def create_copy(path, title, marker, captured):
        media = ("MEDIA_" + marker).encode()
        manifest = {
            "title": title, "author": "browserfixture", "postId": "archive-test",
            "source": job["url"], "capturedAt": captured,
            "assets": [{
                "filename": "attachment.txt", "type": "file",
                "title": "Attachment", "size": len(media),
            }],
            "contentSha256": "PRIVATE_BROWSER_FINGERPRINT",
            "subscription": {
                "level": "PRIVATE_BROWSER_TIER", "paid": True,
                "observedAt": captured, "source": "boosty_subscriptions",
            },
            "commentsStatus": "не запрашивались",
        }
        write(path / "manifest.json", json.dumps(manifest).encode())
        write(path / "index.html", (
            '<!doctype html><html><body><h1>' + marker +
            '</h1><input id="plainText" class="archive-format-toggle" type="checkbox">'
            '<label for="plainText" class="archive-format-label">Обычный текст (без оформления)</label>'
            '<a href="media/attachment.txt">Attachment</a></body></html>'
        ))
        write(path / "media" / "attachment.txt", media)

    create_copy(base, "Latest browser fixture", "LATEST_BROWSER_ARCHIVE", updated)
    create_copy(older, "Older browser fixture", "OLDER_BROWSER_ARCHIVE", created)
    # Raw API payloads and incomplete media must never enter downloadable ZIPs.
    write(base / "post.json", '{"private":"RAW_BROWSER_CDN_SECRET"}')
    write(base / "media" / "unfinished.part", "PARTIAL_BROWSER_FILE")
    security = state / "library" / "admin" / "browserfixture" / "security-test"
    payloads = {
        "payload.html": b"<script>window.__unsafe_attachment=1</script>",
        "payload.svg": b'<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>',
    }
    write(security / "manifest.json", json.dumps({
        "title": security_job["title"], "author": security_job["author"],
        "postId": security_job["postId"], "capturedAt": updated,
        "assets": [{"filename": name, "type": "file", "size": len(data)}
                   for name, data in payloads.items()],
    }))
    write(security / "index.html", "<h1>Security fixture</h1>")
    for name, data in payloads.items():
        write(security / "media" / name, data)



def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


class BrowserE2E(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        binary = os.environ.get("BOOSTY_E2E_BIN")
        if not binary or not Path(binary).is_file():
            raise RuntimeError("BOOSTY_E2E_BIN must point to a built boosty-downloader")
        cls.tmp = tempfile.TemporaryDirectory(prefix="boosty-browser-e2e-")
        root = Path(cls.tmp.name)
        seed_browser_archive(root / "state")
        cls.browser = None
        cls.server = None
        try:
            cert, key = root / "cert.pem", root / "key.pem"
            subprocess.run(
                ["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                 "-keyout", str(key), "-out", str(cert), "-days", "1",
                 "-subj", "/CN=localhost"],
                check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                timeout=20,
            )
            cls.port = free_port()
            cls.url = "https://127.0.0.1:" + str(cls.port)
            env = os.environ.copy()
            env.update({
                "BD_LISTEN": "127.0.0.1:" + str(cls.port),
                "BD_DATA_DIR": str(root / "state"),
                "BD_ADMIN_USER": ADMIN_USER,
                "BD_ADMIN_PASSWORD": ADMIN_PASSWORD,
                "BD_SECRET_KEY": base64.b64encode(secrets.token_bytes(32)).decode(),
                "BD_TLS_CERT": str(cert),
                "BD_TLS_KEY": str(key),
            })
            cls.logs = (root / "server.log").open("wb")
            cls.server = subprocess.Popen(
                [binary], env=env, stdout=cls.logs, stderr=subprocess.STDOUT,
            )
            context = ssl._create_unverified_context()
            for _ in range(100):
                if cls.server.poll() is not None:
                    raise RuntimeError("server exited early: " + (root / "server.log").read_text(errors="replace"))
                try:
                    with urlopen(cls.url + "/healthz", context=context, timeout=1) as response:
                        if response.status == 200:
                            break
                except (OSError, URLError):
                    time.sleep(0.1)
            else:
                raise RuntimeError("server did not serve /healthz")
            cls.playwright = sync_playwright().start()
            browser_args = ["--no-sandbox"]
            local_binary = os.environ.get("BOOSTY_E2E_CHROMIUM")
            kwargs = {"headless": True, "args": browser_args}
            if local_binary:
                kwargs["executable_path"] = local_binary
            cls.browser = cls.playwright.chromium.launch(**kwargs)
        except Exception:
            cls.tearDownClass()
            raise

    @classmethod
    def tearDownClass(cls):
        if getattr(cls, "browser", None):
            cls.browser.close()
        if getattr(cls, "playwright", None):
            cls.playwright.stop()
        if getattr(cls, "server", None):
            cls.server.terminate()
            try:
                cls.server.wait(timeout=5)
            except subprocess.TimeoutExpired:
                cls.server.kill()
                cls.server.wait(timeout=5)
        if getattr(cls, "logs", None):
            cls.logs.close()
        if getattr(cls, "tmp", None):
            cls.tmp.cleanup()

    def setUp(self):
        # Request-mocking tests need direct page routes; PWA has a dedicated
        # browser context with service workers enabled.
        self.context = self.browser.new_context(ignore_https_errors=True, service_workers="block")
        self.page = self.context.new_page()
        self.page.set_default_timeout(12000)
        self.context.on("page", lambda new_page: new_page.close())

    def tearDown(self):
        self.context.close()

    def login(self):
        page = self.page
        page.goto(self.url, wait_until="domcontentloaded")
        expect(page.locator("#loginScreen")).to_be_visible()
        page.locator("#loginUser").fill(ADMIN_USER)
        page.locator("#loginPass").fill(ADMIN_PASSWORD)
        page.locator("#loginForm button[type=submit]").click()
        expect(page.locator("#appScreen")).to_be_visible()
        expect(page.locator("#loginScreen")).to_be_hidden()
        expect(page.locator("#userName")).to_have_text(ADMIN_USER)

    def open_setting(self, page, section):
        if not page.locator("#page-settings").is_visible():
            page.locator("#headerSettings").click()
        toggle = page.locator("#settingsIndexToggle")
        if toggle.is_visible() and toggle.get_attribute("aria-expanded") != "true":
            toggle.click()
        page.locator(f'[data-settings="{section}"]').click()

    def test_profile_changes_credentials_in_real_browser(self):
        self.login()
        headers = {"X-BD-Request": "1"}
        registration_url = self.url + "/api/admin/registration"
        previous = self.context.request.get(registration_url).json()["registrationOpen"]
        user = "profile-" + secrets.token_hex(5)
        renamed = user + "-new"
        password = "T3st!a"
        new_password = "N3w!ab"
        member = self.browser.new_context(ignore_https_errors=True)
        try:
            self.assertEqual(self.context.request.post(
                registration_url, headers=headers, data={"registrationOpen": True}).status, 200)
            self.assertEqual(member.request.post(
                self.url + "/api/account/register", headers=headers,
                data={"username": user, "password": password}).status, 201)
            page = member.new_page()
            page.goto(self.url, wait_until="domcontentloaded")
            expect(page.locator("#appScreen")).to_be_visible()
            before = member.request.get(self.url + "/api/account").json()
            self.assertEqual(page.locator('#navigation [data-page="profile"]').count(), 0)
            page.locator('#headerSettings').click()
            expect(page.locator("#settingsOverview")).to_be_visible()
            self.open_setting(page, "automation")
            expect(page.locator("#archivePreferences")).to_be_visible()
            expect(page.locator("#adminAutomationControls")).to_be_hidden()
            expect(page.locator('[data-settings="storage"]')).to_be_visible()
            expect(page.locator('[data-settings="video"]')).to_be_hidden()
            self.open_setting(page, "storage")
            expect(page.locator("#settingsStorageMeter")).to_be_visible()
            expect(page.locator("#adminStorageControls")).to_be_hidden()
            self.open_setting(page, "profile")
            expect(page.locator("#settingsProfile")).to_be_visible()
            expect(page.locator("#settingsServerSave")).to_be_hidden()
            expect(page.locator("#profileUsername")).to_have_value(user)
            page.locator("#profileCurrentPassword").fill(password)
            page.get_by_role("button", name="Boosty Downloader", exact=True).click()
            page.locator("#userName").click()
            expect(page.locator("#page-settings")).to_be_visible()
            expect(page.locator("#profileUsername")).to_have_value(user)
            expect(page.locator("#profileCurrentPassword")).to_have_value("")
            page.set_viewport_size({"width": 320, "height": 800})
            expect(page.locator("#userInitial")).to_be_visible()
            self.open_setting(page, "automation")
            page.locator("#userInitial").click()
            expect(page.locator("#profileUsername")).to_be_visible()
            self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
            page.set_viewport_size({"width": 1280, "height": 800})
            page.locator("#profileUsername").fill(renamed)
            page.locator("#profileCurrentPassword").fill(password)
            page.locator("#profileNewPassword").fill(new_password)
            page.locator("#profileConfirmPassword").fill("mismatched-password")
            page.locator("#profileSave").click()
            expect(page.locator("#profileError")).to_have_text("Новые пароли не совпадают.")
            page.locator("#profileConfirmPassword").fill(new_password)
            page.locator("#profileSave").click()
            expect(page.locator("#profileStatus")).to_contain_text("Изменения сохранены")
            expect(page.locator("#profileCurrentPassword")).to_have_value("")
            expect(page.locator("#userName")).to_have_text(renamed)
            after = member.request.get(self.url + "/api/account").json()
            self.assertEqual(before["id"], after["id"])
            self.assertFalse(after["admin"])
            page.locator("#logout").click()
            expect(page.locator("#loginScreen")).to_be_visible()
            page.locator("#loginUser").fill(renamed)
            page.locator("#loginPass").fill(new_password)
            page.locator("#loginForm button[type=submit]").click()
            expect(page.locator("#appScreen")).to_be_visible()
            expect(page.locator("#userName")).to_have_text(renamed)
        finally:
            member.close()
            self.context.request.post(
                registration_url, headers=headers, data={"registrationOpen": previous})

    def test_fresh_tab_opens_login_while_panel_assets_and_registration_are_pending(self):
        page = self.page
        pending = {}
        account_requests = []
        page.route(re.compile(r"/ui/admin\.js(?:\?|$)"), lambda route: pending.update(admin=route))
        page.route("**/api/public-config", lambda route: pending.update(config=route))
        page.on("request", lambda request: account_requests.append(request.url)
                if request.url.endswith("/api/account") else None)

        with page.expect_request("**/api/public-config"):
            page.goto(self.url, wait_until="commit")
        expect(page.locator("#loginScreen")).to_be_visible()
        expect(page.locator("#sessionScreen")).to_be_hidden()
        expect(page.locator("#submitLogin")).to_be_enabled()
        self.assertCountEqual(pending, ["admin", "config"])
        self.assertEqual(page.evaluate(
            "performance.getEntriesByType('navigation')[0].domContentLoadedEventStart"), 0)
        self.assertEqual(account_requests, [])

        page.locator("#loginUser").fill(ADMIN_USER)
        page.locator("#loginPass").fill(ADMIN_PASSWORD)
        with page.expect_response(self.url + "/api/account") as result:
            page.locator("#submitLogin").click()
        self.assertEqual(result.value.status, 200)
        expect(page.locator("#appScreen")).to_be_hidden()

        pending["admin"].continue_()
        pending["config"].continue_()
        expect(page.locator("#appScreen")).to_be_visible()
        self.assertEqual(account_requests, [self.url + "/api/account"])

    def test_cross_site_link_restores_a_strict_session_cookie(self):
        self.login()
        page = self.page
        another_site = self.url.replace("127.0.0.1", "localhost")
        page.route(another_site + "/", lambda route: route.fulfill(
            content_type="text/html", body=f'<a href="{self.url}/">Open panel</a>'))
        page.goto(another_site)
        with page.expect_response(lambda response: response.url == self.url + "/api/account") as result:
            page.get_by_role("link", name="Open panel").click()
        self.assertEqual(result.value.status, 200)
        expect(page.locator("#appScreen")).to_be_visible()
        expect(page.locator("#loginScreen")).to_be_hidden()

    def test_reloading_with_a_valid_session_never_displays_the_login_screen(self):
        self.login()
        page = self.page
        page.locator('#navigation [data-page="library"]').click()
        cookies_before = self.context.cookies()
        pending = []
        account_posts = []
        page.on("request", lambda req: account_posts.append(req.url)
                if req.method == "POST" and "/api/account/" in req.url else None)
        page.route("**/api/account", lambda route: pending.append(route))
        page.reload(wait_until="domcontentloaded")
        expect(page.locator("#sessionLoading")).to_be_visible()
        expect(page.locator("#loginScreen")).to_be_hidden()
        expect(page.locator("#appScreen")).to_be_hidden()
        self.assertEqual(len(pending), 1)
        pending.pop().continue_()
        expect(page.locator("#page-library")).to_be_visible()
        expect(page.locator("#sessionScreen")).to_be_hidden()
        expect(page.locator("#loginScreen")).to_be_hidden()
        self.assertEqual(self.context.cookies(), cookies_before)
        self.assertEqual(account_posts, [])

    def test_session_check_outage_offers_retry_without_showing_login(self):
        self.login()
        page = self.page
        page.route("**/api/account", lambda route: route.fulfill(
            status=503, content_type="application/json", body='{"error":"Сервис временно недоступен"}'))
        page.reload(wait_until="domcontentloaded")
        expect(page.locator("#sessionError")).to_have_text("Сервис временно недоступен")
        expect(page.locator("#loginScreen")).to_be_hidden()
        page.unroute("**/api/account")
        page.locator("#retrySession").click()
        expect(page.locator("#appScreen")).to_be_visible()
        expect(page.locator("#sessionScreen")).to_be_hidden()

    def test_session_recovers_when_ui_script_fails(self):
        self.login()
        page = self.page
        route_pattern = re.compile(r"/ui/admin\.js(?:\?|$)")
        page.route(route_pattern, lambda route: route.abort())
        page.reload(wait_until="domcontentloaded")
        expect(page.locator("#sessionFailure")).to_be_visible()
        expect(page.locator("#sessionLoading")).to_be_hidden()
        expect(page.locator("#appScreen")).to_be_hidden()
        page.unroute(route_pattern)
        page.locator("#retrySession").click()
        expect(page.locator("#appScreen")).to_be_visible()

    def test_ui_bundle_version_is_consistent(self):
        page = self.page
        page.goto(self.url, wait_until="domcontentloaded")
        assets = page.locator('script[src], link[rel="stylesheet"]').evaluate_all(
            "(nodes) => nodes.map(n => n.getAttribute('src') || n.getAttribute('href'))")
        versions = {parse_qs(urlsplit(asset).query).get("v", [""])[0] for asset in assets}
        self.assertEqual(len(versions), 1)
        self.assertRegex(next(iter(versions)), r"^[a-f0-9]{64}$")
        self.assertEqual(self.context.request.get(self.url + "/ui/app.js?v=obsolete").status, 409)

    def test_login_password_visibility_toggle(self):
        page = self.page
        page.goto(self.url, wait_until="domcontentloaded")
        password = page.locator("#loginPass")
        toggle = page.locator("#togglePassword")
        password.fill(ADMIN_PASSWORD)
        toggle.click()
        expect(password).to_have_attribute("type", "text")
        expect(toggle).to_have_accessible_name("Скрыть пароль")
        toggle.click()
        expect(password).to_have_attribute("type", "password")
        expect(password).to_have_value(ADMIN_PASSWORD)

    def test_login_with_blocked_local_storage(self):
        self.context.add_init_script("""
            Object.defineProperty(window, 'localStorage', {
                get() { throw new DOMException('Storage disabled', 'SecurityError'); }
            });
        """)
        self.login()

    def test_login_explains_missing_session_cookie(self):
        page = self.page
        page.route("**/api/account", lambda route: route.fulfill(
            status=401, content_type="application/json",
            body='{"error":"not authenticated"}'))
        page.goto(self.url, wait_until="domcontentloaded")
        page.locator("#loginUser").fill(ADMIN_USER)
        page.locator("#loginPass").fill(ADMIN_PASSWORD)
        page.locator("#loginForm button[type=submit]").click()
        expect(page.locator("#authError")).to_contain_text("браузер не сохранил сессию")
        expect(page.locator("#loginScreen")).to_be_visible()

    def test_login_navigation_logout_revokes_session(self):
        page = self.page
        page.goto(self.url)
        response = self.context.request.get(self.url + "/api/jobs")
        self.assertEqual(response.status, 401, "unauthenticated API must not return jobs")
        self.login()
        page.locator('#navigation [data-page="library"]').click()
        expect(page.locator("#page-library")).to_be_visible()
        expect(page.locator("#archiveSearchStatus")).to_contain_text("Найдено:")
        self.open_setting(page, "authors")
        expect(page.locator("#settingsAuthors")).to_be_visible()
        page.locator("#logout").click()
        expect(page.locator("#loginScreen")).to_be_visible()
        self.assertEqual(self.context.request.get(self.url + "/api/jobs").status, 401,
                         "logout must revoke the server session, not just hide the UI")
        page.reload()
        expect(page.locator("#loginScreen")).to_be_visible()

    def test_session_cookie_revocation_and_independent_login(self):
        self.login()
        cookies = [c for c in self.context.cookies() if c["name"] == "bd_session"]
        self.assertEqual(len(cookies), 1)
        cookie = cookies[0]
        self.assertTrue(cookie["secure"])
        self.assertTrue(cookie["httpOnly"])
        self.assertEqual(cookie["sameSite"], "Strict")
        self.assertNotIn("bd_session", self.page.evaluate("document.cookie"))
        replay = self.browser.new_context(ignore_https_errors=True)
        independent = self.browser.new_context(ignore_https_errors=True)
        self.addCleanup(replay.close)
        self.addCleanup(independent.close)
        replay.add_cookies(cookies)
        account = self.url + "/api/account"
        self.assertEqual(replay.request.get(account).status, 200)
        login = independent.request.post(
            self.url + "/api/account/login",
            headers={"X-BD-Request": "1"},
            data={"username": ADMIN_USER, "password": ADMIN_PASSWORD},
        )
        self.assertEqual(login.status, 200)
        # Browser-style cross-site state change and missing CSRF header fail.
        for headers in ({}, {"X-BD-Request": "1", "Sec-Fetch-Site": "cross-site"}):
            self.assertEqual(replay.request.post(
                self.url + "/api/account/logout", headers=headers,
            ).status, 403)
        self.assertEqual(replay.request.get(account).status, 200)
        self.page.locator("#logout").click()
        expect(self.page.locator("#loginScreen")).to_be_visible()
        self.assertEqual(replay.request.get(account).status, 401)
        self.assertEqual(independent.request.get(account).status, 200)
        self.assertEqual(independent.request.post(
            self.url + "/api/account/logout", headers={"X-BD-Request": "1"},
        ).status, 200)

    def test_unsafe_archive_attachments_download_without_execution(self):
        self.login()
        base = self.url + "/library/" + SECURITY_JOB_ID + "/"
        page = self.page
        page.goto(base + "index.html")
        expect(page.locator("h1")).to_have_text("Security fixture")
        for name in ("payload.html", "payload.svg"):
            media_url = base + "media/" + name
            response = self.context.request.get(media_url)
            self.assertEqual(response.status, 200)
            self.assertEqual(response.headers["content-type"], "application/octet-stream")
            self.assertTrue(response.headers["content-disposition"].startswith("attachment"))
            self.assertIn("sandbox", response.headers["content-security-policy"])
            self.assertEqual(response.headers["cross-origin-resource-policy"], "same-origin")
            self.assertEqual(response.headers["x-content-type-options"], "nosniff")
            # Clicking a real link must trigger a Chromium download, not
            # navigate the current origin to attacker-controlled HTML/SVG.
            page.evaluate("""url => {
                const a = document.createElement('a');
                a.id = 'unsafe-fixture'; a.href = url; a.textContent = 'Download';
                document.body.appendChild(a);
            }""", media_url)
            with page.expect_download() as event:
                page.locator("#unsafe-fixture").click()
            download = event.value
            self.assertEqual(download.suggested_filename, name)
            self.assertEqual(Path(download.path()).read_bytes(), response.body())
            self.assertEqual(page.url, base + "index.html")
            self.assertIsNone(page.evaluate("window.__unsafe_attachment || null"))
            page.locator("#unsafe-fixture").evaluate("node => node.remove()")

    def test_post_comments_and_catalog_escape_untrusted_text(self):
        page = self.page
        payload = '<img src=x onerror="window.__browser_xss=1">'
        source = "https://boosty.to/creator/posts/offline-fixture"

        def mock_post(route):
            route.fulfill(json={
                "title": payload, "author": "<svg onload=alert(1)>",
                "hasAccess": True, "source": source,
                "media": [], "comments": 2,
                "blocks": [
                    {"type": "header", "text": "Заголовок " + payload},
                    {"type": "text", "text": "Text before <script>bad()</script>"},
                    {"type": "unsupported", "text": "SECRET_UNSUPPORTED_RAW_BLOCK"},
                    {"type": "text", "text": "Text after", "runs": [{"text": "Text after", "bold": True}]},
                ],
            })

        def mock_comments(route):
            route.fulfill(json={
                "received": 2, "partial": True,
                "reason": "Boosty returned fewer replies",
                "comments": [{
                    "author": "Comment author " + payload,
                    "text": "Safe literal <script>blocked()</script>",
                    "createdAt": 0,
                    "replies": [{"author": "Child", "text": "Child reply", "replies": []}],
                }],
            })

        page.route(re.compile(r"/api/post[?]"), mock_post)
        page.route(re.compile(r"/api/comments[?]"), mock_comments)
        self.login()
        page.locator('#navigation [data-page="downloads"]').click()
        page.locator("#downloadAddPost").click()
        expect(page.locator("#postEntryDialog")).to_be_visible()
        expect(page.locator("#postUrl")).to_be_focused()
        page.locator("#postUrl").fill(source)
        page.locator("#openForm button[type=submit]").click()
        expect(page.locator("#postEntryDialog")).to_be_hidden()
        expect(page.locator("#postViewer")).to_be_visible()
        expect(page.locator("#postTitle")).to_have_text(payload)
        expect(page.locator("#postBlocks")).to_contain_text("Text after")
        expect(page.locator("#postBlocks")).to_contain_text("Неподдерживаемый блок Boosty")
        self.assertNotIn("SECRET_UNSUPPORTED_RAW_BLOCK", page.locator("#postBlocks").inner_text())
        self.assertEqual(page.locator("#postBlocks img, #postBlocks script").count(), 0,
                         "malicious post text must never create elements")

        # Comments are loaded automatically, and the same control can retry.
        expect(page.locator("#commentsArea")).to_contain_text("Boosty returned fewer replies")
        page.locator("#loadComments").click()
        expect(page.locator("#commentsArea")).to_contain_text("Boosty returned fewer replies")
        expect(page.locator("#commentsArea")).to_contain_text("Child reply")
        self.assertEqual(page.locator("#commentsArea .comment-item").count(), 2)
        self.assertEqual(page.locator("#commentsArea img, #commentsArea script").count(), 0)
        formatted = page.locator("#postBlocks strong").filter(has_text="Text after")
        expect(formatted).to_have_css("font-weight", "700")
        expect(page.locator("#postFormat")).to_have_count(0)

        def mock_catalog(route):
            route.fulfill(json={
                "page": 1, "pages": 1, "total": 1,
                "items": [{
                    "id": "aaaaaaaaaaaaaaaaaaaaaaaa",
                    "title": "Archived " + payload,
                    "url": source, "author": "creator", "postId": "offline-fixture",
                    "state": "done", "doneFiles": 0, "totalFiles": 0,
                    "createdAt": "2026-11-14T00:00:00Z",
                }],
            })

        page.route(re.compile(r"/api/catalog([?]|$)"), mock_catalog)
        page.locator('#navigation [data-page="library"]').click()
        expect(page.locator("#libraryJobs .job-title").filter(has_text="Archived " + payload)).to_have_count(1)
        self.assertEqual(page.locator("#libraryJobs img, #libraryJobs script").count(), 0)
        self.assertIsNone(page.evaluate("window.__browser_xss || null"))

    def test_header_reload_keyboard_settings_and_download_action(self):
        self.login()
        page = self.page
        page.reload()
        expect(page.locator("#appScreen")).to_be_visible()
        self.assertTrue(page.evaluate("document.activeElement === document.body"))
        wordmark = page.get_by_role("button", name="Boosty Downloader")
        expect(wordmark.locator(".logo")).to_have_count(0)
        page.keyboard.press("Tab")
        expect(wordmark).to_be_focused()
        expect(wordmark).to_have_css("outline-style", "solid")

        expect(page.get_by_role("heading", name="Архив Boosty", exact=True)).to_have_count(0)
        expect(page.locator("#page-home")).to_be_visible()
        page.locator('#headerSettings').click()
        expect(page.locator("#page-home")).to_be_hidden()
        expect(page.get_by_role("button", name="Загрузить с сервера")).to_have_count(0)
        self.open_setting(page, "storage")
        expect(page.locator("#adminStorageControls")).to_be_visible()
        expect(page.locator("#adminSavePolicy")).to_be_disabled()
        page.evaluate("window.scrollTo(0, document.documentElement.scrollHeight)")
        self.assertGreater(page.evaluate("window.scrollY"), 0)
        self.assertAlmostEqual(page.locator(".topbar").bounding_box()["y"], 0, delta=1)
        expect(page.locator(".topbar").get_by_role("button", name="Открыть публикацию")).to_have_count(0)
        page.locator("#settingsBack").click()
        page.locator('#navigation [data-page="downloads"]').click()
        page.locator("#downloadAddPost").click()
        expect(page.locator("#postUrl")).to_be_focused()
        page.keyboard.press("Escape")
        wordmark.click()
        expect(page.locator("#page-home")).to_be_visible()
        expect(page.locator("#page-home h1")).to_have_css("outline-style", "none")

    def test_pwa_manifest_and_private_cache_isolation(self):
        # The isolated fixture uses a self-signed certificate. Chromium's
        # service-worker registration requires explicit certificate handling.
        # Do not change production TLS or the other browser test contexts.
        self.context.close()
        kwargs = {"headless": True, "args": ["--no-sandbox", "--ignore-certificate-errors"]}
        local_binary = os.environ.get("BOOSTY_E2E_CHROMIUM")
        if local_binary:
            kwargs["executable_path"] = local_binary
        browser = self.playwright.chromium.launch(**kwargs)
        self.addCleanup(browser.close)
        self.context = browser.new_context(ignore_https_errors=True, service_workers="allow")
        self.page = self.context.new_page()
        self.page.set_default_timeout(12000)
        page = self.page
        self.login()
        manifest = page.request.get(self.url + "/ui/manifest.webmanifest")
        self.assertEqual(manifest.status, 200)
        data = manifest.json()
        self.assertEqual(data["display"], "standalone")
        self.assertEqual(data["scope"], "/")
        for icon in data["icons"]:
            response = page.request.get(self.url + icon["src"])
            self.assertEqual(response.status, 200)
            raw = response.body()
            self.assertEqual(raw[:8], b"\x89PNG\r\n\x1a\n")
            size = int(icon["sizes"].split("x")[0])
            self.assertEqual(int.from_bytes(raw[16:20], "big"), size)
            self.assertEqual(int.from_bytes(raw[20:24], "big"), size)
        page.wait_for_function("() => navigator.serviceWorker && navigator.serviceWorker.controller")
        self.assertEqual(page.evaluate("async () => await caches.keys()"), [])
        self.assertEqual(page.evaluate("async () => (await fetch('/api/account')).status"), 200)
        page.locator('#headerSettings').click()
        self.open_setting(page, "profile")
        expect(page.locator("#pwaInstallApp")).to_be_visible()
        page.set_viewport_size({"width": 320, "height": 740})
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
        self.context.set_offline(True)
        try:
            self.assertEqual(page.evaluate("async () => {try{await fetch('/api/account',{cache:'no-store'});return false}catch{return true}}"), True)
            page.goto(self.url + "/", wait_until="domcontentloaded")
            expect(page.locator("h1")).to_have_text("Нет связи с сервером")
            self.assertEqual(page.evaluate("async () => await caches.keys()"), [])
        finally:
            self.context.set_offline(False)
        page.goto(self.url + "/", wait_until="domcontentloaded")
        expect(page.locator("#appScreen")).to_be_visible()

    def test_settings_replace_sidebar_and_return_to_previous_page(self):
        self.login()
        page = self.page
        page.locator('#navigation [data-page="library"]').click()
        expect(page.locator("#mainMenu")).to_be_visible()
        expect(page.locator("#settingsMenu")).to_be_hidden()
        page.locator("#headerSettings").click()
        expect(page.locator("#mainMenu")).to_be_hidden()
        expect(page.locator("#sidebar #settingsMenu")).to_be_visible()
        self.open_setting(page, "storage")
        expect(page.locator("#mainMenu")).to_be_hidden()
        page.locator("#settingsBack").click()
        expect(page.locator("#page-library")).to_be_visible()
        expect(page.locator("#mainMenu")).to_be_visible()
        expect(page.locator("#settingsMenu")).to_be_hidden()
        page.locator("#headerSettings").click()
        page.reload()
        expect(page.locator("#sidebar #settingsMenu")).to_be_visible()
        page.locator("#settingsBack").click()
        expect(page.locator("#page-library")).to_be_visible()
        page.set_viewport_size({"width": 390, "height": 844})
        page.locator("#headerSettings").click()
        page.locator("#settingsIndexToggle").click()
        expect(page.locator("#settingsMenu")).to_be_visible()
        expect(page.locator("#mainMenu")).to_be_hidden()
        page.locator('[data-settings="profile"]').click()
        expect(page.locator("#settingsProfile")).to_be_visible()
        expect(page.locator("#sidebar")).to_be_hidden()
        page.locator("#settingsBackMobile").click()
        expect(page.locator("#page-library")).to_be_visible()
        page.locator("#mobileMenu").click()
        expect(page.locator("#mainMenu")).to_be_visible()
        expect(page.locator("#settingsMenu")).to_be_hidden()

    def test_mobile_navigation_on_real_ui(self):
        self.context.close()
        self.context = self.browser.new_context(
            ignore_https_errors=True, viewport={"width": 390, "height": 844},
            is_mobile=True, has_touch=True,
        )
        self.page = self.context.new_page()
        self.page.set_default_timeout(12000)
        self.login()
        page = self.page
        page.locator("#mobileMenu").click()
        expect(page.locator("#sidebar")).to_have_class(re.compile(r"(^| )open( |$)"))
        expect(page.locator("#homeFeedSelected")).to_have_attribute("aria-pressed", "true")
        expect(page.locator("#homeFeedAuthorSearch")).to_be_visible()
        expect(page.locator("#navigation button")).to_have_count(3)
        page.locator('#navigation [data-page="library"]').click()
        expect(page.locator("#page-library")).to_be_visible()
        expect(page.locator("#sidebar")).not_to_have_class(re.compile(r"(^| )open( |$)"))

    def test_mobile_drawer_focus_and_all_sections_at_narrow_width(self):
        page = self.page
        page.set_viewport_size({"width": 320, "height": 740})
        self.login()
        menu = page.locator("#mobileMenu")
        menu.click()
        expect(page.locator("#closeSidebar")).to_be_focused()
        self.assertTrue(page.locator("#mainContent").evaluate("(node) => node.inert"))
        page.keyboard.press("Shift+Tab")
        expect(page.locator(".storage-link")).to_be_focused()
        page.keyboard.press("Tab")
        expect(page.locator("#closeSidebar")).to_be_focused()
        page.keyboard.press("Escape")
        expect(menu).to_be_focused()
        self.assertFalse(page.locator("#mainContent").evaluate("(node) => node.inert"))

        for section in ("library", "shared", "downloads"):
            with self.subTest(section=section):
                menu.click()
                page.locator(f'#navigation [data-page="{section}"]').click()
                expect(page.locator(f"#page-{section} .page-heading h1")).to_be_focused()
                self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))

        page.locator("#headerSettings").click()
        for section in ("boosty", "authors", "events", "storage"):
            with self.subTest(settings=section):
                self.open_setting(page, section)
                expect(page.locator(f'[data-settings-panel="{section}"]')).to_be_visible()
                expect(page.locator("#settingsIndexToggle")).to_have_attribute("aria-expanded", "false")
                self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))

        page.get_by_role("button", name="Boosty Downloader", exact=True).click()
        expect(page.locator("#page-home")).to_be_visible()

    def test_feed_keeps_the_latest_author_and_pages_the_loaded_results(self):
        self.login()
        page = self.page
        pending = []
        queries = []

        def result(title, *, has_more=False):
            return {"hasMore": has_more, "nextOffset": "next" if has_more else "",
                    "posts": [{"title": title, "url": "https://boosty.to/current/posts/" + title.lower().replace(" ", "-"),
                               "publishTime": 1700000000 if has_more else 1700000001000, "mediaCount": 0,
                               "comments": 0, "hasAccess": True}]}

        def respond(route):
            query = parse_qs(urlsplit(route.request.url).query)
            queries.append(query)
            if query["author"] == ["previous"]:
                pending.append(route)
            elif query.get("offset"):
                route.fulfill(json=result("Following page"))
            else:
                route.fulfill(json=result("Current results", has_more=True))

        page.route(re.compile(r"/api/feed[?]"), respond)
        lookup = page.locator("#homeFeedAuthorSearch")
        lookup.fill("current")
        lookup.press("Enter")
        expect(page.locator("#homeFeedTitle")).to_have_text("current")
        page.locator("#homeFeedArchive").click()
        expect(page.locator("#feedResults")).to_contain_text("Current results")
        author = page.locator("#feedAuthor")
        author.fill("previous")
        with page.expect_request(re.compile(r"/api/feed[?]")):
            author.press("Enter")
        expect(page.locator("#feedStatus")).to_have_text("Загружаем публикации…")
        author.fill("current")
        author.press("Enter")
        expect(page.locator("#feedResults")).to_contain_text("Current results")
        with page.expect_response(lambda response: "author=previous" in response.url):
            pending.pop().fulfill(json=result("Stale results"))
        author.fill("draft")
        page.locator("#feedMore").click()
        expect(page.locator("#feedResults .feed-title")).to_have_text(
            ["Following page", "Current results"])
        self.assertEqual(queries[-1], {"author": ["current"], "offset": ["next"]})

    def test_home_feed_merges_pages_and_remembers_selected_authors(self):
        page = self.page
        page.route("**/api/auth", lambda route: route.fulfill(json={"connected": True}))
        page.route("**/api/feed/sources", lambda route: route.fulfill(json={"public": ["public-fixture"], "saved": []}))
        page.route("**/api/feed/sources?*", lambda route: route.fulfill(json=[]))
        page.route("**/api/feed/subscriptions", lambda route: route.fulfill(json={"authors": [
            {"title": "Первый автор", "blog": "first", "avatar": "/api/author-avatar/first?v=fixture"},
            {"title": "Второй автор", "blog": "second"},
            {"title": "Третий автор", "blog": "third"},
        ]}))
        avatar = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jA0kAAAAASUVORK5CYII=")
        page.route("**/api/author-avatar/first?*", lambda route: route.fulfill(content_type="image/png", body=avatar))

        def post(author, number, title):
            return {"url": f"https://boosty.to/{author}/posts/{number}", "title": title,
                    "publishTime": (1700000000 + number) * (1000 if author == "second" else 1),
                    "hasAccess": True, "comments": 0}

        def feed(route):
            query = parse_qs(urlsplit(route.request.url).query)
            author = query["author"][0]
            if author == "first" and "offset" not in query:
                posts = [post(author, n, f"Первый {n}") for n in range(25, 5, -1)]
                route.fulfill(json={"posts": posts, "hasMore": True, "nextOffset": "older"})
            elif author == "first":
                route.fulfill(json={"posts": [post(author, 5, "Первый 5"), post(author, 4, "Первый 4")]})
            elif author == "second":
                route.fulfill(json={"posts": [post(author, 27, "Второй 27"), post(author, 1, "Второй 1")]})
            elif author == "public-fixture":
                route.fulfill(json={"posts": [post(author, 30, "Открытый пост")]})
            else:
                route.fulfill(json={"posts": [post(author, 28, "Третий 28"), post(author, 2, "Третий 2")]})

        page.route(re.compile(r"/api/feed[?]"), feed)
        page.route(re.compile(r"/api/post[?]"), lambda route: route.fulfill(json={
            "title": "Третий 28", "author": "third", "source": "https://boosty.to/third/posts/28",
            "hasAccess": False, "media": [], "blocks": [], "comments": 0,
        }))
        self.login()
        cards = page.locator("#homeFeedResults .feed-card")
        titles = cards.locator(".feed-title")
        expect(titles).to_have_count(24)
        expect(titles.first).to_have_text("Третий 28")
        expect(titles.last).to_have_text("Первый 4")
        expect(cards.first.locator(".feed-avatar")).to_have_text("T")
        expect(cards.nth(1).locator(".feed-avatar")).to_have_text("S")
        first_photo = cards.nth(2).locator(".feed-avatar img")
        expect(first_photo).to_have_js_property("naturalWidth", 1)
        expect(cards.nth(2).locator(".feed-avatar span")).to_be_hidden()
        page.locator("#homeFeedMore").click()
        expect(titles).to_have_count(26)
        expect(titles.last).to_have_text("Второй 1")
        cards.first.click()
        expect(page.locator("#postTitle")).to_have_text("Третий 28")
        page.locator("#backToFeed").click()
        expect(cards.first).to_be_focused()
        expect(cards).to_have_count(26)

        expect(page.locator("#homeFeedSelected")).to_have_attribute("aria-pressed", "true")
        expect(page.locator("#homeFeedChoices")).to_contain_text("Публичные авторы")
        page.locator("#homeFeedAuthorSearch").fill("Первый")
        page.get_by_role("button", name="Убрать из выбранных: Первый автор").click()
        expect(titles).to_have_text(["Третий 28", "Второй 27", "Третий 2", "Второй 1"])
        page.reload()
        expect(titles).to_have_text(["Третий 28", "Второй 27", "Третий 2", "Второй 1"])
        page.locator("#homeFeedAll").click()
        expect(titles).to_have_count(24)
        expect(titles.first).to_have_text("Открытый пост")
        page.locator(".feed-source-link").filter(has_text="@public-fixture").click()
        expect(titles).to_have_text(["Открытый пост"])
        page.locator("#homeFeedSelected").click()
        expect(titles).to_have_text(["Третий 28", "Второй 27", "Третий 2", "Второй 1"])

    def test_public_feed_works_without_a_boosty_session_and_storage_stays_in_sidebar(self):
        page = self.page
        page.route("**/api/auth", lambda route: route.fulfill(json={"connected": False}))
        page.route("**/api/feed/sources", lambda route: route.fulfill(json={"public": ["public-creator"], "saved": []}))
        def public_feed(route):
            slug = parse_qs(urlsplit(route.request.url).query)["author"][0]
            route.fulfill(json={"authorName": "Автор " + slug, "posts": [{
                "title": "Пост " + slug, "url": f"https://boosty.to/{slug}/posts/fixture",
                "publishTime": 1700000000, "hasAccess": True,
            }]})
        page.route(re.compile(r"/api/feed[?]"), public_feed)

        self.login()
        expect(page.locator("#homeFeedSelected")).to_have_attribute("aria-pressed", "true")
        expect(page.locator("#homeFeedChoices")).to_contain_text("@public-creator")
        expect(page.locator("#homeFeedResults .feed-card")).to_have_count(0)
        page.locator("#homeFeedAll").click()
        expect(page.locator("#homeFeedResults .feed-title")).to_have_text("Пост public-creator")
        search = page.locator("#homeFeedAuthorSearch")
        search.fill("https://boosty.to/another-public")
        search.press("Enter")
        expect(page.locator("#homeFeedResults .feed-title")).to_have_text("Пост another-public")
        expect(page.locator("#homeFeedTitle")).to_have_text("Автор another-public")
        storage = page.locator(".sidebar-storage")
        self.assertAlmostEqual(storage.bounding_box()["y"] + storage.bounding_box()["height"],
                               page.viewport_size["height"] - 12, delta=4)
        storage.get_by_role("button", name="Хранилище").click()
        expect(page.locator("#settingsStorage")).to_be_visible()

    def test_player_seeks_and_switches_quality_at_the_same_position(self):
        page = self.page
        source = "https://boosty.to/creator/posts/video-fixture"
        # A tiny twelve-second VP8 clip keeps the test independent of CDN and codecs installed on CI hosts.
        clip = base64.b64decode(
            "GkXfo59ChoEBQveBAULygQRC84EIQoKEd2VibUKHgQJChYECGFOAZwEAAAAAAAMZEU2bdLpNu4tTq4QVSalmU6yBoU27i1Or"
            "hBZUrmtTrIHWTbuMU6uEElTDZ1OsggEjTbuMU6uEHFO7a1OsggMD7AEAAAAAAABZAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
            "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAVSalmsCrX"
            "sYMPQkBNgIxMYXZmNjEuNy4xMDNXQYxMYXZmNjEuNy4xMDNEiYhAx3AAAAAAABZUrmvIrgEAAAAAAAA/14EBc8WIqbX9FTUo"
            "AamcgQAitZyDdW5kiIEAhoVWX1ZQOIOBASPjg4Q7msoA4JCwgRC6gRCagQJVsIRVuYEBElTDZ/tzc59jwIBnyJlFo4dFTkNP"
            "REVSRIeMTGF2ZjYxLjcuMTAzc3PWY8CLY8WIqbX9FTUoAalnyKFFo4dFTkNPREVSRIeUTGF2YzYxLjE5LjEwMSBsaWJ2cHhn"
            "yKFFo4hEVVJBVElPTkSHkzAwOjAwOjEyLjAwMDAwMDAwMAAfQ7Z1QK/ngQCjo4EAAIAQAgCdASoQABAAAEcIhYWImYSIAgIA"
            "DA1gAP7/q1CAo5mBA+gAsQEAARAQABgAMD/0DAAAAP7/q1CAo5mBB9AAsQEAARAQABgAMD/0DAAAAP7/q1CAo5mBC7gAsQEA"
            "ARAQABgAMD/0DAAAAP7/q1CAo5mBD6AAsQEAARAQABgAMD/0DAAAAP7/q1CAo5mBE4gAsQEAARAQABgAMD/0DAAAAP7/q1CA"
            "H0O2dUCl54IXcKOZgQAAALEBAAEQEAAYADA/9AwAAAD+/6tQgKOYgQPoAJEBAAEQEBRgAMD/0DAAAP7/q1CAo5mBB9AAsQEA"
            "ARAQABgAMD/0DAAAAP7/q1CAo5mBC7gAsQEAARAQABgAMD/0DAAAAP7/q1CAo5mBD6AAsQEAARAQABgAMD/0DAAAAP7/q1CA"
            "o5mBE4gAsQEAARAQABgAMD/0DAAAAP7/q1CAHFO7a5G7j7OBALeK94EB8YIBo/CBAw=="
        )

        def stream(route):
            headers = {"Accept-Ranges": "bytes"}
            start, end = 0, len(clip) - 1
            byte_range = re.fullmatch(r"bytes=([0-9]+)-([0-9]*)", route.request.headers.get("range", ""))
            if byte_range:
                start = int(byte_range[1])
                end = min(end, int(byte_range[2])) if byte_range[2] else end
                headers["Content-Range"] = f"bytes {start}-{end}/{len(clip)}"
            route.fulfill(status=206 if byte_range else 200, headers=headers,
                          content_type="video/webm", body=clip[start:end + 1])

        page.route(re.compile(r"/api/stream[?]"), stream)
        page.route(re.compile(r"/api/post[?]"), lambda route: route.fulfill(json={
            "title": "Видео с главами", "author": "creator", "postId": "video-fixture",
            "source": source, "hasAccess": True, "comments": 0,
            "media": [{"index": 0, "title": "Тестовое видео", "type": "ok_video",
                       "qualities": ["full_hd", "medium"],
                       "chapters": [{"seconds": 0, "title": "Начало"}, {"seconds": 5, "title": "Середина"}]},
                      {"index": 1, "type": "ok_video", "qualities": ["high"]}],
            "blocks": [{"type": "ok_video", "index": 0}, {"type": "text", "text": "Перейти к 0:05",
                        "runs": [{"text": "Перейти к "}, {"text": "0:05", "seek": {"index": 0, "seconds": 5}}]},
                       {"type": "ok_video", "index": 1}],
        }))
        page.route(re.compile(r"/api/comments[?]"), lambda route: route.fulfill(json={"comments": [], "received": 0}))
        self.login()
        page.locator('#navigation [data-page="downloads"]').click()
        page.locator("#downloadAddPost").click()
        page.locator("#postUrl").fill(source)
        page.locator("#openForm button[type=submit]").click()
        player = page.locator('#postBlocks [data-video-index="0"] media-player')
        expect(player).to_be_visible()
        video = player.locator("video")
        page.wait_for_function("() => document.querySelector('#postBlocks media-player video')?.readyState >= 1")
        expect(player.locator("media-video-layout")).to_be_visible()
        page.locator(".video-time-link").click()
        page.wait_for_function("() => document.querySelector('#postBlocks media-player video').currentTime >= 5")
        expect(page.locator(".video-chapter[aria-current]")).to_contain_text("Середина")
        self.assertAlmostEqual(video.evaluate("node => { node.pause(); return node.currentTime; }"), 5, delta=0.8)
        page.wait_for_function("""() => {
            const player = document.querySelector('#postBlocks media-player');
            return player.paused && player.state.canPlay && !player.state.seeking;
        }""")
        expect(player.locator(".vds-time-slider .vds-slider-thumb")).to_have_css("opacity", "1")
        expect(page.locator("#postBlocks .video-toolbar select")).to_have_count(0)

        settings = player.get_by_role("button", name="Настройки", exact=True)
        settings.click()
        expect(settings).to_have_attribute("aria-expanded", "true")
        quality = page.get_by_role("menuitemradio", name="480p", exact=True)
        expect(quality).to_be_visible()
        speed = page.get_by_role("slider", name="Скорость", exact=True)
        expect(speed).to_be_visible()
        speed.press("Shift+ArrowRight")
        page.wait_for_function("() => document.querySelector('#postBlocks media-player video').playbackRate === 1.5")
        quality.click()
        page.wait_for_function("""() => {
            const video = document.querySelector('#postBlocks media-player video');
            return video.readyState >= 1 && video.currentSrc.includes('quality=medium') && video.currentTime >= 5;
        }""")
        self.assertAlmostEqual(video.evaluate("node => node.currentTime"), 5, delta=0.8)
        self.assertEqual(video.evaluate("node => node.playbackRate"), 1.5)
        self.assertTrue(video.evaluate("node => node.paused"))
        expect(quality).to_have_attribute("aria-checked", "true")
        if settings.get_attribute("aria-expanded") == "true":
            settings.click()
        page.locator(".video-time-link").click()
        page.wait_for_function("""() => {
            const player = document.querySelector('#postBlocks media-player');
            return !player.paused && !player.querySelector('.vds-controls').hasAttribute('data-visible');
        }""")
        expect(player.locator(".vds-time-slider .vds-slider-thumb")).to_be_visible()
        video.evaluate("node => node.pause()")
        page.set_viewport_size({"width": 390, "height": 800})
        expect(player.locator("media-video-layout")).to_have_attribute("data-sm", "")
        settings.click()
        expect(quality).to_have_attribute("aria-checked", "true")
        speed.press("ArrowRight")
        expect(video).to_have_js_property("playbackRate", 1.75)
        settings.click()
        single = page.locator('#postBlocks [data-video-index="1"] media-player')
        single.get_by_role("button", name="Настройки", exact=True).click()
        expect(page.locator(".vds-menu-section-value").get_by_text("720p", exact=True)).to_be_visible()
        expect(page.locator("#postBlocks .video-toolbar .video-quality-label")).to_have_count(0)

    def test_subscription_filter_preserves_details_and_respects_batch_limit(self):
        page = self.page
        page.route("**/api/auth", lambda route: route.fulfill(json={"connected": True}))
        page.route("**/api/settings", lambda route: route.fulfill(json={"maxImportPosts": 100}))
        page.route("**/api/subscriptions", lambda route: route.fulfill(json={"authors": [
            {"title": f"Author {index:02}", "blog": f"author{index:02}", "paid": True}
            for index in range(25)
        ]}))
        pending = []
        page.route("**/api/subscriptions/import", lambda route: pending.append(route))
        self.login()
        self.open_setting(page, "authors")
        page.locator("#pickSubscriptions").click()
        expect(page.locator(".subscription-choice")).to_have_count(25)
        page.locator(".subscription-choice").first.check()
        page.locator("#subscriptionSearch").fill("Author 2")
        expect(page.locator(".subscription-choice")).to_have_count(5)
        expect(page.locator("#subscriptionList")).to_contain_text("Платная подписка")
        page.locator("#subscriptionSelectAll").click()
        expect(page.locator("#subscriptionSelected")).to_contain_text("6 из 20")
        page.locator("#subscriptionSearch").clear()
        page.locator("#subscriptionSelectAll").click()
        expect(page.locator(".subscription-choice:checked")).to_have_count(20)
        expect(page.locator(".subscription-choice:not(:checked):disabled")).to_have_count(5)

        with page.expect_request("**/api/subscriptions/import"):
            page.locator("#subscriptionSubmit").click()
        expect(page.locator("#subscriptionSearch")).to_be_disabled()
        expect(page.locator("#subscriptionSubmit")).to_be_disabled()
        self.assertEqual(len(pending[0].request.post_data_json["authors"]), 20)
        pending.pop().fulfill(json={"imports": []})
        expect(page.locator("#subscriptionDialog")).to_be_hidden()

    def test_shared_catalog_recovers_when_the_last_page_disappears(self):
        self.login()
        page = self.page
        catalog_pages = []

        def catalog(route):
            current = int(parse_qs(urlsplit(route.request.url).query)["page"][0])
            catalog_pages.append(current)
            page_count = 2 if len(catalog_pages) == 1 else 1
            route.fulfill(json={"page": current, "pages": page_count,
                                "total": 21 if page_count == 2 else 1, "items": []})

        page.route(re.compile(r"/api/catalog[?]scope=shared"), catalog)
        page.locator('[data-page="shared"]').click()
        expect(page.locator("#sharedPageInfo")).to_have_text("Страница 1 из 2")
        page.locator("#sharedNext").click()
        expect(page.locator("#sharedSearchStatus")).to_have_text("Найдено: 1")
        self.assertEqual(catalog_pages, [1, 2, 1])
        expect(page.locator("#sharedNext")).to_be_hidden()

    def test_settings_load_error_can_be_retried_in_place(self):
        self.login()
        page = self.page
        page.route("**/api/admin/policy", lambda route: route.fulfill(
            status=503, json={"error": "Сервер временно недоступен"}))
        page.locator('[data-page="settings"]').click()
        self.open_setting(page, "automation")
        expect(page.locator("#adminPolicyStatus")).to_have_text("Сервер временно недоступен")
        expect(page.locator("#adminSavePolicy")).to_be_hidden()
        page.unroute("**/api/admin/policy")
        page.locator("#adminRetryPolicy").click()
        expect(page.locator("#adminAutomationControls")).to_be_visible()
        expect(page.locator("#adminSavePolicy")).to_be_disabled()
        expect(page.locator("#adminPolicyFeedback")).to_be_hidden()

    def test_download_queue_and_settings_on_mobile(self):
        self.page.set_viewport_size({"width": 390, "height": 844})
        self.login()
        page = self.page
        page.locator("#mobileMenu").click()
        page.locator('#navigation [data-page="downloads"]').click()
        expect(page.locator("#page-downloads")).to_be_visible()
        expect(page.locator("#downloadCenterFilter")).to_have_value("active")

        page.locator("#headerSettings").click()
        expect(page.locator("#settingsOverview")).to_be_visible()
        self.open_setting(page, "automation")
        expect(page.locator("#adminAutomationControls")).to_be_visible()
        expect(page.locator("#adminSavePolicy")).to_be_disabled()
        expect(page.locator("#settingsAutomation")).to_be_visible()
        expect(page.locator("#archivePreferences")).to_be_visible()
        self.open_setting(page, "profile")
        expect(page.locator("#settingsProfile")).to_be_visible()
        expect(page.locator("#adminSavePolicy")).to_be_hidden()
        self.open_setting(page, "automation")
        page.locator("#adminSyncHours").fill("36")
        self.open_setting(page, "storage")
        expect(page.locator("#settingsStorage")).to_be_visible()
        expect(page.locator("#settingsAutomation")).to_be_hidden()
        self.open_setting(page, "automation")
        expect(page.locator("#adminSyncHours")).to_have_value("36")
        expect(page.locator("#settingsSaveStatus")).to_contain_text("1")
        page.locator("#settingsDiscardChanges").click()
        expect(page.locator("#adminSyncHours")).not_to_have_value("36")
        self.assertTrue(page.evaluate(
            "() => document.documentElement.scrollWidth === innerWidth"
        ))

    def test_settings_search_finds_controls_and_presets_remain_drafts(self):
        self.login()
        page = self.page
        page.locator("#headerSettings").click()
        expect(page.locator("#settingsOverview")).to_be_visible()
        page.locator("#settingsSearch").fill("потоки загрузки")
        expect(page.locator(".settings-nav button:visible")).to_have_count(1)
        page.locator("#settingsSearch").press("Enter")
        expect(page.locator("#settingsPerformance")).to_be_visible()
        workers = page.locator("#adminArchiveWorkers")
        initial = workers.input_value()
        page.locator('[data-download-preset="fast"]').click()
        expect(workers).to_have_value("4")
        expect(page.locator("#adminSegmentWorkers")).to_have_value("3")
        expect(page.locator("#settingsSaveStatus")).to_contain_text("Несохранённые")
        page.locator("#settingsDiscardChanges").click()
        expect(workers).to_have_value(initial)
        expect(page.locator("#adminSavePolicy")).to_be_disabled()


    def test_download_workspace_filters_selection_and_details(self):
        self.login()
        page = self.page
        fixture = [
            {"id": "a" * 24, "title": "Alpha video", "author": "alpha", "state": "running",
             "doneFiles": 2, "totalFiles": 4, "createdAt": "2026-11-15T10:00:00Z"},
            {"id": "b" * 24, "title": "Beta archive", "author": "beta", "state": "done",
             "doneFiles": 1, "totalFiles": 1, "createdAt": "2026-11-14T10:00:00Z"},
        ]
        page.route("**/api/jobs", lambda route: route.fulfill(json=fixture))
        page.route("**/api/downloads/progress", lambda route: route.fulfill(json={}))
        page.route("**/api/jobs/" + "b" * 24 + "/manifest",
                   lambda route: route.fulfill(json={"assets": [{"filename": "video.mp4", "type": "ok_video", "size": 1024}]}))
        page.locator('#navigation [data-page="downloads"]').click()
        rows = page.locator("#downloadTableBody tr")
        expect(rows).to_have_count(1)
        page.locator("#downloadCenterFilter").select_option("all")
        expect(rows).to_have_count(2)
        first = rows.first
        first.locator("input").check()
        expect(page.locator("#downloadSelectedCount")).to_have_text("Выбрано: 1")
        expect(page.locator("#downloadBulkStop")).to_be_enabled()
        page.locator("#refreshDownloadCenter").click()
        expect(first.locator("input")).to_be_checked()
        page.locator("#downloadSearch").fill("Beta")
        expect(rows).to_have_count(1)
        rows.first.locator(".download-name").click()
        expect(page.locator("#downloadDetailTitle")).to_have_text("Beta archive")
        page.locator('[data-download-tab="files"]').click()
        expect(page.locator("#downloadDetailContent")).to_contain_text("video.mp4")
        page.locator("#downloadSearch").fill("")
        page.locator("#downloadSelectPage").check()
        expect(page.locator("#downloadSelectedCount")).to_have_text("Выбрано: 2")
        page.locator("#downloadClearSelection").click()
        expect(page.locator("#downloadSelectedCount")).to_have_text("Выбрано: 0")
        page.set_viewport_size({"width": 390, "height": 844})
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))

    def test_theme_selection_persistence_and_system_mode(self):
        self.login()
        page = self.page
        root = page.locator("html")
        expect(root).to_have_attribute("data-theme", "dark")
        page.locator('#headerSettings').click()
        self.open_setting(page, "profile")
        picker = page.locator("#appTheme")
        picker.select_option("light")
        expect(root).to_have_attribute("data-theme", "light")
        self.assertEqual(page.evaluate("getComputedStyle(document.documentElement).colorScheme"), "light")
        self.assertEqual(page.locator('meta[name="theme-color"]').get_attribute("content"), "#f3f5f9")
        page.reload(wait_until="domcontentloaded")
        expect(root).to_have_attribute("data-theme", "light")
        expect(page.locator("#appScreen")).to_be_visible()
        page.locator('#headerSettings').click()
        self.open_setting(page, "profile")
        expect(picker).to_have_value("light")
        page.emulate_media(color_scheme="dark")
        picker.select_option("system")
        expect(root).to_have_attribute("data-theme", "dark")
        page.emulate_media(color_scheme="light")
        expect(root).to_have_attribute("data-theme", "light")
        page.set_viewport_size({"width": 320, "height": 740})
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
        picker.select_option("dark")
        expect(root).to_have_attribute("data-theme", "dark")

    def test_job_events_filter_and_export(self):
        self.login()
        page = self.page
        headers = {"X-BD-Request": "1"}
        jobs = self.context.request.get(self.url + "/api/jobs").json()
        job = next(j for j in jobs if j["id"] == ARCHIVE_JOB_ID)
        previous = {"category": job.get("category", ""), "tags": job.get("tags", [])}
        endpoint = self.url + "/api/jobs/" + ARCHIVE_JOB_ID + "/labels"
        try:
            response = self.context.request.put(endpoint, headers=headers,
                                                data={"category": "Event browser fixture", "tags": []})
            self.assertEqual(response.status, 200)
            self.open_setting(page, "events")
            page.locator("#jobEventKind").select_option("labels")
            page.locator("#jobEventID").fill(ARCHIVE_JOB_ID)
            expect(page.locator("#jobEventList .job-event-row").first).to_contain_text("Изменены метки")
            with page.expect_download() as download:
                page.locator("#exportJobEvents").click()
            with open(download.value.path(), encoding="utf-8-sig") as file:
                rows = file.read()
            self.assertIn(ARCHIVE_JOB_ID + ";labels;", rows)
            self.assertNotIn("Event browser fixture", rows)
            self.assertNotIn(SECURITY_JOB_ID, rows)
            page.set_viewport_size({"width": 320, "height": 740})
            self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
        finally:
            self.context.request.put(endpoint, headers=headers, data=previous)

    def test_archive_labels_edit_filter_and_bulk(self):
        self.login()
        page = self.page
        headers = {"X-BD-Request": "1"}
        ids = [ARCHIVE_JOB_ID, SECURITY_JOB_ID]
        # Restore the shared fixture after the test so ordering does not
        # affect other browser scenarios.
        original = self.context.request.get(self.url + "/api/jobs").json()
        previous = {j["id"]: {"category": j.get("category", ""), "tags": j.get("tags", [])}
                    for j in original if j["id"] in ids}
        def restore():
            for job_id, labels in previous.items():
                response = self.context.request.put(self.url + "/api/jobs/" + job_id + "/labels",
                                                    headers=headers, data=labels)
                self.assertEqual(response.status, 200)
        try:
            page.locator('#navigation [data-page="library"]').click()
            row = page.locator("#libraryJobs .inventory-row").filter(has_text="Latest browser fixture")
            expect(row).to_be_visible()
            row.locator("summary").click()
            row.get_by_role("button", name="Категория и теги", exact=True).click()
            page.locator("#archiveCategoryEdit").fill("E2E Video")
            page.locator("#archiveTagsEdit").fill("E2E Keep, E2E Drop")
            page.locator("#archiveLabelsSubmit").click()
            expect(page.locator("#archiveLabelsDialog")).not_to_be_visible()
            expect(row).to_contain_text("#E2E Keep")
            page.locator("#archiveCategoryFilter").fill("e2e video")
            expect(page.locator("#archiveSearchStatus")).to_have_text("Найдено: 1")
            expect(page.locator("#archiveCategoryOptions option[value='E2E Video']")).to_have_count(1)
            page.locator("#archiveTagFilter").fill("missing-e2e")
            expect(page.locator("#archiveSearchStatus")).to_have_text("Найдено: 0")
            page.locator('#navigation [data-page="downloads"]').click()
            page.locator("#downloadCenterFilter").select_option("done")
            for title in ("Latest browser fixture", "Security fixture"):
                page.locator("#downloadTableBody tr").filter(has_text=title).locator("input[type=checkbox]").check()
            page.locator("#downloadBulkLabels").click()
            expect(page.locator("#archiveLabelsTitle")).to_have_text("Выбрано архивов: 2")
            page.locator("#archiveBatchSetCategory").check()
            page.locator("#archiveCategoryEdit").fill("E2E Batch")
            page.locator("#archiveTagsEdit").fill("E2E Added")
            page.locator("#archiveDropTags").fill("e2e drop")
            page.locator("#archiveLabelsSubmit").click()
            expect(page.locator("#archiveLabelsDialog")).not_to_be_visible()
            page.reload(wait_until="domcontentloaded")
            expect(page.locator("#appScreen")).to_be_visible()
            jobs = self.context.request.get(self.url + "/api/jobs").json()
            records = {j["id"]: j for j in jobs}
            for job_id in ids:
                self.assertEqual(records[job_id]["category"], "E2E Batch")
                self.assertIn("E2E Added", records[job_id]["tags"])
            self.assertIn("E2E Keep", records[ARCHIVE_JOB_ID]["tags"])
            self.assertNotIn("E2E Drop", records[ARCHIVE_JOB_ID]["tags"])
        finally:
            restore()

    def test_adaptive_download_poll_and_conditional_snapshot(self):
        self.login()
        page = self.page
        self.assertEqual(page.evaluate("jobsPollDelay('downloads',true)"), 3000)
        self.assertEqual(page.evaluate("jobsPollDelay('downloads',false)"), 15000)
        self.assertEqual(page.evaluate("jobsPollDelay('library',false)"), 30000)
        self.assertEqual(page.evaluate("jobsPollDelay('downloads',true,4)"), 48000)
        self.assertEqual(page.evaluate("jobsPollDelay('settings',true)"), 0)
        fixture = [{"id": "c" * 24, "title": "Idle archive", "author": "creator",
                    "state": "done", "doneFiles": 1, "totalFiles": 1,
                    "createdAt": "2026-11-15T10:00:00Z"}]
        requests = []
        progress = []

        def snapshot(route):
            tag = route.request.headers.get("if-none-match")
            requests.append(tag)
            if tag == '"fixture-v1"':
                route.fulfill(status=304, headers={"ETag": '"fixture-v1"'})
            else:
                route.fulfill(json=fixture, headers={"ETag": '"fixture-v1"'})

        page.route("**/api/jobs", snapshot)
        page.route("**/api/downloads/progress",
                   lambda route: (progress.append(1), route.fulfill(json={})))
        page.locator('#navigation [data-page="downloads"]').click()
        page.locator("#downloadCenterFilter").select_option("all")
        expect(page.locator("#downloadTableBody")).to_contain_text("Idle archive")
        page.evaluate("async () => {if(jobsRequest)await jobsRequest;await refreshJobs({poll:true})}")
        self.assertIn('"fixture-v1"', requests)
        count = len(progress)
        page.evaluate("async () => {if(jobsRequest)await jobsRequest;await refreshJobs({poll:true})}")
        self.assertEqual(len(progress), count)
        expect(page.locator("#downloadTableBody")).to_contain_text("Idle archive")

    def test_download_statistics_periods_and_csv(self):
        self.login()
        page = self.page
        page.locator('#navigation [data-page="downloads"]').click()
        page.locator("#downloadSpeedHistory summary").click()
        page.locator("#downloadSpeedPeriod").select_option("10")
        page.evaluate("""() => {
            const now=Date.now();
            downloadRateHistory=[{time:now-600000+1000,rate:1024},
                {time:now-9000,rate:3072},{time:now-6000,rate:null},
                {time:now-3000,rate:0}];
            drawDownloadGraph();
        }""")
        expect(page.locator("#downloadGraphSummary")).to_contain_text("Мин.: 0 Б/с")
        expect(page.locator("#downloadGraphSummary")).to_contain_text("макс.: 3.0 КиБ/с")
        stats = page.evaluate("downloadRateStats([{rate:1024},{rate:null},{rate:3072}])")
        self.assertEqual(stats, {"min": 1024, "max": 3072, "mean": 2048, "count": 2})
        page.locator("#downloadSpeedPeriod").select_option("3")
        self.assertEqual(page.evaluate("downloadRateWindow().points.some(p=>p.rate===1024)"), False)
        page.locator("#downloadTrafficHistory summary").click()
        page.locator("#downloadTrafficPeriod").select_option("7")
        page.evaluate("""() => {
            downloadTrafficHistory={today:'2026-12-12',historyStart:'2026-12-10',
                daily:[{day:'2026-12-10',bytes:1024},{day:'2026-12-12',bytes:2048}]};
            drawDownloadTrafficHistory();
        }""")
        expect(page.locator("#downloadTrafficBars .download-traffic-column")).to_have_count(7)
        expect(page.locator("#downloadTrafficBars .unknown")).to_have_count(4)
        expect(page.locator("#downloadTrafficSummary")).to_contain_text("3/7")
        self.assertEqual(page.evaluate("downloadTrafficPoints(downloadTrafficHistory,7).map(p=>p.value)"),
                         [None, None, None, None, 1024, 0, 2048])
        with page.expect_download() as download:
            page.locator("#downloadTrafficExport").click()
        self.assertEqual(download.value.suggested_filename, "download-traffic-7days.csv")
        with open(download.value.path(), encoding="utf-8-sig") as file:
            csv = file.read()
        self.assertIn("2026-12-06;;unknown;no", csv)
        self.assertIn("2026-12-11;0;recorded;no", csv)
        page.set_viewport_size({"width": 390, "height": 844})
        self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))

    def test_personal_storage_meter_and_admin_quota(self):
        self.login()
        page = self.page
        expect(page.locator("#sidebarStorageValue")).to_contain_text("∞")
        page.locator('#headerSettings').click()
        self.open_setting(page, "users")
        expect(page.locator("#settingsUsers")).to_be_visible()
        row = page.locator("#usersStorageReport .user-storage-row").first
        expect(row).to_be_visible()
        row.locator("input").fill("12")
        row.get_by_role("button", name="Сохранить").click()
        expect(page.locator("#sidebarStorageValue")).to_contain_text("12")
        expect(page.locator("#usersStorageReport .user-storage-row").first.locator("input")).to_have_value("12")

    def test_author_and_boosty_drawers(self):
        self.login()
        page = self.page
        self.open_setting(page, "authors")
        page.locator("#openAuthorEntry").click()
        expect(page.locator("#saveAuthorInput")).to_be_focused()
        page.locator("#saveAuthorInput").fill("browserdrawer")
        page.locator("#saveAuthorForm button[type=submit]").click()
        expect(page.locator("#authorEntryDialog")).to_be_hidden()
        expect(page.locator("#savedAuthors")).to_contain_text("browserdrawer")

        self.open_setting(page, "boosty")
        page.locator("#openBoostyEntry").click()
        expect(page.locator("#boostyLoginValue")).to_be_visible()
        page.locator("#boostyLoginValue").fill("fixture-value")
        page.keyboard.press("Escape")
        expect(page.locator("#boostyEntryDialog")).to_be_hidden()
        expect(page.locator("#boostyLoginValue")).to_have_value("")


    def test_video_setup_progress_and_verified_profile(self):
        self.login()
        page = self.page
        run = "a" * 32
        queued = []
        def setup(route):
            if route.request.method == "POST":
                queued.append(True)
                route.fulfill(status=202, json={"runId": run})
            else:
                route.fulfill(json={"available": True, "pendingRunId": "",
                                    "status": {"runId": run, "state": "updated",
                                               "detail": "Пакеты установлены"} if queued else {}})
        page.route("**/api/admin/video/setup", setup)
        page.route("**/api/admin/video?probe=1", lambda route: route.fulfill(json={
            "hardware": {"profile": {"backend": "cpu", "codec": "h264", "verified": True}},
            "diagnostics": {}, "archives": [], "jobs": {}}))
        page.on("dialog", lambda dialog: dialog.accept())
        page.locator('#headerSettings').click()
        self.open_setting(page, "video")
        expect(page.locator("#adminVideoSetup")).to_be_enabled()
        page.locator("#adminVideoSetup").click()
        expect(page.locator("#adminVideoSetupStatus")).to_contain_text("подтверждён CPU / H264")
        self.assertEqual(len(queued), 1)

    def test_boosty_single_field_connection(self):
        self.login()
        page = self.page
        submitted = []
        def auth(route):
            if route.request.method == "POST":
                submitted.append(route.request.post_data_json)
                route.fulfill(status=502, json={"error": "Boosty не подтвердил ключ"})
            else:
                route.fulfill(json={"connected": False})
        page.route("**/api/auth", auth)
        self.open_setting(page, "boosty")
        page.locator("#openBoostyEntry").click()
        expect(page.locator("#boostyLoginValue")).to_be_visible()
        expect(page.locator('#boostyEntryDialog a[href="https://boosty.to/"]')).to_be_visible()
        page.locator("#boostyNoKey summary").click()
        self.assertEqual(page.locator("#boostyNoKey p").inner_text(), (
            "Официальный способ выдачи ключей сторонним загрузчикам не подтверждён.\n"
            "Обычный вход на сайте сам по себе ключ не выдаёт.\n"
            "Уточните у поддержки Boosty, можно ли подключить стороннее приложение к вашему аккаунту."
        ))
        expect(page.locator("#copyBoostyAddress")).to_have_count(0)
        expect(page.locator("#copyBoostySupportRequest")).to_have_count(0)
        expect(page.locator('#boostyEntryDialog a[href="https://boosty.to/knowledge-base/ru"]')).to_have_count(0)
        page.locator("#connectBoostyValue").click()
        expect(page.locator("#boostyFeedback")).to_contain_text("Вставьте готовый ключ")
        page.locator("#boostyLoginValue").fill(json.dumps({"accessToken": "fixture-key"}))
        page.locator("#connectBoostyValue").click()
        expect(page.locator("#boostyFeedback")).to_contain_text("Boosty не подтвердил ключ")
        self.assertEqual(submitted[0]["method"], "verified")
        self.assertEqual(submitted[0]["accessToken"], "fixture-key")
        # Synthetic exported key; unrelated fields must not leave the browser.
        supplied = base64.b64encode(json.dumps({
            "authorization": "Bearer fixture-exported-key",
            "expires_in": int(time.time() * 1000) + 600000,
            "full_cookie": "synthetic-unrelated-data",
        }).encode()).decode()
        page.locator("#boostyLoginValue").fill(supplied)
        page.locator("#connectBoostyValue").click()
        expect(page.locator("#boostyFeedback")).to_contain_text("Boosty не подтвердил ключ")
        self.assertEqual(submitted[1], {
            "method": "verified", "accessToken": "fixture-exported-key",
            "refreshToken": "", "deviceId": "",
        })
        page.keyboard.press("Escape")
        expect(page.locator("#boostyEntryDialog")).to_be_hidden()
        page.locator("#openBoostyEntry").click()
        expect(page.locator("#boostyLoginValue")).to_have_value("")
        expect(page.locator("#boostyPublicBrowse")).to_have_count(0)
        self.assertEqual(len(submitted), 2)

    def test_update_controls_follow_host_status(self):
        page = self.page
        root = Path(self.tmp.name) / "state"
        marker = root / "update-web-ready"
        request = root / "update-request.txt"
        status = root / "update-status.json"
        marker.touch()
        try:
            self.login()
            page.locator('#headerSettings').click()
            self.open_setting(page, "updates")
            expect(page.locator("#adminUpdateCheck")).to_be_enabled()
            expect(page.locator("#adminUpdateInterval")).to_be_hidden()
            page.locator("#updateSchedule summary").click()
            interval = page.locator("#adminUpdateInterval")
            expect(interval).to_be_visible()
            expect(interval).to_have_value("86400")
            for seconds in ("30", "60", "300", "3600", "86400"):
                interval.select_option(seconds)
                expect(interval).to_have_value(seconds)
            interval.select_option("30")
            with page.expect_response(lambda response: response.url.endswith("/api/admin/policy")
                                      and response.request.method == "PUT") as saved:
                page.locator("#adminSavePolicy").click()
            self.assertEqual(saved.value.json()["updates"]["checkSeconds"], 30)
            expect(page.locator("#updateScheduleSummary")).to_contain_text("Раз в 30 секунд")
            interval.select_option("86400")
            page.locator("#adminSavePolicy").click()
            expect(page.locator("#updateScheduleSummary")).to_contain_text("Раз в сутки")
            page.locator("#updateSchedule summary").click()
            page.locator("#adminUpdateCheck").click()
            expect(page.locator("#adminUpdateReport")).to_contain_text("Запрос передан")
            self.assertTrue(request.read_text().startswith("check "))
            run_id = request.read_text().split()[1]
            candidate = root / ".browser-update-status"
            candidate.write_text(json.dumps({
                "state": "available", "runId": run_id, "channel": "dev",
                "installed": "dev-current", "latest": "dev-" + "b" * 40,
                "latestSha": "b" * 40, "manifestSha": "c" * 64,
            }))
            candidate.replace(status)
            request.unlink()
            expect(page.locator("#adminUpdateApply")).to_be_enabled()
            notice = page.get_by_role("button", name="Доступно обновление")
            tooltip = notice.locator(".update-notice-tooltip")
            expect(notice).to_be_visible()
            expect(tooltip).to_be_hidden()
            notice.hover()
            expect(tooltip).to_be_visible()
            expect(tooltip).to_have_text("Доступно обновление")
            satellite = notice.locator(".update-notice-satellite")
            expect(satellite).to_have_css("animation-name", "update-orbit")
            page.emulate_media(reduced_motion="reduce")
            expect(satellite).to_have_css("animation-name", "none")
            page.get_by_role("button", name="Boosty Downloader", exact=True).click()
            expect(tooltip).to_be_hidden()
            page.locator("#headerSettings").focus()
            page.keyboard.press("Tab")
            expect(notice).to_be_focused()
            expect(tooltip).to_be_visible()
            page.keyboard.press("Enter")
            expect(page.locator("#updateConfirmDialog")).to_be_visible()
            expect(page.locator("#settingsUpdates")).to_be_visible()
            expect(page.locator("#updateInstalled")).to_have_text("dev-current")
            expect(page.locator("#updateLatest")).to_have_text("dev-" + "b" * 12)
            expect(page.locator("#updateConfirmDetail")).to_contain_text("b" * 40)
            expect(page.locator("#updateProgress")).to_be_hidden()

            page.set_viewport_size({"width": 320, "height": 800})
            self.assertTrue(page.evaluate("document.documentElement.scrollWidth === innerWidth"))
            expect(page.locator("#cancelUpdateAction")).to_be_focused()
            page.keyboard.press("Escape")
            expect(page.locator("#updateConfirmDialog")).to_be_hidden()
            self.assertFalse(request.exists())

            page.locator("#adminUpdateApply").click()
            page.locator("#confirmUpdateAction").click()
            expect(page.locator("#adminUpdateReport")).to_contain_text("Запрос передан")
            fields = request.read_text().split()
            self.assertEqual(fields[0], "apply")
            self.assertEqual(fields[2:], ["dev", "dev-" + "b" * 40, "b" * 40, "c" * 64])
            candidate.write_text(json.dumps({
                "state": "held", "runId": request.read_text().split()[1], "channel": "dev",
                "installed": "dev-current", "latest": "dev-" + "b" * 40, "autoApplyHeld": True,
                "latestSha": "b" * 40, "manifestSha": "c" * 64,
            }))
            candidate.replace(status)
            request.unlink()
            expect(page.locator("#adminUpdateReport")).to_contain_text("Автоустановка пропущена")
            expect(page.locator("#updateNotice")).to_be_hidden()
            expect(page.locator("#adminUpdateApply")).to_be_enabled()

            # Switching policy must hide the result of a previous channel.
            page.locator("#updateSchedule summary").click()
            channel = page.locator("#adminUpdateChannel")
            expect(channel).to_have_value("dev")
            channel.select_option("stable")
            with page.expect_response(lambda response: response.url.endswith("/api/admin/policy")
                                      and response.request.method == "PUT") as saved:
                page.locator("#adminSavePolicy").click()
            self.assertEqual(saved.value.json()["updates"]["channel"], "stable")
            expect(page.locator("#adminUpdateApply")).to_be_hidden(timeout=20000)
            expect(page.locator("#updateLatest")).to_have_text("—")
            expect(page.locator("#updateNotice")).to_be_hidden()
            expect(page.locator("#updateDetail")).to_contain_text("Выполните новую проверку")
            expect(page.locator("#updateChannelLink")).to_have_text(re.compile("Выпуски Stable"))
            channel.select_option("dev")
            with page.expect_response(lambda response: response.url.endswith("/api/admin/policy")
                                      and response.request.method == "PUT") as saved:
                page.locator("#adminSavePolicy").click()
            self.assertEqual(saved.value.json()["updates"]["channel"], "dev")
        finally:
            for path in (marker, request, status):
                path.unlink(missing_ok=True)


    def test_share_dialog_blocks_stale_controls_and_retries(self):
        self.login()
        page = self.page
        page.set_viewport_size({"width": 320, "height": 740})
        page.locator("#mobileMenu").click()
        page.locator('#navigation [data-page="library"]').click()
        archive = page.locator("#libraryJobs .job-item").filter(has_text="Latest browser fixture")
        security = page.locator("#libraryJobs .job-item").filter(has_text="Security fixture")
        expect(archive).to_have_count(1)
        requests = []
        pending = []

        def shares(route):
            if route.request.method != "GET":
                requests.append(route.request.method)
                route.fulfill(status=500, json={"error": "Unexpected mutation"})
                return
            pending.append(route)

        page.route(re.compile(r"/api/jobs/[^/]+/shares$"), shares)
        archive.locator("summary").click()
        archive.get_by_role("button", name="Поделиться").click()
        expect(page.locator("#shareEveryone")).to_be_disabled()
        expect(page.locator("#shareUsername")).to_be_disabled()
        expect(page.locator("#shareParticipants")).to_contain_text("Загружаем")
        page.wait_for_function("() => document.querySelector('#shareDialog').open")
        for _ in range(20):
            if pending:
                break
            page.wait_for_timeout(50)
        self.assertEqual(len(pending), 1)
        page.locator("#closeShare").click()
        security.locator("summary").click()
        security.get_by_role("button", name="Поделиться").click()
        for _ in range(20):
            if len(pending) == 2:
                break
            page.wait_for_timeout(50)
        self.assertEqual(len(pending), 2)
        pending[1].fulfill(status=503, json={"error": "Временная ошибка"})
        expect(page.locator("#shareRetry")).to_be_visible()
        expect(page.locator("#shareEveryone")).to_be_disabled()
        pending[0].fulfill(json={"everyone": True, "users": ["old-archive-user"]})
        expect(page.locator("#shareParticipants")).not_to_contain_text("old-archive-user")
        expect(page.locator("#shareEveryone")).not_to_be_checked()
        page.locator("#shareRetry").click()
        for _ in range(20):
            if len(pending) == 3:
                break
            page.wait_for_timeout(50)
        self.assertEqual(len(pending), 3)
        pending[2].fulfill(json={"everyone": False, "users": ["current-user"]})
        expect(page.locator("#shareParticipants")).to_contain_text("current-user")
        expect(page.locator("#shareEveryone")).to_be_enabled()
        expect(page.locator("#shareRetry")).to_be_hidden()
        self.assertFalse(requests)
        self.assertTrue(page.evaluate("() => document.documentElement.scrollWidth === innerWidth"))

    def test_z_archive_download_sharing_revision_and_trash(self):
        """Real browser + HTTPS server, using only local filesystem fixtures."""
        archive = "/api/jobs/" + ARCHIVE_JOB_ID
        self.assertEqual(self.context.request.get(self.url + archive + "/zip").status, 401)
        self.login()
        page = self.page
        page.locator('#navigation [data-page="library"]').click()
        owner_card = page.locator("#libraryJobs .job-item").filter(has_text="Latest browser fixture")
        expect(owner_card).to_have_count(1)

        owner_card.locator("summary").click()
        with page.expect_download() as owner_download:
            owner_card.get_by_role("link", name="Скачать ZIP").click()
        owner_zip = Path(self.tmp.name) / "owner-archive.zip"
        owner_download.value.save_as(str(owner_zip))
        with zipfile.ZipFile(owner_zip) as zf:
            self.assertEqual(set(zf.namelist()), {
                "index.html", "manifest.json", "media/attachment.txt",
            })
            self.assertIn(b"LATEST_BROWSER_ARCHIVE", zf.read("index.html"))
            self.assertNotIn(b'id="plainText"', zf.read("index.html"))
            self.assertEqual(zf.read("media/attachment.txt"), b"MEDIA_LATEST_BROWSER_ARCHIVE")
            self.assertIn("PRIVATE_BROWSER_TIER", zf.read("manifest.json").decode())
            self.assertNotIn(b"RAW_BROWSER_CDN_SECRET", owner_zip.read_bytes())
            self.assertNotIn(b"PARTIAL_BROWSER_FILE", owner_zip.read_bytes())

        member_context = self.browser.new_context(
            ignore_https_errors=True, accept_downloads=True,
        )
        try:
            # Enable registration through the authenticated admin API.
            enabled = self.context.request.post(
                self.url + "/api/admin/registration",
                headers={"Content-Type": "application/json", "X-BD-Request": "1"},
                data=json.dumps({"registrationOpen": True}),
            )
            self.assertEqual(enabled.status, 200, enabled.text())
            member_page = member_context.new_page()
            member_page.set_default_timeout(12000)
            member_page.goto(self.url)
            expect(member_page.locator("#switchAuth")).to_be_visible()
            member_page.locator("#switchAuth").click()
            member_page.locator("#loginUser").fill(ARCHIVE_MEMBER)
            member_page.locator("#loginPass").fill(ARCHIVE_MEMBER_PASSWORD)
            member_page.locator("#loginForm button[type=submit]").click()
            expect(member_page.locator("#appScreen")).to_be_visible()

            # No implicit access to other users' manifests, files, ZIP or revisions.
            for suffix in ("/manifest", "/zip", "/revisions"):
                self.assertEqual(member_context.request.get(self.url + archive + suffix).status, 404)
            self.assertEqual(member_context.request.get(
                self.url + "/library/" + ARCHIVE_JOB_ID + "/index.html"
            ).status, 404)

            if not owner_card.locator(".job-controls").evaluate("node => node.open"):
                owner_card.locator("summary").click()
            owner_card.get_by_role("button", name="Поделиться").click()
            expect(page.locator("#shareDialog")).to_be_visible()
            page.locator("#shareUsername").fill(ARCHIVE_MEMBER)
            page.locator('#shareForm button[type=submit]').click()
            expect(page.locator("#shareParticipants")).to_contain_text(ARCHIVE_MEMBER)

            member_page.locator('#navigation [data-page="shared"]').click()
            shared_card = member_page.locator("#sharedJobs .job-item").filter(
                has_text="Latest browser fixture"
            )
            expect(shared_card).to_have_count(1)
            expect(shared_card).to_contain_text(ADMIN_USER)
            self.assertEqual(member_context.request.get(
                self.url + "/library/" + ARCHIVE_JOB_ID + "/index.html"
            ).status, 200)
            manifest_response = member_context.request.get(self.url + archive + "/manifest")
            self.assertEqual(manifest_response.status, 200)
            self.assertNotIn("PRIVATE_BROWSER_TIER", manifest_response.text())
            self.assertNotIn("PRIVATE_BROWSER_FINGERPRINT", manifest_response.text())
            self.assertEqual(member_context.request.get(
                self.url + archive + "/revisions"
            ).status, 404)

            shared_card.locator("summary").click()
            with member_page.expect_download() as member_download:
                shared_card.get_by_role("link", name="Скачать ZIP").click()
            shared_zip = Path(self.tmp.name) / "shared-archive.zip"
            member_download.value.save_as(str(shared_zip))
            with zipfile.ZipFile(shared_zip) as zf:
                self.assertEqual(set(zf.namelist()), {
                    "index.html", "manifest.json", "media/attachment.txt",
                })
                private_data = zf.read("manifest.json").decode()
                self.assertNotIn("PRIVATE_BROWSER_TIER", private_data)
                self.assertNotIn("PRIVATE_BROWSER_FINGERPRINT", private_data)
                self.assertIn(b"LATEST_BROWSER_ARCHIVE", zf.read("index.html"))

            # Revocation applies immediately to catalog, files and downloads.
            page.once("dialog", lambda dialog: dialog.accept())
            page.locator("#shareParticipants").get_by_role(
                "button", name="Отозвать"
            ).click()
            expect(page.locator("#shareParticipants")).not_to_contain_text(ARCHIVE_MEMBER)
            member_page.locator('#navigation [data-page="shared"]').click()
            expect(member_page.locator("#sharedJobs")).not_to_contain_text(
                "Latest browser fixture"
            )
            for suffix in ("/manifest", "/zip"):
                self.assertEqual(member_context.request.get(self.url + archive + suffix).status, 404)

            # Restoring a historical version updates real bytes and catalog data.
            page.keyboard.press("Escape")
            expect(page.locator("#shareDialog")).to_be_hidden()
            owner_card.get_by_role("button", name="История версий").click()
            old_revision = page.locator("#revisionsList .participant-row").filter(
                has_text="Older browser fixture"
            )
            expect(old_revision).to_have_count(1)
            page.once("dialog", lambda dialog: dialog.accept())
            old_revision.get_by_role("button", name="Восстановить").click()
            expect(page.locator("#revisionsList")).to_contain_text("Latest browser fixture")
            page.locator("#closeRevisions").click()
            restored_card = page.locator("#libraryJobs .job-item").filter(
                has_text="Older browser fixture"
            )
            expect(restored_card).to_have_count(1)
            self.assertIn("OLDER_BROWSER_ARCHIVE", self.context.request.get(
                self.url + "/library/" + ARCHIVE_JOB_ID + "/index.html"
            ).text())
            self.assertEqual(member_context.request.get(
                self.url + archive + "/manifest"
            ).status, 404)

            # Trash/restore does not recreate previously revoked grants.
            page.once("dialog", lambda dialog: dialog.accept())
            if not restored_card.locator(".job-controls").evaluate("node => node.open"):
                restored_card.locator("summary").click()
            restored_card.get_by_role("button", name="Удалить", exact=True).click()
            expect(page.locator("#trashJobs")).to_contain_text("Older browser fixture")
            self.assertEqual(self.context.request.get(self.url + archive + "/zip").status, 404)
            page.locator("#trashJobs .job-item").filter(
                has_text="Older browser fixture"
            ).get_by_role("button", name="Восстановить").click()
            expect(page.locator("#libraryJobs")).to_contain_text("Older browser fixture")
            self.assertEqual(self.context.request.get(self.url + archive + "/zip").status, 200)
            self.assertEqual(member_context.request.get(self.url + archive + "/zip").status, 404)
        finally:
            member_context.close()


if __name__ == "__main__":
    unittest.main(verbosity=2)
