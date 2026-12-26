.PHONY: release-binaries run run-debug install-gotestsum test test-report testdox clean install-lint lint lint-fix install-swag swagger build build-browser build-debug dkb-browser dkb-media dockerfile-lint sonar-local e2e-up e2e-down e2e-test e2e-local e2e-multinode e2e-restart e2e-orphans rehearsal-up rehearsal-down rehearsal-test faults-test upgrade-image upgrade-test e2e-measured test-reports test-race fuzz mutation coverage behavior cloud-up cloud-down test-cloud media-up media-down migrate format-data-json bump-version ha-up ha-down infra-up infra-down mysql-up mysql-down test-mysql test-mysql-sql test-large-rows load-test

GOTESTSUM := $(shell go env GOPATH)/bin/gotestsum
GOLANGCI_LINT := $(shell go env GOPATH)/bin/golangci-lint
SWAG := $(shell go env GOPATH)/bin/swag

# Keep in sync with github.com/swaggo/swag/v2 in go.mod (CLI + runtime types).
SWAG_VERSION ?= v2.0.0

# Parse API packages explicitly. With multiple -d entries, -g is relative to the first dir (cmd/fuse).
SWAG_DIRS := ./cmd/fuse,./internal/handlers,./internal/chatserver,./internal/dtos,./internal/datamodel,./internal/testset,./internal/workflow,./pkg/workflow

# A bare `make` builds and returns. CodeQL runs it to build the code it scans.
.DEFAULT_GOAL := build

run: docs/docs.go
	go build -o bin/fuse cmd/fuse/main.go
	./bin/fuse server -o -p 9090 -l debug

# Install gotestsum into GOPATH/bin (same path as GOTESTSUM)
install-gotestsum:
	go install gotest.tools/gotestsum@latest

test: install-gotestsum docs/docs.go
	@mkdir -p reports
	$(GOTESTSUM) --junitfile test-report.xml --jsonfile reports/test.json --format testdox -- ./pkg/... ./internal/... ./tests/...

# Every test with the race detector. The CLI tests start the whole engine, and ergo itself has races
# while it starts, so they are left out: e2e-measured looks for races in the built engine instead.
# The race detector makes the code up to 20 times slower, so the tests that check how long a function takes
# run only in `make test`.
TIMED_TESTS = ^(TestReconcile_ManyEqualAmounts|TestForecast_Weeks|TestConvert_AdversarialDocuments_AreBounded)$$
test-race: docs/docs.go
	go test -race -skip '$(TIMED_TESTS)' $$(go list ./pkg/... ./internal/... | grep -v /internal/app/cli)

# Random input for the parsers, the expressions and the restart of workflows: make fuzz FUZZ_TIME=5m
FUZZ_TIME ?= 30s
fuzz:
	./scripts/fuzz.sh $(FUZZ_TIME)

# Changes the code in many small ways and says which changes no test notices. For the lines that a
# branch changed: make mutation MUTATION_DIFF=origin/main
mutation: docs/docs.go
	./scripts/mutation.sh $(MUTATION_DIFF)

# What the tests run, by package: those of `make test`, those of the databases that are up, and the
# engine of `make e2e-measured`.
coverage: docs/docs.go
	./scripts/coverage.sh

# What Fuse promises and what the tests that ran say about it (tests/behavior).
behavior:
	@go run ./tests/behavior $(wildcard reports/*.json reports/*/*.json)

# Functional tests against a real PostgreSQL instance (requires DB_POSTGRES_DSN).
# Pipeline order: CI (lint+build+test) → Functional → E2E → Load Testing → Release
test-functional: install-gotestsum docs/docs.go
	FUSE_TEST_POSTGRES_DSN='$(DB_POSTGRES_DSN)' $(GOTESTSUM) --junitfile functional-report.xml --format testdox -- \
		-tags=functional -count=1 -p 1 ./tests/functional/... ./internal/repositories/postgres/...

# MySQL repository integration tests (requires a MySQL 8 server, e.g. `make mysql-up`).
FUSE_TEST_MYSQL_DSN ?= fuse:fuse@tcp(localhost:3306)/fuse
test-mysql: install-gotestsum
	FUSE_TEST_MYSQL_DSN='$(FUSE_TEST_MYSQL_DSN)' $(GOTESTSUM) --format testdox -- -count=1 ./internal/repositories/mysql/...

# The sql package against a real server. Needs a user that can create databases and users.
FUSE_TEST_MYSQL_ROOT_DSN ?= root:fuse@tcp(127.0.0.1:3306)/fuse?parseTime=true
test-mysql-sql: install-gotestsum
	FUSE_TEST_MYSQL_DSN='$(FUSE_TEST_MYSQL_ROOT_DSN)' DB_MYSQL_DSN='$(FUSE_TEST_MYSQL_ROOT_DSN)' $(GOTESTSUM) --format testdox -- -count=1 ./internal/packages/functions/sql/...

# A CSV of LARGE_ROWS rows from a download to a table, on PostgreSQL and MySQL, with the memory of the
# built server under 512 MiB (ADR-0090). Linux only.
LARGE_ROWS ?= 1000000
test-large-rows: build
	LARGE_ROWS=$(LARGE_ROWS) DB_POSTGRES_DSN='$(or $(DB_POSTGRES_DSN),postgres://fuse:fuse@localhost:5432/fuse?sslmode=disable)' \
		DB_MYSQL_DSN='$(FUSE_TEST_MYSQL_DSN)' go test -tags=largerows ./tests/largerows -v -count=1 -timeout 25m

# Queue triggers against local RabbitMQ and NATS servers (start them with `make brokers-up`). Kafka
# runs on a fake server in `make test`; set FUSE_TEST_KAFKA=host:9092 to use a real one too.
FUSE_TEST_RABBITMQ ?= amqp://guest:guest@localhost:5672/
FUSE_TEST_NATS ?= nats://fuse:fuse@localhost:4222
brokers-up:
	docker run -d --name fuse-rabbitmq -p 5672:5672 rabbitmq:4
	docker run -d --name fuse-nats -p 4222:4222 nats:2 -js --user fuse --pass fuse
	@# Read the log: a command run in the container too early leaves it a cookie file of root, and it does not start.
	timeout 120 sh -c 'until docker logs fuse-rabbitmq 2>&1 | grep -q "Server startup complete"; do sleep 1; done'

brokers-down:
	docker rm -f fuse-rabbitmq fuse-nats

test-brokers: install-gotestsum docs/docs.go
	FUSE_TEST_RABBITMQ='$(FUSE_TEST_RABBITMQ)' FUSE_TEST_NATS='$(FUSE_TEST_NATS)' $(GOTESTSUM) --format testdox -- -count=1 ./internal/queue/...

test-benchmark: docs/docs.go
	go test -bench=. -benchmem ./...

# The e2e targets show each test as it runs and keep the results in reports/ for `make behavior`.
VERBOSE_TEST = $(GOTESTSUM) --format standard-verbose --jsonfile reports/$(or $(1),$@).json --
test-reports: install-gotestsum
	@mkdir -p reports

# E2E on the 3-node compose stack, with PostgreSQL or with E2E_DB_DRIVER=mysql.
E2E_DB_DRIVER ?= postgres
E2E_PROFILE = $(if $(filter mysql,$(E2E_DB_DRIVER)),e2e-mysql,e2e)

# Start the stack from the fuse-app:test image.
e2e-up:
	E2E_DB_DRIVER=$(E2E_DB_DRIVER) docker compose --profile $(E2E_PROFILE) up -d --wait --wait-timeout 120

e2e-down:
	docker compose --profile $(E2E_PROFILE) down -v

# The suite against a running stack, with the AWS emulator and the mail server that come with it.
# The sql package is tested on MySQL, where the stack has a second database.
E2E_SQL_DSN = $(if $(filter mysql,$(E2E_DB_DRIVER)),shop:shop-password@tcp(mysql:3306)/shop)
e2e-test: test-reports
	E2E_API_URL=http://localhost:9091 E2E_AWS_ENDPOINT=http://localhost:4566 E2E_A2A_SELF_URL=http://localhost:9091 \
		E2E_MAIL_URL=http://localhost:8025 E2E_SMTP_ADDR=localhost:2525 E2E_SQL_DSN='$(E2E_SQL_DSN)' \
		E2E_REJECT_HTML=1 E2E_TESSERACT=1 E2E_BROKERS=1 E2E_HOST=host.docker.internal E2E_MODEL_ADDR=:18080 \
		$(VERBOSE_TEST) -tags=e2e ./tests/e2e -count=1 -timeout 10m

# The sweep of payloads without an execution, on the bucket server and the database of the running
# e2e stack. It needs the executions that e2e-test leaves there.
E2E_ORPHANS_DSN = $(if $(filter mysql,$(E2E_DB_DRIVER)),fuse:fuse@tcp(127.0.0.1:3306)/fuse,postgres://fuse:fuse@localhost:5432/fuse?sslmode=disable&search_path=fuse_e2e)
e2e-orphans: docs/docs.go
	FUSE_TEST_ORPHANS_DSN='$(E2E_ORPHANS_DSN)' FUSE_TEST_S3_ENDPOINT=http://localhost:9000 \
		FUSE_TEST_S3_ACCESS_KEY=rustfsadmin FUSE_TEST_S3_SECRET_KEY=rustfsadmin \
		go test ./internal/actors ./pkg/objectstore -run 'TestOrphanCleaner_Real|TestS3ObjectStore_Contract' -v -count=1

# Build the image, start the stack, run every E2E test, tear down.
e2e-local:
	docker build -t fuse-app:test .
	$(MAKE) e2e-up && $(MAKE) e2e-test && $(MAKE) e2e-multinode && $(MAKE) e2e-restart; \
		rc=$$?; $(MAKE) e2e-down; exit $$rc

# Multi-node signal delivery E2E against the running e2e stack (nodes on :9091-9093).
e2e-multinode: test-reports
	$(VERBOSE_TEST) -tags="e2e e2e_multinode" ./tests/e2e -run TestMultiNode -count=1 -timeout 5m

# Kills a node of the running e2e stack in the middle of a workflow and starts it again.
e2e-restart: test-reports
	E2E_MAIL_URL=http://localhost:8025 E2E_SQL_DSN='$(E2E_SQL_DSN)' $(VERBOSE_TEST) -tags="e2e e2e_restart" ./tests/e2e -run TestRestart -count=1 -timeout 12m

# The e2e suite on an engine that counts the lines it runs and looks for data races. It leaves the lines
# in coverage/e2e for `make coverage`, and fails on a race in the code of Fuse.
MEASURED_COMPOSE = docker compose -f docker-compose.yml -f deploy/e2e/measured.yml --profile $(E2E_PROFILE)
MEASURED_NODES = fuse-e2e-1 fuse-e2e-2 fuse-e2e-3
e2e-measured: docs/docs.go
	docker build -t fuse-app:measured -f deploy/e2e/measured.Dockerfile .
	mkdir -p coverage/e2e reports
	$(MEASURED_COMPOSE) up -d --wait --wait-timeout 240
	$(MAKE) e2e-test && $(MAKE) e2e-multinode; rc=$$?; \
		$(MEASURED_COMPOSE) stop $(MEASURED_NODES); \
		$(MEASURED_COMPOSE) logs --no-log-prefix $(MEASURED_NODES) > reports/measured.log; \
		$(MEASURED_COMPOSE) down -v; \
		./scripts/check-races.sh reports/measured.log && exit $$rc

# Rehearsal of a production deployment from the fuse-app:test image: two copies on MySQL and S3 that
# cannot reach each other. rehearsal-test runs the suite there and then load, killing a copy on the way:
#   make rehearsal-test REHEARSAL_DURATION=4h REHEARSAL_RATE=10
REHEARSAL_DURATION ?= 5m
REHEARSAL_RATE ?= 5
REHEARSAL_KILL_EVERY ?= 2m
# mysql or postgres. The suite and the load of rehearsal-test need the shop database, which is on MySQL.
REHEARSAL_DB ?= mysql
REHEARSAL_PROFILE = $(if $(filter postgres,$(REHEARSAL_DB)),rehearsal-postgres,rehearsal)
REHEARSAL_COMPOSE = E2E_DB_DRIVER=$(REHEARSAL_DB) docker compose --profile $(REHEARSAL_PROFILE)
REHEARSAL_ENV = E2E_API_KEY=rehearsal-key-for-local-tests-only E2E_API_URL=http://localhost:9091 \
	E2E_NODE_URLS=http://localhost:9091,http://localhost:9092 E2E_NODE_CONTAINERS=fuse-rehearsal-1,fuse-rehearsal-2 \
	E2E_A2A_SELF_URL=http://localhost:9091 E2E_MAIL_URL=http://localhost:8025 E2E_SMTP_ADDR=localhost:2525 \
	E2E_SQL_DSN='shop:shop-password@tcp(mysql:3306)/shop' E2E_REJECT_HTML=1 E2E_TESSERACT=1

rehearsal-up:
	$(REHEARSAL_COMPOSE) up -d --wait --wait-timeout 120

rehearsal-down:
	$(REHEARSAL_COMPOSE) down -v

rehearsal-test: test-reports
	$(REHEARSAL_ENV) $(VERBOSE_TEST) -tags="e2e e2e_slow e2e_multinode" ./tests/e2e -count=1 -timeout 15m
	$(REHEARSAL_ENV) E2E_LOAD_DURATION=$(REHEARSAL_DURATION) E2E_LOAD_RATE=$(REHEARSAL_RATE) \
		E2E_LOAD_KILL_EVERY=$(REHEARSAL_KILL_EVERY) $(call VERBOSE_TEST,$@-load) -tags="e2e e2e_load" ./tests/e2e -run TestLoad -count=1 -timeout 0

# What is promised to whoever starts a workflow, while something breaks or changes. The steps call a
# server of the test, so the engine must reach the machine that runs it.
FAULTS_TEST = $(REHEARSAL_ENV) E2E_HOST=host.docker.internal E2E_DB_DRIVER=$(REHEARSAL_DB) \
	E2E_COMPOSE_PROFILE=$(REHEARSAL_PROFILE) $(VERBOSE_TEST) -tags="e2e e2e_faults" ./tests/e2e -count=1 -timeout 25m

# The database is killed under load on a running rehearsal stack, for a few seconds and for longer
# than a lease: make rehearsal-up faults-test REHEARSAL_DB=postgres
faults-test: test-reports
	E2E_DB_CONTAINER=fuse-$(REHEARSAL_DB) $(FAULTS_TEST) -run TestFault

# From the image of the release before to fuse-app:test and back, with workflows running. It starts
# its own rehearsal stack: make upgrade-image upgrade-test
UPGRADE_FROM ?= $(shell ./scripts/release-before.sh)
UPGRADE_IMAGE ?= fuse-app:before
upgrade-image:
	git worktree add --force --detach .upgrade-from $(UPGRADE_FROM)
	docker build -t $(UPGRADE_IMAGE) .upgrade-from; rc=$$?; git worktree remove --force .upgrade-from; exit $$rc

upgrade-test: test-reports
	FUSE_IMAGE_1=$(UPGRADE_IMAGE) FUSE_IMAGE_2=$(UPGRADE_IMAGE) FUSE_IMAGE_MIGRATE=$(UPGRADE_IMAGE) $(MAKE) rehearsal-up
	E2E_UPGRADE_FROM=$(UPGRADE_IMAGE) $(FAULTS_TEST) -run TestUpgrade

# The browser of media/animate. Start Fuse with MEDIA_BROWSER_URL=http://localhost:9222.
media-up:
	docker compose --profile media up -d --wait

media-down:
	docker compose --profile media down

# The cloud packages and queue triggers against emulators of AWS, GCP and Azure (ADR-0062).
cloud-up:
	docker compose --profile cloud up -d --wait --wait-timeout 120

cloud-down:
	docker compose --profile cloud down -v

test-cloud:
	go test -tags=cloud ./tests/cloud -v -count=1 -timeout 5m

# E2E against a Kubernetes cluster with PG (requires: Kind/k3d cluster, kubectl, helm).
# Pipeline order: CI → Functional → E2E → Load Testing → Release
e2e-k8s: test-reports
	E2E_API_URL=http://localhost:9091 $(VERBOSE_TEST) -tags=e2e ./tests/e2e -count=1 -timeout 5m

# How many workflows one and two replicas can run (docs/CAPACITY.md). Takes about an hour and a quarter; the
# LOAD_* variables in scripts/load-test.sh pick fewer cases.
load-test:
	docker build -t fuse-app:test .
	./scripts/load-test.sh

build: docs/docs.go
	go build -o bin/fuse cmd/fuse/main.go

# The programs of a release, in dist/. Usage: make release-binaries VERSION=0.36.0
release-binaries: docs/docs.go
	@test -n "$(VERSION)" || (echo "Usage: make release-binaries VERSION=x.y.z" >&2; exit 1)
	./scripts/build-release.sh $(VERSION)

build-browser:
	go build -o bin/fuse-browser ./cmd/fuse-browser

build-debug: docs/docs.go
	go build -tags pprof -o bin/fuse cmd/fuse/main.go

run-debug: build-debug
	./bin/fuse server -o -p 9090 -l debug

clean:
	rm -rf bin/

# golangci-lint must be built with Go >= the "go" line in go.mod (golangci-lint refuses older toolchains).
# GOTOOLCHAIN makes `go install` use that SDK even when the host `go` is older (e.g. gvm go1.24 + go.mod 1.27).
GOMOD_GOVER := $(shell sed -n 's/^go //p' go.mod | head -1 | tr -d ' \t\r')
# "go 1.27" needs the go1.27.0 toolchain; "go 1.27.5" already names one.
GOMOD_TOOLCHAIN := go$(GOMOD_GOVER)$(if $(word 3,$(subst ., ,$(GOMOD_GOVER))),,.0)

# Install golangci-lint into GOPATH/bin (same path as GOLANGCI_LINT)
install-lint:
	GOTOOLCHAIN=$(GOMOD_TOOLCHAIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0

# Run linter
lint: install-lint docs/docs.go
	$(GOLANGCI_LINT) run ./... --timeout=5m

# Run linter with auto-fix
lint-fix: install-lint docs/docs.go
	$(GOLANGCI_LINT) run ./... --fix --timeout=5m

format:
	go fmt ./...

# Pretty-print JSON under data/ (filesystem object store). No-op if data/ is missing. Requires jq.
format-data-json:
	@test -d data || exit 0
	@find data -type f -name '*.json' -exec sh -c 'jq . "$$1" > "$$1.tmp" && mv "$$1.tmp" "$$1"' _ {} \;

# Install swag CLI v2 into GOPATH/bin (same path as SWAG)
install-swag:
	GOTOOLCHAIN=$(GOMOD_TOOLCHAIN) go install github.com/swaggo/swag/v2/cmd/swag@latest

# The server imports the generated docs package, which is not committed, so a fresh clone does not
# compile without it. Generated only when missing: run `make swagger` after an API change.
docs/docs.go:
	$(MAKE) swagger

# Generate Swagger 2.0 docs under docs/ (default swag v2; avoid --v3.1 — OpenAPI 3.1 breaks many UIs/validators)
swagger: install-swag
	$(SWAG) init -g main.go -o docs/ -d $(SWAG_DIRS)

# Lint Dockerfiles (consecutive RUN merge, etc.). Mirrors Sonar Docker rules; requires Docker.
HADOLINT_IMAGE := hadolint/hadolint:2.12.0-alpine
dockerfile-lint:
	docker run --rm -v "$$(pwd):/work" -w /work --entrypoint /bin/hadolint $(HADOLINT_IMAGE) \
		--config /work/.hadolint.yaml Dockerfile deploy/media/Dockerfile

# SonarCloud local analysis (reads ./sonar-project.properties). Requires Docker.
# SONAR_TOKEN: https://sonarcloud.io/account/security — use a SonarCloud user or org
# scoped token with analysis permission (not a GitHub OAuth token).
# If you see "Error 404 on .../analysis/analyses", try SONAR_REGION=us for US-hosted orgs.
# Optional: SONAR_SCANNER_IMAGE=sonarsource/sonar-scanner-cli:latest
SONAR_SCANNER_IMAGE ?= sonarsource/sonar-scanner-cli:latest

sonar-local:
	@test -n "$$SONAR_TOKEN" || (echo "Set SONAR_TOKEN (SonarCloud > My Account > Security)." >&2; exit 1)
	@set -e; \
	opts=""; \
	b=$$(git rev-parse --abbrev-ref HEAD 2>/dev/null || true); \
	if [ -n "$$b" ] && [ "$$b" != "HEAD" ]; then \
		opts="$$opts -Dsonar.branch.name=$$b"; \
	fi; \
	if [ -n "$$SONAR_REGION" ]; then \
		opts="$$opts -Dsonar.region=$$SONAR_REGION"; \
	fi; \
	rev=$$(git rev-parse HEAD 2>/dev/null || true); \
	if [ -n "$$rev" ]; then \
		opts="$$opts -Dsonar.scm.revision=$$rev"; \
	fi; \
	docker run --rm \
		-e SONAR_TOKEN \
		-v "$$(pwd):/usr/src" \
		-w /usr/src \
		$(SONAR_SCANNER_IMAGE) \
		$$opts

dkb:
	docker build -t fuse-app:dev .

dkb-browser:
	docker build -f deploy/browser-worker/Dockerfile -t fuse-browser:dev .

# The Fuse image with FFmpeg, for the media package.
dkb-media: dkb
	docker build -f deploy/media/Dockerfile --build-arg FUSE_IMAGE=fuse-app:dev -t fuse-app:media deploy/media

dkx:
	docker stop fuse-local 2>/dev/null || true
	docker rm fuse-local 2>/dev/null || true
	docker run --name fuse-local --env-file .env -p 9090:9090 fuse-app:dev

# Start full HA stack: 3 Fuse nodes + PostgreSQL + S3 + etcd (built from source).
ha-up:
	docker compose --profile ha up --build -d

ha-down:
	docker compose --profile ha down -v

# Start infrastructure only (PG + S3 + etcd) for local dev with fuse on host.
infra-up:
	docker compose --profile infra up -d

infra-down:
	docker compose --profile infra down -v

# MySQL 8.4 only, for DB_DRIVER=mysql with the engine running on the host.
mysql-up:
	docker compose --profile mysql up -d --wait

mysql-down:
	docker compose --profile mysql down -v

# Apply PostgreSQL migrations only (requires DB_POSTGRES_DSN, same as server).
migrate: build
	./bin/fuse migrate

seed: build
	./bin/fuse seed examples -l debug

# Bump release version across deploy manifests. Usage: make bump-version VERSION=0.3.0
bump-version:
	@test -n "$(VERSION)" || (echo "Usage: make bump-version VERSION=x.y.z" >&2; exit 1)
	@chmod +x scripts/bump-version.sh
	./scripts/bump-version.sh $(VERSION)

deploy:
	./scripts/k3s-setup.sh

# Local Kubernetes (Docker Desktop): kind + Helm (same values as k3d script).
.PHONY: kind-deploy kind-redeploy
kind-deploy:
	@chmod +x scripts/kind-setup.sh scripts/kind-redeploy.sh
	./scripts/kind-setup.sh

# Rebuild image, load into kind, helm upgrade, rollout restart (refreshes /docs from Dockerfile swag).
kind-redeploy:
	@chmod +x scripts/kind-redeploy.sh
	./scripts/kind-redeploy.sh