"""Unit tests for scripts/update_articles.py."""

from __future__ import annotations

import contextlib
import http.client
import io
import json
import ssl
import stat
import tempfile
import unittest
from collections.abc import Mapping
from pathlib import Path
from unittest import mock

import update_articles


class _FakeHTTPResponse:
    def __init__(
        self,
        status: int,
        body: bytes = b"",
        headers: Mapping[str, str] | None = None,
        *,
        remaining_length: int | None = None,
        read_error: Exception | None = None,
    ) -> None:
        self.status = status
        self._body = body
        self._headers = {k.lower(): v for k, v in (headers or {}).items()}
        self.length = remaining_length
        self._read_error = read_error

    def getheader(self, name: str) -> str | None:
        return self._headers.get(name.lower())

    def read(self, size: int = -1, /) -> bytes:
        if self._read_error is not None:
            raise self._read_error
        if size < 0:
            return self._body
        return self._body[:size]


class _FakeHTTPSConnection:
    def __init__(
        self,
        responses: list[_FakeHTTPResponse],
        host: str,
        *,
        timeout: int | None = None,
        context: ssl.SSLContext | None = None,
        recorded: list[dict[str, object]],
    ) -> None:
        self._responses = responses
        self._entry: dict[str, object] = {
            "host": host,
            "timeout": timeout,
            "context": context,
            "requests": [],
            "closed": False,
        }
        recorded.append(self._entry)

    def request(self, method: str, target: str, headers: Mapping[str, str] | None = None) -> None:
        reqs = self._entry["requests"]
        if isinstance(reqs, list):
            reqs.append((method, target, dict(headers or {})))

    def getresponse(self) -> _FakeHTTPResponse:
        return self._responses.pop(0)

    def close(self) -> None:
        self._entry["closed"] = True


def _sample_article(
    *,
    date: str = "2026-09-20T00:00:00Z",
    slug: str = "ok",
    title: str = "Ok",
    url: str = "https://www.fmind.dev/articles/ok/",
) -> dict[str, object]:
    return {"date": date, "slug": slug, "title": title, "url": url}


def _make_conn_factory(
    responses: list[_FakeHTTPResponse],
) -> tuple[list[dict[str, object]], mock.Mock]:
    recorded: list[dict[str, object]] = []

    def _factory(
        host: str, *, timeout: int | None = None, context: ssl.SSLContext | None = None
    ) -> _FakeHTTPSConnection:
        return _FakeHTTPSConnection(responses, host, timeout=timeout, context=context, recorded=recorded)

    return recorded, mock.Mock(side_effect=_factory)


class UpdateArticlesTests(unittest.TestCase):
    def test_updates_between_markers_sorted_newest_first_and_idempotent(self) -> None:
        payload = {
            "articles": [
                _sample_article(
                    date="2026-06-25T00:00:00Z",
                    slug="oldest",
                    title="Oldest post",
                    url="https://www.fmind.dev/articles/oldest/",
                ),
                _sample_article(
                    date="2026-08-16T00:00:00Z",
                    slug="alpha-tie",
                    title="Alpha tie",
                    url="https://www.fmind.dev/articles/alpha-tie/",
                ),
                _sample_article(
                    date="2026-09-20T00:00:00Z",
                    slug="newest",
                    title="Newest post",
                    url="https://www.fmind.dev/articles/newest/",
                ),
                _sample_article(
                    date="2026-08-16T00:00:00Z",
                    slug="zeta-tie",
                    title="Zeta tie",
                    url="https://www.fmind.dev/articles/zeta-tie/",
                ),
            ]
        }
        with tempfile.TemporaryDirectory() as tmpdir:
            root = Path(tmpdir)
            source = root / "profile.json"
            readme = root / "README.md"
            source.write_text(json.dumps(payload), encoding="utf-8")
            readme.write_text(
                "# Header\n\n<!-- articles:start -->\n\n- old\n\n<!-- articles:end -->\n\nFooter\n",
                encoding="utf-8",
            )

            changed = update_articles.update_readme(readme, str(source), limit=3)
            self.assertTrue(changed)
            expected = (
                "# Header\n\n"
                "<!-- articles:start -->\n\n"
                "- [Newest post](https://www.fmind.dev/articles/newest/) (2026-09-20)\n"
                "- [Zeta tie](https://www.fmind.dev/articles/zeta-tie/) (2026-08-16)\n"
                "- [Alpha tie](https://www.fmind.dev/articles/alpha-tie/) (2026-08-16)\n\n"
                "<!-- articles:end -->\n\n"
                "Footer\n"
            )
            self.assertEqual(readme.read_text(encoding="utf-8"), expected)

            changed_again = update_articles.update_readme(readme, str(source), limit=3)
            self.assertFalse(changed_again)

    def test_escapes_backslashes_brackets_and_collapses_whitespace(self) -> None:
        payload = {
            "articles": [
                {
                    "date": "2026-10-01",
                    "slug": "a-ws",
                    "title": "  Agent\t[v2]\n  notes  ",
                    "url": "https://www.fmind.dev/articles/escaped/",
                },
                {
                    "date": "2026-10-02T12:30:00Z",
                    "slug": "b-inject",
                    "title": r"Post\](https://evil.example) \[more\](https://phish.example)",
                    "url": "https://www.fmind.dev/articles/inject/",
                },
                {
                    "date": "2026-10-03T00:00:00+00:00",
                    "slug": "c-trailing",
                    "title": "Post\\",
                    "url": "https://www.fmind.dev/articles/trailing/",
                },
            ]
        }
        entries = update_articles.select_articles(payload, limit=3)
        self.assertEqual(
            entries,
            [
                (r"Post\\", "https://www.fmind.dev/articles/trailing/", "2026-10-03"),
                (
                    r"Post\\\](https://evil.example) \\\[more\\\](https://phish.example)",
                    "https://www.fmind.dev/articles/inject/",
                    "2026-10-02",
                ),
                (r"Agent \[v2\] notes", "https://www.fmind.dev/articles/escaped/", "2026-10-01"),
            ],
        )

    def test_rejects_type_errors(self) -> None:
        bad_type_payloads: list[dict[str, object]] = [
            {},
            {"articles": "not-a-list"},
            {"articles": ["not-an-object"]},
            {"articles": [{"date": 20260920, "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": 123}]},
            {
                "articles": [
                    {"date": "2026-09-20", "slug": "x", "title": None, "url": "https://www.fmind.dev/articles/x/"}
                ]
            },
            {
                "articles": [
                    {"date": "2026-09-20", "slug": 42, "title": "Ok", "url": "https://www.fmind.dev/articles/x/"}
                ]
            },
        ]
        for payload in bad_type_payloads:
            with self.subTest(payload=payload), self.assertRaises(TypeError):
                update_articles.select_articles(payload, limit=3)

        with tempfile.TemporaryDirectory() as tmpdir:
            list_json = Path(tmpdir) / "list.json"
            list_json.write_text("[]", encoding="utf-8")
            with self.assertRaises(TypeError):
                update_articles.load_payload(str(list_json))

    def test_rejects_untrusted_origin_traversal_and_bad_values(self) -> None:
        bad_urls = [
            "http://www.fmind.dev/articles/x/",
            "https://evil.example/articles/x/",
            "https://WWW.FMIND.DEV/articles/x/",
            "https://www.fmind.dev:8443/articles/x/",
            "https://www.fmind.dev:/articles/x/",
            "https://" + "user" + ":" + "pass" + "@www.fmind.dev/articles/x/",
            "https://www.fmind.dev/other/x/",
            "https://www.fmind.dev/articles/",
            "https://www.fmind.dev/articles/../other/",
            "https://www.fmind.dev/articles/%2e%2e/other/",
            "https://www.fmind.dev/articles/./x/",
            "https://www.fmind.dev/articles//x/",
            "https://www.fmind.dev/articles/x\\",
            "https://www.fmind.dev/articles/x`y/",
            "https://www.fmind.dev/articles/x?next=https://evil.example",
            "https://www.fmind.dev/articles/x?",
            "https://www.fmind.dev/articles/x#frag",
            "https://www.fmind.dev/articles/x#",
            "https://www.fmind.dev/articles/x%00/",
            "https://www.fmind.dev/articles/x%0a/",
            "https://www.fmind.dev/articles/x%20/",
            "https://www.fmind.dev/articles/x%60/",
            "https://www.fmind.dev/articles/x(1)/",
            "https://www.fmind.dev/articles/x y/",
        ]
        bad_payloads: list[Mapping[str, object]] = [
            {"articles": []},
            *[{"articles": [_sample_article(url=url)]} for url in bad_urls],
            {"articles": [_sample_article(date="not-a-date")]},
            {"articles": [_sample_article(date="2026-02-30")]},
            {"articles": [_sample_article(date="2026-09-20garbage")]},
            {"articles": [_sample_article(title="   ")]},
            {"articles": [_sample_article(title="<script>alert(1)</script>")]},
            {"articles": [_sample_article(title="bad\x1btitle")]},
        ]
        for payload in bad_payloads:
            with self.subTest(payload=payload), self.assertRaises(ValueError):
                update_articles.select_articles(payload, limit=3)

        for bad_limit in (0, -1):
            with self.assertRaises(ValueError):
                update_articles.select_articles({"articles": [_sample_article()]}, limit=bad_limit)

        for bad_source in (
            "https://evil.example/api/profile",
            "HTTPS://evil.example/api/profile",
            "http://www.fmind.dev/api/profile",
            "HTTP://www.fmind.dev/api/profile",
        ):
            with self.subTest(source=bad_source), self.assertRaises(ValueError):
                update_articles.load_payload(bad_source)

    def test_load_payload_https_success_and_redirects(self) -> None:
        body = json.dumps({"articles": [_sample_article()]}).encode("utf-8")
        recorded, factory = _make_conn_factory([_FakeHTTPResponse(200, body, remaining_length=0)])
        with mock.patch.object(update_articles.http.client, "HTTPSConnection", factory):
            loaded = update_articles.load_payload(update_articles.DEFAULT_SOURCE)
        self.assertEqual(loaded, {"articles": [_sample_article()]})
        self.assertEqual(len(recorded), 1)
        entry = recorded[0]
        self.assertEqual(entry["host"], update_articles.ALLOWED_HOST)
        self.assertEqual(entry["timeout"], update_articles.TIMEOUT_SECONDS)
        ctx = entry["context"]
        if not isinstance(ctx, ssl.SSLContext):
            self.fail(f"Expected ssl.SSLContext, got {type(ctx).__name__}")
        self.assertTrue(ctx.check_hostname)
        self.assertEqual(ctx.verify_mode, ssl.CERT_REQUIRED)
        self.assertEqual(
            entry["requests"],
            [("GET", "/api/profile", {"User-Agent": "fmind-profile-updater", "Accept": "application/json"})],
        )
        self.assertTrue(entry["closed"])

        redir_recorded, redir_factory = _make_conn_factory(
            [
                _FakeHTTPResponse(302, headers={"Location": "/api/v2/profile?v=1"}),
                _FakeHTTPResponse(301, headers={"Location": "https://www.fmind.dev/api/v3/profile"}),
                _FakeHTTPResponse(200, body, remaining_length=0),
            ]
        )
        with mock.patch.object(update_articles.http.client, "HTTPSConnection", redir_factory):
            loaded = update_articles.load_payload(update_articles.DEFAULT_SOURCE)
        self.assertEqual(loaded, {"articles": [_sample_article()]})
        targets = [entry["requests"][0][1] for entry in redir_recorded if isinstance(entry["requests"], list)]
        self.assertEqual(targets, ["/api/profile", "/api/v2/profile?v=1", "/api/v3/profile"])
        self.assertTrue(all(entry["closed"] for entry in redir_recorded))

    def test_load_payload_https_rejects_bad_redirects_status_size_and_truncation(self) -> None:
        cases: list[tuple[str, list[_FakeHTTPResponse]]] = [
            ("cross-host", [_FakeHTTPResponse(302, headers={"Location": "https://evil.example/api/profile"})]),
            ("downgrade", [_FakeHTTPResponse(302, headers={"Location": "http://www.fmind.dev/api/profile"})]),
            ("missing-location", [_FakeHTTPResponse(302)]),
            (
                "redirect-loop",
                [_FakeHTTPResponse(302, headers={"Location": "/api/profile"})] * (update_articles.MAX_REDIRECTS + 1),
            ),
            ("status-500", [_FakeHTTPResponse(500, b"boom")]),
            ("oversized", [_FakeHTTPResponse(200, b"x" * (update_articles.MAX_BYTES + 1))]),
            ("truncated", [_FakeHTTPResponse(200, b"{}", remaining_length=10)]),
        ]
        for label, responses in cases:
            recorded, factory = _make_conn_factory(responses)
            with (
                self.subTest(case=label),
                mock.patch.object(update_articles.http.client, "HTTPSConnection", factory),
                self.assertRaises(ValueError),
            ):
                update_articles.load_payload(update_articles.DEFAULT_SOURCE)
            self.assertTrue(all(entry["closed"] for entry in recorded))

    def test_update_readme_refuses_symlink_preserves_mode_and_cleans_temp(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            root = Path(tmpdir)
            source = root / "profile.json"
            source.write_text(json.dumps({"articles": [_sample_article()]}), encoding="utf-8")

            target = root / "target.md"
            original = "<!-- articles:start -->\n\n- old\n\n<!-- articles:end -->\n"
            target.write_text(original, encoding="utf-8")
            link = root / "link.md"
            link.symlink_to(target)

            with self.assertRaises(ValueError):
                update_articles.update_readme(link, str(source))
            self.assertTrue(link.is_symlink())
            self.assertEqual(target.read_text(encoding="utf-8"), original)

            readme = root / "README.md"
            readme.write_text(original, encoding="utf-8")
            readme.chmod(0o640)
            self.assertTrue(update_articles.update_readme(readme, str(source)))
            self.assertEqual(stat.S_IMODE(readme.stat().st_mode), 0o640)

            readme.write_text(original, encoding="utf-8")
            with mock.patch.object(Path, "replace", side_effect=OSError("disk full")), self.assertRaises(OSError):
                update_articles.update_readme(readme, str(source))
            self.assertEqual(readme.read_text(encoding="utf-8"), original)
            self.assertEqual(list(root.glob(".README.md.*")), [])

    def test_markers_and_cli_modes_capture_stderr(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            root = Path(tmpdir)
            source = root / "profile.json"
            source.write_text(
                json.dumps(
                    {
                        "articles": [
                            _sample_article(date="2026-09-20", slug="newer", title="Newer"),
                            _sample_article(date="2026-08-01", slug="older", title="Older"),
                        ]
                    }
                ),
                encoding="utf-8",
            )
            bad_docs = {
                "missing.md": "# No markers\n",
                "dup_start.md": "<!-- articles:start -->\n<!-- articles:start -->\n<!-- articles:end -->\n",
                "dup_end.md": "<!-- articles:start -->\n<!-- articles:end -->\n<!-- articles:end -->\n",
                "reversed.md": "<!-- articles:end -->\n<!-- articles:start -->\n",
            }
            for name, content in bad_docs.items():
                doc = root / name
                doc.write_text(content, encoding="utf-8")
                with self.subTest(doc=name), self.assertRaises(ValueError):
                    update_articles.update_readme(doc, str(source))

            readme = root / "README.md"
            stale = "<!-- articles:start -->\n\n- stale\n\n<!-- articles:end -->\n"
            readme.write_text(stale, encoding="utf-8")

            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                rc_check = update_articles.main(["--source", str(source), "--readme", str(readme), "--check"])
            self.assertEqual(rc_check, 1)
            self.assertIn("is out of date.", err.getvalue())
            self.assertEqual(readme.read_text(encoding="utf-8"), stale)

            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                rc_update = update_articles.main(["--source", str(source), "--readme", str(readme), "--limit", "1"])
            self.assertEqual(rc_update, 0)
            self.assertEqual(err.getvalue(), "")
            self.assertIn("Newer", readme.read_text(encoding="utf-8"))
            self.assertNotIn("Older", readme.read_text(encoding="utf-8"))

            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                rc_clean = update_articles.main(
                    ["--source", str(source), "--readme", str(readme), "--limit", "1", "--check"]
                )
            self.assertEqual(rc_clean, 0)
            self.assertEqual(err.getvalue(), "")

            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                rc_err = update_articles.main(["--source", str(root / "nope.json"), "--readme", str(readme)])
            self.assertEqual(rc_err, 1)
            self.assertTrue(err.getvalue().startswith("error:"))

            _recorded, factory = _make_conn_factory(
                [_FakeHTTPResponse(200, read_error=http.client.IncompleteRead(b'{"articles":'))]
            )
            err = io.StringIO()
            with (
                mock.patch.object(update_articles.http.client, "HTTPSConnection", factory),
                contextlib.redirect_stderr(err),
            ):
                rc_http = update_articles.main(["--source", update_articles.DEFAULT_SOURCE, "--readme", str(readme)])
            self.assertEqual(rc_http, 1)
            self.assertTrue(err.getvalue().startswith("error:"))


if __name__ == "__main__":
    unittest.main()
