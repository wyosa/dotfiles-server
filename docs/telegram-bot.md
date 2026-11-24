# Telegram bot

Alerts, charts and a control panel for the server, in one chat.

```bash
bash scripts/services/alerts.sh
```

The script asks for a bot token (@BotFather → `/newbot`), shows a one-time
code to send to the bot (`/start 123456`) and takes the chat id from the chat
that sent it — not from whoever wrote to a new bot first. It installs the bot
and runs it as `server-alerts.service`, sandboxed — started at boot,
restarted if it crashes. Then send `/start`.

The bot is built on the server from `alerts/` with the distribution's Go
(`golang-go`, installed on first use): nothing is downloaded but signed
source ([dfs.md](dfs.md#signed-updates)). Its version is a hash of that
source; `dfs update` rebuilds it when the source changes, and
`dfs check alerts` tells whether the running binary matches.

Turn on two-step verification in Telegram (Settings → Privacy → Two-Step
Verification): whoever controls your Telegram account controls the panel.

## Panel

`/start` posts one panel. Buttons edit it in place; every section has
`← Back` and `↻ Refresh`, confirmations appear in the same message. After
2 minutes without taps the panel returns to the main menu.

The menu's title is the server: its public address, CPU, cores, RAM and the
root disk (`203.0.113.5 / EPYC 7763 / 4 cores / 8GB RAM / 80GB SSD`). Behind
NAT (at home, in a VM) the bot learns the public address from Cloudflare
(`https://1.1.1.1/cdn-cgi/trace`, once an hour); a server with a public
address of its own asks nobody.

A typed command (`/status`, `/reboot`, …) opens a standalone window:
`✕ Close` / `✕ Cancel` remove it.

With Bans open, send an address to unban it: the Bans message asks for
confirmation and then shows the list again. In a group the bot sees plain
messages only with privacy mode off (or as an admin); `/unban <ip>` works
everywhere.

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
update is running. In a private chat only you can run them; in a group with
`TG_ADMINS` the bot answers only those users (everyone else is ignored), and
without it everybody sees the views but nobody can run actions.
`ALLOW_ACTIONS=0` turns them off.

`/restart` refuses units that belong to the system itself
(`DefaultDependencies=no`, or a `SuccessAction`/`FailureAction` such as
`systemd-poweroff.service`): from Telegram you restart services, not power
off the machine or load kernel modules. The bot leaves any other group it is
added to.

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

Metrics are sampled every minute and kept for 8 days. Graphs shows CPU (%),
RAM and disk `/` (bytes) and network as text: a line of block characters per
metric with the top of its scale on the left and a shared time axis
(`-24h … now`) underneath. They are as wide as a Telegram Desktop message
gets; on a phone the chart lines wrap.

Times of day (backup snapshots, next run, unit start) are the server's, with
its zone (`Nov 24 03:00 UTC`): set `TIMEZONE` (`system` step) to see your own.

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
| `TG_ADMINS` |  | group chats: the only user ids the bot answers and lets run actions |
| `TG_COMMANDS` | `1` | answer commands (one server per bot) |
| `MESSAGE_TTL` | `2m` | lifetime of bot replies, `0` = keep |
| `ALERT_TTL` | `0` | lifetime of alerts, `0` = keep |
| `HC_PING_URL` |  | dead man's switch ping URL, empty = off |
| `ALERT_BACKUP_AGE` | `26h` | alert when the last successful backup is older, `0` = off |
| `ALERT_DOTFILES_UPDATES` | `1` | alert on new dotfiles-server commits |
| `DFS_REPO` |  | dotfiles-server checkout, written by `alerts.sh` |
| `TG_API_URL` |  | self-hosted Bot API server; `https://` (plain `http://` only on localhost) |

Use one bot per server: alerts don't name the server, and Telegram lets only
one process answer a bot's commands.

```bash
journalctl -u server-alerts            # logs
sudo server-alerts send "text"         # message from scripts
sudo server-alerts stats -range 24h    # charts in the terminal
```
