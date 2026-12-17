#!/usr/bin/env bash
set -euo pipefail

version="${1:-}"
version="${version#v}"
if [ -z "$version" ]; then
  echo "usage: scripts/release-latest.sh <version>" >&2
  exit 2
fi
cd "$(dirname "$0")/.."
repo=ai-ecoverse/slicc-cli
tag="v$version"
if [ -n "${SLICC_RELEASE_TOKEN:-}" ]; then
  export GH_TOKEN="$SLICC_RELEASE_TOKEN"
fi

fail() {
  echo "::error title=release-latest::$tag $*, so it stays a draft and the previous release stays latest" >&2
  exit 1
}

scratch="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/slicc-release-latest.XXXXXX")"
trap 'rm -rf "$scratch"' EXIT

id="$(gh release view "$tag" --repo "$repo" --json databaseId --jq .databaseId)" || fail "has no GitHub release"
gh api "repos/$repo/releases/$id" >"$scratch/release.json" || fail "can't be read"
gh release download "$tag" --repo "$repo" --dir "$scratch" --pattern SHA256SUMS --pattern SHA256SUMS.sigstore.json || fail "has no SHA256SUMS or SHA256SUMS.sigstore.json"
go run ./scripts/release-verify "$tag" "$scratch/release.json" "$scratch/SHA256SUMS" "$scratch/SHA256SUMS.sigstore.json" || fail "doesn't verify"

latest="$(gh api "repos/$repo/releases/latest" --jq .tag_name 2>/dev/null)" || latest=""
if [ -n "$latest" ] && [ "$latest" != "$tag" ] && [ "$(printf '%s\n%s\n' "$latest" "$tag" | sort -V | tail -1)" = "$latest" ]; then
  gh release edit "$tag" --repo "$repo" --draft=false --latest=false >/dev/null || fail "can't be published"
  echo "release-latest: PASS $tag published; $latest is newer and stays latest"
  exit 0
fi

gh release edit "$tag" --repo "$repo" --draft=false --latest >/dev/null || fail "can't be published"
for attempt in 1 2 3 4 5; do
  latest="$(gh api "repos/$repo/releases/latest" --jq .tag_name 2>/dev/null)" || latest=""
  if [ "$latest" = "$tag" ]; then
    echo "release-latest: PASS $tag is latest"
    exit 0
  fi
  [ "$attempt" = 5 ] || sleep $((attempt * 3))
done
echo "::error title=release-latest::$tag is published, but GitHub names ${latest:-no release} latest" >&2
exit 1
