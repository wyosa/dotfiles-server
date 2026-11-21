# Managing servers

## New server

```bash
curl -fsSL https://raw.githubusercontent.com/wyosa/.dotfiles-server/main/scripts/bootstrap.sh | bash
curl -fsSL …/bootstrap.sh | bash -s -- --all --yes     # arguments go to install.sh
```

Installs git, clones to `~/.dotfiles-server` (or pulls), starts
`install.sh`.

## dfs

On the server (`~/.local/bin/dfs`, linked by the dotfiles step):

| | |
|---|---|
| `dfs update` | `git pull`, show the new commits, re-apply only the steps whose files changed and that are set up here |
| `dfs update --yes` | the same without questions |
| `dfs check [steps]` | verify everything, or `dfs check docker,ssh` |
| `dfs install [args]` | `install.sh` (no args: the menu) |
| `dfs status` | server status |
| `dfs motd` | the [login summary](system.md#login-summary) |
| `cd "$(dfs root)"` | to the repository |

The [bot](telegram-bot.md) alerts when the repository has new commits.

## From your machine

```bash
task deploy HOST=web-1                   # sync, then the menu there
task deploy HOST=web-1 -- --all --yes    # sync, then install.sh --all --yes
task check HOST=web-1                    # install.sh --check there, no sync
```

`HOST` is anything `ssh` accepts. The working tree, uncommitted changes and
`.git` included, is mirrored to `~/.dotfiles-server` (files deleted here are
deleted there). The server keeps its `server.env`, unless `hosts/<HOST>.env`
exists here (git-ignored) — then that file becomes it.
