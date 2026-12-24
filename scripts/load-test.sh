#!/usr/bin/env bash
# Measures how many workflows one and two replicas can run, and prints Markdown tables.
# The method is in docs/CAPACITY.md. Needs Docker, Go and the image fuse-app:test
# (`make load-test` builds it). Do not point it at a server that people use.
#
#   LOAD_DATABASES="mysql postgres"   databases to test
#   LOAD_REPLICAS="1 2"               replica counts
#   LOAD_WORKFLOWS="short parallel"   files of tests/load/workflows ("" skips this test)
#   LOAD_WAITING="1000"               waiting workflows to hold open ("" skips that test)
#   LOAD_CPUS=0.5 LOAD_MEMORY=2g      limits of each replica
#   LOAD_S3_DELAY_MS="0 25"           delay added to each request to the bucket
#   LOAD_REPEAT=3                     repetitions of each case
set -euo pipefail

cd "$(dirname "$0")/.."

DATABASES="${LOAD_DATABASES:-mysql postgres}"
REPLICAS="${LOAD_REPLICAS:-1 2}"
WORKFLOWS="${LOAD_WORKFLOWS-short parallel}"
WAITING="${LOAD_WAITING-1000}"
DELAYS="${LOAD_S3_DELAY_MS:-0 25}"
REPEAT="${LOAD_REPEAT:-3}"
export LOAD_CPUS="${LOAD_CPUS:-0.5}" LOAD_MEMORY="${LOAD_MEMORY:-2g}"

NODES=(fuse-load-1 fuse-load-2)
URLS=(http://localhost:9091 http://localhost:9092)
OUT="$(mktemp -d)"
STATS_PID=""

compose() { docker compose --profile load "$@"; }

cleanup() {
	[ -z "$STATS_PID" ] || kill "$STATS_PID" 2>/dev/null || true
	compose down -v >/dev/null 2>&1 || true
	rm -rf "$OUT"
}
trap cleanup EXIT

# delay_bucket <milliseconds>
delay_bucket() {
	local api=http://localhost:8474/proxies
	curl -sf --retry 10 --retry-connrefused --retry-delay 1 -o /dev/null "$api" \
		-d '{"name": "s3", "listen": "0.0.0.0:9000", "upstream": "s3:9000"}'
	curl -sf -o /dev/null "$api/s3/toxics" -d "{\"type\": \"latency\", \"attributes\": {\"latency\": $1}}"
}

# start_stack <database> <replicas> <delay>: empty storage and new replicas for every case.
start_stack() {
	export LOAD_DB_DRIVER="$1"
	compose down -v >/dev/null 2>&1
	compose up -d --wait "$1" s3 s3-delay etcd >/dev/null 2>&1
	delay_bucket "$3"
	compose up -d --wait "${NODES[@]:0:$2}" >/dev/null 2>&1
}

urls() { local IFS=,; echo "${URLS[*]:0:$1}"; }

# run_case <name> <load arguments>: also records what each container used, to show the bottleneck.
run_case() {
	local name="$1"
	shift
	(while true; do docker stats --no-stream --format '{{.Name}} {{.CPUPerc}}'; done >"$OUT/$name.stats") &
	STATS_PID=$!
	"$OUT/load" "$@"
	kill "$STATS_PID" 2>/dev/null || true
	wait "$STATS_PID" 2>/dev/null || true
	STATS_PID=""
	awk -v name="$name" '{ sub("%", "", $2); sum[$1] += $2; n[$1]++ }
		END { printf "%s: average CPU", name; for (c in sum) printf " %s=%.2f", c, sum[c] / n[c] / 100; print "" }' \
		"$OUT/$name.stats" >&2
}

go build -o "$OUT/load" ./tests/load

echo "Commit $(git rev-parse --short HEAD), $(date -u +%F), $(nproc) CPUs, $LOAD_CPUS CPU and $LOAD_MEMORY per replica"
echo
echo "| Database, bucket delay | Workflow | Replicas | Finished per second | Median time | p95 time | CPU used | Memory used |"
echo "| --- | --- | --- | --- | --- | --- | --- | --- |"
for delay in $DELAYS; do
	for db in $DATABASES; do
		for replicas in $REPLICAS; do
			start_stack "$db" "$replicas" "$delay"
			for workflow in $WORKFLOWS; do
				run_case "$db-$delay-$replicas-$workflow" -label "$db, $delay ms" -urls "$(urls "$replicas")" \
					-workflow "tests/load/workflows/$workflow.json" -repeat "$REPEAT"
			done
		done
	done
done

[ -n "$WAITING" ] || exit 0
echo
echo "| Database, bucket delay | Replicas | Waiting workflows | Time to start all | Memory before | Memory while waiting | CPU while waiting |"
echo "| --- | --- | --- | --- | --- | --- | --- |"
for db in $DATABASES; do
	for replicas in $REPLICAS; do
		for count in $WAITING; do
			start_stack "$db" "$replicas" 0
			run_case "$db-$replicas-waiting-$count" -label "$db, 0 ms" -urls "$(urls "$replicas")" \
				-workflow tests/load/workflows/wait.json -waiting "$count"
		done
	done
done
