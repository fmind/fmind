# AGENTS.md

`fmind/fmind` is Médéric Hurier's public GitHub profile repository, publishing [README.md](README.md) with an automated feed of recent articles from `www.fmind.dev`.

It owns only the profile copy, banner asset, and the `fmind-ops` updater CLI, leaving articles, website publishing, and client work in their own repositories.

## Principles

- **Public personal repo, zero secrets**: Speak only for Médéric Hurier (never clients, 33N Ventures, IMA, or AAIF), and never commit secrets or private data.
- **Generated articles block only**: Never hand-edit between `<!-- articles:start -->` and `<!-- articles:end -->` in [README.md](README.md), keeping one ordered marker pair refreshed via `fmind-ops`.
- **Zero-dependency static Go**: Keep `cmd/fmind-ops` stdlib-only with `CGO_ENABLED=0` static builds, isolating auxiliary tools like `govulncheck` under `tools/*.mod`.
- **Untrusted remote feed**: Allow HTTPS on `www.fmind.dev` only, block private or reserved IPs via DNS-pinned dialing, cap payload and redirects, require canonical `/articles/...` paths, and sanitize and escape titles.
- **Safe atomic README writes**: Read and replace [README.md](README.md) through `os.Root` regular-file checks (no symlinks) with atomic temp-file rename and directory sync.
- **Split least-privilege automation**: Keep `update-articles.yml` split into a read-only `prepare` job (`mise run all`) and a `contents: write` `commit` job on `main` using the GitHub Contents API with the verified blob SHA.
- **Offline-first checks, pinned tools**: Keep `mise run check` and `mise run test` fully offline (fixtures or `httptest` only), regenerate `mise.lock` via `mise`, and keep Actions SHA-pinned via `arbitre`.

## Commands

- **Full CI gate**: `mise run all` (runs `check` and `test` in parallel, then `build`). List tasks via `mise tasks`.
- **Focused checks and tests**: `mise run check`, `mise run test`, or `go test -race ./cmd/fmind-ops -run <Pattern>`.
- **Format, setup, and build**: `mise run format` (Go and `dprint`), `mise run install` (modules and Lefthook), and `mise run build` (writes static `bin/fmind-ops`).
- **Refresh articles online**: `mise run articles:check` or `mise run articles:update` (pass `--source <file>` to `go run ./cmd/fmind-ops` for offline runs).
- **Online security and upgrades**: `mise run secure` (`vuln`, `mise audit`, strict `arbitre`, online `lychee`) and `mise run upgrade`.

## Layout

- **Profile assets**: Public GitHub profile page in [README.md](README.md) and header artwork in [assets/banner.svg](assets/banner.svg).
- **`cmd/fmind-ops/`**: Stdlib-only Go CLI and unit/smoke tests for fetching, validating, sorting, and updating the profile article list.
- **`.github/` & `tools/`**: CI (`ci.yml`), weekly security (`security.yml`), article refresh (`update-articles.yml`), `arbitre.yaml`, `dependabot.yml`, and isolated `govulncheck.mod`.
- **Tooling configs**: Toolchain and gates in [mise.toml](mise.toml), `lefthook.yml`, `.golangci.yml`, `.vale.ini`, `.typos.toml`, `dprint.jsonc`, and `.betterleaks.toml`.
- **Policy and license**: Repo code and copy use [LICENSE](LICENSE) (MIT), and shared community health policies (`SECURITY.md`) come from `fmind/.github`.

## Gotchas

- **Cross-repo workflow dispatch**: `fmind/www` dispatches `update-articles.yml` post-deploy via `WORKFLOW_DISPATCH_TOKEN`, and `prepare` aborts if `git status --porcelain` differs from ` M README.md`.
- **Bot-blocked profile links**: `mise run check` runs `lychee --offline`, while `mise run secure` checks external links excluding `x.com/fmind_dev` (HTTP 403) and accepting HTTP 999 for LinkedIn.
