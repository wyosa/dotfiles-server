#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/lib/common.sh"

DOTFILES=(.bashrc .bash_aliases .gitconfig .tmux.conf .inputrc .vimrc)
GITCONFIG_LOCAL="$HOME/.gitconfig.local"
BASHRC_LOCAL="$HOME/.bashrc.local"
BIN_DIR="$HOME/.local/bin"

# ble.sh (suggestions as you type): a pinned nightly build, checked by hash.
BLESH_VERSION=nightly-20260908+d81fd54
BLESH_SHA256=7a2445f138e7f099dd5dee749391a8b045646d1b8a605975885be5b34b6b5f7e
BLESH_DIR="$HOME/.local/share/blesh"
BLESH_STAMP="$BLESH_DIR/.dotfiles-server-version"

# Identity and version-specific settings live in ~/.gitconfig.local
# (included by the repo's .gitconfig), not in the repo.
local_git() { git config --file "$GITCONFIG_LOCAL" "$@"; }

# Keep user.name/email from a ~/.gitconfig that is about to be replaced.
migrate_git_identity() {
   local old=$1 key value
   command -v git >/dev/null || return 0
   for key in user.name user.email; do
      value=$(git config --file "$old" "$key" 2>/dev/null || true)
      if [ -n "$value" ] && ! local_git "$key" >/dev/null 2>&1; then
         local_git "$key" "$value"
         info "Moved $key from the old ~/.gitconfig to ~/.gitconfig.local"
      fi
   done
}

link_dotfiles() {
   local dotfile src dst backup
   echo -e "${BOLD}📁 Linking dotfiles...${NC}"
   for dotfile in "${DOTFILES[@]}"; do
      src="$DFS_ROOT/$dotfile"
      dst="$HOME/$dotfile"

      if [ ! -f "$src" ]; then
         warn "$dotfile not found in repo, skipping"
         continue
      fi

      if [ -L "$dst" ] && [ "$(readlink "$dst")" = "$src" ]; then
         ok "$dotfile already linked"
      elif [ -f "$dst" ] || [ -L "$dst" ]; then
         if [ "$dotfile" = .gitconfig ] && [ ! -L "$dst" ]; then
            migrate_git_identity "$dst"
         fi
         backup="${dst}.backup.$(date +%Y%m%d%H%M%S)"
         mv "$dst" "$backup"
         ln -s "$src" "$dst"
         ok "$dotfile linked (old → $backup)"
      else
         ln -s "$src" "$dst"
         ok "$dotfile linked"
      fi
   done
}

setup_git_local() {
   local version
   if ! command -v git >/dev/null; then
      warn "git is not installed — skipping ~/.gitconfig.local"
      return 0
   fi

   echo ""
   echo -e "${BOLD}🔧 Git (~/.gitconfig.local)${NC}"
   # GIT_NAME/GIT_EMAIL from env/server.env always win; otherwise ask once.
   if [ -n "${GIT_NAME:-}" ] || ! local_git user.name >/dev/null 2>&1; then
      ask GIT_NAME "   Git user.name for this server (Enter to skip)"
      if [ -n "$GIT_NAME" ]; then
         local_git user.name "$GIT_NAME"
      fi
   fi
   if [ -n "${GIT_EMAIL:-}" ] || ! local_git user.email >/dev/null 2>&1; then
      ask GIT_EMAIL "   Git user.email for this server (Enter to skip)"
      if [ -n "$GIT_EMAIL" ]; then
         local_git user.email "$GIT_EMAIL"
      fi
   fi

   # zdiff3 needs git >= 2.35; older git dies on any merge/checkout with it.
   version=$(git --version | awk '{print $3}')
   if dpkg --compare-versions "$version" ge 2.35 && ! local_git merge.conflictstyle >/dev/null 2>&1; then
      local_git merge.conflictstyle zdiff3
      echo "   merge.conflictstyle = zdiff3 (git $version)"
   fi
}

# ble.sh shows the rest of a command from history or completion in a dim
# color as you type (like fish); → accepts it. Removed with BLESH=0.
install_blesh() {
   local tmp
   echo ""
   echo -e "${BOLD}✨ ble.sh (suggestions as you type)${NC}"
   ask_yn BLESH "   Install ble.sh?" y
   if [ "$BLESH" != 1 ]; then
      if [ -f "$BLESH_STAMP" ]; then
         rm -rf "$BLESH_DIR"
         ok "ble.sh removed"
      else
         echo "   ⏭️  Skipped"
      fi
      return 0
   fi
   if [ "$(cat "$BLESH_STAMP" 2>/dev/null)" = "$BLESH_VERSION" ]; then
      ok "ble.sh $BLESH_VERSION already installed"
      return 0
   fi
   # ble.sh refuses to load without ps; with mawk it is slow and glitchy
   apt_install curl ca-certificates xz-utils gawk procps
   tmp=$(mktemp -d)
   if ! curl -fsSL --retry 3 -o "$tmp/ble.tar.xz" \
      "https://github.com/akinomyoga/ble.sh/releases/download/nightly/ble-$BLESH_VERSION.tar.xz"; then
      rm -rf "$tmp"
      warn "ble.sh download failed — the shell works without it; re-run this step later"
      return 0
   fi
   if ! echo "$BLESH_SHA256  $tmp/ble.tar.xz" | sha256sum -c --quiet >/dev/null 2>&1; then
      rm -rf "$tmp"
      err "ble.sh archive checksum mismatch — not installed"
      return 1
   fi
   tar -xJf "$tmp/ble.tar.xz" -C "$tmp"
   # Install next to the archive and move it into place only when it
   # worked: .bashrc loads whatever is in $BLESH_DIR.
   if ! bash "$tmp/ble-$BLESH_VERSION/ble.sh" --install "$tmp/share" >"$tmp/install.log" 2>&1 ||
      [ ! -f "$tmp/share/blesh/ble.sh" ]; then
      tail -n 5 "$tmp/install.log" >&2
      rm -rf "$tmp"
      warn "ble.sh install failed — the shell works without it"
      return 0
   fi
   rm -rf "$BLESH_DIR"
   mkdir -p "$(dirname "$BLESH_DIR")"
   mv "$tmp/share/blesh" "$BLESH_DIR"
   echo "$BLESH_VERSION" >"$BLESH_STAMP"
   rm -rf "$tmp"
   ok "ble.sh $BLESH_VERSION installed (→ accepts a suggestion, Alt-F one word)"
}

# dfs: update the repo and re-apply changed steps (scripts/bin/dfs).
link_bin() {
   [ -f "$DFS_ROOT/scripts/bin/dfs" ] || return 0
   mkdir -p "$BIN_DIR"
   ln -sfn "$DFS_ROOT/scripts/bin/dfs" "$BIN_DIR/dfs"
   ok "dfs → $BIN_DIR/dfs"
}

# tmux on SSH login: a managed line in ~/.bashrc.local.
setup_tmux_auto() {
   local current=n
   echo ""
   grep -q '^DFS_TMUX_AUTO=1' "$BASHRC_LOCAL" 2>/dev/null && current=y
   ask_yn TMUX_AUTO "   Open tmux on every SSH login (detach = log out)?" "$current"
   if [ "$TMUX_AUTO" = 1 ] && [ "$current" = n ]; then
      echo 'DFS_TMUX_AUTO=1  # tmux on SSH login (scripts/dotfiles.sh)' >>"$BASHRC_LOCAL"
   elif [ "$TMUX_AUTO" != 1 ] && [ "$current" = y ]; then
      sed -i '/^DFS_TMUX_AUTO=/d' "$BASHRC_LOCAL"
   fi
   if [ "$TMUX_AUTO" = 1 ]; then
      echo "   🪟 tmux session \"main\" opens on SSH login"
   fi
}

apply() {
   link_dotfiles
   link_bin
   setup_git_local
   install_blesh
   setup_tmux_auto
   echo ""
   info "Run 'source ~/.bashrc' or re-login to apply"
}

verify() {
   local dotfile style version
   section "🔍 Dotfiles"
   for dotfile in "${DOTFILES[@]}"; do
      if [ -L "$HOME/$dotfile" ] && [ "$(readlink "$HOME/$dotfile")" = "$DFS_ROOT/$dotfile" ]; then
         pass "$dotfile → repo"
      else
         fail "$dotfile is not linked to $DFS_ROOT/$dotfile"
      fi
   done

   if [ -f "$DFS_ROOT/scripts/bin/dfs" ]; then
      if [ "$(readlink "$BIN_DIR/dfs" 2>/dev/null)" = "$DFS_ROOT/scripts/bin/dfs" ]; then
         pass "dfs → $BIN_DIR/dfs"
      else
         fail "dfs is not linked to $BIN_DIR/dfs"
      fi
   fi
   if [ -f "$BLESH_STAMP" ]; then
      if [ "$(cat "$BLESH_STAMP")" = "$BLESH_VERSION" ] && [ -f "$BLESH_DIR/ble.sh" ]; then
         pass "ble.sh $BLESH_VERSION"
      else
         fail "ble.sh $(cat "$BLESH_STAMP") is installed, expected $BLESH_VERSION"
      fi
   else
      info "ble.sh is not installed (suggestions as you type)"
   fi
   if command -v git >/dev/null; then
      version=$(git --version | awk '{print $3}')
      style=$(git config --get merge.conflictstyle || true)
      if [ "$style" = zdiff3 ] && dpkg --compare-versions "$version" lt 2.35; then
         fail "merge.conflictstyle=zdiff3 is not supported by git $version"
      else
         pass "git $version understands merge.conflictstyle=${style:-default}"
      fi
      if git config --get user.name >/dev/null; then
         pass "git identity: $(git config --get user.name) <$(git config --get user.email || true)>"
      else
         info "git identity is not set (git config --file ~/.gitconfig.local user.name ...)"
      fi
   fi
   check_summary
}

run_main "$@"
