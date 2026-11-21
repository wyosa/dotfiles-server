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
```

## Layout

| | |
|---|---|
| `scripts/install.sh` | menu and steps; each step is a script with `apply` and `verify` (`--check`) |
| `scripts/lib/common.sh` | prompts, `server.env`, apt, UFW/SSH helpers |
| `scripts/bin/` | server-side tools: `server-backup`, `server-auto-reboot`, `dfs` |
| `scripts/hooks/`, `scripts/motd/` | backup hooks, login summary |
| `alerts/` | the Telegram bot, Go standard library only |

## Rules

- shell: bash, 3-space indent, `shfmt` settings in `.editorconfig`
- every setting can come from `server.env` (`ask`, `ask_yn`), so `--yes`
  never stops at a prompt
- a step run twice changes nothing the second time
- the bot builds with Go 1.18 (Ubuntu 22.04): no newer standard library
- CI: `.github/workflows/lint.yml` — lint, Go on 1.18 and stable, smoke on
  four images
