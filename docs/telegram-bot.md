# Telegram bot

Alerts, charts and a control panel for the server, in one chat.

```bash
bash scripts/services/alerts.sh
```

The script asks for a bot token (@BotFather → `/newbot`), finds your chat id
after you message the bot, builds the bot (`alerts/`, Go, standard library
only) and runs it as `server-alerts.service` — started at boot, restarted if it
crashes. Then send `/start`.

## Panel

`/start` posts one panel. Buttons edit it in place; every section has
`← Back` and `↻ Refresh`, confirmations appear in the same message. After
2 minutes without taps the panel returns to the main menu.

A typed command (`/status`, `/reboot`, …) opens a standalone window:
`✕ Close` / `✕ Cancel` remove it.

The chat stays clean: typed commands are removed, bot replies delete
themselves 2 minutes after the last tap, action results arrive as a separate
message with a countdown. Alerts stay until `✕ Dismiss`.

## Commands

| | |
|---|---|
| `/start` | control panel |
| `/status` | uptime, load, memory, disks, units, containers, bans |
| `/stats [1h\|24h\|7d]` | CPU, memory and network charts |
| `/top` | top processes |
| `/docker` | containers, logs, restart |
| `/services` · `/restart <unit>` | systemd units |
| `/logs <unit> [n]` | journal of a unit |
| `/updates` | pending updates, install security updates |
| `/backup` | snapshots, run a backup now |
| `/bans` · `/unban <ip>` | fail2ban |
| `/reboot` | reboot |

Actions always ask for confirmation; a reboot warns when a backup or an
update is running. In a private chat only you can run them,
in a group only the users in `TG_ADMINS`; `ALLOW_ACTIONS=0` turns them off.

## Alerts

- disk space and inodes — at the threshold, at 95 % and when full
  (99 % or under 1 GB free)
- processes killed for lack of memory (OOM)
- SSH logins, failed services, reboot required
- unhealthy or crash-looping containers
- installed updates, failed backups, optionally every fail2ban ban
- overdue backups — no successful run for `ALERT_BACKUP_AGE` (a timer that
  never fired doesn't fail)
- new commits for dotfiles-server (checked every 6 h, read-only) — `dfs update`
- automatic reboots (`AUTO_REBOOT`), a minute before they happen
- after a reboot: how long the server was down, and whether it was a
  planned reboot or a crash / power loss

Each alert is sent once, with a follow-up when it clears; restarting the bot
doesn't repeat them.

## Dead man's switch

The bot can't tell you that the server is down. Create a check on
[healthchecks.io](https://healthchecks.io) (period 1 min, grace ~5 min),
connect its Telegram integration and put the ping URL in `HC_PING_URL`: the
bot pings after every round of checks, and when the pings stop, healthchecks
alerts you. Any URL that expects a periodic GET works too (e.g. an Uptime Kuma
push monitor).

## Charts

Metrics are sampled every minute and kept for 8 days. Charts are text
sparklines; when Telegram enables
[widgets](https://core.telegram.org/bots/widgets) for the bot, an interactive
HTML chart is offered as well.

## Settings

`/etc/server-alerts/config.env` (root, 600) — written by `alerts.sh`, restart
the service after editing.

| | default | |
|---|---|---|
| `ALERT_SSH_LOGIN` | `1` | alert on SSH logins |
| `ALERT_FAIL2BAN` | `0` | alert on every ban |
| `ALERT_DISK_PERCENT` | `90` | disk threshold, `0` = off |
| `ALERT_OOM` | `1` | alert on out-of-memory kills |
| `ALLOW_ACTIONS` | `1` | reboot, restarts, updates, backups |
| `TG_ADMINS` |  | group chats: user ids allowed to run actions |
| `TG_COMMANDS` | `1` | answer commands (one server per bot) |
| `MESSAGE_TTL` | `2m` | lifetime of bot replies, `0` = keep |
| `ALERT_TTL` | `0` | lifetime of alerts, `0` = keep |
| `HC_PING_URL` |  | dead man's switch ping URL, empty = off |
| `ALERT_BACKUP_AGE` | `26h` | alert when the last successful backup is older, `0` = off |
| `ALERT_DOTFILES_UPDATES` | `1` | alert on new dotfiles-server commits |
| `DFS_REPO` |  | dotfiles-server checkout, written by `alerts.sh` |

Use one bot per server: alerts don't name the server, and Telegram lets only
one process answer a bot's commands.

```bash
journalctl -u server-alerts            # logs
sudo server-alerts send "text"         # message from scripts
sudo server-alerts stats -range 24h    # charts in the terminal
```
