# shellcheck shell=bash
# This file is sourced by other scripts — variables are used there.
# shellcheck disable=SC2034

# Shared helpers for dotfiles-server scripts.
# Source from other scripts: . "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"

DFS_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# Markers shared between scripts (e.g. SSH restricted to Tailscale).
DFS_STATE_DIR=/etc/dotfiles-server
SSH_TAILSCALE_ONLY_MARKER="$DFS_STATE_DIR/ssh-tailscale-only"

# ── Colors ─────────────────────────────────────────────────
if [ -t 1 ]; then
   RED='\033[0;31m'
   GREEN='\033[0;32m'
   YELLOW='\033[1;33m'
   CYAN='\033[0;36m'
   BOLD='\033[1m'
   NC='\033[0m'
else
   RED='' GREEN='' YELLOW='' CYAN='' BOLD='' NC=''
fi

info() { echo -e "${CYAN}ℹ️  $1${NC}"; }
ok() { echo -e "${GREEN}✅ $1${NC}"; }
warn() { echo -e "${YELLOW}⚠️  $1${NC}"; }
err() { echo -e "${RED}❌ $1${NC}" >&2; }

section() {
   echo ""
   echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
   echo "$1"
   echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
   echo ""
}

# ── PATH ───────────────────────────────────────────────────
# Debian leaves /usr/sbin out of a normal user's PATH, so `command -v ufw`
# fails even when ufw is installed.
case ":$PATH:" in
   *:/usr/sbin:*) ;;
   *) PATH="$PATH:/usr/local/sbin:/usr/sbin:/sbin" ;;
esac
export PATH

# cloud-init and systemd units run without HOME; dotfiles and go build need it.
if [ -z "${HOME:-}" ]; then
   HOME=$(getent passwd "$(id -un)" | cut -d: -f6)
   export HOME
fi

# ── Privileges ─────────────────────────────────────────────
# Minimal Debian installs have no sudo; as root just run the command.
if [ "$(id -u)" -eq 0 ] && ! command -v sudo >/dev/null 2>&1; then
   sudo() { "$@"; }
fi

# ── Verification counters ──────────────────────────────────
# NB: use pre-increment — ((var++)) returns exit 1 when var=0
# and would kill the script under `set -e`.
CHECKS_PASSED=0
CHECKS_FAILED=0

pass() {
   echo "   ✅ $1"
   ((++CHECKS_PASSED))
}
fail() {
   echo "   ❌ $1"
   ((++CHECKS_FAILED))
}

check_summary() {
   echo ""
   echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
   if [ "$CHECKS_FAILED" -eq 0 ]; then
      echo "🎉 All $CHECKS_PASSED checks passed!"
   else
      echo "⚠️  $CHECKS_PASSED passed, $CHECKS_FAILED failed"
   fi
   echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
   [ "$CHECKS_FAILED" -eq 0 ]
}

# ── Config & prompts ───────────────────────────────────────
# Settings come from the environment or server.env (see server.env.example).
# Environment wins: KEY=value bash install.sh overrides server.env.
NONINTERACTIVE="${NONINTERACTIVE:-0}"
[ -t 0 ] || NONINTERACTIVE=1
export NONINTERACTIVE

# Values are taken literally — no shell expansion, so passwords with $, &, '
# or spaces survive. KEY=value, KEY="value" or KEY='value'; text after
# " #" on an unquoted value is a comment. Only settings documented in
# server.env.example are read: a typo, PATH or LD_PRELOAD is skipped with a
# warning instead of being exported to every step.
load_config() {
   local file="${DFS_CONFIG:-$DFS_ROOT/server.env}" line key val known
   [ "${DFS_CONFIG_LOADED:-}" = 1 ] && return 0
   export DFS_CONFIG_LOADED=1
   if [ ! -f "$file" ]; then
      if [ -n "${DFS_CONFIG:-}" ]; then
         err "Config not found: $file"
         exit 1
      fi
      return 0
   fi
   # It holds tokens and passwords.
   if [ -O "$file" ] && [ -n "$(find "$file" -perm /077 2>/dev/null)" ]; then
      chmod 600 "$file"
      info "$(basename "$file") holds secrets — permissions set to 600"
   fi
   known=" $(sed -nE 's/^# ?([A-Z][A-Z0-9_]*)=.*/\1/p' "$DFS_ROOT/server.env.example" | tr '\n' ' ') "
   while IFS= read -r line || [ -n "$line" ]; do
      line=${line#"${line%%[![:space:]]*}"}
      line=${line#export }
      [[ "$line" =~ ^([A-Za-z_][A-Za-z0-9_]*)=(.*)$ ]] || continue
      key=${BASH_REMATCH[1]}
      val=${BASH_REMATCH[2]}
      if [[ "$known" != *" $key "* ]]; then
         warn "${file##*/}: unknown setting $key — ignored (see server.env.example)"
         continue
      fi
      [ -n "${!key+x}" ] && continue
      case "$val" in
         \"*)
            val=${val#\"}
            val=${val%%\"*}
            ;;
         \'*)
            val=${val#\'}
            val=${val%%\'*}
            ;;
         *)
            val=${val%%[[:space:]]#*}
            val=${val%"${val##*[![:space:]]}"}
            ;;
      esac
      printf -v "$key" '%s' "$val"
      export "${key?}"
   done <"$file"
}

# masked VALUE — VALUE for the screen (and cloud-init's log): the password
# of a user:pass@ URL (restic rest-server, S3 endpoints) is hidden.
masked() { printf '%s' "$1" | sed -E 's#(://[^/:@]*):[^/@]*@#\1:***@#'; }

# ask VAR "Question" [default]
# Keeps a value that is already set (environment / server.env), uses the
# default in non-interactive mode, otherwise prompts.
ask() {
   local __var=$1 __question=$2 __default=${3:-} __answer
   if [ -n "${!__var+x}" ]; then
      echo "$__question: $(masked "${!__var}") (from config)"
      return 0
   fi
   if [ "$NONINTERACTIVE" = 1 ]; then
      printf -v "$__var" '%s' "$__default"
      return 0
   fi
   read -rp "$__question${__default:+ [$(masked "$__default")]}: " __answer || __answer=""
   printf -v "$__var" '%s' "${__answer:-$__default}"
}

# ask_secret VAR "Question" — like ask, but input is hidden and never echoed.
ask_secret() {
   local __var=$1 __question=$2 __answer
   [ -n "${!__var+x}" ] && return 0
   if [ "$NONINTERACTIVE" = 1 ]; then
      printf -v "$__var" '%s' ""
      return 0
   fi
   read -rsp "$__question: " __answer || __answer=""
   echo ""
   printf -v "$__var" '%s' "$__answer"
}

# ask_yn VAR "Question" y|n — sets VAR to 1 or 0.
ask_yn() {
   local __var=$1 __question=$2 __default=${3:-n} __answer __hint="[y/N]"
   [ "$__default" = y ] && __hint="[Y/n]"
   if [ -n "${!__var+x}" ]; then
      __answer=${!__var}
   elif [ "$NONINTERACTIVE" = 1 ]; then
      __answer=$__default
   else
      read -rp "$__question $__hint: " __answer || __answer=""
      __answer=${__answer:-$__default}
   fi
   case "${__answer,,}" in
      1 | y | yes | true | on) printf -v "$__var" 1 ;;
      *) printf -v "$__var" 0 ;;
   esac
}

# ── Step scripts ───────────────────────────────────────────
# Every step script defines apply() and verify() and ends with: run_main "$@"
#   --check   only run verify() (no changes)
#   --yes     non-interactive: values from env/server.env, defaults otherwise
DFS_MODE=apply

run_main() {
   local arg
   for arg in "$@"; do
      case "$arg" in
         --check) DFS_MODE=check ;;
         -y | --yes) NONINTERACTIVE=1 ;;
         -h | --help)
            echo "Usage: $(basename "$0") [--check] [--yes]"
            exit 0
            ;;
         *)
            err "Unknown option: $arg"
            exit 2
            ;;
      esac
   done
   load_config
   if [ "$DFS_MODE" = check ]; then
      verify
      return
   fi
   apply
   verify
}

# ── Files ──────────────────────────────────────────────────
# write_file MODE DEST <content — puts stdin into DEST (root:root, MODE)
# unless DEST already is exactly that; returns 1 then. Restart services only
# after a change: a step run twice changes nothing. Nothing goes through /tmp
# (configs hold tokens). Don't pipe into it: a failure would read as
# "unchanged" in the pipeline's subshell — use < or <<.
write_file() {
   local mode=$1 dest=$2 content
   content=$(
      cat
      echo .
   )
   content=${content%.}
   if printf '%s' "$content" | sudo cmp -s - "$dest" 2>/dev/null &&
      [ "$(sudo stat -c %a "$dest")" = "$mode" ]; then
      return 1
   fi
   printf '%s' "$content" | sudo install -m "$mode" -o root -g root /dev/stdin "$dest" || {
      err "Cannot write $dest"
      exit 1
   }
}

# ── APT ────────────────────────────────────────────────────
pkg_installed() {
   [ "$(dpkg-query -W -f='${db:Status-Status}' "$1" 2>/dev/null)" = installed ]
}

# Runs once per install.sh run (DFS_APT_STAMP) or once per script.
# Pass --force after adding a repository.
apt_update() {
   if [ "${1:-}" != --force ]; then
      [ "${DFS_APT_UPDATED:-0}" = 1 ] && return 0
      [ -n "${DFS_APT_STAMP:-}" ] && [ -f "$DFS_APT_STAMP" ] && return 0
   fi
   # One broken third-party repo must not stop the whole setup; a package
   # that really cannot be found still fails in apt_install.
   if ! sudo apt-get update -qq -o DPkg::Lock::Timeout=300; then
      warn "apt-get update reported errors — continuing with the package lists it could fetch"
   fi
   DFS_APT_UPDATED=1
   if [ -n "${DFS_APT_STAMP:-}" ]; then
      touch "$DFS_APT_STAMP"
   fi
}

# Installs only missing packages, never stops on interactive prompts.
apt_install() {
   local missing=() pkg
   for pkg in "$@"; do
      pkg_installed "$pkg" || missing+=("$pkg")
   done
   [ ${#missing[@]} -eq 0 ] && return 0
   apt_update
   # Fresh cloud VMs run apt-daily at boot: wait for its lock instead of failing.
   sudo env DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get install -y -qq \
      -o DPkg::Lock::Timeout=300 \
      -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold \
      "${missing[@]}"
}

# apt_repo_key URL DEST FINGERPRINT — installs a repository signing key only
# when its primary key is exactly FINGERPRINT: HTTPS alone would trust whatever
# the server (or anyone who controls it) hands out.
apt_repo_key() {
   local url=$1 dest=$2 want=$3 tmp got
   apt_install curl ca-certificates gnupg
   tmp=$(mktemp -d)
   if ! curl -fsSL --retry 3 -o "$tmp/key" "$url"; then
      rm -rf "$tmp"
      err "Cannot download $url"
      return 1
   fi
   got=$(GNUPGHOME="$tmp" gpg --batch --show-keys --with-colons "$tmp/key" 2>/dev/null |
      awk -F: '$1 == "pub" {p = 1; next} p && $1 == "fpr" {print $10; p = 0}' | paste -sd' ' -)
   if [ "$got" != "$want" ]; then
      rm -rf "$tmp"
      err "$url: key ${got:-unreadable}, expected $want — not installed"
      return 1
   fi
   sudo install -d -m 755 "$(dirname "$dest")"
   sudo install -m 644 "$tmp/key" "$dest"
   rm -rf "$tmp"
}

# ── SSH & UFW ──────────────────────────────────────────────
# Include the port of the active session (also covers SSH socket activation).
# sshd -t/-T need /run/sshd, which only exists while ssh.service runs — with
# socket activation (Ubuntu 24.04) that is not the case until the first login.
sshd_prepare() { sudo install -d -m 755 /run/sshd; }

ssh_ports() {
   local config session_port
   sshd_prepare
   config=$(sudo /usr/sbin/sshd -T) || return 1
   session_port=$(printf '%s\n' "${SSH_CONNECTION:-}" | awk '{print $4}')
   # "port N" lines plus ports from "listenaddress host:port" ([::]:22, 0.0.0.0:2222)
   {
      printf '%s\n' "$config" | awk '$1 == "port" {print $2} $1 == "listenaddress" {n = split($2, a, ":"); print a[n]}'
      printf '%s\n' "$session_port"
   } |
      awk '/^[0-9]+$/ && $1 > 0 && $1 < 65536 && !seen[$1]++ {print $1}'
}

ssh_tailscale_only() { [ -f "$SSH_TAILSCALE_ONLY_MARKER" ]; }

ufw_active() {
   command -v ufw >/dev/null 2>&1 && sudo ufw status | grep -q '^Status: active'
}

# Open SSH ports: rate-limited from anywhere, or only on tailscale0 once
# SSH was restricted to Tailscale (scripts/services/tailscale.sh).
ufw_allow_ssh() {
   local port
   for port in "$@"; do
      if ssh_tailscale_only; then
         sudo ufw allow in on tailscale0 to any port "$port" proto tcp >/dev/null
      else
         sudo ufw limit "$port/tcp" >/dev/null
      fi
   done
}

# Numbers (descending) of UFW rules that open an SSH port to everyone: any
# form (22, 22/tcp, OpenSSH, v6) not bound to an interface. With "allow-only",
# LIMIT rules are kept (they are ours); otherwise every public rule is listed.
ufw_public_ssh_rules() {
   local mode=$1 ports
   shift
   ports=$(printf '%s|' "$@")
   sudo ufw status numbered | awk -v ports="${ports%|}" -v mode="$mode" '
      /^\[ *[0-9]+\]/ {
         num = $0; sub(/^\[ */, "", num); sub(/\].*/, "", num)
         rule = $0; sub(/^\[ *[0-9]+\] */, "", rule)
         to = rule; sub(/  .*/, "", to)
         if (to ~ / on /) next
         sub(/ \(v6\)$/, "", to)
         if (to != "OpenSSH" && to !~ ("^(" ports ")(/tcp)?$")) next
         if (mode == "allow-only" && rule ~ /LIMIT/) next
         print num
      }' | sort -rn
}

ufw_ssh_allowed() {
   local port=$1 status
   status=$(sudo ufw status)
   if ssh_tailscale_only; then
      grep -qE "^${port}/tcp on tailscale0[[:space:]]+(ALLOW|LIMIT)" <<<"$status"
   else
      grep -qE "^${port}/tcp[[:space:]]+(ALLOW|LIMIT)" <<<"$status"
   fi
}

# ── OS Detection ───────────────────────────────────────────
# Sets OS_ID, OS_VERSION, OS_CODENAME
detect_os() {
   if [ -f /etc/os-release ]; then
      . /etc/os-release
      OS_ID="$ID"
      OS_VERSION="${VERSION_ID:-unknown}"
      OS_CODENAME="${VERSION_CODENAME:-unknown}"
   else
      err "Cannot detect OS — /etc/os-release not found"
      exit 1
   fi
}

require_supported_os() {
   detect_os
   case "$OS_ID" in
      ubuntu | debian) ;;
      *)
         err "Unsupported OS: $OS_ID (only Ubuntu/Debian supported)"
         exit 1
         ;;
   esac
}
