#!/usr/bin/env bash
# Build command for Laravel Cloud (and any buildpack-style platform).
#
# The Swagger package under docs/ is generated and git-ignored, so a plain
# `go build ./cmd/fuse` fails on a fresh clone. This script generates it first,
# then builds a static binary named ./app, which is what Laravel Cloud starts.
#
# Usage (Laravel Cloud build command):  bash scripts/laravel-cloud-build.sh
set -euo pipefail

cd "$(dirname "$0")/.."

# Keep in sync with github.com/swaggo/swag/v2 in go.mod.
SWAG_VERSION="${SWAG_VERSION:-v2.0.0-rc5}"
SWAG_DIRS="./cmd/fuse,./internal/handlers,./internal/dtos,./internal/testset,./internal/workflow,./pkg/workflow"
OUTPUT="${OUTPUT:-app}"

go run "github.com/swaggo/swag/v2/cmd/swag@${SWAG_VERSION}" init -q -g main.go -o docs/ -d "${SWAG_DIRS}"
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "${OUTPUT}" ./cmd/fuse
