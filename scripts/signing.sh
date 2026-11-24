#!/bin/bash
# Sign commits and tags of this repository with your SSH key, and trust that
# key on servers:  task signing [KEY=~/.ssh/id_ed25519.pub]
#
# Adds the key to .allowed_signers. Once a commit with that file is on the
# servers, `dfs update` there accepts only commits signed by a key in it —
# a stolen GitHub account alone can no longer push code that runs as root.
# Only this repository's git config changes (not ~/.gitconfig).
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

key=${1:-$HOME/.ssh/id_ed25519.pub}
key=${key/#\~/$HOME}
[ -f "$key" ] || {
   echo "signing: $key not found — pass the public key: task signing KEY=~/.ssh/other.pub" >&2
   exit 1
}
# .allowed_signers is committed: never a private key in it.
case $(awk '{print $1; exit}' "$key") in
   ssh-* | ecdsa-* | sk-*) ;;
   *)
      echo "signing: $key is not an SSH public key (the .pub file)" >&2
      exit 1
      ;;
esac
# The principal only names the key in .allowed_signers: the email if git
# has one, else the user name (no spaces allowed).
principal=$(git config user.email || true)
[ -n "$principal" ] || principal=$(git config user.name | tr -s ' ' '-' || true)
[ -n "$principal" ] || {
   echo "signing: set git user.name or user.email first" >&2
   exit 1
}

git config gpg.format ssh
git config user.signingkey "$key"
git config commit.gpgSign true
git config tag.gpgSign true
# git log --show-signature / verify-commit work locally too
git config gpg.ssh.allowedSignersFile "$ROOT/.allowed_signers"

line="$principal namespaces=\"git\" $(awk '{print $1, $2}' "$key")"
touch .allowed_signers
if grep -qxF "$line" .allowed_signers; then
   echo "✓ $key is already in .allowed_signers"
else
   echo "$line" >>.allowed_signers
   echo "✓ $key added to .allowed_signers"
fi
echo "Commit and push .allowed_signers (this commit is signed already)."
echo "GitHub shows commits as Verified once the key is added as a Signing key:"
echo "   https://github.com/settings/ssh/new"
