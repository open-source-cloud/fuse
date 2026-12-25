#!/usr/bin/env bash
# What the tests run, joined: those of every package, those that need PostgreSQL (DB_POSTGRES_DSN) or
# MySQL (FUSE_TEST_MYSQL_DSN) when they are set, and the engine of `make e2e-measured`. A line counts
# when any of them ran it. That says where tests are missing, not that the others are good: for that see
# scripts/mutation.sh.
set -euo pipefail

cd "$(dirname "$0")/.."

all="./cmd/...,./internal/...,./pkg/..."
rm -rf coverage/unit
mkdir -p coverage/unit coverage/e2e reports
root="$PWD"

measure() {
	go test -count=1 -cover -covermode=atomic -coverpkg="$all" "$@" -args -test.gocoverdir="$root/coverage/unit" >reports/coverage.log ||
		{ grep -vE '^(ok|\{|\s|\?)' reports/coverage.log | tail -n 40; exit 1; }
}

measure ./cmd/... ./internal/... ./pkg/...
[ -z "${DB_POSTGRES_DSN:-}" ] || FUSE_TEST_POSTGRES_DSN="$DB_POSTGRES_DSN" measure -tags=functional -p 1 ./tests/functional/... ./internal/repositories/postgres/...

dirs=coverage/unit
[ -z "$(ls coverage/e2e)" ] || dirs="$dirs,coverage/e2e"
go tool covdata textfmt -i="$dirs" -o coverage/all.txt

# By package, the least covered first. Mocks and generated code do not count.
awk '
	NR == 1 || /\/mocks\/|\/repotest\/|docs\.go/ { next }
	{
		split($1, place, ":"); if (!($1 in size)) { size[$1] = $2; file[$1] = place[1] }
		if ($3 > 0) ran[$1] = 1
	}
	END {
		for (block in size) {
			package = file[block]; sub(/\/[^\/]*$/, "", package); sub(/^github.com\/open-source-cloud\/fuse\//, "", package)
			total[package] += size[block]; all += size[block]
			if (block in ran) { done[package] += size[block]; allDone += size[block] }
		}
		printf "TOTAL %.1f %d\n", 100 * allDone / all, all - allDone
		for (package in total) printf "%s %.1f %d\n", package, 100 * done[package] / total[package], total[package] - done[package]
	}
' coverage/all.txt | sort -k2,2n >reports/coverage.txt

{
	echo "## Coverage"
	echo
	awk '$1 == "TOTAL" { printf "The tests run **%s%%** of the statements. From: %s.\n\n", $2, from }' from="${dirs//,/ and }" reports/coverage.txt
	echo "| Package | Run | Statements no test runs |"
	echo "| --- | --- | --- |"
	awk '$1 != "TOTAL" && $3 >= 40 && $2 < 70 { printf "| %s | %s%% | %d |\n", $1, $2, $3 }' reports/coverage.txt
} | tee reports/coverage.md
