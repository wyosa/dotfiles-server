```
         __      __  _____ __ 
    ____/ /___  / /_/ __(_) /__  _____      ________  ______   _____  _____
   / __  / __ \/ __/ /_/ / / _ \/ ___/_____/ ___/ _ \/ ___/ | / / _ \/ ___/
 _/ /_/ / /_/ / /_/ __/ / /  __(__  )_____(__  )  __/ /   | |/ /  __/ /
(_)__,_/\____/\__/_/ /_/_/\___/____/     /____/\___/_/    |___/\___/_/
```

Dotfiles & setup scripts for Ubuntu Server / Debian (Ubuntu 22.04+, Debian 12+).

### Quick start

```bash
git clone https://github.com/wyosa/.dotfiles-server.git ~/.dotfiles-server
cd ~/.dotfiles-server
bash scripts/install.sh            # interactive menu
```

Run it as your normal user — the scripts call `sudo` themselves (as root without
sudo, e.g. fresh Debian, they run the commands directly).

### Usage

```bash
bash scripts/install.sh --all --yes               # full install, no questions
bash scripts/install.sh --only docker,firewall    # selected steps
bash scripts/install.sh --only security           # ssh, firewall, fail2ban, upgrades
bash scripts/install.sh --check                   # verify everything, change nothing
bash scripts/services/firewall.sh --check         # any step can be run on its own
```

Answers can be preset in `server.env` (git-ignored) — copy
[`server.env.example`](server.env.example). With `--yes` (or without a
terminal, e.g. cloud-init) unset values fall back to safe defaults. Environment
variables win over the file. Every step prints a summary; a failed step does not
stop the following ones.

### Steps

| Step | Script | What it does |
|---|---|---|
| `dotfiles` | `scripts/dotfiles.sh` | Link dotfiles; git identity and `zdiff3` (git ≥ 2.35) go to `~/.gitconfig.local` |
| `packages` | `scripts/packages.sh` | Base packages, molly-guard, Go Task (official APT repository) |
| `system` | `scripts/system.sh` | Timezone, hostname, swap, `en_US.UTF-8`, NTP, journald size limit |
| `docker` | `scripts/services/docker.sh` | Docker Engine + Compose |
| `ssh` | `scripts/services/sshd.sh` | Enable SSH keys; preserve password/root policy; validate and back up changes |
| `firewall` | `scripts/services/firewall.sh` | UFW: deny incoming, rate-limit SSH, extra ports from `UFW_ALLOW` |
| `fail2ban` | `scripts/services/fail2ban.sh` | 3 attempts → 24h ban on SSH |
| `upgrades` | `scripts/services/unattended-upgrades.sh` | Daily security updates (no auto-reboot) |
| `alerts` | `scripts/services/alerts.sh` | Telegram bot: alerts, charts, server commands ([below](#telegram-bot)) |
| `tailscale` | `scripts/services/tailscale.sh` | Tailscale VPN; optionally SSH only via the tailnet |
| `backup` | `scripts/services/backup.sh` | Daily restic backups with retention |

`--all` runs the first eight; `alerts`, `tailscale` and `backup` are set up
separately because they need tokens and decisions.

### Telegram bot

`bash scripts/services/alerts.sh` asks for the bot token (@BotFather →
`/newbot`) and finds your chat id after you message the bot. The bot
(`alerts/`, Go, standard library only) is built on the server — `golang-go` is
installed if Go is missing — and runs as `server-alerts.service`: enabled at
boot and restarted forever if it crashes. Open `/menu` in the chat.

**Alerts** — SSH logins, disk above the threshold, failed systemd units, reboot
required, unhealthy/restarting containers, unattended-upgrades results, failed
backups, optionally every fail2ban ban. Each alert is sent once, plus a message
when it clears; after a reboot the bot says it is back.

**Commands**

| Command | |
|---|---|
| `/menu` | buttons for everything below |
| `/status` | uptime, load, memory, disks, failed units, containers, bans |
| `/stats [1h\|24h\|7d]` | CPU, memory and network chart for the last hour/day/week |
| `/top` | top processes by CPU and memory |
| `/docker` | containers, restart buttons |
| `/services`, `/restart <unit>` | failed units, restart a unit |
| `/logs <unit> [n]` | last journal lines of a unit |
| `/updates` | pending updates, install security updates now |
| `/backup` | recent snapshots, run a backup now |
| `/bans`, `/unban <ip>` | fail2ban |
| `/reboot` | reboot the server |

Actions (reboot, restarts, updates, backups, unban) always ask for
confirmation with buttons and can be turned off (`ALLOW_ACTIONS=0`). In a
private chat only you can run them; in a group only the users in `TG_ADMINS`.

**Charts** use Telegram widgets (Bot API 10.4): an interactive chart inside the
message with 1h / 24h / 7d switches, light and dark theme. Widgets work in
private chats with an up-to-date Telegram app; in groups (and old apps) the bot
sends text sparklines instead. The bot samples metrics every minute and keeps
8 days in `/var/lib/server-alerts/metrics`.

- One bot answers commands on one server only (Telegram allows one poller per
  bot): use a bot per server, or `TG_COMMANDS=0` on the others (alerts still work).
- Config: `/etc/server-alerts/config.env` (root, 600); logs:
  `journalctl -u server-alerts`; manual message: `sudo server-alerts send "text"`;
  chart in the terminal: `sudo server-alerts stats -range 24h`.

### Backups

`bash scripts/services/backup.sh` asks for a restic repository (local path,
`sftp:`, `s3:`, `b2:`, `rest:`) and a password — **store the password**, the
backups cannot be restored without it. Runs daily via `server-backup.timer`,
keeps 7 daily / 4 weekly / 6 monthly snapshots. Executables in
`/etc/restic/hooks.d/` run before each backup (e.g. database dumps).

```bash
sudo server-backup snapshots
sudo server-backup restore latest --target /tmp/restore
```

### Tailscale

`bash scripts/services/tailscale.sh` installs Tailscale and logs in (URL or
`TS_AUTHKEY`). It can then close the public SSH port — only from a session
that already comes through Tailscale, so you cannot lock yourself out from
here. Disable key expiry for the server in the Tailscale admin console. Run
the script again to re-open public SSH.

### Shell

- `~/.bashrc.local` for per-server settings, e.g. `PROMPT_COLOR='01;35'` on
  production (root is red by default)
- SSH login shows: reboot required, failed units, disks over 90%
- `apti` / `aptr` / `apts` — apt install / remove / search
- `sudo reboot` asks for the hostname first (molly-guard)
- tmux: `C-a` prefix, `v`/`y` copy to the local clipboard over SSH (OSC 52)

### Security defaults

- SSH: public key auth enabled; existing password and root login policy preserved
- SSH: MaxAuthTries 3, X11 forwarding disabled; managed include loaded first
- SSH: test key login in a second session before disabling password or root login
- UFW: deny incoming, allow all configured SSH ports and the current session port
- Docker-published ports bypass UFW — bind them to `127.0.0.1` unless public
- Fail2ban: 3 failed attempts → 24h ban
- Unattended upgrades: security patches auto-installed
