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
sums=$(gh release download "$VERSION" --repo "$REPO" -p checksums.txt -O -)
sha()  { awk -v f="kt_$1.tar.gz" '$2 == f {print $1}' <<<"$sums"; }
id()   { gh api "repos/$REPO/releases/tags/$VERSION" --jq ".assets[] | select(.name == \"kt_$1.tar.gz\") | .id"; }

tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
gh repo clone "$TAP" "$tmp/tap" -- -q
mkdir -p "$tmp/tap/Formula"

block() { # os arch  -> url + sha256 for that platform
  local k="$1_$2"
  printf '      url "https://api.github.com/repos/%s/releases/assets/%s", headers: HEADERS\n' "$REPO" "$(id "$k")"
  printf '      sha256 "%s"\n' "$(sha "$k")"
}

{
cat <<RUBY
class Kt < Formula
  desc "Kubernetes TUI: restart, logs, linked-service logs, secrets, port-forward"
  homepage "https://github.com/$REPO"
  version "${VERSION#v}"

  # The release lives in a private repo, so assets are fetched through the API
  # with your GitHub token (HOMEBREW_GITHUB_API_TOKEN, or your \`gh auth login\`).
  HEADERS = [
    "Accept: application/octet-stream",
    "Authorization: Bearer #{GitHub::API.credentials}",
  ].freeze

  on_macos do
    on_arm do
$(block darwin arm64)
    end
    on_intel do
$(block darwin amd64)
    end
  end

  on_linux do
    on_arm do
$(block linux arm64)
    end
    on_intel do
$(block linux amd64)
    end
  end

  def install
    bin.install "kt"
  end

  def caveats
    <<~EOS
      kt shells out to kubectl, which must be on your PATH.
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/kt --version")
  end
end
RUBY
} > "$tmp/tap/Formula/kt.rb"

cd "$tmp/tap"
git checkout -q -B main   # also handles a brand-new, empty tap
git add Formula/kt.rb
if git diff --cached --quiet; then echo "formula already up to date"; else
  git commit -q -m "kt $VERSION"
  "${GIT[@]}" push -q origin main
fi
echo "==> done: brew upgrade ayadagain/tap/kt"
