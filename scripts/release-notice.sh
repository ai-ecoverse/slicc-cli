#!/bin/sh
set -u
last="${1:-}"
pin="slicc-shared-web/.github/workflows/pipeline.yml@v2."
if [ -z "$last" ]; then
  exit 0
fi
if ! current="$(git show "HEAD:.github/workflows/ci.yml" 2>/dev/null)" || ! previous="$(git show "$last:.github/workflows/ci.yml" 2>/dev/null)"; then
  echo "release-notice: can't read .github/workflows/ci.yml at HEAD and at $last, so the notes get no notice" >&2
  exit 0
fi
case "$current" in
  *"$pin"*) exit 0 ;;
esac
case "$previous" in
  *"$pin"*) ;;
  *) exit 0 ;;
esac
cat <<'EOF'
**Installs older than v1.76.5 can't `slicc update` to this release**, the first one signed by slicc-shared-web's pipeline at v3: reinstall once with `curl -fsSL https://get.sliccy.ai/slicc | sh` (`curl -fsSL https://get.sliccy.ai/slicc | sh -s -- --dir <folder>` for a slicc outside `~/.local/bin`; on Windows `irm https://get.sliccy.ai/slicc.ps1 | iex`).
EOF
