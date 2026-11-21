```
         __      __  _____ __ 
    ____/ /___  / /_/ __(_) /__  _____      ________  ______   _____  _____
   / __  / __ \/ __/ /_/ / / _ \/ ___/_____/ ___/ _ \/ ___/ | / / _ \/ ___/
 _/ /_/ / /_/ / /_/ __/ / /  __(__  )_____(__  )  __/ /   | |/ /  __/ /
(_)__,_/\____/\__/_/ /_/_/\___/____/     /____/\___/_/    |___/\___/_/
```

Dotfiles & setup scripts for Ubuntu 22.04+ / Debian 12+.

```bash
curl -fsSL https://raw.githubusercontent.com/wyosa/.dotfiles-server/main/scripts/bootstrap.sh | bash
```

or by hand:

```bash
git clone https://github.com/wyosa/.dotfiles-server.git ~/.dotfiles-server
cd ~/.dotfiles-server && bash scripts/install.sh
```

### Usage

```bash
bash scripts/install.sh                          # menu
bash scripts/install.sh --all --yes              # full install, no questions
bash scripts/install.sh --only docker,firewall   # selected steps
bash scripts/install.sh --check                  # verify, change nothing
bash scripts/ssh-key.sh github                   # SSH key for GitHub, GitLab, Gitea, Tangled, servers
```

Run as a normal user — the scripts use `sudo`. Preset answers in `server.env`,
see [`server.env.example`](server.env.example).

Afterwards, on the server:

```bash
dfs update        # git pull, re-apply the steps whose files changed
dfs check         # verify everything
dfs status        # server status · dfs motd — the login summary
```

### Steps

| | |
|---|---|
| `dotfiles` | bash, readline, git, tmux, vim, `dfs` — [shell](#shell) |
| `packages` | base tools, fzf, ripgrep, fd, bat, btop, duf, molly-guard, Go Task |
| `system` | timezone, hostname, swap, locale, NTP, journald limit, login summary |
| `docker` | Docker Engine + Compose, log rotation, ports on 127.0.0.1, weekly cleanup |
| `ssh` | key auth, optionally keys only, validated config |
| `firewall` | UFW, rate-limited SSH |
| `fail2ban` | 3 failed logins → 24 h ban |
| `upgrades` | daily security updates, optional automatic reboot |
| `alerts` | Telegram bot — [docs/telegram-bot.md](docs/telegram-bot.md) |
| `backup` | restic backups, database dumps — [docs/backups.md](docs/backups.md) |
| `tailscale` | VPN, optionally SSH only via the tailnet |

`--all` runs the first eight.

### Shell

- As you type, the rest of a matching command appears in gray
  ([ble.sh](https://github.com/akinomyoga/ble.sh)): `→` or `End` accepts it,
  `Alt-F` one word. `DFS_BLESH=0 bash` for a shell without it.
- `↑`/`↓` search the history by what is typed; `Ctrl-R` fuzzy history,
  `Ctrl-T` files, `Alt-C` directories (fzf).
- The prompt shows the exit code when it isn't 0 and the duration from 5 s.
- vim: `Space` leader, `<leader>sf` files, `<leader>sg` grep (ripgrep),
  `\` file tree, `Alt-h/j/k/l` resize splits, yanks reach your local
  clipboard over SSH (OSC 52), `Esc Esc` clears the search highlight.
- Per server, in `~/.bashrc.local`: `DFS_THEME=dark` for a dark terminal,
  `PROMPT_COLOR='01;35'` to mark production, `DFS_TMUX_AUTO=1` to land in
  tmux on SSH login. `~/.vimrc.local` and `~/.gitconfig.local` likewise.

### Development

```bash
task                                    # list tasks
task lint                               # what CI runs: bash -n, shellcheck, shfmt, gofmt, go vet
task fmt · task test · task hooks       # format, bot tests, pre-commit hook
task smoke IMAGE=ubuntu:24.04           # install in a fresh container
task deploy HOST=web-1 -- --all --yes   # sync this checkout to a server, run install.sh
task check HOST=web-1                   # install.sh --check over SSH
```

`deploy` mirrors the working tree (with `.git`) to `~/.dotfiles-server` on the
server; `hosts/<host>.env` (git-ignored) becomes its `server.env`.
