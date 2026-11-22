#!/bin/bash
# Publish the Telegram bot and pin it for servers:  task release VERSION=v1.2.3
#
#   1. tags HEAD (signed when tag.gpgSign is on) and pushes the tag — the
#      release workflow tests and builds server-alerts for amd64 and arm64;
#   2. waits for it, downloads the binaries and checks their build
#      provenance (gh attestation verify: built by this repository's workflow
#      from this tag) and SHA256SUMS;
#   3. writes their SHA-256 to alerts/RELEASE, commits and pushes it.
#
# Servers install only a binary whose hash is in alerts/RELEASE.
# Runs on macOS (bash 3.2) and Linux; needs gh (GitHub CLI), logged in.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

die() {
   echo "release: $1" >&2
   exit 1
}

version=${1:-}
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "usage: task release VERSION=v1.2.3"
command -v gh >/dev/null || die "gh (GitHub CLI) is needed: brew install gh && gh auth login"
[ -z "$(git status --porcelain)" ] || die "commit or stash your changes first"
git fetch --quiet origin
[ "$(git rev-parse HEAD)" = "$(git rev-parse '@{upstream}')" ] ||
   die "push $(git symbolic-ref --short HEAD) first: the tag must point to a published commit"
if git rev-parse -q --verify "refs/tags/$version" >/dev/null; then
   die "tag $version already exists"
fi
repo=$(gh repo view --json nameWithOwner -q .nameWithOwner)
commit=$(git rev-parse HEAD)

echo "▶ Tag $version → $commit"
git tag -m "server-alerts $version" "$version"
git push --quiet origin "refs/tags/$version"

echo "▶ Waiting for the release workflow"
run=""
for _ in $(seq 60); do
   run=$(gh run list --repo "$repo" --workflow release.yml --commit "$commit" \
      --json databaseId -q '.[0].databaseId' 2>/dev/null || true)
   [ -n "$run" ] && break
   sleep 5
done
[ -n "$run" ] || die "no release workflow run for $commit — see the Actions tab"
gh run watch "$run" --repo "$repo" --exit-status >/dev/null || die "the release workflow failed: gh run view $run --log-failed"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
gh release download "$version" --repo "$repo" --dir "$tmp"
(
   cd "$tmp"
   if command -v sha256sum >/dev/null; then
      sha256sum -c --quiet SHA256SUMS
   else
      shasum -a 256 -c --quiet SHA256SUMS
   fi
) || die "the downloaded binaries don't match SHA256SUMS"
for file in "$tmp"/server-alerts-linux-*; do
   gh attestation verify "$file" --repo "$repo" >/dev/null ||
      die "$(basename "$file"): no valid build provenance from $repo"
   echo "   ✓ $(basename "$file"): built by $repo's release workflow"
done

{
   grep '^#' alerts/RELEASE
   echo "version $version"
   awk '{print "sha256", $2, $1}' "$tmp/SHA256SUMS"
} >"$tmp/RELEASE"
mv "$tmp/RELEASE" alerts/RELEASE
git add alerts/RELEASE
git commit --quiet -m "release: server-alerts $version"
git push --quiet
echo "✓ alerts/RELEASE pins $version — servers get it with: dfs update"
