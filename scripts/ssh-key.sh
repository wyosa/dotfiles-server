#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/lib/common.sh"

# SSH keys for GitHub, GitLab, Gitea/Forgejo, Tangled, deploy keys or any
# server — one key per purpose.
#   bash scripts/ssh-key.sh                 asks what the key is for
#   bash scripts/ssh-key.sh github          key for GitHub
#   bash scripts/ssh-key.sh gitea --host git.example.com --port 2222
#   bash scripts/ssh-key.sh deploy-shop --host github.com   a second GitHub key
#   bash scripts/ssh-key.sh backup --host 203.0.113.7       key for a server
#   bash scripts/ssh-key.sh --list          keys made by this script
# Running it again for an existing name shows and copies the same key.

SSH_DIR="$HOME/.ssh"
SSH_CONFIG="$SSH_DIR/config"
MARK="dotfiles-server ssh-key"

usage() {
   cat <<EOF
Usage: $(basename "$0") [NAME] [--host HOST] [--port PORT] [--user USER] [--no-passphrase] [--list]

  NAME              what the key is for: github, gitlab, gitea, forgejo,
                    tangled, bitbucket, codeberg, or any name (deploy-shop, …)
  --host HOST       server it is for (github.com for github*, your Gitea or
                    Tangled knot, …)
  --port PORT       SSH port on HOST (self-hosted Gitea and knots: often 2222)
  --user USER       login user on HOST (git for code hosting)
  --no-passphrase   no passphrase prompt (keys for automation)
  --list            list keys made by this script
EOF
}

# Code hosting: the kind comes from the name (gitea-work, my-gitea → gitea) or the host.
# Codeberg runs Forgejo, a Gitea fork — same pages and greeting. Tangled
# (AT Protocol) serves git from "knots": tangled.org or your own knot.
service_kind() {
   case "$1" in
      *github*) echo github ;;
      *gitlab*) echo gitlab ;;
      *bitbucket*) echo bitbucket ;;
      *gitea* | *forgejo* | *codeberg*) echo gitea ;;
      *tangled*) echo tangled ;;
      *)
         case "$2" in
            github.com) echo github ;;
            gitlab.com) echo gitlab ;;
            bitbucket.org) echo bitbucket ;;
            gitea.com | codeberg.org) echo gitea ;;
            tangled.org | tangled.sh) echo tangled ;;
         esac
         ;;
   esac
}

default_host() {
   case "$1" in
      *github*) echo github.com ;;
      *gitlab*) echo gitlab.com ;;
      *bitbucket*) echo bitbucket.org ;;
      *codeberg*) echo codeberg.org ;;
      *gitea*) echo gitea.com ;;
      *tangled*) echo tangled.org ;;
   esac
}

# GitLab, Gitea/Forgejo and Tangled knots are often self-hosted: ask for the server.
self_hostable() {
   case "$1" in gitlab | gitea | tangled) return 0 ;; esac
   return 1
}

# The hosted services themselves — never "self-hosted", always port 22.
public_host() {
   case "$1" in
      github.com | gitlab.com | bitbucket.org | gitea.com | codeberg.org | tangled.org) return 0 ;;
   esac
   return 1
}

# Default SSH port of a self-hosted server (a knot listens on 2222).
self_hosted_port() { case "$1" in tangled) echo 2222 ;; *) echo 22 ;; esac }

service_page() {
   case "$1" in
      github) echo "https://github.com/settings/ssh/new" ;;
      gitlab) echo "https://$2/-/user_settings/ssh_keys" ;;
      bitbucket) echo "https://bitbucket.org/account/settings/ssh-keys/" ;;
      gitea) echo "https://$2/user/settings/keys" ;;
      # Keys live in your AT Protocol account, also for self-hosted knots.
      tangled) echo "https://tangled.org/settings/keys/new" ;;
   esac
}

service_label() {
   case "$1" in
      github) echo GitHub ;;
      gitlab) echo GitLab ;;
      bitbucket) echo Bitbucket ;;
      gitea) echo "Gitea / Forgejo" ;;
      tangled) echo "Tangled knot" ;;
   esac
}

# What "ssh -T git@host" answers once the key is accepted.
service_greeting() {
   case "$1" in
      github | gitea) echo "successfully authenticated" ;;
      gitlab) echo "Welcome to GitLab" ;;
      bitbucket) echo "authenticated via ssh key" ;;
      # "Hi <you>! You're authenticated to <knot> knot."
      tangled) echo "authenticated to" ;;
   esac
}

list_keys() {
   local key name alias found=0
   for key in "$SSH_DIR"/id_ed25519_*.pub; do
      [ -f "$key" ] || continue
      found=1
      name=${key##*/id_ed25519_}
      name=${name%.pub}
      alias=$(awk -v m="# >>> $MARK: $name" '$0 == m {getline; print $2; exit}' "$SSH_CONFIG" 2>/dev/null)
      printf '  %-20s %s\n' "$name" "${alias:+ssh/git host: $alias}"
   done
   [ "$found" = 1 ] || echo "  no keys yet — bash scripts/ssh-key.sh github"
}

# Copy text to the clipboard of the machine in front of you: local tools on a
# desktop, otherwise the OSC 52 escape sequence — the terminal (iTerm2, kitty,
# WezTerm, Alacritty, Windows Terminal; tmux passes it on) puts it into the
# local clipboard even over SSH. Prints how it was copied.
copy_to_clipboard() {
   local text=$1
   if [ -z "${SSH_CONNECTION:-}" ]; then
      if command -v pbcopy >/dev/null 2>&1; then
         printf '%s' "$text" | pbcopy && {
            echo "pbcopy"
            return 0
         }
      elif [ -n "${WAYLAND_DISPLAY:-}" ] && command -v wl-copy >/dev/null 2>&1; then
         printf '%s' "$text" | wl-copy && {
            echo "wl-copy"
            return 0
         }
      elif [ -n "${DISPLAY:-}" ] && command -v xclip >/dev/null 2>&1; then
         printf '%s' "$text" | xclip -selection clipboard && {
            echo "xclip"
            return 0
         }
      fi
   fi
   # Called inside $(...), so stdout is never the terminal: write to /dev/tty,
   # which only opens when there is a terminal in front of us.
   if [ "$NONINTERACTIVE" != 1 ] &&
      { printf '\033]52;c;%s\a' "$(printf '%s' "$text" | base64 | tr -d '\n')" >/dev/tty; } 2>/dev/null; then
      echo "osc52"
      return 0
   fi
   return 1
}

# GitHub publishes its host keys over HTTPS — pin them instead of trusting
# whatever answers on the first connection.
pin_github_host_keys() {
   local keys key added=0
   keys=$(curl -fsSL --max-time 15 https://api.github.com/meta 2>/dev/null |
      jq -r '.ssh_keys[]?' 2>/dev/null) || true
   if [ -z "$keys" ]; then
      warn "Could not fetch GitHub's host keys — ssh will ask to confirm the fingerprint once"
      return 0
   fi
   touch "$SSH_DIR/known_hosts"
   chmod 600 "$SSH_DIR/known_hosts"
   while IFS= read -r key; do
      if ! grep -qF "github.com $key" "$SSH_DIR/known_hosts"; then
         echo "github.com $key" >>"$SSH_DIR/known_hosts"
         added=1
      fi
   done <<<"$keys"
   if [ "$added" = 1 ]; then
      echo "   ✅ GitHub host keys pinned (from api.github.com/meta)"
   fi
}

# Is HOST already a Host pattern outside this NAME's block?
host_claimed() {
   awk -v h="$1" -v start="# >>> $MARK: $2" -v end="# <<< $MARK: $2" '
      $0 == start {skip = 1; next}
      $0 == end {skip = 0; next}
      !skip && tolower($1) == "host" {for (i = 2; i <= NF; i++) if ($i == h) found = 1}
      END {exit !found}' "$SSH_CONFIG" 2>/dev/null
}

# Our block in ~/.ssh/config, replaced on every run for this NAME. The first
# key for a host also answers to the real host name, so clone URLs copied from
# the website (git@git.example.com:owner/repo.git) use it; later keys for the
# same host (a second GitHub account, deploy keys) get only their alias.
write_ssh_config() {
   local name=$1 alias=$2 host=$3 user=$4 port=$5 tmp patterns
   touch "$SSH_CONFIG"
   chmod 600 "$SSH_CONFIG"
   patterns=$alias
   HOST_CLAIMED=0
   if [ "$alias" != "$host" ] && ! host_claimed "$host" "$name"; then
      patterns="$alias $host"
      HOST_CLAIMED=1
   fi
   tmp=$(mktemp)
   awk -v start="# >>> $MARK: $name" -v end="# <<< $MARK: $name" '
      $0 == start {skip = 1; next}
      $0 == end {skip = 0; next}
      !skip' "$SSH_CONFIG" >"$tmp"
   {
      cat "$tmp"
      [ -s "$tmp" ] && echo ""
      echo "# >>> $MARK: $name"
      echo "Host $patterns"
      echo "    HostName $host"
      if [ "$port" != 22 ]; then
         echo "    Port $port"
      fi
      echo "    User $user"
      echo "    IdentityFile ~/.ssh/id_ed25519_$name"
      echo "    IdentitiesOnly yes"
      echo "# <<< $MARK: $name"
   } >"$SSH_CONFIG"
   rm -f "$tmp"
   # OpenSSH takes the first matching Host — an older entry would win.
   if awk -v a="$alias" -v start="# >>> $MARK: $name" '
         $0 == start {exit}
         tolower($1) == "host" {for (i = 2; i <= NF; i++) if ($i == a) found = 1}
         END {exit !found}' "$SSH_CONFIG"; then
      warn "$SSH_CONFIG already has \"Host $alias\" above this block — that one wins"
   fi
}

show_key() {
   local pub=$1 host=$2 page=$3 how key
   key=$(cat "$pub")
   section "🔑 Public key — ${pub/#$HOME/\~}"
   echo "$key"
   echo ""
   if how=$(copy_to_clipboard "$key"); then
      case "$how" in
         osc52) ok "Sent to your clipboard via the terminal (OSC 52). Empty? Select the line above." ;;
         *) ok "Copied to the clipboard" ;;
      esac
   else
      info "Select the line above to copy it"
   fi
   if [ -n "$page" ]; then
      echo -e "   ➜ Paste it here: ${BOLD}$page${NC}"
      echo "   ➜ Title: $(hostname -s)"
   fi
}

# After the key is added on the website: does the service accept it?
test_service() {
   local alias=$1 host=$2 kind=$3 greeting out
   greeting=$(service_greeting "$kind")
   [ -n "$greeting" ] || return 0
   [ "$NONINTERACTIVE" = 1 ] && return 0
   echo ""
   read -rp "Press Enter once the key is added (Ctrl+C to finish later)… " _ || return 0
   # accept-new: the first connection records the host key, like typing "yes".
   out=$(ssh -T -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=accept-new \
      -o LogLevel=ERROR "git@$alias" 2>&1 || true)
   if grep -q "$greeting" <<<"$out"; then
      ok "$host accepts the key: $(grep -m 1 "$greeting" <<<"$out")"
   else
      warn "$host did not accept the key yet:"
      echo "   $out"
      if [ "$kind" = tangled ]; then
         info "Knots refresh keys from your account up to once an hour."
      fi
      info "Check it later with: ssh -T git@$alias"
   fi
}

main() {
   local name="" host="" port="" user="" no_pass=0 key alias page kind default
   while [ $# -gt 0 ]; do
      case "$1" in
         --host)
            host=${2:?--host needs a value}
            shift
            ;;
         --port)
            port=${2:?--port needs a value}
            shift
            ;;
         --user)
            user=${2:?--user needs a value}
            shift
            ;;
         --no-passphrase) no_pass=1 ;;
         --list)
            list_keys
            exit 0
            ;;
         -y | --yes) NONINTERACTIVE=1 ;;
         -h | --help)
            usage
            exit 0
            ;;
         -*)
            err "Unknown option: $1"
            usage
            exit 2
            ;;
         *) name=$1 ;;
      esac
      shift
   done

   install -d -m 700 "$SSH_DIR"

   if [ -z "$name" ]; then
      if [ "$NONINTERACTIVE" = 1 ]; then
         err "Name the key: bash scripts/ssh-key.sh github"
         exit 2
      fi
      read -rp "What is the key for? (github, gitlab, gitea, tangled, deploy-shop, backup…) [github]: " name || name=""
      name=${name:-github}
   fi
   if [[ ! "$name" =~ ^[A-Za-z0-9._-]+$ ]]; then
      err "Invalid name: $name (letters, digits, . _ -)"
      exit 2
   fi
   key="$SSH_DIR/id_ed25519_$name"

   default=$(default_host "$name")
   kind=$(service_kind "$name" "")
   if [ -z "$host" ]; then
      if [ "$NONINTERACTIVE" = 1 ]; then
         host=$default
      elif self_hostable "$kind"; then
         read -rp "$(service_label "$kind") server${default:+ [$default]}: " host || host=""
         host=${host:-$default}
      elif [ -n "$default" ]; then
         host=$default
      else
         read -rp "Server it is for (domain or IP; Enter to skip ~/.ssh/config): " host || host=""
      fi
   fi
   if [ -n "$kind" ] && [ -z "$host" ]; then
      err "Which $(service_label "$kind") server? Pass --host git.example.com"
      exit 2
   fi
   host=${host#*://}
   host=${host%%/*}
   [ "$host" = tangled.sh ] && host=tangled.org # moved to tangled.org
   kind=$(service_kind "$name" "$host")

   # Self-hosted Gitea/GitLab often listen on another port (2222 in Docker).
   if [ -z "$port" ] && [ -n "$host" ] && self_hostable "$kind" && ! public_host "$host" &&
      [ "$NONINTERACTIVE" != 1 ]; then
      read -rp "SSH port on $host [$(self_hosted_port "$kind")]: " port || port=""
      port=${port:-$(self_hosted_port "$kind")}
   fi
   if [ -z "$port" ] && [ -n "$host" ] && self_hostable "$kind" && ! public_host "$host"; then
      port=$(self_hosted_port "$kind")
   fi
   port=${port:-22}
   if [[ ! "$port" =~ ^[0-9]+$ ]] || [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
      err "Invalid port: $port"
      exit 2
   fi

   if [ -f "$key" ]; then
      info "Key '$name' already exists — showing it again"
   else
      local comment passphrase_opt=()
      comment="$(id -un)@$(hostname -s) $name $(date +%F)"
      if [ "$no_pass" = 1 ] || [ "$NONINTERACTIVE" = 1 ]; then
         passphrase_opt=(-N "")
      else
         ask_yn KEY_PASSPHRASE "Protect the key with a passphrase? (asked on every use)" n
         [ "$KEY_PASSPHRASE" = 1 ] || passphrase_opt=(-N "")
      fi
      ssh-keygen -q -t ed25519 -a 100 -C "$comment" -f "$key" "${passphrase_opt[@]}"
      ok "Created ${key/#$HOME/\~}"
   fi

   page=""
   if [ -n "$host" ]; then
      # github → "Host github.com" (plain git@github.com URLs use it);
      # deploy-shop → "Host deploy-shop" (git@deploy-shop:owner/repo.git).
      if [ "$name" = "${host%%.*}" ]; then alias=$host; else alias=$name; fi
      if [ -z "$user" ]; then
         if [ -n "$kind" ]; then
            user=git
         elif [ "$NONINTERACTIVE" = 1 ]; then
            user=$(id -un)
         else
            read -rp "Login user on $host [$(id -un)]: " user || user=""
            user=${user:-$(id -un)}
         fi
      fi
      write_ssh_config "$name" "$alias" "$host" "$user" "$port"
      echo "   ✅ ~/.ssh/config: Host $alias → $user@$host$([ "$port" != 22 ] && echo ":$port")"
      [ "$host" = github.com ] && pin_github_host_keys
      page=$(service_page "$kind" "$host")
   fi

   show_key "$key.pub" "$host" "$page"
   case "$kind" in
      github | gitlab | gitea)
         # A key on a server is as safe as the server: if it is taken over,
         # an account key opens every repository you can push to.
         warn "On a server prefer a deploy key: one repository, read-only —"
         echo "   repository → Settings → Deploy keys (\"Allow write access\" off)."
         ;;
   esac

   if [ -n "$page" ]; then
      test_service "$alias" "$host" "$kind"
      if [ "$alias" != "$host" ]; then
         echo ""
         if [ "$HOST_CLAIMED" = 1 ]; then
            info "Clone URLs from the website work as they are; short form: git@$alias:owner/repo.git"
         else
            info "$host already uses another key — use the alias in URLs: git clone git@$alias:owner/repo.git"
         fi
      fi
   elif [ -n "$host" ]; then
      echo ""
      info "Install it on $host (asks for the password once): ssh-copy-id -i ${key/#$HOME/\~}.pub $user@$host"
      info "Then connect with: ssh $alias"
   fi
}

main "$@"
