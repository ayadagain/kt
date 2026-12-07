#!/usr/bin/env bash
# Write Formula/kt.rb in the Homebrew tap for an already-published release.
#
#   ./tap.sh v0.2.0
#
# Used by release.sh (your gh login) and by CI (GH_TOKEN reads the release,
# TAP_TOKEN writes the tap; TAP_TOKEN falls back to GH_TOKEN).
set -euo pipefail

REPO=ayadagain/kt
TAP=ayadagain/homebrew-tap
VERSION="${1:-}"
die() { echo "tap: $*" >&2; exit 1; }
[[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "usage: ./tap.sh vX.Y.Z"

# git over https would otherwise use the macOS keychain's (possibly stale) token
GIT=(git -c credential.helper= -c "credential.helper=!gh auth git-credential")
tap_gh() { if [ -n "${TAP_TOKEN:-}" ]; then GH_TOKEN="$TAP_TOKEN" "$@"; else "$@"; fi; }

echo "==> updating the Homebrew tap"
sums=$(gh release download "$VERSION" --repo "$REPO" -p checksums.txt -O -)
sha()  { awk -v f="kt_$1.tar.gz" '$2 == f {print $1}' <<<"$sums"; }
id()   { gh api "repos/$REPO/releases/tags/$VERSION" --jq ".assets[] | select(.name == \"kt_$1.tar.gz\") | .id"; }

tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
tap_gh gh repo clone "$TAP" "$tmp/tap" -- -q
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
  git -c user.name="kt release" -c user.email="noreply@github.com" commit -q -m "kt $VERSION"
  tap_gh "${GIT[@]}" push -q origin main
fi
echo "==> done: brew upgrade ayadagain/tap/kt"
