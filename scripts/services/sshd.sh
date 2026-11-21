#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

MAIN_CONFIG=/etc/ssh/sshd_config
MANAGED_CONFIG=/etc/ssh/sshd_config.d/00-dotfiles-server.conf

apply() {
   local backup_dir temp_config effective ports

   info "Configuring SSH without changing password or root login policy..."
   if [ ! -x /usr/sbin/sshd ]; then
      apt_install openssh-server
   fi

   backup_dir=$(sudo mktemp -d /etc/ssh/dotfiles-backup.XXXXXX)
   temp_config=$(mktemp)
   sudo cp -p "$MAIN_CONFIG" "$backup_dir/sshd_config"
   if sudo test -f "$MANAGED_CONFIG"; then
      sudo cp -p "$MANAGED_CONFIG" "$backup_dir/managed.conf"
   fi

   # Restore both files if validation or reload fails.
   # shellcheck disable=SC2064  # expand paths now, they are locals
   trap "rollback '$backup_dir' '$temp_config'" EXIT

   sudo install -d -m 755 /etc/ssh/sshd_config.d
   sudo tee "$MANAGED_CONFIG" >/dev/null <<'CONFIG'
# Managed by dotfiles-server. Preserve existing password and root login policy.
PubkeyAuthentication yes
MaxAuthTries 3
X11Forwarding no
CONFIG
   sudo chmod 644 "$MANAGED_CONFIG"

   # OpenSSH uses the first value; keep this include before existing directives.
   {
      printf 'Include %s\n' "$MANAGED_CONFIG"
      sudo sed "\|^Include $MANAGED_CONFIG\$|d" "$MAIN_CONFIG"
   } > "$temp_config"
   sudo install -m 600 "$temp_config" "$MAIN_CONFIG"
   sudo /usr/sbin/sshd -t
   effective=$(sudo /usr/sbin/sshd -T)
   if ! printf '%s\n' "$effective" | grep -qx 'pubkeyauthentication yes'; then
      err "Public key authentication is not enabled; refusing to reload SSH"
      exit 1
   fi

   # Allow the configured and current session ports before any service reload.
   ports=$(ssh_ports)
   if ufw_active; then
      # shellcheck disable=SC2086  # one port per word
      ufw_allow_ssh $ports
   fi
   sudo systemctl enable ssh
   sudo systemctl reload ssh 2>/dev/null || sudo systemctl restart ssh
   rm -f "$temp_config"
   trap - EXIT
   info "Backup: $backup_dir"
}

rollback() {
   local status=$? backup_dir=$1 temp_config=$2
   rm -f "$temp_config"
   if [ "$status" -ne 0 ]; then
      sudo cp -p "$backup_dir/sshd_config" "$MAIN_CONFIG"
      if sudo test -f "$backup_dir/managed.conf"; then
         sudo cp -p "$backup_dir/managed.conf" "$MANAGED_CONFIG"
      else
         sudo rm -f "$MANAGED_CONFIG"
      fi
      err "SSH configuration restored from $backup_dir"
   fi
}

verify() {
   local effective ports port
   section "🔍 SSH"

   if [ ! -x /usr/sbin/sshd ]; then
      fail "openssh-server is not installed"
      check_summary
      return
   fi

   if sudo /usr/sbin/sshd -t 2>/dev/null; then
      pass "sshd configuration is valid"
   else
      fail "sshd -t reports configuration errors"
   fi

   effective=$(sudo /usr/sbin/sshd -T 2>/dev/null || true)
   if grep -qx 'pubkeyauthentication yes' <<<"$effective"; then
      pass "public key authentication is enabled"
   else
      fail "public key authentication is disabled"
   fi
   if sudo grep -qx "Include $MANAGED_CONFIG" "$MAIN_CONFIG"; then
      pass "managed config is included first"
   else
      fail "$MANAGED_CONFIG is not included by $MAIN_CONFIG"
   fi

   # Ubuntu 22.10+ may run SSH via socket activation (ssh.socket).
   if { systemctl is-active --quiet ssh || systemctl is-active --quiet ssh.socket; } &&
      { systemctl is-enabled --quiet ssh || systemctl is-enabled --quiet ssh.socket; }; then
      pass "SSH is active and enabled on boot"
   else
      fail "SSH service is not active/enabled"
   fi

   ports=$(ssh_ports || true)
   info "SSH ports: $(printf '%s\n' "$ports" | paste -sd, -)"
   if ufw_active; then
      for port in $ports; do
         if ufw_ssh_allowed "$port"; then
            pass "UFW allows SSH port $port"
         else
            fail "UFW has no rule for SSH port $port"
         fi
      done
   fi

   if [ "$DFS_MODE" = apply ]; then
      info "Test key login in a second session before disabling password or root login."
   fi
   check_summary
}

run_main "$@"
