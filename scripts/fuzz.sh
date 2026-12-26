#!/usr/bin/env bash
# Runs every fuzz test of the repository for a while, one after the other: scripts/fuzz.sh 60s
# An input that breaks something is written to testdata/fuzz next to the test. Commit it with the fix:
# from then on `make test` runs it.
set -uo pipefail

cd "$(dirname "$0")/.."

time="${1:-30s}"
failed=0
while IFS=: read -r file target; do
	echo "== $target, $(dirname "$file")"
	go test "./$(dirname "$file")" -run '^$' -fuzz "^$target\$" -fuzztime "$time" || failed=1
done < <(grep -roE --include='*_test.go' '^func Fuzz[A-Za-z0-9_]+' internal pkg | sed 's/func //' | sort)
exit $failed
