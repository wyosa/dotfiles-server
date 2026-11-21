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
   # build
   build-essential
)

MOLLY_RC=/etc/molly-guard/rc

# Task is distributed through its official APT repository.
install_task() {
   local setup
   command -v task >/dev/null && return 0
   setup=$(mktemp)
   curl -fsSL https://dl.cloudsmith.io/public/task/task/setup.deb.sh -o "$setup"
   sudo bash "$setup"
   rm -f "$setup"
   # shellcheck disable=SC2034  # read by apt_install (common.sh)
   DFS_APT_UPDATED=1 # the setup script has just run apt-get update
   apt_install task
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
   install_task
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

   if task --version >/dev/null 2>&1 && task --help 2>&1 | grep -q 'Taskfile'; then
      pass "$(task --version)"
   else
      fail "Go Task is missing or another program is installed as task"
   fi

   check_summary
}

run_main "$@"
