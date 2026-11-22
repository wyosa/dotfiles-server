#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/lib/common.sh"

PACKAGES=(
   # essentials
   curl
   wget
   git
   unzip
   rsync
   ca-certificates
   gnupg
   lsb-release
   # monitoring
   procps
   htop
   btop
   iotop
   ncdu
   duf
   # network
   net-tools
   bind9-dnsutils
   iproute2
   # editors
   vim
   # terminal
   tmux
   tree
   jq
   bash-completion
   # search: fzf (Ctrl-R/Ctrl-T), ripgrep (rg), fd (fdfind), bat (batcat)
   fzf
   ripgrep
   fd-find
   bat
   # ble.sh (scripts/dotfiles.sh): gawk, xz for its archive
   gawk
   xz-utils
   # asks for the hostname before reboot/shutdown over SSH
   molly-guard
)

MOLLY_RC=/etc/molly-guard/rc

# Earlier versions installed Go Task by running Cloudsmith's setup script as
# root. A third-party APT repository may ship any package (openssh-server
# included), and servers don't need Task: drop the repository, keep the binary.
remove_task_repository() {
   local file
   while IFS= read -r file; do
      sudo rm -f "$file"
      echo "   🗑️  Removed the Go Task APT repository ($file)"
   done < <(grep -lsF 'dl.cloudsmith.io/public/task/task' /etc/apt/sources.list.d/*)
   sudo rm -f /usr/share/keyrings/task-task-archive-keyring.gpg
}

# By default molly-guard only asks when the terminal belongs to sshd, so
# `sudo reboot` inside tmux (sudo drops SSH_CONNECTION) goes through unasked.
configure_molly_guard() {
   [ -f "$MOLLY_RC" ] || return 0
   if grep -qE '^#?ALWAYS_QUERY_HOSTNAME=' "$MOLLY_RC"; then
      sudo sed -i -E 's/^#?ALWAYS_QUERY_HOSTNAME=.*/ALWAYS_QUERY_HOSTNAME=true/' "$MOLLY_RC"
   else
      echo 'ALWAYS_QUERY_HOSTNAME=true' | sudo tee -a "$MOLLY_RC" >/dev/null
   fi
}

apply() {
   echo "📥 Installing ${#PACKAGES[@]} packages (only missing ones)..."
   apt_install "${PACKAGES[@]}"
   configure_molly_guard
   remove_task_repository
}

verify() {
   local pkg
   section "🔍 Packages"
   for pkg in "${PACKAGES[@]}"; do
      if pkg_installed "$pkg"; then
         pass "$pkg"
      else
         fail "$pkg NOT installed"
      fi
   done

   if grep -qx 'ALWAYS_QUERY_HOSTNAME=true' "$MOLLY_RC" 2>/dev/null; then
      pass "molly-guard always asks for the hostname"
   else
      fail "molly-guard: ALWAYS_QUERY_HOSTNAME is not enabled in $MOLLY_RC"
   fi

   if grep -qsF 'dl.cloudsmith.io/public/task/task' /etc/apt/sources.list.d/*; then
      fail "the Go Task APT repository is still configured (re-run: bash scripts/packages.sh)"
   fi

   check_summary
}

run_main "$@"
