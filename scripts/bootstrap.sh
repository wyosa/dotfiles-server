#!/bin/bash
# First run on a fresh server:
#
#   curl -fsSL https://raw.githubusercontent.com/wyosa/dotfiles-server/main/scripts/bootstrap.sh | bash
#   curl -fsSL …/bootstrap.sh | bash -s -- --all --yes     # arguments go to install.sh
#
# Installs git if needed, clones the repository to ~/.dotfiles-server (or
# updates an existing clone) and starts scripts/install.sh.
# DFS_REPO / DFS_DIR override the repository URL / the target directory.
#
# Everything lives in main(), called on the last line: a download cut off
# halfway runs nothing.

as_root() {
   if [ "$(id -u)" -eq 0 ]; then
      "$@"
   else
      sudo "$@"
   fi
}

main() {
   set -euo pipefail
   local home repo dir
   home=${HOME:-$(getent passwd "$(id -un)" | cut -d: -f6)}
   repo=${DFS_REPO:-https://github.com/wyosa/dotfiles-server.git}
   dir=${DFS_DIR:-$home/.dotfiles-server}

   if [ "$(id -u)" -ne 0 ] && ! command -v sudo >/dev/null; then
      echo "bootstrap: sudo is not installed — run as root or install sudo" >&2
      return 1
   fi

   if ! command -v git >/dev/null; then
      echo "📥 Installing git…"
      # A fresh cloud VM runs apt-daily at boot: wait for its lock.
      as_root apt-get update -qq -o DPkg::Lock::Timeout=300
      as_root env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq -o DPkg::Lock::Timeout=300 git ca-certificates >/dev/null
   fi

   if [ -d "$dir/.git" ]; then
      # Not pulled here: dfs update checks commit signatures (docs/dfs.md).
      echo "📁 Using the clone in $dir (update it with: dfs update)"
   elif [ -e "$dir" ]; then
      echo "bootstrap: $dir exists and is not a git clone — move it away or set DFS_DIR" >&2
      return 1
   else
      echo "📥 Cloning $repo → $dir"
      git clone --quiet "$repo" "$dir"
   fi

   cd "$dir"
   # Under `curl | bash` stdin is the script itself: the menu and the prompts
   # need the terminal instead.
   if (exec </dev/tty) 2>/dev/null; then
      exec bash scripts/install.sh "$@" </dev/tty
   fi
   exec bash scripts/install.sh "$@"
}

main "$@"
