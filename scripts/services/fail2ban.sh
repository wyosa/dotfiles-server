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
   local ports ignore
   echo "🚫 Fail2ban"
   # The systemd backend needs journal support, even on existing installs.
   apt_install fail2ban python3-systemd

   ports=$(ssh_ports)
   [ -n "$ports" ] || {
      err "Cannot determine SSH ports"
      exit 1
   }
   ports=$(printf '%s\n' "$ports" | paste -sd, -)
   sudo install -d -m 755 /etc/fail2ban/jail.d

   # Never ban localhost or, once Tailscale is installed, the tailnet (admin
   # access; scripts/services/tailscale.sh re-runs this step). Without
   # Tailscale 100.64.0.0/10 is just carrier-grade NAT — no reason to trust
   # it. Own addresses: F2B_IGNOREIP="203.0.113.7 198.51.100.0/24".
   ignore="127.0.0.1/8 ::1"
   if command -v tailscale >/dev/null; then
      ignore+=" 100.64.0.0/10 fd7a:115c:a1e0::/48"
   fi
   if [[ ! "${F2B_IGNOREIP:-}" =~ ^[0-9A-Fa-f:./[:blank:]]*$ ]]; then
      err "Invalid F2B_IGNOREIP: $F2B_IGNOREIP (addresses or CIDRs, space-separated)"
      return 1
   fi
   ignore+="${F2B_IGNOREIP:+ $F2B_IGNOREIP}"

   # aggressive: also counts probes that never try a password (key-only
   # servers see mostly those). bantime.increment: every repeat ban of an
   # address doubles, up to 4 weeks (fail2ban remembers bans in its database).
   local changed=0
   write_file 644 "$JAIL_FILE" <<EOF && changed=1
[sshd]
enabled  = true
port     = $ports
filter   = sshd[mode=aggressive]
findtime = 10m
maxretry = 3
backend  = systemd
bantime  = 24h
bantime.increment = true
bantime.maxtime   = 4w
ignoreip = $ignore
EOF
   echo "   📄 $JAIL_FILE — SSH ($ports): 3 attempts → 24h ban, doubling for repeat offenders"
   echo "   🤝 never banned: $ignore"

   sudo fail2ban-client -t >/dev/null
   sudo systemctl enable fail2ban
   # A restart only for a new jail file (bans survive it in fail2ban's database).
   if [ "$changed" = 1 ] || ! systemctl is-active --quiet fail2ban; then
      sudo systemctl restart fail2ban
      echo "⏳ Waiting for the sshd jail..."
      wait_for_jail || true
   fi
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
