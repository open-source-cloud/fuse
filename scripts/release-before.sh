#!/usr/bin/env bash
# Prints the commit of the release before the one in this checkout: its tag, or its release branch
# while it is not out yet. The releases are the files of docs/releases, the last one is this one.
set -euo pipefail

cd "$(dirname "$0")/.."

before="$(find docs/releases -name 'v*.md' -exec basename {} .md \; | sort -V | tail -n 2 | head -n 1)"
for ref in "refs/tags/$before" "refs/remotes/origin/release/$before"; do
	if git rev-parse --verify --quiet "$ref^{commit}"; then exit 0; fi
done
echo "No tag and no release branch for $before. Fetch the tags and the branches first." >&2
exit 1
