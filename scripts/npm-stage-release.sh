#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
if [ $# -lt 1 ] || [ $# -gt 3 ]; then
  echo "usage: scripts/npm-stage-release.sh <x.y.z> [artifacts dir] [out dir]" >&2
  exit 2
fi
version="$1"
from="${2:-artifacts/release}"
out="${3:-dist}"
sliccy="$(node scripts/sliccy-version.mjs "$version")"
node scripts/npm-stage.mjs --version "$version" --from "$from" --out "$out/npm" --companions --wasi
node scripts/npm-stage.mjs --name sliccy --launcher-only --from "$from" --out "$out/npm-sliccy" \
  --version "$sliccy" --deps-version "$version" --companions
echo "npm-stage-release: staged slicc $version in $out/npm and sliccy@$sliccy in $out/npm-sliccy"
