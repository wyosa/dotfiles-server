#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

JAIL_FILE="/etc/fail2ban/jail.d/99-dotfiles-server.local"

# An active systemd service does not mean its jails have finished loading.
wait_for_jail() {
   local attempt
   for ((attempt = 0; attempt < 30; attempt++)); do
      sudo fail2ban-client status sshd >/dev/null 2>&1 && return 0
      sleep 1
   done
   return 1
}

apply() {
   local ports
   echo "🚫 Fail2ban"
   # The systemd backend needs journal support, even on existing installs.
   apt_install fail2ban python3-systemd

   ports=$(ssh_ports)
   [ -n "$ports" ] || { err "Cannot determine SSH ports"; exit 1; }
   ports=$(printf '%s\n' "$ports" | paste -sd, -)
   sudo install -d -m 755 /etc/fail2ban/jail.d

   sudo tee "$JAIL_FILE" >/dev/null <<EOF
[sshd]
enabled  = true
port     = $ports
filter   = sshd
findtime = 10m
maxretry = 3
backend  = systemd
bantime  = 24h
EOF
   echo "   📄 $JAIL_FILE — SSH ($ports): 3 attempts → 24h ban"

   sudo fail2ban-client -t >/dev/null
   sudo systemctl enable fail2ban
   sudo systemctl restart fail2ban
   echo "⏳ Waiting for the sshd jail..."
   wait_for_jail || true
}

verify() {
   section "🔍 Fail2ban"

   if command -v fail2ban-server &>/dev/null; then
      pass "fail2ban-server found"
   else
      fail "fail2ban-server not found"
   fi

   if systemctl is-active --quiet fail2ban && systemctl is-enabled --quiet fail2ban; then
      pass "fail2ban.service is active and enabled"
   else
      fail "fail2ban.service is NOT active/enabled"
   fi

   if wait_for_jail; then
      pass "sshd jail is active ($(sudo fail2ban-client status sshd | awk -F: '/Currently banned/ {gsub(/[[:space:]]/, "", $2); print $2}') banned now)"
   else
      fail "sshd jail did not become ready"
      sudo fail2ban-client status sshd 2>&1 || true
      sudo journalctl -u fail2ban -n 30 --no-pager || true
   fi

   if [ -f "$JAIL_FILE" ]; then
      pass "$JAIL_FILE exists"
   else
      fail "$JAIL_FILE not found"
   fi

   info "sudo fail2ban-client status sshd · sudo fail2ban-client set sshd unbanip <IP>"
   check_summary
}

run_main "$@"
