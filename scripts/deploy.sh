#!/bin/bash
# Copy this checkout (working tree and .git) to a server, then run install.sh there.
#
#   bash scripts/deploy.sh HOST                   # sync, then the interactive menu
#   bash scripts/deploy.sh HOST -- --all --yes    # sync, then install.sh --all --yes
#   bash scripts/deploy.sh HOST --sync-only       # sync only
#
# HOST is anything ssh accepts: an alias from ~/.ssh/config, user@host…
# The copy lands in ~/.dotfiles-server and mirrors this one (files deleted here
# are deleted there). The server keeps its own server.env, unless
# hosts/HOST.env exists here (git-ignored): then that file becomes it.
#
# Runs on macOS (bash 3.2) and Linux: no mapfile, no associative arrays.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
REMOTE_DIR=.dotfiles-server # relative to the remote home

usage() {
   sed -n '2,13s/^# \{0,1\}//p' "$0"
}

die() {
   echo "deploy: $1" >&2
   exit "${2:-1}"
}

host=""
sync_only=0
args=()
while [ $# -gt 0 ]; do
   case "$1" in
      -h | --help)
         usage
         exit 0
         ;;
      --sync-only) sync_only=1 ;;
      --)
         shift
         args=("$@")
         break
         ;;
      -*) die "unknown option: $1 (install.sh options go after --)" 2 ;;
      *)
         [ -z "$host" ] || die "only one HOST, got '$host' and '$1'" 2
         host=$1
         ;;
   esac
   shift
done
[ -n "$host" ] || {
   usage >&2
   exit 2
}

# One SSH connection for every step: one password / key prompt.
ctl_dir=$(mktemp -d /tmp/dfs-deploy.XXXXXX)
ctl_path="$ctl_dir/%C"
SSH=(ssh -o ControlMaster=auto -o "ControlPath=$ctl_path" -o ControlPersist=120)
cleanup() {
   ssh -o "ControlPath=$ctl_path" -O exit "$host" >/dev/null 2>&1 || true
   rm -rf "$ctl_dir"
}
trap cleanup EXIT

# remote CMD — runs CMD with bash on the server, whatever its login shell is.
remote() {
   "${SSH[@]}" "$host" "bash -c $(printf '%q' "$1")"
}

# tar of the checkout without macOS metadata (no ._* files, no xattr headers).
tar_checkout() {
   local excludes=(--exclude ./server.env --exclude ./hosts --exclude .DS_Store)
   if tar --version 2>/dev/null | grep -q bsdtar; then
      COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata "${excludes[@]}" -C "$ROOT" -cf - .
   else
      tar "${excludes[@]}" -C "$ROOT" -cf - .
   fi
}

sync_rsync() {
   # Excluded paths are also protected from --delete: the remote server.env stays.
   rsync -a --delete \
      --exclude=/server.env --exclude=/hosts/ --exclude=.DS_Store \
      -e "ssh -o ControlPath=$ctl_path" \
      "$ROOT/" "$host:$REMOTE_DIR/"
}

sync_tar() {
   tar_checkout | remote "mkdir -p ~/$REMOTE_DIR && cd ~/$REMOTE_DIR && find . -mindepth 1 -maxdepth 1 ! -name server.env -exec rm -rf {} + && tar -xf -"
}

echo "▶ Connecting to $host"
"${SSH[@]}" -o ConnectTimeout=15 "$host" true || die "cannot connect to $host"

if command -v rsync >/dev/null && remote 'command -v rsync' >/dev/null 2>&1; then
   echo "▶ Syncing $ROOT → $host:~/$REMOTE_DIR (rsync)"
   sync_rsync
else
   echo "▶ Syncing $ROOT → $host:~/$REMOTE_DIR (tar; rsync is missing on one side)"
   sync_tar
fi

env_file=""
for candidate in "$ROOT/hosts/$host.env" "$ROOT/hosts/${host#*@}.env"; do
   if [ -f "$candidate" ]; then
      env_file=$candidate
      break
   fi
done
if [ -n "$env_file" ]; then
   echo "▶ ${env_file#"$ROOT"/} → ~/$REMOTE_DIR/server.env"
   remote "umask 077 && cat > ~/$REMOTE_DIR/server.env && chmod 600 ~/$REMOTE_DIR/server.env" <"$env_file"
fi

[ "$sync_only" = 1 ] && exit 0

cmd="cd ~/$REMOTE_DIR && exec bash scripts/install.sh"
for arg in ${args[@]+"${args[@]}"}; do
   cmd+=" $(printf '%q' "$arg")"
done
echo "▶ $host: install.sh ${args[*]+"${args[*]}"}"
"${SSH[@]}" -t "$host" "bash -c $(printf '%q' "$cmd")"
