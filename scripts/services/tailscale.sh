#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

# Tailscale VPN; optionally closes the public SSH port so SSH is reachable
# only through the tailnet. Settings: TS_AUTHKEY, TS_SSH_ONLY=1|0,
# TS_SSH_PUBLIC=1 (server.env.example).

KEYRING=/usr/share/keyrings/tailscale-archive-keyring.gpg
SOURCES=/etc/apt/sources.list.d/tailscale.list
# "Tailscale Inc. (Package repository signing key)"
TAILSCALE_KEY_FPR=2596A99EAAB33821893C0A79458CA832957F5868
TS_UDP_PORT=41641
F2B_JAIL=/etc/fail2ban/jail.d/99-dotfiles-server.local

# The repository line is written here, not downloaded: a fetched .list file
# could point apt anywhere.
install_tailscale() {
   local repo="https://pkgs.tailscale.com/stable/$OS_ID"
   pkg_installed tailscale && return 0
   apt_repo_key "$repo/$OS_CODENAME.noarmor.gpg" "$KEYRING" "$TAILSCALE_KEY_FPR"
   echo "deb [signed-by=$KEYRING] $repo $OS_CODENAME main" | sudo tee "$SOURCES" >/dev/null
   apt_update --force
   apt_install tailscale
}

ts_ip() { tailscale ip -4 2>/dev/null | head -n 1; }

login() {
   local keyfile
   if [ -n "$(ts_ip)" ]; then
      echo "   ✅ Already connected as $(ts_ip)"
      return 0
   fi
   ask_secret TS_AUTHKEY "   Auth key (https://login.tailscale.com/admin/settings/keys; Enter to log in via URL)"
   if [ -n "$TS_AUTHKEY" ]; then
      # Via a file: an argument would show up in ps and in sudo's log.
      keyfile=$(mktemp) # 0600; removed on any exit
      trap 'rm -f "$keyfile"' EXIT
      printf '%s' "$TS_AUTHKEY" >"$keyfile"
      if ! sudo tailscale up --auth-key="file:$keyfile"; then
         rm -f "$keyfile"
         return 1
      fi
      rm -f "$keyfile"
   elif [ "$NONINTERACTIVE" = 1 ]; then
      err "TS_AUTHKEY is required in non-interactive mode"
      return 1
   else
      echo "   Open the URL below to add this server to your tailnet:"
      sudo tailscale up
   fi
   echo "   ✅ Connected as $(ts_ip)"
}

# Is the current SSH session coming through Tailscale (100.64.0.0/10, fd7a:115c:a1e0::/48)?
session_via_tailscale() {
   local client=${SSH_CONNECTION%% *} a b
   case "$client" in
      fd7a:115c:a1e0:*) return 0 ;;
   esac
   IFS=. read -r a b _ <<<"$client"
   [[ "$a" == 100 && "$b" =~ ^[0-9]+$ ]] && [ "$b" -ge 64 ] && [ "$b" -le 127 ]
}

restrict_ssh() {
   local ports num
   if ! ufw_active; then
      warn "UFW is not active — run the firewall step first; SSH stays public"
      return 0
   fi
   if [ -z "${SSH_CONNECTION:-}" ]; then
      warn "No SSH session detected (sudo drops SSH_CONNECTION — run the script without sudo)."
      warn "SSH stays public."
      return 0
   fi
   if ! session_via_tailscale; then
      warn "This session does not come through Tailscale. To avoid locking you out,"
      warn "reconnect with: ssh $(id -un)@$(ts_ip) — and run this step again."
      return 0
   fi
   ports=$(ssh_ports)
   sudo install -d -m 755 "$DFS_STATE_DIR"
   sudo touch "$SSH_TAILSCALE_ONLY_MARKER"
   # shellcheck disable=SC2086  # one port per word
   ufw_allow_ssh $ports
   # Every public SSH rule, in any form: 22/tcp, 22, OpenSSH, v6, LIMIT/ALLOW.
   # shellcheck disable=SC2086
   for num in $(ufw_public_ssh_rules all $ports); do
      sudo ufw --force delete "$num" >/dev/null
   done
   ok "SSH is now reachable only via Tailscale ($(ts_ip))"
   warn "Disable key expiry for this machine in the Tailscale admin console,"
   warn "otherwise SSH is locked once the node key expires (provider console still works)."
}

reopen_ssh() {
   local ports port
   ports=$(ssh_ports)
   sudo rm -f "$SSH_TAILSCALE_ONLY_MARKER"
   if ufw_active; then
      # shellcheck disable=SC2086
      ufw_allow_ssh $ports
      for port in $ports; do
         sudo ufw --force delete allow in on tailscale0 to any port "$port" proto tcp >/dev/null 2>&1 || true
      done
   fi
   ok "Public SSH is open again (rate-limited)"
}

apply() {
   echo "🕸️  Tailscale"
   install_tailscale
   sudo systemctl enable --now tailscaled
   login

   # fail2ban trusts the tailnet only once Tailscale is installed.
   if [ -f "$F2B_JAIL" ] && ! grep -q '100.64.0.0/10' "$F2B_JAIL"; then
      echo "   🚫 fail2ban: never ban the tailnet"
      bash "$SCRIPT_DIR/fail2ban.sh" --yes >/dev/null ||
         warn "fail2ban was not updated — run: bash scripts/services/fail2ban.sh"
   fi

   # Direct (non-relayed) connections are faster with this UDP port open.
   if ufw_active; then
      sudo ufw allow "$TS_UDP_PORT/udp" >/dev/null
   fi

   if ssh_tailscale_only; then
      ask_yn TS_SSH_PUBLIC "   SSH is Tailscale-only. Re-open public SSH?" n
      if [ "$TS_SSH_PUBLIC" = 1 ]; then
         reopen_ssh
      fi
   else
      ask_yn TS_SSH_ONLY "   Close public SSH and allow it only via Tailscale?" n
      if [ "$TS_SSH_ONLY" = 1 ]; then
         restrict_ssh
      fi
   fi
}

verify() {
   local ip ports port
   section "🔍 Tailscale"
   if [ "$DFS_MODE" = check ] && ! command -v tailscale >/dev/null; then
      info "Tailscale is not installed — skipped"
      return 0
   fi

   if systemctl is-active --quiet tailscaled && systemctl is-enabled --quiet tailscaled; then
      pass "tailscaled is active and enabled"
   else
      fail "tailscaled is NOT active/enabled"
   fi

   ip=$(ts_ip)
   if [ -n "$ip" ]; then
      pass "connected: $ip ($(tailscale status --self --peers=false 2>/dev/null | awk 'NR == 1 {print $2}'))"
   else
      fail "not logged in (sudo tailscale up)"
   fi

   if ssh_tailscale_only; then
      ports=$(ssh_ports || true)
      for port in $ports; do
         if ufw_ssh_allowed "$port"; then
            pass "SSH $port allowed on tailscale0"
         else
            fail "SSH $port has no tailscale0 rule"
         fi
         if [ -n "$(ufw_public_ssh_rules all "$port")" ]; then
            fail "SSH $port is still open publicly (sudo ufw status numbered)"
         else
            pass "SSH $port is closed publicly"
         fi
      done
   else
      info "SSH is reachable publicly and via Tailscale"
   fi
   check_summary
}

require_supported_os
run_main "$@"
