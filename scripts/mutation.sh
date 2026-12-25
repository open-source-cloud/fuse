#!/usr/bin/env bash
# Mutation tests: gremlins changes the code in small ways, such as == to !=, and runs the tests that
# reach the line. A change that no test notices (LIVED) is a rule nobody checks.
#
#	scripts/mutation.sh                 the packages below, all lines. About an hour
#	scripts/mutation.sh origin/main     only the lines that changed since then
#
# It reports and does not fail: some changes make no difference, such as > for >= on a time.
set -uo pipefail

cd "$(dirname "$0")/.."

since="${1:-}"
bin="$(go env GOPATH)/bin/gremlins"
[ -x "$bin" ] || go install github.com/go-gremlins/gremlins/cmd/gremlins@v0.10.2

# Where a wrong rule loses, repeats or reveals something.
packages=(
	internal/workflow
	internal/condition
	internal/idempotency
	internal/signals
	internal/services
	internal/actors
	internal/packages/functions/logic
	internal/packages/functions/fiscal
	internal/packages/functions/sql
)

mkdir -p reports/mutation
summary=reports/mutation/summary.md
{
	echo "## Mutation tests${since:+, lines changed since $since}"
	echo
	echo "| Package | Noticed by a test | Not noticed | No test runs the line |"
	echo "| --- | --- | --- | --- |"
} >"$summary"

failed=0
for package in "${packages[@]}"; do
	name="${package//\//-}"
	report="reports/mutation/$name.json"
	echo "== $package"
	"$bin" unleash "./$package" --schemata --timeout-coefficient 5 ${since:+--diff "$since"} --output "$report" >"reports/mutation/$name.txt" 2>&1 ||
		{ tail -n 5 "reports/mutation/$name.txt"; failed=1; continue; }
	jq -r --arg package "$package" 'select(.mutants_total > 0) |
		"| \($package) | \(.mutants_killed) (\(.test_efficacy | round)%) | \(.mutants_lived) | \(.mutants_not_covered) |"' "$report" >>"$summary"
	jq -r --arg package "$package" '.files[] | .file_name as $file | .mutations[] | select(.status == "LIVED") |
		"\($file):\(.line):\(.column) \(.type)"' "$report" | sort -V >"reports/mutation/$name.lived"
done
cat "$summary"
exit $failed
