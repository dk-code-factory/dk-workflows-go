#!/bin/sh
# Check the actual release archives, including metadata for cross-built binaries.
set -eu
scripts=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
output=${1:-dist}
output=$(CDPATH='' cd -- "$output" && pwd)
(
  cd "$output"
  test "$(wc -l < SHA256SUMS | tr -d ' ')" = 4
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c SHA256SUMS
  else
    shasum -a 256 -c SHA256SUMS
  fi
)
work=$(mktemp -d)
trap 'rm -r -- "$work"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
host_os=$(go env GOHOSTOS)
host_arch=$(go env GOHOSTARCH)
for target_os in linux darwin; do
  for arch in amd64 arm64; do
    package="dk-workflows-go-$target_os-$arch"
    tar -xzf "$output/$package.tar.gz" -C "$work"
    binary="$work/$package/dk-workflows"
    test -x "$binary"
    for resource in README.md FEATURES.md LICENSE examples/leaf.json \
      .codex-plugin/plugin.json .claude-plugin/plugin.json \
      .claude-plugin/marketplace.json .agents/plugins/marketplace.json \
      .mcp.codex.json .mcp.claude.json skills/dk-pr-iter/SKILL.md \
      skills/dk-repo-decisions/SKILL.md skills/dk-develop/SKILL.md \
      docs/repository-decisions.md docs/setup.md docs/development-workflow.md \
      docs/development-requests.md docs/development-readiness.md \
      examples/development/request.json examples/development/settings-ci.json \
      examples/development/settings-local.json; do
      test -s "$work/$package/$resource"
    done
    metadata=$(go version -m "$binary")
    printf '%s\n' "$metadata" | awk -v want="GOOS=$target_os" '$1 == "build" && $2 == want { found=1 } END { exit !found }'
    printf '%s\n' "$metadata" | awk -v want="GOARCH=$arch" '$1 == "build" && $2 == want { found=1 } END { exit !found }'
    if [ "$target_os/$arch" = "$host_os/$host_arch" ]; then
      "$binary" catalog > "$work/catalog.json"
      "$binary" features > "$work/features.json"
      test -s "$work/catalog.json"
      test -s "$work/features.json"
      python3 "$scripts/verify-release-development.py" "$work/$package" "$work/development"
    fi
  done
done
