```
         __      __  _____ __ 
    ____/ /___  / /_/ __(_) /__  _____      ________  ______   _____  _____
   / __  / __ \/ __/ /_/ / / _ \/ ___/_____/ ___/ _ \/ ___/ | / / _ \/ ___/
 _/ /_/ / /_/ / /_/ __/ / /  __(__  )_____(__  )  __/ /   | |/ /  __/ /
(_)__,_/\____/\__/_/ /_/_/\___/____/     /____/\___/_/    |___/\___/_/
```

Dotfiles & setup scripts for Ubuntu 22.04+ / Debian 12+.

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

### Steps

| | |
|---|---|
| `dotfiles` | bash, git, tmux, aliases |
| `packages` | base tools, molly-guard |
| `system` | timezone, hostname, swap, locale, NTP, journald limit, kernel hardening |
| `docker` | Docker Engine + Compose, ports on 127.0.0.1 |
| `ssh` | keys only when safe, root only with a key, validated config |
| `firewall` | UFW, rate-limited SSH |
| `fail2ban` | 3 failed logins → 24 h ban, doubling for repeat offenders |
| `upgrades` | daily security updates (Docker, Tailscale too), service restarts |
| `alerts` | Telegram bot — [docs/telegram-bot.md](docs/telegram-bot.md) |
| `backup` | restic backups — [docs/backups.md](docs/backups.md) |
| `tailscale` | VPN, optionally SSH only via the tailnet |

`--all` runs the first eight.

### Docs

- [Shell](docs/shell.md) — bash, suggestions, fzf, tmux, vim
- [System](docs/system.md) — swap, locale, journald, login summary
- [SSH, firewall, fail2ban](docs/security.md)
- [Updates](docs/updates.md) — security updates, automatic reboot
- [Docker](docs/docker.md)
- [Telegram bot](docs/telegram-bot.md)
- [Backups](docs/backups.md)
- [Tailscale](docs/tailscale.md)
- [SSH keys](docs/ssh-keys.md)
- [Managing servers](docs/dfs.md) — bootstrap, `dfs`, deploy
- [Development](docs/development.md)
