# Development

Needs [Go Task](https://taskfile.dev), shellcheck, Go and Docker (or
shfmt; without it shfmt runs in Docker).

```bash
task                            # list tasks
task lint                       # bash -n, shellcheck, shfmt, gofmt, go vet — what CI runs
task fmt                        # shfmt + gofmt in place
task test                       # Go tests of the bot
task smoke                      # install dotfiles + packages in fresh Debian 12/13, Ubuntu 22.04/24.04
task smoke IMAGE=ubuntu:24.04   # one image
task hooks                      # pre-commit hook: the same checks on staged files
task signing                    # sign commits/tags with your SSH key (docs/dfs.md)
task release VERSION=v1.2.3     # publish the bot and pin it (below)
```

## Releases

Servers don't build the bot: they download the binary of the GitHub release
pinned in `alerts/RELEASE` and install it only if its SHA-256 matches.
`task release VERSION=v1.2.3` (needs `gh`, logged in, and a pushed, clean
`main`):

1. tags `HEAD` and pushes the tag; `.github/workflows/release.yml` tests,
   builds static `server-alerts-linux-{amd64,arm64}` and publishes them with
   `SHA256SUMS` and a signed build provenance;
2. waits for the run, downloads the binaries and verifies `SHA256SUMS` and
   the provenance (`gh attestation verify`);
3. writes the hashes to `alerts/RELEASE`, commits (signed) and pushes.

`dfs update` then installs the new bot. Changes to `alerts/*.go` reach
servers only with a release; `ALERTS_BUILD=1` builds from source on the
server instead.

## Layout

| | |
|---|---|
| `scripts/install.sh` | menu and steps; each step is a script with `apply` and `verify` (`--check`) |
| `scripts/lib/common.sh` | prompts, `server.env`, apt, UFW/SSH helpers |
| `scripts/bin/` | server-side tools: `server-backup`, `server-auto-reboot`, `dfs` |
| `scripts/release.sh`, `scripts/signing.sh` | `task release`, `task signing` (run on your machine) |
| `scripts/hooks/`, `scripts/motd/` | backup hooks, login summary |
| `alerts/` | the Telegram bot, Go standard library only; `alerts/RELEASE` pins its binaries |

## Rules

- shell: bash, 3-space indent, `shfmt` settings in `.editorconfig`
- every setting can come from `server.env` (`ask`, `ask_yn`), so `--yes`
  never stops at a prompt; `server.env` accepts only keys documented in
  `server.env.example` — add new ones there
- a step run twice changes nothing the second time
- the bot builds with Go 1.18 (Ubuntu 22.04): no newer standard library
- CI: `.github/workflows/lint.yml` — lint, Go on 1.18 and stable, smoke on
  four images; actions are pinned by commit SHA
- downloads are pinned: apt keys by fingerprint, archives and binaries by
  SHA-256
