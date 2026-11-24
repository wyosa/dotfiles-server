# Managing servers

## New server

```bash
curl -fsSL https://raw.githubusercontent.com/wyosa/dotfiles-server/main/scripts/bootstrap.sh | bash
curl -fsSL …/bootstrap.sh | bash -s -- --all --yes     # arguments go to install.sh
```

Installs git, clones to `~/.dotfiles-server` (an existing clone is left as
it is: `dfs update` updates it), starts
`install.sh`. Piping a script into bash trusts this repository as it is
today; read it first if that matters (`curl … -o bootstrap.sh`).

## dfs

On the server (`~/.local/bin/dfs`, linked by the dotfiles step):

| | |
|---|---|
| `dfs update` | fetch, [check signatures](#signed-updates), show the new commits, fast-forward, re-apply only the steps whose files changed and that are set up here |
| `dfs update --yes` | the same without questions |
| `dfs check [steps]` | verify everything, or `dfs check docker,ssh` |
| `dfs install [args]` | `install.sh` (no args: the menu) |
| `dfs status` | server status |
| `dfs motd` | the [login summary](system.md#login-summary) |
| `cd "$(dfs root)"` | to the repository |

The [bot](telegram-bot.md) alerts when the repository has new commits.

## Signed updates

What `dfs update` pulls runs as root. Without signatures a stolen GitHub
account means root on every server. On your machine, once:

```bash
task signing        # this repo signs commits and tags with ~/.ssh/id_ed25519.pub
git add .allowed_signers && git commit -m "Trust my signing key" && git push
```

From then on `dfs update` refuses to update when any new commit lacks a valid
SSH signature by a key in `.allowed_signers` — the file as it is in the
commit the server already has, so a new commit can't add its own key (a
signed commit can add or replace keys). Without `.allowed_signers` it warns
and updates. Merges made in GitHub's web UI are signed by GitHub, not by
you: merge locally instead.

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
