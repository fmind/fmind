# AGENTS.md

`fmind/fmind` is Médéric Hurier's public GitHub profile repository, publishing [README.md](README.md) and its header banner.

It owns only the profile copy and banner asset, leaving articles, website publishing, and client work in their own repositories.

## Principles

- **Public personal repo, zero secrets**: Speak only for Médéric Hurier (never clients, 33N Ventures, IMA, or AAIF), and never commit secrets or private data.
- **Single source of truth**: Link out to `www.fmind.dev/articles/` and `www.fmind.dev/news/` rather than mirroring volatile feeds in [README.md](README.md).
- **Offline-first checks, pinned tools**: Keep `mise run all` fully offline, regenerate `mise.lock` via `mise`, and keep Actions SHA-pinned via `arbitre`.

## Commands

- **Full CI gate**: `mise run all` (runs `check`). List tasks via `mise tasks`.
- **Format and setup**: `mise run format` (`dprint`) and `mise run install` (Lefthook hooks).
- **Online security and upgrades**: `mise run secure` (strict `arbitre` and online `lychee`) and `mise run upgrade`.

## Layout

- **Profile assets**: Public GitHub profile page in [README.md](README.md) and header artwork in [assets/banner.svg](assets/banner.svg).
- **`.github/`**: CI (`ci.yml`), weekly security (`security.yml`), and workflow lint rules (`arbitre.yaml`).
- **Tooling configs**: Toolchain and gates in [mise.toml](mise.toml), `lefthook.yml`, `lychee.toml`, `.typos.toml`, `dprint.jsonc`, and `.betterleaks.toml`.
- **Policy and license**: Repo copy uses [LICENSE](LICENSE) (MIT), and shared community health policies (`SECURITY.md`) come from `fmind/.github`.

## Gotchas

- **Bot-blocked profile links**: `mise run check` runs `lychee --offline`, while `mise run secure` checks external links excluding `x.com/fmind_dev` (HTTP 403) and accepting HTTP 999 for LinkedIn.
