# Updates

```bash
bash scripts/services/unattended-upgrades.sh
```

unattended-upgrades installs security updates daily, with the distribution's
own origins (Debian-Security / Ubuntu security); the package cache is
cleaned weekly. The [bot](telegram-bot.md) reports every run and when a reboot is
needed; so does the [login summary](system.md#login-summary).

## Automatic reboot

`AUTO_REBOOT=1` (asked by the step): every day at `AUTO_REBOOT_TIME`
(05:00) the server reboots — only when an installed update needs it (kernel,
libc…).

- waits while a backup, a repository check or a package installation runs
  (up to 2 h, then it tries the next day)
- a minute before: an alert in Telegram and a message to logged-in users
- after it: the bot reports the server back online
- a time missed while the server was off is not caught up after boot

`server-auto-reboot.timer` → `/usr/local/sbin/server-auto-reboot`.

```bash
systemctl list-timers server-auto-reboot.timer   # next check
journalctl -u server-auto-reboot                 # what it did
cat /var/run/reboot-required.pkgs                # what needs the reboot
```
