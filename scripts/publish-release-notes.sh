#!/usr/bin/env bash
# Puts docs/releases/<tag>.md above the generated commit list of a GitHub release.
# Usage: publish-release-notes.sh <tag>. Needs gh with write access to releases.
set -euo pipefail

tag="v${1#v}"
notes="$(dirname "$0")/../docs/releases/${tag}.md"

if [[ ! -f "$notes" ]]; then
  echo "no ${notes##*/}: the release keeps its generated list"
  exit 0
fi

generated="$(gh release view "$tag" --json body --jq .body)"
{
  cat "$notes"
  printf '\n---\n\n%s\n' "$generated"
} | gh release edit "$tag" --notes-file -
