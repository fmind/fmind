#!/usr/bin/env python3
"""Refresh the Latest articles block in README.md from www.fmind.dev."""

from __future__ import annotations

import argparse
import datetime
import json
import os
import posixpath
import re
import sys
import tempfile
import urllib.error
import urllib.request
from pathlib import Path
from urllib.parse import unquote, urlsplit

DEFAULT_SOURCE = "https://www.fmind.dev/api/profile"
ALLOWED_HOST = "www.fmind.dev"
ALLOWED_PATH_PREFIX = "/articles/"
MAX_BYTES = 5 * 1024 * 1024
TIMEOUT_SECONDS = 15
START_MARKER = "<!-- articles:start -->"
END_MARKER = "<!-- articles:end -->"
DATE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}$")
UNSAFE_URL_CHARS = re.compile(r"[\s<>()\[\]\\`\x00-\x1f\x7f]")
FORBIDDEN_TITLE_CHARS = re.compile(r"[<>\x00-\x08\x0b\x0c\x0e-\x1f\x7f]")


class _SameHostRedirectHandler(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):  # type: ignore[no-untyped-def]
        _validate_remote_url(newurl)
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def _validate_remote_url(url: str) -> None:
    if UNSAFE_URL_CHARS.search(url):
        raise ValueError(f"Unsafe characters in URL: {url!r}")
    parsed = urlsplit(url)
    if (
        parsed.scheme != "https"
        or parsed.hostname != ALLOWED_HOST
        or parsed.username is not None
        or parsed.password is not None
        or parsed.port is not None
    ):
        raise ValueError(f"Untrusted URL origin: {url!r}")


def _read_bounded_bytes(reader) -> bytes:  # type: ignore[no-untyped-def]
    raw = reader.read(MAX_BYTES + 1)
    if len(raw) > MAX_BYTES:
        raise ValueError(f"Payload exceeds maximum allowed size of {MAX_BYTES} bytes")
    return raw


def load_payload(source: str) -> dict[str, object]:
    """Load and parse JSON from an allowed HTTPS endpoint or local file."""
    if source.startswith(("http://", "https://")):
        _validate_remote_url(source)
        opener = urllib.request.build_opener(_SameHostRedirectHandler())
        req = urllib.request.Request(
            source,
            headers={"User-Agent": "fmind-profile-updater", "Accept": "application/json"},
        )
        with opener.open(req, timeout=TIMEOUT_SECONDS) as resp:
            _validate_remote_url(resp.geturl())
            raw = _read_bounded_bytes(resp)
    else:
        with Path(source).open("rb") as fh:
            raw = _read_bounded_bytes(fh)
    parsed = json.loads(raw.decode("utf-8"))
    if not isinstance(parsed, dict):
        raise ValueError("Expected JSON object at root of payload")
    return parsed


def select_articles(payload: dict[str, object], limit: int = 3) -> list[tuple[str, str, str]]:
    """Validate, sort newest-first, and return up to limit (title, url, date) tuples."""
    if limit <= 0:
        raise ValueError(f"limit must be positive, got {limit}")
    raw_articles = payload.get("articles")
    if not isinstance(raw_articles, list) or not raw_articles:
        raise ValueError("Expected non-empty 'articles' list in payload")

    candidates: list[tuple[str, str, str, str]] = []
    for item in raw_articles:
        if not isinstance(item, dict):
            raise ValueError("Expected object entry in 'articles' list")

        raw_date = item.get("date")
        if not isinstance(raw_date, str) or len(raw_date) < 10:
            raise ValueError(f"Invalid article date: {raw_date!r}")
        date_str = raw_date[:10]
        if not DATE_RE.match(date_str):
            raise ValueError(f"Invalid article date format: {raw_date!r}")
        datetime.date.fromisoformat(date_str)

        raw_url = item.get("url")
        if not isinstance(raw_url, str):
            raise ValueError(f"Invalid article URL: {raw_url!r}")
        _validate_remote_url(raw_url)
        parsed_url = urlsplit(raw_url)
        decoded_path = unquote(parsed_url.path)
        if (
            parsed_url.query
            or parsed_url.fragment
            or "\\" in decoded_path
            or "//" in decoded_path
            or any(seg in {".", ".."} for seg in decoded_path.split("/"))
            or not parsed_url.path.startswith(ALLOWED_PATH_PREFIX)
            or not posixpath.normpath(decoded_path).startswith(ALLOWED_PATH_PREFIX)
        ):
            raise ValueError(f"Article URL must be a canonical {ALLOWED_PATH_PREFIX!r} path: {raw_url!r}")

        raw_title = item.get("title")
        if not isinstance(raw_title, str) or FORBIDDEN_TITLE_CHARS.search(raw_title):
            raise ValueError(f"Invalid article title: {raw_title!r}")
        collapsed = " ".join(raw_title.split())
        if not collapsed:
            raise ValueError("Article title must not be empty")
        escaped_title = collapsed.replace("\\", r"\\").replace("[", r"\[").replace("]", r"\]")

        raw_slug = item.get("slug", "")
        if not isinstance(raw_slug, str):
            raise ValueError(f"Invalid article slug: {raw_slug!r}")

        candidates.append((date_str, raw_slug, escaped_title, raw_url))

    candidates.sort(key=lambda row: (row[0], row[1]), reverse=True)
    return [(title, url, date_str) for date_str, _slug, title, url in candidates[:limit]]


def render_block(entries: list[tuple[str, str, str]]) -> str:
    """Render the marker-delimited Markdown list matching dprint formatting."""
    lines = [f"- [{title}]({url}) ({date_str})" for title, url, date_str in entries]
    return f"{START_MARKER}\n\n" + "\n".join(lines) + f"\n\n{END_MARKER}"


def update_readme(
    readme_path: Path,
    source: str = DEFAULT_SOURCE,
    limit: int = 3,
    *,
    check_only: bool = False,
) -> bool:
    """Update the Latest articles section in readme_path atomically."""
    text = readme_path.read_text(encoding="utf-8")
    if text.count(START_MARKER) != 1 or text.count(END_MARKER) != 1:
        raise ValueError(f"Expected exactly one {START_MARKER!r} and one {END_MARKER!r} in {readme_path}")
    start = text.index(START_MARKER)
    end = text.index(END_MARKER)
    if start >= end:
        raise ValueError(f"Marker {START_MARKER!r} must appear before {END_MARKER!r} in {readme_path}")

    entries = select_articles(load_payload(source), limit=limit)
    updated = text[:start] + render_block(entries) + text[end + len(END_MARKER) :]
    if updated == text:
        return False
    if check_only:
        return True

    mode = readme_path.stat().st_mode & 0o777
    tmp_path: Path | None = None
    try:
        with tempfile.NamedTemporaryFile(
            mode="w",
            encoding="utf-8",
            dir=readme_path.parent,
            prefix=f".{readme_path.name}.",
            delete=False,
        ) as fh:
            tmp_path = Path(fh.name)
            fh.write(updated)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp_path, mode)
        os.replace(tmp_path, readme_path)
    except BaseException:
        if tmp_path is not None:
            tmp_path.unlink(missing_ok=True)
        raise
    return True


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Refresh the Latest articles block in README.md.")
    parser.add_argument("--source", default=DEFAULT_SOURCE, help="Profile JSON URL or local file path.")
    parser.add_argument("--readme", type=Path, default=Path("README.md"), help="Target Markdown file.")
    parser.add_argument("--limit", type=int, default=3, help="Number of articles to include.")
    parser.add_argument("--check", action="store_true", help="Exit 1 if README.md would change.")
    args = parser.parse_args(argv)
    try:
        changed = update_readme(args.readme, args.source, limit=args.limit, check_only=args.check)
    except (OSError, ValueError, urllib.error.URLError, json.JSONDecodeError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    if args.check and changed:
        print(f"{args.readme} is out of date.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
