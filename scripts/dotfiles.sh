#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$SCRIPT_DIR/lib/common.sh"

DOTFILES=(.bashrc .bash_aliases .gitconfig .tmux.conf)
GITCONFIG_LOCAL="$HOME/.gitconfig.local"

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

apply() {
   link_dotfiles
   setup_git_local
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
