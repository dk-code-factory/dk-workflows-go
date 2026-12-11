#!/bin/sh
set -eu
repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$repo"
output=${1:-dist}
mkdir -p "$output"
output=$(CDPATH= cd -- "$output" && pwd)
work=$(mktemp -d)
trap 'rm -r -- "$work"' EXIT HUP INT TERM
for arch in amd64 arm64; do
  package="dk-workflows-go-linux-$arch"
  mkdir -p "$work/$package"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$work/$package/dk-workflows" ./cmd/dk-workflows
  cp README.md FEATURES.md LICENSE "$work/$package/"
  cp -R examples "$work/$package/examples"
  tar -czf "$output/$package.tar.gz" -C "$work" "$package"
done
(cd "$output" && sha256sum dk-workflows-go-linux-*.tar.gz > SHA256SUMS)
