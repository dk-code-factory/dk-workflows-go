#!/bin/sh
set -eu
repo=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
output=${1:-dist}
mkdir -p "$output"
output=$(CDPATH='' cd -- "$output" && pwd)
cd "$repo"
work=$(mktemp -d)
trap 'rm -r -- "$work"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
for target_os in linux darwin; do
  for arch in amd64 arm64; do
    package="dk-workflows-go-$target_os-$arch"
    mkdir -p "$work/$package"
    CGO_ENABLED=0 GOOS="$target_os" GOARCH="$arch" go build -trimpath -o "$work/$package/dk-workflows" ./cmd/dk-workflows
    cp README.md FEATURES.md LICENSE "$work/$package/"
    cp -R examples "$work/$package/examples"
    cp -R docs "$work/$package/docs"
    cp -R skills .codex-plugin .claude-plugin .agents "$work/$package/"
    cp .mcp.codex.json .mcp.claude.json "$work/$package/"
    tar -czf "$output/$package.tar.gz" -C "$work" "$package"
  done
done
(
  cd "$output"
  set -- dk-workflows-go-linux-amd64.tar.gz dk-workflows-go-linux-arm64.tar.gz \
    dk-workflows-go-darwin-amd64.tar.gz dk-workflows-go-darwin-arm64.tar.gz
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@" > SHA256SUMS
  else
    shasum -a 256 "$@" > SHA256SUMS
  fi
)
