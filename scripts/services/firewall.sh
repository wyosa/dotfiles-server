#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

# Public SSH rules that must go: in Tailscale-only mode all of them, otherwise
# the ones (allow OpenSSH, allow 22) that would bypass our rate limit.
stray_ssh_rules() {
   if ssh_tailscale_only; then
      ufw_public_ssh_rules all "$@"
   else
      ufw_public_ssh_rules allow-only "$@"
   fi
}

apply() {
   local ports rule num
   echo "🧱 UFW firewall"
   apt_install ufw

   # Abort before changing policy if the SSH configuration cannot be read.
   ports=$(ssh_ports)
   [ -n "$ports" ] || {
      err "Cannot determine SSH ports"
      exit 1
   }

   # Allow configured ports and the active session before enabling the firewall.
   # shellcheck disable=SC2086  # one port per word
   ufw_allow_ssh $ports
   if ssh_tailscale_only; then
      echo "   🔑 SSH ports (Tailscale only): $(printf '%s\n' "$ports" | paste -sd, -)"
   else
      echo "   🔑 SSH ports (rate-limited): $(printf '%s\n' "$ports" | paste -sd, -)"
   fi

   sudo ufw default deny incoming >/dev/null
   sudo ufw default allow outgoing >/dev/null
   echo "   🔒 Default: deny incoming, allow outgoing"

   # Extra rules, e.g. UFW_ALLOW="80/tcp 443/tcp 51820/udp"
   ask UFW_ALLOW "   Extra ports to open, space-separated (e.g. 80/tcp 443/tcp; Enter to skip)"
   for rule in ${UFW_ALLOW//,/ }; do
      if [[ ! "$rule" =~ ^[0-9]+(:[0-9]+)?(/(tcp|udp))?$ ]]; then
         err "Invalid port rule: $rule (expected 80/tcp, 6000:6010/udp, 443)"
         exit 1
      fi
      sudo ufw allow "$rule" >/dev/null
      echo "   ➕ $rule"
   done

   if ufw_active; then
      echo "📌 UFW is already active"
   else
      sudo ufw --force enable
   fi

   # shellcheck disable=SC2086  # one port per word
   for num in $(stray_ssh_rules $ports); do
      echo "   ➖ removing $(sudo ufw status numbered | grep -F "[$(printf '%2s' "$num")]" | sed 's/^\[ *[0-9]*\] *//; s/  */ /g')"
      sudo ufw --force delete "$num" >/dev/null
   done
}

verify() {
   local ports port rule
   section "🔍 Firewall"

   if ! command -v ufw &>/dev/null; then
      fail "ufw is not installed"
      check_summary
      return
   fi

   if ufw_active; then
      pass "UFW is active"
   else
      fail "UFW is NOT active"
   fi

   if sudo ufw status verbose | grep -qi "deny (incoming)"; then
      pass "default deny incoming"
   else
      fail "default incoming policy is not deny"
   fi

   ports=$(ssh_ports || true)
   for port in $ports; do
      if ufw_ssh_allowed "$port"; then
         pass "SSH port $port is allowed$(ssh_tailscale_only && echo ' (tailscale0 only)')"
      else
         fail "SSH rule for port $port not found"
      fi
   done
   # shellcheck disable=SC2086  # one port per word
   if [ -n "$ports" ] && [ -n "$(stray_ssh_rules $ports)" ]; then
      if ssh_tailscale_only; then
         fail "SSH is still open publicly (rules: $(stray_ssh_rules $ports | paste -sd, -))"
      else
         fail "SSH is open without rate limit (rules: $(stray_ssh_rules $ports | paste -sd, -))"
      fi
   fi

   for rule in ${UFW_ALLOW//,/ }; do
      if sudo ufw status | grep -qE "^${rule}[[:space:]]+ALLOW"; then
         pass "$rule is open"
      else
         fail "$rule from UFW_ALLOW is not open"
      fi
   done

   if systemctl is-enabled --quiet ufw 2>/dev/null; then
      pass "ufw.service is enabled"
   else
      fail "ufw.service is NOT enabled for autostart"
   fi

   echo ""
   echo "📋 Current rules:"
   sudo ufw status numbered | sed 's/^/   /'
   if command -v docker >/dev/null && ! sudo grep -qs '"ip": *"127.0.0.1"' /etc/docker/daemon.json; then
      echo "   Docker-published ports bypass UFW — DOCKER_LOCAL_PORTS=1 (docker step) keeps them on 127.0.0.1."
   fi
   check_summary
}

run_main "$@"
