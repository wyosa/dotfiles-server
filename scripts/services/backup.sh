#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

# Daily restic backups. Settings: the backup section of server.env.example
# (RESTIC_REPOSITORY, RESTIC_PASSWORD, BACKUP_* and HC_BACKUP_URL; AWS_* for
# s3:, B2_* for b2: repositories).

CONF_DIR=/etc/restic
CONF="$CONF_DIR/env"
EXCLUDES="$CONF_DIR/excludes"
HOOKS="$CONF_DIR/hooks.d"
WRAPPER=/usr/local/sbin/server-backup
SERVICE=/etc/systemd/system/server-backup.service
TIMER=/etc/systemd/system/server-backup.timer
VERIFY_SERVICE=/etc/systemd/system/server-backup-verify.service
VERIFY_TIMER=/etc/systemd/system/server-backup-verify.timer
DB_HOOK="$HOOKS/10-docker-databases"
STAMP=/var/lib/server-backup/last-success

# current KEY — KEY in /etc/restic/env ("" when the file doesn't set it,
# whatever this shell has).
current() {
   sudo test -f "$CONF" || return 0
   (
      unset "$1"
      . /dev/stdin
      printf '%s' "${!1:-}"
   ) < <(sudo cat "$CONF")
}

ask_password() {
   local saved confirm
   saved=$(current RESTIC_PASSWORD)
   if [ -n "${RESTIC_PASSWORD:-}" ]; then
      return 0
   fi
   if [ -n "$saved" ]; then
      RESTIC_PASSWORD=$saved
      echo "   🔑 Keeping the current repository password"
      return 0
   fi
   if [ "$NONINTERACTIVE" = 1 ]; then
      err "RESTIC_PASSWORD is required in non-interactive mode"
      return 1
   fi
   read -rsp "   Repository password (hidden; Enter to generate one): " RESTIC_PASSWORD || RESTIC_PASSWORD=""
   echo ""
   if [ -z "$RESTIC_PASSWORD" ]; then
      RESTIC_PASSWORD=$(head -c 32 /dev/urandom | base64 | tr -d '/+=' | head -c 32)
      echo ""
      warn "Generated password — store it in your password manager NOW."
      warn "Without it the backups cannot be restored:"
      echo ""
      echo "      $RESTIC_PASSWORD"
      echo ""
      ask_yn PASSWORD_SAVED "   I have saved the password" n
      if [ "$PASSWORD_SAVED" != 1 ]; then
         err "Aborted — nothing was changed"
         return 1
      fi
   else
      read -rsp "   Repeat password: " confirm || confirm=""
      echo ""
      if [ "$confirm" != "$RESTIC_PASSWORD" ]; then
         err "Passwords do not match"
         return 1
      fi
   fi
}

render_config() {
   local key
   echo "# Managed by dotfiles-server (scripts/services/backup.sh)"
   for key in RESTIC_REPOSITORY RESTIC_PASSWORD BACKUP_PATHS BACKUP_TIME \
      BACKUP_KEEP_DAILY BACKUP_KEEP_WEEKLY BACKUP_KEEP_MONTHLY BACKUP_CHECK_SUBSET \
      BACKUP_APPEND_ONLY HC_BACKUP_URL AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY B2_ACCOUNT_ID B2_ACCOUNT_KEY; do
      if [ -n "${!key:-}" ]; then
         printf '%s=%q\n' "$key" "${!key}"
      fi
   done
}

# Try the new settings against the repository BEFORE installing them, so a
# typo in the password can't replace the working one. Prints ok | missing.
probe_repository() {
   local candidate=$1 out
   if out=$(sudo bash -c 'set -a; . "$1"; set +a; restic cat config 2>&1 >/dev/null' _ "$candidate"); then
      echo ok
      return 0
   fi
   case "$out" in
      *"wrong password"* | *"no key found"*)
         err "The repository exists, but this password does not open it — nothing was changed"
         return 1
         ;;
      *"does not exist"* | *"Is there a repository at the following location"*)
         echo missing
         ;;
      *)
         err "Cannot open the repository: $(printf '%s' "$out" | tail -n 3)"
         return 1
         ;;
   esac
}

# A new local repository on the system disk dies together with the server —
# usually it means the backup disk is not mounted.
confirm_local_repository() {
   local repo=$RESTIC_REPOSITORY dir
   case "$repo" in
      /*) ;;
      *) return 0 ;;
   esac
   dir=$repo
   while [ ! -d "$dir" ]; do dir=$(dirname "$dir"); done
   if [ "$(stat -c %d "$dir")" = "$(stat -c %d /)" ]; then
      warn "$repo is on the system disk — if the backup disk is not mounted, mount it first."
      ask_yn BACKUP_ON_SYSTEM_DISK "   Create the repository there anyway?" n
      [ "$BACKUP_ON_SYSTEM_DISK" = 1 ] || {
         err "Aborted — nothing was changed"
         return 1
      }
   fi
}

install_config() {
   local candidate=$1
   sudo install -d -m 700 "$CONF_DIR"
   if sudo test -f "$CONF"; then
      sudo cp -p "$CONF" "$CONF.bak"
   fi
   sudo install -m 600 -o root -g root "$candidate" "$CONF"
}

install_units() {
   sudo tee "$SERVICE" >/dev/null <<EOF
# Managed by dotfiles-server
[Unit]
Description=Restic backup (server-backup)
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
ExecStart=$WRAPPER run
Nice=10
IOSchedulingClass=idle
# restic needs a cache, or every run re-downloads indexes from the repository
CacheDirectory=restic
Environment=RESTIC_CACHE_DIR=/var/cache/restic
EOF
   sudo tee "$TIMER" >/dev/null <<EOF
# Managed by dotfiles-server
[Unit]
Description=Daily restic backup

[Timer]
OnCalendar=*-*-* $BACKUP_TIME:00
RandomizedDelaySec=30m
Persistent=true

[Install]
WantedBy=timers.target
EOF
   # Monthly: read back a part of the stored data (server-backup verify).
   sudo tee "$VERIFY_SERVICE" >/dev/null <<EOF
# Managed by dotfiles-server
[Unit]
Description=Restic repository check (server-backup verify)
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
ExecStart=$WRAPPER verify
Nice=10
IOSchedulingClass=idle
CacheDirectory=restic
Environment=RESTIC_CACHE_DIR=/var/cache/restic
EOF
   sudo tee "$VERIFY_TIMER" >/dev/null <<EOF
# Managed by dotfiles-server
[Unit]
Description=Monthly restic repository check

[Timer]
OnCalendar=*-*-01 05:30:00
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
EOF
   sudo systemctl daemon-reload
   sudo systemctl enable --now server-backup.timer server-backup-verify.timer >/dev/null 2>&1
}

# Hooks that come with the repo, refreshed on every run; DOCKER_DB_DUMPS=0
# removes the database dump hook. Own hooks in hooks.d are left alone.
install_hooks() {
   if [ "${DOCKER_DB_DUMPS:-1}" = 0 ]; then
      sudo rm -f "$DB_HOOK"
      return 0
   fi
   sudo install -m 700 "$DFS_ROOT/scripts/hooks/docker-databases" "$DB_HOOK"
   if command -v docker >/dev/null; then
      echo "   🗄️  Databases in Docker containers are dumped before each backup ($DB_HOOK)"
   fi
}

# Existing repositories: start the "last success" time from the newest
# snapshot, so the overdue alert works before the next run.
seed_stamp() {
   local time
   sudo test -f "$STAMP" && return 0
   time=$(sudo "$WRAPPER" snapshots --latest 1 --json --no-lock 2>/dev/null |
      jq -r 'map(.time) | max // empty' 2>/dev/null) || return 0
   [ -n "$time" ] || return 0
   time=$(date -d "$time" +%s 2>/dev/null) || return 0
   sudo install -d -m 755 "$(dirname "$STAMP")"
   echo "$time" | sudo tee "$STAMP" >/dev/null
}

apply() {
   local saved_repo candidate repo
   echo "💾 Backups (restic)"
   # curl: healthchecks pings; jq: reading snapshots
   apt_install restic curl jq

   saved_repo=$(current RESTIC_REPOSITORY)
   echo "   Repository examples: /mnt/backup/restic · sftp:user@host:/srv/restic"
   echo "                        s3:https://s3.eu-central-1.amazonaws.com/bucket/server · rest:https://host:8000/"
   ask RESTIC_REPOSITORY "   Repository" "$saved_repo"
   if [ -z "$RESTIC_REPOSITORY" ]; then
      err "RESTIC_REPOSITORY is required"
      return 1
   fi
   case "$RESTIC_REPOSITORY" in
      s3:*)
         ask AWS_ACCESS_KEY_ID "   S3 access key id" "$(current AWS_ACCESS_KEY_ID)"
         : "${AWS_SECRET_ACCESS_KEY:=$(current AWS_SECRET_ACCESS_KEY)}"
         [ -n "$AWS_SECRET_ACCESS_KEY" ] || unset AWS_SECRET_ACCESS_KEY
         ask_secret AWS_SECRET_ACCESS_KEY "   S3 secret access key (hidden)"
         ;;
      b2:*)
         ask B2_ACCOUNT_ID "   B2 account id" "$(current B2_ACCOUNT_ID)"
         : "${B2_ACCOUNT_KEY:=$(current B2_ACCOUNT_KEY)}"
         [ -n "$B2_ACCOUNT_KEY" ] || unset B2_ACCOUNT_KEY
         ask_secret B2_ACCOUNT_KEY "   B2 account key (hidden)"
         ;;
      sftp:*)
         info "root must reach the host without a password: sudo ssh ${RESTIC_REPOSITORY#sftp:}"
         ;;
   esac
   ask_password
   ask BACKUP_PATHS "   Paths to back up" "$(current BACKUP_PATHS | grep . || echo "/etc /home /root /srv /opt")"
   ask BACKUP_TIME "   Daily backup time (HH:MM)" "$(current BACKUP_TIME | grep . || echo 03:30)"
   if [[ ! "$BACKUP_TIME" =~ ^([01][0-9]|2[0-3]):[0-5][0-9]$ ]]; then
      err "Invalid BACKUP_TIME: $BACKUP_TIME"
      return 1
   fi
   BACKUP_KEEP_DAILY=${BACKUP_KEEP_DAILY:-$(current BACKUP_KEEP_DAILY | grep . || echo 7)}
   BACKUP_KEEP_WEEKLY=${BACKUP_KEEP_WEEKLY:-$(current BACKUP_KEEP_WEEKLY | grep . || echo 4)}
   BACKUP_KEEP_MONTHLY=${BACKUP_KEEP_MONTHLY:-$(current BACKUP_KEEP_MONTHLY | grep . || echo 6)}
   BACKUP_CHECK_SUBSET=${BACKUP_CHECK_SUBSET:-$(current BACKUP_CHECK_SUBSET | grep . || echo 5%)}
   # The server's credentials can delete snapshots — so can whoever takes
   # over the server. An append-only repository (rest-server --append-only,
   # a B2 key without deleteFiles, S3 Object Lock) keeps them; old snapshots
   # are then removed from another machine (docs/backups.md).
   ask_yn BACKUP_APPEND_ONLY "   Append-only repository (retention runs elsewhere)?" "$([ "$(current BACKUP_APPEND_ONLY)" = 1 ] && echo y || echo n)"
   # Dead man's switch: healthchecks.io alerts when a day passes without a
   # successful backup — even if the server itself is gone.
   ask HC_BACKUP_URL "   healthchecks.io ping URL for backups (Enter to skip)" "$(current HC_BACKUP_URL)"
   if [ -n "$HC_BACKUP_URL" ] && [[ ! "$HC_BACKUP_URL" =~ ^https?://[^/[:space:]]+(/[^[:space:]]*)?$ ]]; then
      err "Invalid HC_BACKUP_URL: $HC_BACKUP_URL"
      return 1
   fi

   candidate=$(mktemp) # 0600; holds the password: removed on any exit
   trap 'rm -f "$candidate"' EXIT
   render_config >"$candidate"
   if ! repo=$(probe_repository "$candidate"); then
      rm -f "$candidate"
      return 1
   fi
   if [ "$repo" = missing ] && ! confirm_local_repository; then
      rm -f "$candidate"
      return 1
   fi
   install_config "$candidate"
   rm -f "$candidate"

   sudo install -m 755 "$DFS_ROOT/scripts/bin/server-backup" "$WRAPPER"
   sudo install -d -m 700 "$HOOKS"
   install_hooks
   if ! sudo test -f "$EXCLUDES"; then
      printf '%s\n' '/home/*/.cache' '/root/.cache' '**/node_modules' '**/.venv' |
         sudo tee "$EXCLUDES" >/dev/null
   fi
   if [ "$repo" = missing ]; then
      echo "   ✨ Creating the repository"
      sudo "$WRAPPER" init
   else
      echo "   ✅ Repository opened with this password"
   fi
   install_units
   seed_stamp
   if [ "$BACKUP_APPEND_ONLY" = 1 ]; then
      echo "   ⏰ Daily at $BACKUP_TIME (±30m), append-only: prune from another machine (docs/backups.md)"
   else
      echo "   ⏰ Daily at $BACKUP_TIME (±30m), keep ${BACKUP_KEEP_DAILY}d/${BACKUP_KEEP_WEEKLY}w/${BACKUP_KEEP_MONTHLY}m"
      info "Anyone who takes over this server can delete the backups too — BACKUP_APPEND_ONLY=1 (docs/backups.md)"
   fi
   echo "   🔎 Monthly check reads back $BACKUP_CHECK_SUBSET of the data (server-backup-verify.timer)"
   if [ -n "$HC_BACKUP_URL" ]; then
      echo "   💓 healthchecks.io is pinged after each run"
   fi

   ask_yn BACKUP_RUN_NOW "   Run the first backup now?" y
   if [ "$BACKUP_RUN_NOW" = 1 ]; then
      echo "   ⏳ Backing up..."
      if sudo systemctl start server-backup.service; then
         sudo "$WRAPPER" snapshots --compact | tail -n 4
      else
         err "First backup failed: journalctl -u server-backup -n 50"
      fi
   fi
}

verify() {
   local mode result
   section "🔍 Backups"
   if [ "$DFS_MODE" = check ] && ! sudo test -f "$CONF"; then
      info "Backups are not configured — skipped (bash scripts/services/backup.sh)"
      return 0
   fi

   if command -v restic >/dev/null; then
      pass "$(restic version | awk '{print $1 " " $2}')"
   else
      fail "restic is not installed"
   fi

   if cmp -s "$WRAPPER" "$DFS_ROOT/scripts/bin/server-backup"; then
      pass "$WRAPPER matches the repository"
   else
      fail "$WRAPPER differs from scripts/bin/server-backup (re-run: bash scripts/services/backup.sh)"
   fi

   mode=$(sudo stat -c '%a' "$CONF" 2>/dev/null || true)
   if [ "$mode" = 600 ]; then
      pass "$CONF (mode 600)"
   else
      fail "$CONF missing or not mode 600 (${mode:-missing})"
   fi

   if [ "$(current BACKUP_APPEND_ONLY)" = 1 ]; then
      pass "append-only mode: this server never deletes snapshots (retention runs elsewhere)"
   else
      info "this server can delete its own snapshots (BACKUP_APPEND_ONLY=1, docs/backups.md)"
   fi

   if sudo "$WRAPPER" cat config >/dev/null 2>&1; then
      pass "repository is reachable: $(masked "$(current RESTIC_REPOSITORY)")"
   else
      fail "repository is not reachable (sudo server-backup snapshots)"
   fi

   if systemctl is-enabled --quiet server-backup.timer && systemctl is-active --quiet server-backup.timer; then
      pass "server-backup.timer is active ($(systemctl show server-backup.timer -p NextElapseUSecRealtime --value 2>/dev/null | grep . || echo 'next run scheduled'))"
   else
      fail "server-backup.timer is not active"
   fi

   if systemctl is-enabled --quiet server-backup-verify.timer 2>/dev/null; then
      pass "monthly repository check: server-backup-verify.timer"
   else
      fail "server-backup-verify.timer is not enabled (re-run: bash scripts/services/backup.sh)"
   fi

   if sudo test -f "$STAMP"; then
      pass "last successful backup: $(date -d "@$(sudo cat "$STAMP")" '+%F %H:%M' 2>/dev/null || echo unknown)"
   fi
   if [ -n "$(current HC_BACKUP_URL)" ]; then
      pass "healthchecks.io ping is configured"
   else
      info "no healthchecks.io ping (HC_BACKUP_URL) — nobody notices if the server itself is gone"
   fi

   result=$(systemctl show server-backup.service -p Result --value 2>/dev/null || true)
   if [ "$(systemctl show server-backup.service -p ExecMainStartTimestampMonotonic --value 2>/dev/null)" = 0 ]; then
      info "no backup has run since boot"
   elif [ "$result" = success ]; then
      pass "last backup succeeded"
   else
      fail "last backup failed: $result (journalctl -u server-backup)"
   fi

   info "sudo server-backup snapshots · sudo server-backup restore latest --target /tmp/restore"
   check_summary
}

run_main "$@"
