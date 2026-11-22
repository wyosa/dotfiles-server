# SSH, firewall, fail2ban

```bash
bash scripts/install.sh --only security   # ssh, firewall, fail2ban, upgrades
```

## SSH

Settings go to `/etc/ssh/sshd_config.d/00-dotfiles-server.conf`, included
first so they win. The config is validated (`sshd -t`) before the reload; on
any error both files are restored. Backups: `/etc/ssh/dotfiles-backup.*` (the
last 5). `--check` confirms that every line of the file is in effect.

| | |
|---|---|
| keys only | `SSH_KEY_ONLY`, see below |
| root | only with a key (`PermitRootLogin prohibit-password`) when it was `yes`; `no` stays `no` |
| `MaxAuthTries 6`, `LoginGraceTime 30` | agents with several keys still get in; idle half-open logins are dropped |
| `AllowAgentForwarding no` | root here can't use your local keys while you are logged in; `SSH_AGENT_FORWARDING=1` allows it |
| `AllowTcpForwarding local` | `-L`/`-D` tunnels (Docker ports on 127.0.0.1, VS Code Remote) work, `-R` can't publish ports from the server; `SSH_TCP_FORWARDING=no\|local\|yes` |
| `X11Forwarding no`, `PermitTunnel no` | |
| `ClientAliveInterval 300` × 2 | dead connections close after ~10 min |
| `DebianBanner no` | the greeting doesn't reveal the distribution's patch level |

### Keys only

`SSH_KEY_ONLY=1` turns passwords off. It is the default when that can't lock
anyone out: root or a sudo user has keys and this session logged in with a
key — or the run is cloud-init's (no SSH session, no sudo, no terminal;
`sudo -i` hides how its session logged in, so it doesn't count). It is
refused when nobody has keys, and asks for proof when this session didn't
log in with a key. Once on, re-runs keep it without asking again. If root
has no key and this session is root, root keeps its password.

The ports of the configured SSH and of the current session are always
allowed in UFW before a reload.

## Firewall

UFW: deny incoming, allow outgoing. SSH ports are rate-limited (`ufw limit`);
plain `allow` rules for SSH that would bypass the limit are removed.
`UFW_ALLOW="80/tcp 443/tcp"` opens more ports.

Docker publishes ports past UFW — see [docker.md](docker.md).

## Fail2ban

The `sshd` jail reads the journal in aggressive mode — probes that never
try a password count too: 3 failures within 10 minutes → 24 h ban, doubling
for every repeat ban of the same address (up to 4 weeks). localhost is never
banned, nor — once Tailscale is installed — the tailnet, plus
`F2B_IGNOREIP`. Bans can be listed and lifted from the
[bot](telegram-bot.md) (`/bans`, `/unban`).

```bash
sudo fail2ban-client status sshd        # banned IPs
sudo fail2ban-client set sshd unbanip 203.0.113.7
```

## Kernel

The `system` step hardens kernel and network settings (sysctl) —
[system.md](system.md#kernel-hardening).

Security updates: [updates.md](updates.md). SSH only through a VPN:
[tailscale.md](tailscale.md). Signed updates of this repository:
[dfs.md](dfs.md#signed-updates).
