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

`server-backup-verify.timer` reads back 5 % of the stored data on the 1st of
every month (`BACKUP_CHECK_SUBSET`, a different part each time), so damaged
or missing data shows up before you need it.

Runs never overlap: the timer, the bot's "Run now" and the monthly check
wait for each other.

## Append-only repository

The server's credentials can delete snapshots — so can whoever takes over
the server, and ransomware usually does. With `BACKUP_APPEND_ONLY=1` the
server only adds snapshots and never runs `forget --prune`; old snapshots are
removed from another, trusted machine. The repository must enforce it:

| | |
|---|---|
| REST server | `rest-server --append-only` (lock files may still be removed) |
| Backblaze B2 | an application key without `deleteFiles` for the server, a full key for pruning |
| S3 | a bucket with Object Lock / versioning; the server's key without `s3:DeleteObject` |

Retention, from the trusted machine (full-access credentials):

```bash
restic -r <repository> forget --tag server-backup --prune \
  --keep-daily 7 --keep-weekly 4 --keep-monthly 6
```

## Databases in Docker

Copying the files of a running database gives a broken copy. Before each
backup, `/etc/restic/hooks.d/10-docker-databases` dumps every running
container that has `pg_dumpall`, `mysqldump`/`mariadb-dump` or `mongodump`
inside, with the credentials from its own environment (`POSTGRES_USER`,
`MARIADB_ROOT_PASSWORD`, `MONGO_INITDB_ROOT_USERNAME`…; passwords stay out
of `ps`, except with mongodump older than the MongoDB 4.4 tools), into
`/var/backups/server-backup/docker/` — always backed up, mode 700.

- skip a container: label `dotfiles-server.backup=false`
- restore: `gunzip -c app-db-1.postgres.sql.gz | docker exec -i app-db-1 psql -U postgres`
- dumps take space on the system disk; `DOCKER_DB_DUMPS=0` turns the hook off

Other executables in `/etc/restic/hooks.d/` run too, in name order. A failing
hook doesn't stop the backup, but the run counts as failed. Exclusions:
`/etc/restic/excludes`.

## Alerts

With the [bot](telegram-bot.md): a failed backup, and a backup that is
overdue — no successful run for 26 h (`ALERT_BACKUP_AGE`), even if the
timer never fired.

Neither helps if the whole server is gone. For that, create a check on
[healthchecks.io](https://healthchecks.io) (period 1 day, grace 2 h), connect
its Telegram integration and set `HC_BACKUP_URL` to the ping URL: each run
pings start, success or failure, and healthchecks alerts when a day passes
without a success.

## Commands

```bash
sudo server-backup                                  # back up now
sudo server-backup snapshots                        # list snapshots
sudo server-backup restore latest --target /tmp/r   # restore
sudo server-backup check                            # verify the repository
sudo server-backup verify                           # …and read back 5 % of the data
journalctl -u server-backup                         # logs
```

`server-backup <args>` runs any restic command with the config loaded.

## Settings

`/etc/restic/env` (root, 600) — written by `backup.sh`; or preset in
`server.env`: `RESTIC_REPOSITORY`, `RESTIC_PASSWORD`, `BACKUP_PATHS`,
`BACKUP_TIME`, `BACKUP_KEEP_DAILY` / `WEEKLY` / `MONTHLY`,
`BACKUP_CHECK_SUBSET`, `BACKUP_APPEND_ONLY`, `HC_BACKUP_URL`,
`DOCKER_DB_DUMPS`, plus `AWS_*` or `B2_*` keys for cloud storage.
