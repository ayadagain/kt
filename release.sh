#!/usr/bin/env bash
# Cut a release: tag main, wait for CI to build it, then update the Homebrew tap.
#
#   ./release.sh v0.2.0
#
# Before running: add a "## v0.2.0 - <date>" section to CHANGELOG.md, commit and push to main.
# Uses your `gh` login for everything, so no extra tokens are needed.
set -euo pipefail

REPO=ayadagain/kt
TAP=ayadagain/homebrew-tap
VERSION="${1:-}"
die() { echo "release: $*" >&2; exit 1; }

[[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "usage: ./release.sh vX.Y.Z"
cd "$(dirname "$0")"

# git over https would otherwise use the macOS keychain's (possibly stale) token
GIT=(git -c credential.helper= -c "credential.helper=!gh auth git-credential")

[ "$(git rev-parse --abbrev-ref HEAD)" = main ] || die "run this from the main branch"
[ -z "$(git status --porcelain)" ] || die "you have uncommitted changes"
"${GIT[@]}" fetch -q origin main
[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || die "main is not pushed (or is behind origin)"
grep -q "^## $VERSION " CHANGELOG.md || die "add a '## $VERSION - <date>' section to CHANGELOG.md first"
git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null && die "tag $VERSION already exists"

echo "==> tagging $VERSION"
git tag "$VERSION"
"${GIT[@]}" push -q origin "$VERSION"

echo "==> waiting for the build"
run=""
for _ in $(seq 1 30); do
  run=$(gh run list --repo "$REPO" --branch "$VERSION" --limit 1 --json databaseId -q '.[0].databaseId' 2>/dev/null || true)
  [ -n "$run" ] && break
  sleep 2
done
[ -n "$run" ] || die "the build did not start; check https://github.com/$REPO/actions"
gh run watch "$run" --repo "$REPO" --exit-status >/dev/null || die "the build failed: https://github.com/$REPO/actions/runs/$run"

echo "==> updating the Homebrew tap"
./tap.sh "$VERSION"   # CI does this too when the TAP_TOKEN secret is set (same result)
