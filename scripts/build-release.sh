#!/usr/bin/env bash
# Builds the programs of a release and their checksums into dist/, for scripts/install.sh.
# Usage: build-release.sh <version>. Needs docs/docs.go: run it with `make release-binaries`.
set -euo pipefail

cd "$(dirname "$0")/.."
version="${1#v}"

rm -rf dist
mkdir dist
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
  os="${target%/*}" arch="${target#*/}"
  build="dist/${os}_${arch}"
  mkdir "$build"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/open-source-cloud/fuse/internal/app/cli.version=${version}" \
    -o "$build/fuse" ./cmd/fuse
  cp LICENSE "$build/"
  # The name has no version, so releases/latest/download/<name> always works.
  tar -czf "dist/fuse_${os}_${arch}.tar.gz" -C "$build" fuse LICENSE
  rm -r "$build"
done
cd dist
sha256sum -- *.tar.gz > checksums.txt
cat checksums.txt
