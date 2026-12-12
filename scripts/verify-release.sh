#!/bin/sh
# Check the actual release archives, including metadata for cross-built binaries.
set -eu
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
trap 'rm -r -- "$work"' EXIT HUP INT TERM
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
      skills/dk-repo-decisions/SKILL.md docs/repository-decisions.md; do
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
      printf '%s\n' \
        '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' \
        '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
        '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' | \
        "$binary" plugin serve --runtime "$work/native" > "$work/plugin.jsonl"
      awk '/"name":"start_workflow"/ { found=1 } END { exit !found }' "$work/plugin.jsonl"
    fi
  done
done
