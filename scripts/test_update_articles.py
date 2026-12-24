"""Unit tests for scripts/update_articles.py."""

from __future__ import annotations

import io
import json
import tempfile
import unittest
import urllib.request
from pathlib import Path

import update_articles


class UpdateArticlesTests(unittest.TestCase):
    def test_updates_between_markers_sorted_newest_first_and_idempotent(self) -> None:
        payload = {
            "articles": [
                {
                    "date": "2026-06-25T00:00:00Z",
                    "slug": "oldest",
                    "title": "Oldest post",
                    "url": "https://www.fmind.dev/articles/oldest/",
                },
                {
                    "date": "2026-08-16T00:00:00Z",
                    "slug": "alpha-tie",
                    "title": "Alpha tie",
                    "url": "https://www.fmind.dev/articles/alpha-tie/",
                },
                {
                    "date": "2026-09-20T00:00:00Z",
                    "slug": "newest",
                    "title": "Newest post",
                    "url": "https://www.fmind.dev/articles/newest/",
                },
                {
                    "date": "2026-08-16T00:00:00Z",
                    "slug": "zeta-tie",
                    "title": "Zeta tie",
                    "url": "https://www.fmind.dev/articles/zeta-tie/",
                },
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
                    "date": "2026-10-01T00:00:00Z",
                    "slug": "a-ws",
                    "title": "  Agent\t[v2]\n  notes  ",
                    "url": "https://www.fmind.dev/articles/escaped/",
                },
                {
                    "date": "2026-10-02T00:00:00Z",
                    "slug": "b-inject",
                    "title": r"Post\](https://evil.example) \[more\](https://phish.example)",
                    "url": "https://www.fmind.dev/articles/inject/",
                },
                {
                    "date": "2026-10-03T00:00:00Z",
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

    def test_rejects_untrusted_origin_traversal_and_bad_entries(self) -> None:
        bad_payloads: list[dict[str, object]] = [
            {"articles": []},
            {"articles": ["not-an-object"]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "http://www.fmind.dev/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://evil.example/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev:8443/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://" + "user" + ":" + "pass" + "@www.fmind.dev/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/other/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/../other/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/%2e%2e/other/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/./x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles//x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x\\"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x`y/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x?next=https://evil.example"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x#frag"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x(1)/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x y/"}]},
            {"articles": [{"date": "not-a-date", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x/"}]},
            {"articles": [{"date": "2026-02-30", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "   ", "url": "https://www.fmind.dev/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "<script>alert(1)</script>", "url": "https://www.fmind.dev/articles/x/"}]},
            {"articles": [{"date": "2026-09-20", "slug": "x", "title": "bad\x1btitle", "url": "https://www.fmind.dev/articles/x/"}]},
        ]
        for payload in bad_payloads:
            with self.subTest(payload=payload), self.assertRaises(ValueError):
                update_articles.select_articles(payload, limit=3)

        with self.assertRaises(ValueError):
            update_articles.select_articles(
                {"articles": [{"date": "2026-09-20", "slug": "x", "title": "Ok", "url": "https://www.fmind.dev/articles/x/"}]},
                limit=0,
            )

        with self.assertRaises(ValueError):
            update_articles.load_payload("https://evil.example/api/profile")
        with self.assertRaises(ValueError):
            update_articles.load_payload("http://www.fmind.dev/api/profile")

        handler = update_articles._SameHostRedirectHandler()
        req = urllib.request.Request("https://www.fmind.dev/api/profile")
        for bad_redirect in ("https://evil.example/api/profile", "http://www.fmind.dev/api/profile"):
            with self.assertRaises(ValueError):
                handler.redirect_request(req, None, 302, "Found", {}, bad_redirect)

        oversized = io.BytesIO(b"x" * (update_articles.MAX_BYTES + 1))
        with self.assertRaises(ValueError):
            update_articles._read_bounded_bytes(oversized)

    def test_markers_root_payload_and_cli_check_mode(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            root = Path(tmpdir)
            list_json = root / "list.json"
            list_json.write_text("[]", encoding="utf-8")
            with self.assertRaises(ValueError):
                update_articles.load_payload(str(list_json))

            source = root / "profile.json"
            source.write_text(
                json.dumps(
                    {
                        "articles": [
                            {
                                "date": "2026-09-20T00:00:00Z",
                                "slug": "ok",
                                "title": "Ok",
                                "url": "https://www.fmind.dev/articles/ok/",
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )
            missing = root / "missing.md"
            missing.write_text("# No markers\n", encoding="utf-8")
            with self.assertRaises(ValueError):
                update_articles.update_readme(missing, str(source))

            dup_start = root / "dup_start.md"
            dup_start.write_text(
                "<!-- articles:start -->\n<!-- articles:start -->\n<!-- articles:end -->\n",
                encoding="utf-8",
            )
            with self.assertRaises(ValueError):
                update_articles.update_readme(dup_start, str(source))

            dup_end = root / "dup_end.md"
            dup_end.write_text(
                "<!-- articles:start -->\n<!-- articles:end -->\n<!-- articles:end -->\n",
                encoding="utf-8",
            )
            with self.assertRaises(ValueError):
                update_articles.update_readme(dup_end, str(source))

            reversed_markers = root / "reversed.md"
            reversed_markers.write_text(
                "<!-- articles:end -->\n<!-- articles:start -->\n",
                encoding="utf-8",
            )
            with self.assertRaises(ValueError):
                update_articles.update_readme(reversed_markers, str(source))

            readme = root / "README.md"
            stale = "<!-- articles:start -->\n\n- stale\n\n<!-- articles:end -->\n"
            readme.write_text(stale, encoding="utf-8")

            rc_check = update_articles.main(["--source", str(source), "--readme", str(readme), "--check"])
            self.assertEqual(rc_check, 1)
            self.assertEqual(readme.read_text(encoding="utf-8"), stale)

            rc_update = update_articles.main(["--source", str(source), "--readme", str(readme)])
            self.assertEqual(rc_update, 0)
            rc_clean = update_articles.main(["--source", str(source), "--readme", str(readme), "--check"])
            self.assertEqual(rc_clean, 0)

            rc_err = update_articles.main(["--source", str(root / "nope.json"), "--readme", str(readme)])
            self.assertEqual(rc_err, 1)


if __name__ == "__main__":
    unittest.main()
