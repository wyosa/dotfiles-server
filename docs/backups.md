# Backups

Daily [restic](https://restic.net) backups with retention.

```bash
bash scripts/services/backup.sh
```

The script asks for a repository and a password, checks the password against
an existing repository (or creates a new one) and runs the first backup.
Re-running it with a wrong password changes nothing.

> **Store the password.** Without it the backups cannot be restored.

## Repository

| | |
|---|---|
| local / mounted disk | `/mnt/backup/restic` |
| SFTP | `sftp:user@host:/srv/restic` — root needs key access: `sudo ssh user@host` |
| S3-compatible | `s3:https://s3.eu-central-1.amazonaws.com/bucket/server` |
| Backblaze B2 | `b2:bucket:server` |
| REST server | `rest:https://host:8000/` |

## Schedule

`server-backup.timer` runs daily at `BACKUP_TIME` (default 03:30, ±30 min) and
keeps 7 daily, 4 weekly and 6 monthly snapshots. Paths default to
`/etc /home /root /srv /opt`.

Executables in `/etc/restic/hooks.d/` run before each backup, in name order —
e.g. a database dump into a backed-up path. Exclusions: `/etc/restic/excludes`.

A failed backup sends a Telegram alert when the [bot](telegram-bot.md) is set up.

## Commands

```bash
sudo server-backup                                  # back up now
sudo server-backup snapshots                        # list snapshots
sudo server-backup restore latest --target /tmp/r   # restore
sudo server-backup check                            # verify the repository
journalctl -u server-backup                         # logs
```

`server-backup <args>` runs any restic command with the config loaded.

## Settings

`/etc/restic/env` (root, 600) — written by `backup.sh`; or preset in
`server.env`: `RESTIC_REPOSITORY`, `RESTIC_PASSWORD`, `BACKUP_PATHS`,
`BACKUP_TIME`, `BACKUP_KEEP_DAILY` / `WEEKLY` / `MONTHLY`, plus `AWS_*` or
`B2_*` keys for cloud storage.
