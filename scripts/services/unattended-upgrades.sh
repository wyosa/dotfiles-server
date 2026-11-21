#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

AUTOUPGRADE_FILE="/etc/apt/apt.conf.d/20auto-upgrades"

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
   echo "   📄 $AUTOUPGRADE_FILE — daily security updates, no automatic reboot"

   # Some images ship the apt timers disabled or masked.
   sudo systemctl unmask apt-daily.timer apt-daily-upgrade.timer >/dev/null 2>&1 || true
   sudo systemctl enable --now apt-daily.timer apt-daily-upgrade.timer
   sudo systemctl enable unattended-upgrades
   sudo systemctl restart unattended-upgrades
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

   if [ -f /var/run/reboot-required ]; then
      warn "Reboot required: sudo reboot"
   fi
   info "Log: /var/log/unattended-upgrades/unattended-upgrades.log"
   check_summary
}

run_main "$@"
