#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/../lib/common.sh"

MAIN_CONFIG=/etc/ssh/sshd_config
MANAGED_CONFIG=/etc/ssh/sshd_config.d/00-dotfiles-server.conf

key_only_enabled() { sudo grep -qx 'PasswordAuthentication no' "$MANAGED_CONFIG" 2>/dev/null; }

# Admins with authorized keys: "user (N)". Admins are root, whoever runs this
# script (it needs sudo) and members of sudo/admin/wheel.
admin_key_owners() {
   local user home files file n keys
   files=$(sudo /usr/sbin/sshd -T 2>/dev/null | awk '$1 == "authorizedkeysfile" {$1 = ""; print}')
   [ -n "$files" ] || files=".ssh/authorized_keys .ssh/authorized_keys2"
   for user in root "$(id -un)" ${SUDO_USER:-} $(getent group sudo admin wheel | cut -d: -f4 | tr ',' ' '); do
      home=$(getent passwd "$user" | cut -d: -f6) || continue
      keys=0
      for file in $files; do
         file=${file//%h/$home}
         file=${file//%u/$user}
         case "$file" in /*) ;; *) file="$home/$file" ;; esac
         n=$(sudo grep -cvE '^[[:space:]]*(#|$)' "$file" 2>/dev/null || true)
         keys=$((keys + ${n:-0}))
      done
      if [ "$keys" -gt 0 ]; then
         echo "$user ($keys)"
      fi
   done | sort -u
}

# How the current SSH session logged in: publickey, password,
# keyboard-interactive/pam — or nothing when it can't be told.
session_auth_method() {
   local ip port
   [ -n "${SSH_CONNECTION:-}" ] || return 0
   read -r ip port _ <<<"$SSH_CONNECTION"
   sudo journalctl -b --no-pager -o cat -t sshd -t sshd-session 2>/dev/null |
      awk -v ip="$ip" -v port="$port" \
         '$1 == "Accepted" && $5 == "from" && $6 == ip && $7 == "port" && $8 == port {m = $2} END {print m}'
}

# Turning passwords off must never lock the admin out.
key_only_guard() {
   local owners method
   owners=$(admin_key_owners)
   if [ -z "$owners" ]; then
      err "No SSH keys for root or sudo users — add yours first (ssh-copy-id user@server)"
      return 1
   fi
   echo "   🔑 Keys found: $(printf '%s\n' "$owners" | paste -sd, - | sed 's/,/, /g')"
   method=$(session_auth_method)
   case "$method" in
      publickey)
         echo "   ✅ This session logged in with a key"
         ;;
      "")
         # cloud-init / console without an SSH session: the keys above are the check.
         if [ -n "${SSH_CONNECTION:-}" ] || [ "$NONINTERACTIVE" != 1 ]; then
            warn "Could not confirm that this session logged in with a key."
            ask_yn SSH_KEY_TESTED "   Did you just log in with your key in another session?" n
            if [ "$SSH_KEY_TESTED" != 1 ]; then
               err "Test a key login first — passwords stay enabled"
               return 1
            fi
         fi
         ;;
      *)
         err "This session logged in with '$method', not a key."
         err "Log in with your key in a second session, then run this again — passwords stay enabled."
         return 1
         ;;
   esac
}

apply() {
   local backup_dir temp_config effective ports root_policy key_only=""

   info "Configuring SSH..."
   if [ ! -x /usr/sbin/sshd ]; then
      apt_install openssh-server
   fi
   sshd_prepare

   # Optional: keys only (SSH_KEY_ONLY=1). Checked before anything changes.
   ask_yn SSH_KEY_ONLY "   Allow SSH login only with keys (turn passwords off)?" "$(key_only_enabled && echo y || echo n)"
   if [ "$SSH_KEY_ONLY" = 1 ]; then
      key_only_guard || return 1
      key_only=$'PasswordAuthentication no\nKbdInteractiveAuthentication no'
      # root keeps logging in, but only with a key; "no" stays "no".
      root_policy=$(sudo /usr/sbin/sshd -T | awk '$1 == "permitrootlogin" {print $2}')
      if [ "$root_policy" = yes ] || sudo grep -qx 'PermitRootLogin prohibit-password' "$MANAGED_CONFIG" 2>/dev/null; then
         key_only+=$'\nPermitRootLogin prohibit-password'
      fi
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
   {
      echo "# Managed by dotfiles-server (scripts/services/sshd.sh)."
      echo "# Loaded first: OpenSSH keeps the first value it sees."
      echo "PubkeyAuthentication yes"
      # 6 (OpenSSH's default): agents with several keys need the tries.
      echo "MaxAuthTries 6"
      echo "X11Forwarding no"
      if [ -n "$key_only" ]; then
         echo "# Keys only (SSH_KEY_ONLY=1)"
         echo "$key_only"
      fi
   } | sudo tee "$MANAGED_CONFIG" >/dev/null
   sudo chmod 644 "$MANAGED_CONFIG"

   # OpenSSH uses the first value; keep this include before existing directives.
   {
      printf 'Include %s\n' "$MANAGED_CONFIG"
      sudo sed "\|^Include $MANAGED_CONFIG\$|d" "$MAIN_CONFIG"
   } > "$temp_config"
   sudo install -m 600 "$temp_config" "$MAIN_CONFIG"
   sshd_prepare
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
   prune_backups
   info "Backup: $backup_dir"
   if [ -n "$key_only" ]; then
      warn "Passwords are off. Keep this session open and test a new login with your key."
   fi
}

# Keep the 5 newest config backups (every run adds one).
prune_backups() {
   local dir
   sudo find /etc/ssh -maxdepth 1 -type d -name 'dotfiles-backup.*' -printf '%T@ %p\n' |
      sort -rn | tail -n +6 | cut -d' ' -f2- |
      while IFS= read -r dir; do
         sudo rm -r -- "$dir"
      done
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

   sshd_prepare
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
   if key_only_enabled; then
      if grep -qx 'passwordauthentication no' <<<"$effective" && ! grep -qx 'kbdinteractiveauthentication yes' <<<"$effective"; then
         pass "password login is off (keys only)"
      else
         fail "keys only is configured, but sshd still allows passwords"
      fi
   else
      info "password login: $(awk '$1 == "passwordauthentication" {print $2}' <<<"$effective") (SSH_KEY_ONLY=1 = keys only)"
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
      if ! key_only_enabled; then
         info "Keys only: SSH_KEY_ONLY=1 bash scripts/services/sshd.sh (refuses if it would lock you out)"
      fi
   fi
   check_summary
}

run_main "$@"
