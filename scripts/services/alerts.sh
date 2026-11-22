#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

# Telegram alerts bot (Go source: alerts/, binary from the release pinned in
# alerts/RELEASE). Configure it separately:
#   bash scripts/services/alerts.sh          (asks for bot token and chat id)
#   bash scripts/services/alerts.sh --yes    (TG_BOT_TOKEN, TG_CHAT_ID in server.env)

SRC_DIR="$DFS_ROOT/alerts"
# Release tag and SHA-256 of each binary — the server never runs a binary
# whose hash is not in this (signed) repository. `task release` writes it.
RELEASE_FILE="$SRC_DIR/RELEASE"
UPSTREAM_REPO=wyosa/.dotfiles-server
BIN=/usr/local/bin/server-alerts
CONF_DIR=/etc/server-alerts
CONF="$CONF_DIR/config.env"
UNIT=/etc/systemd/system/server-alerts.service
F2B_ACTION=/etc/fail2ban/action.d/server-alerts.conf
F2B_JAIL=/etc/fail2ban/jail.d/99-server-alerts.local
APT_DROPIN=/etc/systemd/system/apt-daily-upgrade.service.d/server-alerts.conf

# Value from the existing config (defaults when reconfiguring).
current() {
   sudo test -f "$CONF" || return 0
   sudo sed -n "s/^$1=//p" "$CONF" | tail -n 1 | sed -E "s/^['\"](.*)['\"]$/\1/"
}

# Token-only bot calls; never read the root-only config.
bot() { TG_BOT_TOKEN="$token" "$BIN" "$@" -config /dev/null; }

# Building on the server needs a Go toolchain there: only on request
# (ALERTS_BUILD=1), for forks and development.
build_binary() {
   local out version
   if ! command -v go >/dev/null; then
      info "Go is not installed — installing golang-go to build the bot"
      apt_install golang-go
   fi
   version=$(go env GOVERSION 2>/dev/null || go version | awk '{print $3}')
   echo "   🔨 Building server-alerts with $version (ALERTS_BUILD=1)..."
   out=$(mktemp -d)
   (cd "$SRC_DIR" && CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false \
      go build -trimpath -ldflags='-s -w' -o "$out/server-alerts" .)
   sudo install -m 755 "$out/server-alerts" "$BIN"
   rm -rf "$out"
}

release_version() { awk '$1 == "version" {print $2}' "$RELEASE_FILE" 2>/dev/null; }
release_asset() { echo "server-alerts-linux-$(dpkg --print-architecture)"; }
release_sum() { awk -v a="$(release_asset)" '$1 == "sha256" && $2 == a {print $3}' "$RELEASE_FILE" 2>/dev/null; }

# owner/repo of the origin remote on GitHub (a fork publishes its own
# releases), else upstream. The hash check makes the source irrelevant.
release_repo() {
   local url
   url=$(git -C "$DFS_ROOT" remote get-url origin 2>/dev/null || true)
   url=${url%.git}
   if [[ "$url" =~ github\.com[:/]([^/]+/[^/]+)$ ]]; then
      echo "${BASH_REMATCH[1]}"
   else
      echo "$UPSTREAM_REPO"
   fi
}

installed_is_release() {
   local sum
   sum=$(release_sum)
   [ -n "$sum" ] && [ -x "$BIN" ] && echo "$sum  $BIN" | sha256sum -c --quiet >/dev/null 2>&1
}

# The binary from the GitHub release pinned in alerts/RELEASE, checked
# against its SHA-256 before it is installed.
install_release() {
   local version asset sum url tmp
   version=$(release_version)
   asset=$(release_asset)
   sum=$(release_sum)
   if [ -z "$version" ] || [ -z "$sum" ]; then
      err "alerts/RELEASE has no $asset — publish one (task release) or build here: ALERTS_BUILD=1"
      return 1
   fi
   if installed_is_release; then
      echo "   ✅ server-alerts $version is installed"
      return 0
   fi
   apt_install curl ca-certificates
   url="https://github.com/$(release_repo)/releases/download/$version/$asset"
   echo "   📥 server-alerts $version ($asset)"
   tmp=$(mktemp -d)
   if ! curl -fsSL --retry 3 -o "$tmp/$asset" "$url"; then
      rm -rf "$tmp"
      err "Download failed: $url"
      return 1
   fi
   if ! echo "$sum  $tmp/$asset" | sha256sum -c --quiet >/dev/null 2>&1; then
      rm -rf "$tmp"
      err "$asset: SHA-256 differs from alerts/RELEASE — not installed"
      return 1
   fi
   sudo install -m 755 "$tmp/$asset" "$BIN"
   rm -rf "$tmp"
}

install_binary() {
   # ps for /top, journalctl for /logs — minimal images may lack procps.
   apt_install procps
   if [ "${ALERTS_BUILD:-0}" = 1 ]; then
      build_binary
   else
      install_release
   fi
}

ask_token() {
   local saved
   saved=$(current TG_BOT_TOKEN)
   token=${TG_BOT_TOKEN:-}
   if [ -z "$token" ] && [ -n "$saved" ]; then
      ask_yn KEEP_TOKEN "   Keep the current bot token (…${saved: -6})?" y
      [ "$KEEP_TOKEN" = 1 ] && token=$saved
   fi
   for _ in 1 2 3; do
      if [ -z "$token" ]; then
         if [ "$NONINTERACTIVE" = 1 ]; then
            err "TG_BOT_TOKEN is required in non-interactive mode"
            return 1
         fi
         echo "   Create a bot: Telegram → @BotFather → /newbot, then paste its token."
         read -rsp "   Bot token (hidden): " token || token=""
         echo ""
      fi
      if bot_name=$(bot whoami 2>&1); then
         echo "   🤖 Bot: $bot_name"
         return 0
      fi
      err "Token rejected: $bot_name"
      [ "$NONINTERACTIVE" = 1 ] && return 1
      token=""
   done
   return 1
}

ask_chat() {
   local saved chats code default=""
   saved=$(current TG_CHAT_ID)
   chat=${TG_CHAT_ID:-}
   if [ -z "$chat" ] && [ -n "$saved" ]; then
      ask_yn KEEP_CHAT "   Keep the current chat ($saved)?" y
      [ "$KEEP_CHAT" = 1 ] && chat=$saved
   fi
   if [ -z "$chat" ]; then
      if [ "$NONINTERACTIVE" = 1 ]; then
         err "TG_CHAT_ID is required in non-interactive mode"
         return 1
      fi
      # A running daemon would take the code message itself (and getUpdates
      # → 409): stop it first; the EXIT trap starts it again if this step
      # fails or is interrupted.
      if systemctl is-active --quiet server-alerts; then
         BOT_STOPPED=1
         sudo systemctl stop server-alerts
      fi
      # A one-time code: only a chat that sends it is offered, not whoever
      # happened to message a new bot first.
      code=$(($(od -An -N4 -tu4 /dev/urandom | tr -d ' ') % 900000 + 100000))
      echo "   Send this to $bot_name in a private chat:"
      echo ""
      echo "      /start $code"
      echo ""
      echo "   For a group: add $bot_name and send there: /start${bot_name} $code"
      read -rp "   Then press Enter… " _ || true
      if chats=$(bot chats -code "$code" 2>&1) && [ -n "$chats" ]; then
         echo "   Chats that sent the code:"
         printf '%s\n' "$chats" | awk -F'\t' '{printf "      %s  (%s: %s)\n", $1, $2, $3}'
         default=$(printf '%s\n' "$chats" | head -n 1 | cut -f1)
      elif [ -n "$chats" ]; then
         warn "$chats"
      else
         warn "No chat sent the code — enter the chat id manually (e.g. from @userinfobot)"
      fi
      read -rp "   Chat ID${default:+ [$default]}: " chat || chat=""
      chat=${chat:-$default}
   fi
   if [[ ! "$chat" =~ ^-?[0-9]+$ ]]; then
      err "Invalid chat id: '$chat' (a number, negative for groups)"
      return 1
   fi
}

# Settings alerts.sh doesn't ask about: environment, else the current config
# (hand edits survive a re-run), else the default.
keep() {
   local value=${!1:-}
   [ -n "$value" ] || value=$(current "$1")
   printf '%s' "${value:-$2}"
}

# Go durations as the bot parses them (2m, 90s, 1h30m), or 0/off.
valid_duration() { [[ "$1" =~ ^(0|off|([0-9]+(ms|s|m|h))+)$ ]]; }

write_config() {
   local tmp
   tmp=$(mktemp)
   cat >"$tmp" <<EOF
# Managed by dotfiles-server (scripts/services/alerts.sh)
TG_BOT_TOKEN=$token
TG_CHAT_ID=$chat
ALERT_SSH_LOGIN=$ALERT_SSH_LOGIN
ALERT_FAIL2BAN=$ALERT_FAIL2BAN
ALERT_DISK_PERCENT=$ALERT_DISK_PERCENT
ALERT_FAILED_UNITS=$(keep ALERT_FAILED_UNITS 1)
ALERT_REBOOT_REQUIRED=$(keep ALERT_REBOOT_REQUIRED 1)
ALERT_DOCKER=$(keep ALERT_DOCKER 1)
ALERT_OOM=$(keep ALERT_OOM 1)
CHECK_INTERVAL=$(keep CHECK_INTERVAL 60s)
TG_COMMANDS=$TG_COMMANDS
ALLOW_ACTIONS=$ALLOW_ACTIONS
TG_ADMINS=$TG_ADMINS
MESSAGE_TTL=$MESSAGE_TTL
ALERT_TTL=$ALERT_TTL
HC_PING_URL=$HC_PING_URL
ALERT_BACKUP_AGE=$(keep ALERT_BACKUP_AGE 26h)
ALERT_DOTFILES_UPDATES=$(keep ALERT_DOTFILES_UPDATES 1)
DFS_REPO=$DFS_ROOT
EOF
   # Self-hosted Bot API server (https://github.com/tdlib/telegram-bot-api)
   if [ -n "$(keep TG_API_URL "")" ]; then
      echo "TG_API_URL=$(keep TG_API_URL "")" >>"$tmp"
   fi
   sudo install -d -m 700 "$CONF_DIR"
   sudo install -m 600 -o root -g root "$tmp" "$CONF"
   rm -f "$tmp"
}

# fail2ban calls the bot on every ban (opt-in: noisy on public servers).
setup_fail2ban_hook() {
   if [ "$ALERT_FAIL2BAN" = 1 ] && command -v fail2ban-client >/dev/null; then
      sudo tee "$F2B_ACTION" >/dev/null <<EOF
# Managed by dotfiles-server (scripts/services/alerts.sh)
[Definition]
# restored bans after a fail2ban restart are not news
norestored = 1
# in the background: send may wait up to a minute when the network is down
actionban = $BIN event ban ip=<ip> jail=<name> failures=<failures> >/dev/null 2>&1 &
actionunban =
EOF
      sudo tee "$F2B_JAIL" >/dev/null <<'EOF'
# Managed by dotfiles-server (scripts/services/alerts.sh)
[sshd]
action = %(action_)s
         server-alerts
EOF
   elif sudo test -f "$F2B_JAIL"; then
      sudo rm -f "$F2B_JAIL" "$F2B_ACTION"
   else
      return 0
   fi
   sudo fail2ban-client -t >/dev/null
   # A reload does not add/remove actions of a running jail; bans survive
   # the restart (fail2ban keeps them in its database).
   sudo systemctl restart fail2ban
}

# Actions of the running sshd jail (waits for the jail after a restart).
fail2ban_actions() {
   local attempt
   for ((attempt = 0; attempt < 30; attempt++)); do
      sudo fail2ban-client get sshd actions 2>/dev/null && return 0
      sleep 1
   done
   return 1
}

apply() {
   local token chat bot_name
   echo "🔔 Telegram alerts"
   install_binary

   ask_token
   ask_chat
   ask_yn ALERT_SSH_LOGIN "   Alert on every SSH login?" "$([ "$(current ALERT_SSH_LOGIN)" = 0 ] && echo n || echo y)"
   ask_yn ALERT_FAIL2BAN "   Alert on every fail2ban ban (noisy on public servers)?" "$([ "$(current ALERT_FAIL2BAN)" = 1 ] && echo y || echo n)"
   # Only one process may poll a bot: with one bot for several servers,
   # answer commands on one of them only.
   ask_yn TG_COMMANDS "   Answer bot commands (/status, /bans…) from this server? (one server per bot)" "$([ "$(current TG_COMMANDS)" = 0 ] && echo n || echo y)"
   if [ "$TG_COMMANDS" = 1 ]; then
      ask_yn ALLOW_ACTIONS "   Allow actions from Telegram (reboot, restart services/containers, updates, backups)?" "$([ "$(current ALLOW_ACTIONS)" = 0 ] && echo n || echo y)"
   else
      ALLOW_ACTIONS=0
   fi
   # In a private chat the chat owner is the admin. In a group TG_ADMINS are
   # the only members the bot answers (and who may run actions); without it
   # every member sees the status views and nobody can run actions.
   if [ "$TG_COMMANDS" = 1 ] && [ "${chat#-}" != "$chat" ]; then
      ask TG_ADMINS "   Group chat: user ids the bot answers (comma-separated)" "$(current TG_ADMINS)"
   fi
   TG_ADMINS=${TG_ADMINS-$(current TG_ADMINS)}
   # Bot replies vanish after MESSAGE_TTL (0 = keep); alerts stay unless ALERT_TTL is set.
   MESSAGE_TTL=${MESSAGE_TTL:-$(current MESSAGE_TTL | grep . || echo 2m)}
   ALERT_TTL=${ALERT_TTL:-$(current ALERT_TTL | grep . || echo 0)}
   if [ -n "$TG_ADMINS" ] && [[ ! "$TG_ADMINS" =~ ^[0-9]+(,[0-9]+)*$ ]]; then
      err "Invalid TG_ADMINS: $TG_ADMINS (comma-separated numeric user ids)"
      return 1
   fi
   # Dead man's switch: the bot pings every minute; healthchecks.io alerts
   # (in Telegram too) when the pings stop — the server is down or offline.
   ask HC_PING_URL "   healthchecks.io ping URL — alerts when this server goes down (Enter to skip)" "$(current HC_PING_URL)"
   if [ -n "$HC_PING_URL" ] && [[ ! "$HC_PING_URL" =~ ^https?://[^/[:space:]]+(/[^[:space:]]*)?$ ]]; then
      err "Invalid HC_PING_URL: $HC_PING_URL"
      return 1
   fi
   ask ALERT_DISK_PERCENT "   Disk usage alert threshold, % (0 = off)" "$(current ALERT_DISK_PERCENT | grep . || echo 90)"
   if [[ ! "$ALERT_DISK_PERCENT" =~ ^[0-9]+$ ]] || [ "$ALERT_DISK_PERCENT" -gt 100 ]; then
      err "Invalid disk threshold: $ALERT_DISK_PERCENT"
      return 1
   fi

   local key
   if ! valid_duration "$(keep ALERT_BACKUP_AGE 26h)"; then
      err "Invalid ALERT_BACKUP_AGE: $(keep ALERT_BACKUP_AGE 26h) (e.g. 26h, 0 = off)"
      return 1
   fi
   for key in MESSAGE_TTL ALERT_TTL; do
      if ! valid_duration "${!key}"; then
         err "Invalid $key: ${!key} (e.g. 2m, 90s, 0 = off)"
         return 1
      fi
   done
   if ! valid_duration "$(keep CHECK_INTERVAL 60s)" && [[ ! "$(keep CHECK_INTERVAL 60s)" =~ ^[0-9]+$ ]]; then
      err "Invalid CHECK_INTERVAL: $(keep CHECK_INTERVAL 60s)"
      return 1
   fi

   write_config
   sudo install -m 644 "$SRC_DIR/server-alerts.service" "$UNIT"
   # Report unattended-upgrades results after every run.
   sudo install -d -m 755 "$(dirname "$APT_DROPIN")"
   # LANGUAGE=C: unattended-upgrades translates its log, upgrades-report reads English.
   printf '# Managed by dotfiles-server\n[Service]\nEnvironment=LANGUAGE=C\nExecStopPost=-%s upgrades-report\n' "$BIN" |
      sudo tee "$APT_DROPIN" >/dev/null
   sudo systemctl daemon-reload
   sudo systemctl enable server-alerts >/dev/null 2>&1
   sudo systemctl restart server-alerts
   setup_fail2ban_hook

   sudo "$BIN" send "✓ Alerts configured — open the panel: /start"
   echo "   📨 Test message sent"
}

verify() {
   local mode
   section "🔍 Telegram alerts"
   if [ "$DFS_MODE" = check ] && ! sudo test -f "$CONF"; then
      info "Alerts are not configured — skipped (bash scripts/services/alerts.sh)"
      return 0
   fi

   if [ ! -x "$BIN" ]; then
      fail "$BIN is missing"
   elif installed_is_release; then
      pass "server-alerts $(release_version) — SHA-256 matches alerts/RELEASE"
   elif [ "${ALERTS_BUILD:-0}" = 1 ]; then
      info "server-alerts $("$BIN" version 2>/dev/null) was built from source (ALERTS_BUILD=1)"
   else
      fail "$BIN is not the release pinned in alerts/RELEASE (re-run: bash scripts/services/alerts.sh)"
   fi

   mode=$(sudo stat -c '%a' "$CONF" 2>/dev/null || true)
   if [ "$mode" = 600 ]; then
      pass "$CONF (mode 600)"
   else
      fail "$CONF missing or not mode 600 (${mode:-missing})"
   fi

   if systemctl is-active --quiet server-alerts && systemctl is-enabled --quiet server-alerts; then
      pass "server-alerts.service is active and enabled"
   else
      fail "server-alerts.service is NOT active/enabled (journalctl -u server-alerts)"
   fi

   if sudo "$BIN" whoami >/dev/null 2>&1; then
      pass "bot token is valid ($(sudo "$BIN" whoami))"
   else
      fail "bot token check failed (sudo $BIN whoami)"
   fi

   if [ -f "$APT_DROPIN" ]; then
      pass "unattended-upgrades reports hooked"
   else
      fail "$APT_DROPIN is missing"
   fi

   if [ -n "$(current HC_PING_URL)" ]; then
      pass "healthchecks.io heartbeat is configured"
   else
      info "no healthchecks.io heartbeat (HC_PING_URL) — nobody is told when the server is down"
   fi

   if [ "$(current ALERT_FAIL2BAN)" = 1 ]; then
      if fail2ban_actions | grep -qw 'server-alerts'; then
         pass "fail2ban ban alerts are active in the sshd jail"
      else
         fail "fail2ban ban alerts are enabled, but the sshd jail has no server-alerts action"
      fi
   fi

   info "Bot: /menu /status /stats /top /docker /services /logs /updates /backup /bans /reboot · logs: journalctl -u server-alerts"
   check_summary
}

BOT_STOPPED=0
restart_stopped_bot() {
   if [ "$BOT_STOPPED" = 1 ] && ! systemctl is-active --quiet server-alerts; then
      sudo systemctl start server-alerts || true
   fi
}
trap restart_stopped_bot EXIT

run_main "$@"
