#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

AUTOUPGRADE_FILE="/etc/apt/apt.conf.d/20auto-upgrades"
REBOOT_BIN=/usr/local/sbin/server-auto-reboot
REBOOT_SERVICE=/etc/systemd/system/server-auto-reboot.service
REBOOT_TIMER=/etc/systemd/system/server-auto-reboot.timer
ORIGINS_FILE=/etc/apt/apt.conf.d/51dotfiles-server-origins
NEEDRESTART_CONF=/etc/needrestart/conf.d/dotfiles-server.conf

# Docker and Tailscale come from their own repositories, which the
# distribution's 50unattended-upgrades doesn't cover: runc/containerd escapes
# and Tailscale advisories would never be patched. live-restore (docker
# step) keeps containers running while dockerd is upgraded.
setup_extra_origins() {
   local default=y
   echo ""
   # Configured before (needrestart's file) without the origins: turned off.
   [ -f "$NEEDRESTART_CONF" ] && [ ! -f "$ORIGINS_FILE" ] && default=n
   ask_yn UPGRADES_EXTRA_REPOS "   Also install Docker and Tailscale updates automatically?" "$default"
   if [ "$UPGRADES_EXTRA_REPOS" != 1 ]; then
      sudo rm -f "$ORIGINS_FILE"
      echo "   ⏭️  Docker and Tailscale: manual updates"
      return 0
   fi
   sudo tee "$ORIGINS_FILE" >/dev/null <<'EOF'
// Managed by dotfiles-server (scripts/services/unattended-upgrades.sh)
Unattended-Upgrade::Origins-Pattern {
   "site=download.docker.com";
   "site=pkgs.tailscale.com";
};
EOF
   echo "   📄 $ORIGINS_FILE — Docker and Tailscale updates too"
}

# Only a kernel update flags a reboot: after an OpenSSL or libc security
# update sshd and other daemons keep running the old code until restarted.
# needrestart restarts them after every upgrade (not docker: its default
# list skips it).
setup_needrestart() {
   apt_install needrestart
   sudo install -d -m 755 /etc/needrestart/conf.d
   sudo tee "$NEEDRESTART_CONF" >/dev/null <<'EOF'
# Managed by dotfiles-server (scripts/services/unattended-upgrades.sh)
# Restart services that still use replaced libraries, without asking.
$nrconf{restart} = 'a';
EOF
   echo "   🔁 needrestart restarts services after library updates"
}

# Our own reboot timer rather than unattended-upgrades' Automatic-Reboot:
# it waits for a running backup, tells Telegram first, and never reboots
# right after boot for a missed time (Persistent=false).
setup_auto_reboot() {
   local enabled=n saved
   echo ""
   systemctl is-enabled --quiet server-auto-reboot.timer 2>/dev/null && enabled=y
   ask_yn AUTO_REBOOT "   Reboot automatically when an update needs it?" "$enabled"
   if [ "$AUTO_REBOOT" != 1 ]; then
      if [ -f "$REBOOT_TIMER" ]; then
         sudo systemctl disable --now server-auto-reboot.timer >/dev/null 2>&1 || true
         sudo rm -f "$REBOOT_TIMER" "$REBOOT_SERVICE" "$REBOOT_BIN"
         sudo systemctl daemon-reload
      fi
      echo "   ⏭️  No automatic reboot — the bot and the login summary say when one is needed"
      return 0
   fi
   saved=$(sed -n 's/^OnCalendar=\*-\*-\* \([0-9:]*\):00$/\1/p' "$REBOOT_TIMER" 2>/dev/null || true)
   ask AUTO_REBOOT_TIME "   Reboot at (HH:MM, after the backup)" "${saved:-05:00}"
   if [[ ! "$AUTO_REBOOT_TIME" =~ ^([01][0-9]|2[0-3]):[0-5][0-9]$ ]]; then
      err "Invalid AUTO_REBOOT_TIME: $AUTO_REBOOT_TIME (HH:MM)"
      return 1
   fi
   sudo install -m 755 "$DFS_ROOT/scripts/bin/server-auto-reboot" "$REBOOT_BIN"
   sudo tee "$REBOOT_SERVICE" >/dev/null <<EOF
# Managed by dotfiles-server (scripts/services/unattended-upgrades.sh)
[Unit]
Description=Reboot when an update needs it (server-auto-reboot)

[Service]
Type=oneshot
ExecStart=$REBOOT_BIN
# waits up to 2 h for a running backup or package installation
TimeoutStartSec=3h
EOF
   sudo tee "$REBOOT_TIMER" >/dev/null <<EOF
# Managed by dotfiles-server (scripts/services/unattended-upgrades.sh)
[Unit]
Description=Daily check: reboot when an update needs it

[Timer]
OnCalendar=*-*-* $AUTO_REBOOT_TIME:00
Persistent=false

[Install]
WantedBy=timers.target
EOF
   sudo systemctl daemon-reload
   sudo systemctl enable --now server-auto-reboot.timer >/dev/null 2>&1
   echo "   ↯ Reboots at $AUTO_REBOOT_TIME when an update needs it (waits for a running backup)"
}

apply() {
   echo "🔄 Unattended upgrades"
   apt_install unattended-upgrades

   sudo tee "$AUTOUPGRADE_FILE" >/dev/null <<EOF
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
APT::Periodic::AutocleanInterval "7";
APT::Periodic::Download-Upgradeable-Packages "1";
EOF

   # NB: we deliberately do NOT rewrite /etc/apt/apt.conf.d/50unattended-upgrades.
   # The package's default template already has the correct per-OS origins
   # (Debian security needs label=Debian-Security, which a hand-written
   # "${ORIGIN}:${codename}-security" entry silently fails to match).
   echo "   📄 $AUTOUPGRADE_FILE — daily security updates"
   setup_extra_origins
   setup_needrestart

   # Some images ship the apt timers disabled or masked.
   sudo systemctl unmask apt-daily.timer apt-daily-upgrade.timer >/dev/null 2>&1 || true
   sudo systemctl enable --now apt-daily.timer apt-daily-upgrade.timer
   sudo systemctl enable --now unattended-upgrades

   setup_auto_reboot
}

verify() {
   local value
   section "🔍 Unattended upgrades"

   if pkg_installed unattended-upgrades; then
      pass "unattended-upgrades is installed"
   else
      fail "unattended-upgrades is NOT installed"
   fi

   # Effective APT config, not just our file (another file may override it).
   eval "$(apt-config shell value APT::Periodic::Unattended-Upgrade)"
   if [ "${value:-0}" != 0 ]; then
      pass "periodic unattended-upgrade enabled"
   else
      fail "APT::Periodic::Unattended-Upgrade is disabled"
   fi

   if apt-config dump | grep -E '^Unattended-Upgrade::(Origins-Pattern|Allowed-Origins)' | grep -qi security; then
      pass "security origin is allowed"
   else
      fail "no security origin in Unattended-Upgrade::Origins-Pattern/Allowed-Origins"
   fi

   if [ -f "$ORIGINS_FILE" ]; then
      pass "Docker and Tailscale updates are installed automatically"
   else
      info "Docker and Tailscale updates are manual (UPGRADES_EXTRA_REPOS=1)"
   fi

   if pkg_installed needrestart && grep -qs "restart} = 'a'" "$NEEDRESTART_CONF"; then
      pass "needrestart restarts services after library updates"
   else
      fail "needrestart is missing or not automatic ($NEEDRESTART_CONF)"
   fi

   if systemctl is-enabled --quiet apt-daily-upgrade.timer && systemctl is-active --quiet apt-daily-upgrade.timer; then
      pass "apt-daily-upgrade.timer is active"
   else
      fail "apt-daily-upgrade.timer is not active"
   fi

   if sudo unattended-upgrades --dry-run &>/dev/null; then
      pass "dry run succeeded"
   else
      fail "dry run failed (sudo unattended-upgrades --dry-run --debug)"
   fi

   if systemctl is-enabled --quiet server-auto-reboot.timer 2>/dev/null; then
      if cmp -s "$REBOOT_BIN" "$DFS_ROOT/scripts/bin/server-auto-reboot"; then
         pass "automatic reboot at $(sed -n 's/^OnCalendar=\*-\*-\* \([0-9:]*\):00$/\1/p' "$REBOOT_TIMER") when an update needs it"
      else
         fail "$REBOOT_BIN differs from the repo (re-run: bash scripts/services/unattended-upgrades.sh)"
      fi
   else
      info "no automatic reboot (AUTO_REBOOT=1 enables it)"
   fi

   if [ -f /var/run/reboot-required ]; then
      warn "Reboot required: sudo reboot"
   fi
   info "Log: /var/log/unattended-upgrades/unattended-upgrades.log"
   check_summary
}

run_main "$@"
