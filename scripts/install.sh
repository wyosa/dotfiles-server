#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

. "$SCRIPT_DIR/lib/common.sh"

# ── Steps ──────────────────────────────────────────────────
STEPS=(dotfiles packages system docker ssh firewall fail2ban upgrades alerts tailscale backup)
FULL_STEPS=(dotfiles packages system docker ssh firewall fail2ban upgrades)
SECURITY_STEPS=(ssh firewall fail2ban upgrades)

step_script() {
   case "$1" in
      dotfiles) echo dotfiles.sh ;;
      packages) echo packages.sh ;;
      system) echo system.sh ;;
      docker) echo services/docker.sh ;;
      ssh) echo services/sshd.sh ;;
      firewall) echo services/firewall.sh ;;
      fail2ban) echo services/fail2ban.sh ;;
      upgrades) echo services/unattended-upgrades.sh ;;
      alerts) echo services/alerts.sh ;;
      tailscale) echo services/tailscale.sh ;;
      backup) echo services/backup.sh ;;
      *) return 1 ;;
   esac
}

usage() {
   cat <<EOF
Usage: $(basename "$0") [options]

Without options an interactive menu is shown.

  --all             full install: ${FULL_STEPS[*]}
  --only STEPS      comma-separated steps (or "security"), e.g. --only docker,firewall
  --check           verify only, change nothing (all steps, or those from --only)
  -y, --yes         non-interactive: values from env/server.env, defaults otherwise
  --config FILE     settings file (default: server.env in the repo root)
  --list            list steps
  -h, --help        this help

Steps: ${STEPS[*]}
EOF
}

# Runs steps in order and keeps going after a failure; prints a summary.
# Usage: run_steps [--check] step...
run_steps() {
   local args=() results=() step script failed=0
   if [ "${1:-}" = --check ]; then
      args+=(--check)
      shift
   fi
   [ "$NONINTERACTIVE" = 1 ] && args+=(--yes)

   for step in "$@"; do
      script="$SCRIPT_DIR/$(step_script "$step")"
      echo ""
      echo -e "${BOLD}▶ $step${NC}"
      if bash "$script" "${args[@]}"; then
         results+=("✅ $step")
      else
         results+=("❌ $step")
         failed=1
      fi
   done

   if [ $# -gt 1 ]; then
      section "📋 Summary"
      printf '   %s\n' "${results[@]}"
   fi
   [ "${args[0]:-}" = --check ] || warn_secrets
   return "$failed"
}

# Once set up, the server keeps these root-only (/etc/server-alerts,
# /etc/restic) or never needs them again (a Tailscale auth key): a copy in
# server.env is just one more place to steal them from.
warn_secrets() {
   local file="${DFS_CONFIG:-$DFS_ROOT/server.env}" key found=()
   [ -f "$file" ] || return 0
   for key in TG_BOT_TOKEN RESTIC_PASSWORD AWS_SECRET_ACCESS_KEY B2_ACCOUNT_KEY TS_AUTHKEY; do
      if grep -qE "^[[:space:]]*(export[[:space:]]+)?$key=([^[:space:]#\"']|\"[^\"]|'[^'])" "$file"; then
         found+=("$key")
      fi
   done
   [ ${#found[@]} -gt 0 ] || return 0
   echo ""
   warn "$(basename "$file") still holds ${found[*]}."
   echo "   Once their steps are done, delete them from $file (and from hosts/<host>.env"
   echo "   if you deploy): re-runs keep the stored values."
}

# expand_steps "docker,security" — the steps of a --only list, one per line.
expand_steps() {
   local item items
   IFS=, read -ra items <<<"$1"
   for item in "${items[@]}"; do
      case "$item" in
         "") ;; # "a,,b" or a trailing comma
         all) printf '%s\n' "${FULL_STEPS[@]}" ;;
         security) printf '%s\n' "${SECURITY_STEPS[@]}" ;;
         *)
            if ! step_script "$item" >/dev/null; then
               err "Unknown step: $item (see --list)"
               return 1
            fi
            echo "$item"
            ;;
      esac
   done
}

# ── Menu ───────────────────────────────────────────────────
show_menu() {
   echo ""
   echo -e "${BOLD}🖥  dotfiles-server — setup for Ubuntu/Debian${NC}"
   echo -e "   OS: ${GREEN}$OS_ID $OS_VERSION ($OS_CODENAME)${NC}"
   echo ""
   echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
   echo "  1) 📁 Dotfiles"
   echo "  2) 📦 Base packages"
   echo "  3) ⚙️  System (timezone, hostname, swap, locale, NTP, sysctl, journald, MOTD)"
   echo "  4) 🐳 Docker"
   echo "  5) 🔑 SSH server"
   echo "  6) 🧱 Firewall (UFW)"
   echo "  7) 🚫 Fail2ban"
   echo "  8) 🔄 Unattended upgrades"
   echo "  9) 🛡️  Security bundle (5 + 6 + 7 + 8)"
   echo "  a) 🚀 Full install (1–8)"
   echo "  ─────────────────────────"
   echo "  n) 🔔 Telegram alerts"
   echo "  t) 🕸️  Tailscale VPN"
   echo "  b) 💾 Backups (restic)"
   echo "  k) 🔑 SSH key (GitHub, GitLab, Gitea, Tangled, servers)"
   echo "  c) 🔍 Check everything (no changes)"
   echo "  q) Quit"
   echo "━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━"
   echo ""
}

menu() {
   local choice
   while true; do
      show_menu
      read -rp "Select: " choice || exit 0
      case "$choice" in
         1) run_steps dotfiles || true ;;
         2) run_steps packages || true ;;
         3) run_steps system || true ;;
         4) run_steps docker || true ;;
         5) run_steps ssh || true ;;
         6) run_steps firewall || true ;;
         7) run_steps fail2ban || true ;;
         8) run_steps upgrades || true ;;
         9) run_steps "${SECURITY_STEPS[@]}" || true ;;
         a | A) run_steps "${FULL_STEPS[@]}" || true ;;
         n | N) run_steps alerts || true ;;
         t | T) run_steps tailscale || true ;;
         b | B) run_steps backup || true ;;
         k | K) bash "$SCRIPT_DIR/ssh-key.sh" || true ;;
         c | C) run_steps --check "${STEPS[@]}" || true ;;
         q | Q)
            echo "👋 Bye!"
            exit 0
            ;;
         *) warn "Invalid option" ;;
      esac
   done
}

# ── Main ───────────────────────────────────────────────────
mode=menu
only=""
while [ $# -gt 0 ]; do
   case "$1" in
      --all)
         [ "$mode" = check ] || mode=install
         only=all
         ;;
      --only)
         [ -n "${2:-}" ] || {
            err "--only needs a list of steps"
            exit 2
         }
         [ "$mode" = check ] || mode=install
         only=$2
         shift
         ;;
      --check) mode=check ;;
      -y | --yes) NONINTERACTIVE=1 ;;
      --config)
         [ -f "${2:-}" ] || {
            err "--config needs an existing file: ${2:-}"
            exit 2
         }
         DFS_CONFIG=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
         export DFS_CONFIG
         shift
         ;;
      --list)
         printf '%s\n' "${STEPS[@]}"
         exit 0
         ;;
      -h | --help)
         usage
         exit 0
         ;;
      *)
         err "Unknown option: $1"
         usage
         exit 2
         ;;
   esac
   shift
done

require_supported_os
load_config

if [ "$(id -u)" -ne 0 ]; then
   command -v sudo >/dev/null || {
      err "sudo is not installed — run as root or install sudo"
      exit 1
   }
   sudo -v
fi

# One apt-get update per run, shared by all step scripts.
DFS_RUN_DIR=$(mktemp -d)
trap 'rm -rf "$DFS_RUN_DIR"' EXIT
export DFS_APT_STAMP="$DFS_RUN_DIR/apt-updated"

case "$mode" in
   menu)
      if [ ! -t 0 ]; then
         err "No terminal for the menu — use --all, --only or --check (see --help)"
         exit 2
      fi
      menu
      ;;
   install | check)
      selected=("${STEPS[@]}") # --check alone: every step
      if [ -n "$only" ]; then
         list=$(expand_steps "$only") || exit 2
         [ -n "$list" ] || {
            err "--only: no steps given"
            exit 2
         }
         mapfile -t selected <<<"$list"
      fi
      if [ "$mode" = check ]; then
         run_steps --check "${selected[@]}"
      else
         run_steps "${selected[@]}"
      fi
      ;;
esac
