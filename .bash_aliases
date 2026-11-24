# ── Listing ────────────────────────────────────────────────
alias ls='ls --color=auto'
alias grep='grep --color=auto'
alias ll='ls -lah'
alias la='ls -A'
alias lf='ls -alF'
alias lt='ls -ltah'
alias ld='ls -d */'

# ── Navigation ─────────────────────────────────────────────
alias ..='cd ..'
alias ...='cd ../..'
alias ....='cd ../../..'

# ── System ─────────────────────────────────────────────────
alias reboot='sudo reboot' # molly-guard asks for the hostname first
alias update='sudo apt update && sudo apt upgrade -y'
alias cleanup='sudo apt autoremove -y && sudo apt autoclean'

# not install/search — `install` would shadow /usr/bin/install
apti() { sudo apt install "$@"; }
aptr() { sudo apt remove "$@"; }
apts() { apt search "$@"; }

# ── Docker ─────────────────────────────────────────────────
# Without the docker group (root without a password; DOCKER_GROUP=1 in
# scripts/services/docker.sh adds it) docker goes through sudo. The aliases
# below start with "docker", so they get sudo too.
if [ "$EUID" -ne 0 ] && command -v docker >/dev/null && [[ " $(id -nG) " != *" docker "* ]]; then
   alias docker='sudo docker'
fi
alias dc='docker compose'
alias dps='docker ps --format "table {{.ID}}\t{{.Names}}\t{{.Status}}\t{{.Ports}}"'
alias dimg='docker images'
alias dlog='docker logs -f --tail 100'

# ── systemd ────────────────────────────────────────────────
alias sctl='sudo systemctl'
alias jctl='sudo journalctl'

# ── Find / Search ──────────────────────────────────────────
fh() { find . -name "*$1*"; }

# Debian/Ubuntu install fd and bat as fdfind and batcat.
if ! command -v fd >/dev/null && command -v fdfind >/dev/null; then
   alias fd=fdfind
fi
if ! command -v bat >/dev/null && command -v batcat >/dev/null; then
   alias bat=batcat
fi

# ── Misc ───────────────────────────────────────────────────
alias df='df -h'
alias du='du -h'
alias free='free -h'
alias ports='sudo ss -tlnp'
alias myip='hostname -I'
alias myipext='curl -fsS https://ifconfig.me && echo'
alias aliases='echo "── Aliases ──" && alias'
alias path='echo -e ${PATH//:/\\n}'
mkcd() { mkdir -p "$1" && cd "$1" || return; }
