#!/usr/bin/env python3
"""Refresh the Latest articles block in README.md from www.fmind.dev."""

from __future__ import annotations

import argparse
import contextlib
import datetime
import http.client
import json
import os
import posixpath
import re
import ssl
import sys
import tempfile
from collections.abc import Mapping, Sequence
from pathlib import Path
from typing import Protocol
from urllib.parse import unquote, urljoin, urlsplit

DEFAULT_SOURCE = "https://www.fmind.dev/api/profile"
ALLOWED_HOST = "www.fmind.dev"
ALLOWED_PATH_PREFIX = "/articles/"
MAX_BYTES = 5 * 1024 * 1024
MAX_REDIRECTS = 5
TIMEOUT_SECONDS = 15
REDIRECT_STATUSES = frozenset({301, 302, 303, 307, 308})
START_MARKER = "<!-- articles:start -->"
END_MARKER = "<!-- articles:end -->"
DATE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}$")
UNSAFE_URL_CHARS = re.compile(r"[\s<>()\[\]\\`\x00-\x1f\x7f]")
FORBIDDEN_TITLE_CHARS = re.compile(r"[<>\x00-\x08\x0b\x0c\x0e-\x1f\x7f]")


class _BytesReader(Protocol):
    def read(self, size: int = -1, /) -> bytes: ...


def _validate_remote_url(url: str) -> None:
    if UNSAFE_URL_CHARS.search(url):
        raise ValueError(f"Unsafe characters in URL: {url!r}")
    parsed = urlsplit(url)
    if parsed.scheme != "https" or parsed.netloc != ALLOWED_HOST:
        raise ValueError(f"Untrusted URL origin: {url!r}")


def _read_bounded_bytes(reader: _BytesReader) -> bytes:
    raw = reader.read(MAX_BYTES + 1)
    if len(raw) > MAX_BYTES:
        raise ValueError(f"Payload exceeds maximum allowed size of {MAX_BYTES} bytes")
    remaining = getattr(reader, "length", None)
    if type(remaining) is int and remaining > 0:
        raise ValueError(f"Truncated response: {remaining} unread bytes remaining")
    return raw


def _fetch_https(url: str) -> bytes:
    _validate_remote_url(url)
    ssl_context = ssl.create_default_context()
    current_url = url
    headers = {"User-Agent": "fmind-profile-updater", "Accept": "application/json"}
    for _ in range(MAX_REDIRECTS + 1):
        parsed = urlsplit(current_url)
        target = parsed.path or "/"
        if parsed.query:
            target = f"{target}?{parsed.query}"
        with contextlib.closing(
            http.client.HTTPSConnection(ALLOWED_HOST, timeout=TIMEOUT_SECONDS, context=ssl_context)
        ) as conn:
            conn.request("GET", target, headers=headers)
            resp = conn.getresponse()
            if resp.status in REDIRECT_STATUSES:
                location = resp.getheader("Location")
                if not location:
                    raise ValueError(f"HTTP {resp.status} redirect missing Location header")
                current_url = urljoin(current_url, location)
                _validate_remote_url(current_url)
                continue
            if resp.status != 200:
                raise ValueError(f"Unexpected HTTP status {resp.status} for {current_url}")
            return _read_bounded_bytes(resp)
    raise ValueError(f"Too many redirects fetching {url}")


def load_payload(source: str) -> dict[str, object]:
    """Load and parse JSON from an allowed HTTPS endpoint or local file."""
    if source.lower().startswith(("http://", "https://")):
        raw = _fetch_https(source)
    else:
        with Path(source).open("rb") as fh:
            raw = _read_bounded_bytes(fh)
    parsed = json.loads(raw.decode("utf-8"))
    if not isinstance(parsed, dict):
        raise TypeError("Expected JSON object at root of payload")
    return parsed


def _validate_article_date(raw_date: object) -> str:
    if not isinstance(raw_date, str):
        raise TypeError(f"Invalid article date: {raw_date!r}")
    if len(raw_date) < 10 or not DATE_RE.match(raw_date[:10]):
        raise ValueError(f"Invalid article date format: {raw_date!r}")
    if len(raw_date) == 10:
        datetime.date.fromisoformat(raw_date)
    else:
        if raw_date[10] != "T":
            raise ValueError(f"Invalid article date format: {raw_date!r}")
        datetime.datetime.fromisoformat(raw_date)
    return raw_date[:10]


def _validate_article_url(raw_url: object) -> str:
    if not isinstance(raw_url, str):
        raise TypeError(f"Invalid article URL: {raw_url!r}")
    _validate_remote_url(raw_url)
    parsed_url = urlsplit(raw_url)
    decoded_path = unquote(parsed_url.path)
    if (
        "?" in raw_url
        or "#" in raw_url
        or UNSAFE_URL_CHARS.search(decoded_path)
        or "//" in decoded_path
        or any(seg in {".", ".."} for seg in decoded_path.split("/"))
        or not parsed_url.path.startswith(ALLOWED_PATH_PREFIX)
        or not posixpath.normpath(decoded_path).startswith(ALLOWED_PATH_PREFIX)
    ):
        raise ValueError(f"Article URL must be a canonical {ALLOWED_PATH_PREFIX!r} path: {raw_url!r}")
    return raw_url


def _parse_article(item: object) -> tuple[str, str, str, str]:
    if not isinstance(item, Mapping):
        raise TypeError("Expected object entry in 'articles' list")
    date_str = _validate_article_date(item.get("date"))
    raw_url = _validate_article_url(item.get("url"))

    raw_title = item.get("title")
    if not isinstance(raw_title, str):
        raise TypeError(f"Invalid article title: {raw_title!r}")
    if FORBIDDEN_TITLE_CHARS.search(raw_title):
        raise ValueError(f"Invalid article title: {raw_title!r}")
    collapsed = " ".join(raw_title.split())
    if not collapsed:
        raise ValueError("Article title must not be empty")
    escaped_title = collapsed.replace("\\", r"\\").replace("[", r"\[").replace("]", r"\]")

    raw_slug = item.get("slug", "")
    if not isinstance(raw_slug, str):
        raise TypeError(f"Invalid article slug: {raw_slug!r}")
    return (date_str, raw_slug, escaped_title, raw_url)


def select_articles(payload: Mapping[str, object], limit: int = 3) -> list[tuple[str, str, str]]:
    """Validate, sort newest-first, and return up to limit (title, url, date) tuples."""
    if limit <= 0:
        raise ValueError(f"limit must be positive, got {limit}")
    raw_articles = payload.get("articles")
    if not isinstance(raw_articles, list):
        raise TypeError("Expected 'articles' list in payload")
    if not raw_articles:
        raise ValueError("Expected non-empty 'articles' list in payload")

    candidates = [_parse_article(item) for item in raw_articles]
    candidates.sort(key=lambda row: (row[0], row[1]), reverse=True)
    return [(title, url, date_str) for date_str, _slug, title, url in candidates[:limit]]


def render_block(entries: Sequence[tuple[str, str, str]]) -> str:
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
    if readme_path.is_symlink():
        raise ValueError(f"Refusing to replace symlink: {readme_path}")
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
            newline="\n",
            dir=readme_path.parent,
            prefix=f".{readme_path.name}.",
            delete=False,
        ) as fh:
            tmp_path = Path(fh.name)
            os.fchmod(fh.fileno(), mode)
            fh.write(updated)
            fh.flush()
            os.fsync(fh.fileno())
        tmp_path.replace(readme_path)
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
    except (OSError, TypeError, ValueError, http.client.HTTPException) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    if args.check and changed:
        print(f"{args.readme} is out of date.", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
