# SSH, firewall, fail2ban

```bash
bash scripts/install.sh --only security   # ssh, firewall, fail2ban, upgrades
```

## SSH

Settings go to `/etc/ssh/sshd_config.d/00-dotfiles-server.conf`, included
first so they win: key authentication on, `MaxAuthTries 6`, no X11
forwarding. The config is validated (`sshd -t`) before the reload; on any
error both files are restored. Backups: `/etc/ssh/dotfiles-backup.*` (the
last 5).

`SSH_KEY_ONLY=1` turns passwords off — refused when root and sudo users have
no keys, and asks for proof when this session didn't log in with a key.
root, if it may log in at all, then needs a key too.

The ports of the configured SSH and of the current session are always
allowed in UFW before a reload.

## Firewall

UFW: deny incoming, allow outgoing. SSH ports are rate-limited (`ufw limit`);
plain `allow` rules for SSH that would bypass the limit are removed.
`UFW_ALLOW="80/tcp 443/tcp"` opens more ports.

Docker publishes ports past UFW — see [docker.md](docker.md).

## Fail2ban

The `sshd` jail reads the journal: 3 failed logins within 10 minutes → 24 h
ban. localhost and Tailscale addresses are never banned, plus
`F2B_IGNOREIP`. Bans can be listed and lifted from the
[bot](telegram-bot.md) (`/bans`, `/unban`).

```bash
sudo fail2ban-client status sshd        # banned IPs
sudo fail2ban-client set sshd unbanip 203.0.113.7
```

Security updates: [updates.md](updates.md). SSH only through a VPN:
[tailscale.md](tailscale.md).
