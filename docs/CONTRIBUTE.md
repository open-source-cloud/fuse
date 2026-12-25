# Contributing to FUSE

Thank you for your interest in contributing to FUSE (Utility for Stateful Events)! This document provides guidelines and instructions for contributing to the project.

## Getting Started

### Prerequisites

- Go 1.27 or later
- Make
- Git

### Setting Up Development Environment

1. Fork the repository
2. Clone your fork: `git clone https://github.com/your-username/fuse.git`
3. Set up upstream remote: `git remote add upstream https://github.com/open-source-cloud/fuse.git`
4. Create a new branch for your changes: `git checkout -b feat/your-feature-name`

> **AI guidance & symlinks:** Shared agent guidance (rules, skills, Spec Kit commands) lives in
> [`.agents/`](../.agents); `.cursor/` and `.claude/` are symlinks into it (see
> [ADR-0009](adr/0009-portable-ai-agent-guidance.md)). On Windows, enable symlink checkout with
> `git config core.symlinks true` (and Developer Mode), or those paths appear as plain text files.

### API and documentation changes

When you add or change HTTP behavior:

1. Update Swagger annotations on handlers and regenerate OpenAPI: `make swagger`.
2. Update [docs/API.md](API.md) for human-readable REST docs.
3. Keep the root [README.md](../README.md) short. Details go in `docs/`.

Page titles name the thing, not its id: `# Archive`, not ``# Archive package (`fuse/pkg/archive`)``.
Put the id on the line below (``Package id: `fuse/pkg/archive` ``), where people copy it into a
workflow. docs.uranus.com.br copies these pages and its build fails when a title shows an id. A queue
or broker gets its own page under `docs/triggers/queue-<driver>.md`, linked from
[the queue triggers page](triggers/queue.md).

Follow the project’s quality workflow: **Lint → Build → Test** (`make lint && make build && make test`) before every commit.

## Development Workflow

### Building the Project

```bash
make swagger    # once after cloning, and again when the API changes
make build
```

[SETUP.md](SETUP.md) shows how to run the engine from source, with or without a database.

### Running Tests

```bash
make test               # unit tests
make test-functional    # repositories and migrations on a real PostgreSQL (needs DB_POSTGRES_DSN)
make test-mysql         # repositories on MySQL (start it with make mysql-up)
make test-large-rows    # a million rows from a CSV to a table on both databases, with limited memory (Linux)
make test-benchmark     # benchmarks
make e2e-local          # builds the image, starts 3 nodes with PostgreSQL, S3 and etcd, and tests them
```

The tests above say whether the code does what it should. These look for what nobody thought of. The last
three need the image `fuse-app:test` (`docker build -t fuse-app:test .`), and `REHEARSAL_DB=postgres` picks the other database:

```bash
make test-race                        # the tests with the race detector of Go
make fuzz FUZZ_TIME=1m                # random input for parsers, expressions, SQL filters and restarts
make mutation MUTATION_DIFF=origin/main  # puts mistakes in the lines you changed: which ones does no test notice?
make e2e-measured                     # the e2e suite on an engine that looks for races and counts its lines
make coverage                         # the lines that all tests together run
make rehearsal-up faults-test         # kills the database under load
make rehearsal-up rehearsal-test      # load with replicas that are killed, and the memory afterwards
make upgrade-image upgrade-test       # from the version before to this one and back, under load
```

`tests/behavior/catalog.go` lists what Fuse promises, with the tests that check it and what has no test yet. Each CI
run shows it as a table on its page, and `make behavior` prints it after a local run. When you add a promise, add it there.
A fuzz test that finds something writes the input to `testdata/fuzz`: commit it with the fix. The workflow *Deep tests*
runs the long ones every night.

The [CI/CD diagram](images/ci-cd-pipeline.svg) shows when each of these runs. Every release publishes
the image to Docker Hub as [`uranustechnologies/fuse`](https://hub.docker.com/r/uranustechnologies/fuse)
and the Helm chart as [`uranustechnologies/fuse-chart`](https://hub.docker.com/r/uranustechnologies/fuse-chart).
It also adds the program for macOS and Linux to the release, which [the install script](INSTALL.md)
downloads. `make release-binaries VERSION=x.y.z` builds the same files in `dist/`.
Its [release notes](releases/README.md) are written in the pull request of the release.

### Linting

The project uses golangci-lint for code quality checks:

```bash
make lint
```

To automatically fix linting issues where possible:

```bash
make lint-fix
```

## Code Conventions

### Project Structure

- `cmd/fuse/`: Command line entry point (server, workflow, mermaid, migrate, seed)
- `pkg/`: Public libraries that can be imported by external projects, such as the Go SDK in `pkg/fuse`
- `internal/`: Private application code
  - `app/config/`: Settings read from environment variables
  - `app/di/`: Dependency injection modules
  - `actors/`: Actors that run the workflows
  - `handlers/`: HTTP handlers
  - `services/`: Business logic
  - `repositories/`: Data access, with memory, PostgreSQL and MySQL implementations
  - `workflow/`: The engine: graph, nodes, edges and execution
  - `packages/`: The functions that nodes can use
  - `messaging/`: Messages between actors
  - `dtos/`: Request and response types
- `deploy/helm/fuse/`: Kubernetes Helm chart
- `tests/`: E2E tests (`go test -tags=e2e ./tests/e2e` against a live API; env `E2E_API_URL`, default `http://localhost:9090`; optional `-args -workflows=dir` or `E2E_WORKFLOWS_DIR`). One `workflow_*_e2e_test.go` per `examples/workflows/*.json`, REST smoke tests in `apis_e2e_test.go`. Helper tests: `go test ./tests/e2e`. `tests/cloud` runs the cloud packages against emulators (`make cloud-up && make test-cloud`)
- `bin/`: Build artifacts (not committed to git)
- `docs/`: Documentation
- `deploy/laravel-cloud/`: Laravel Cloud runbook
- `examples/`: Example usage and configurations

### Database Migrations

- A schema change needs a migration in `internal/repositories/mysql/migrations` and in `internal/repositories/postgres/migrations`, each with an `up` and a `down` file.
- The version before must keep working on the new schema, because it runs next to the new one during an update and people go back to it. Add tables, columns with a default and values. Remove or rename something only in the release after the one that stopped using it.
- A migration that was released does not change. Add another one.

### Architecture and Main Libraries

Read [Architecture](https://docs.uranus.com.br/fuse/architecture/) for how the engine works, and the
[ADRs](adr/README.md) for why. Two diagrams help: [the parts of the engine](images/architecture.svg)
and [the life of a run](images/workflow-execution.svg).

| Part | Library |
| ---- | ------- |
| Actor model | [ergo.services](https://docs.ergo.services/) |
| Dependency injection | [uber-go/fx](https://github.com/uber-go/fx) |
| Command line | [cobra](https://github.com/spf13/cobra) |
| HTTP routing | [gorilla/mux](https://github.com/gorilla/mux) |
| Logging | [zerolog](https://github.com/rs/zerolog) |
| API docs | [swag](https://github.com/swaggo/swag) |
| Tests | [testify](https://github.com/stretchr/testify) and [gotestsum](https://github.com/gotestyourself/gotestsum) |
| Lint | [golangci-lint v2](https://golangci-lint.run/) |

### Coding Style

- Follow standard Go conventions and [Effective Go](https://golang.org/doc/effective_go)
- Use meaningful variable and function names
- Write comprehensive comments for public APIs
- Keep functions focused and small
- Use interfaces to enable modularity

### Commit Messages

- Use the imperative mood ("Add feature" not "Added feature")
- Keep the first line under 50 characters
- Reference issues and pull requests where appropriate
- Consider using conventional commits format:
  - `feat:` for new features
  - `fix:` for bug fixes
  - `docs:` for documentation changes
  - `style:` for formatting changes
  - `refactor:` for code refactoring
  - `test:` for adding or modifying tests
  - `chore:` for maintenance tasks

On `main`, the type also decides the next version: see [How a version is made](VERSIONS.md#how-a-version-is-made).

## AI-assisted and agentic contributions

AI coding tools and agents are welcome. The person who opens the pull request is the author and is responsible for every line in it, whatever wrote it.

1. **Understand what you submit.** You must be able to explain each change in review without asking the tool. If you can't, don't open the PR.
2. **Run the quality gate yourself.** `make lint && make build && make test` must pass locally. Never skip, disable or weaken a test to get green.
3. **Keep PRs small and focused.** One change per PR. No drive-by refactors, reformatting or renamed files that the change doesn't need.
4. **No invented facts.** Don't cite files, functions, issues, flags or benchmarks that don't exist. Check every reference.
5. **No filler.** Write PR descriptions, issues, comments, commit messages and docs plainly and briefly:
   - no "Generated by" footers, AI signatures, AI co-author lines or emoji, also in the message of a squash merge;
   - no em dashes (—); use a colon, comma or a new sentence;
   - no marketing words ("seamless", "robust", "comprehensive", "leverage") or restating the diff line by line;
   - say what changed and why, and how you tested it.
6. **Tests prove behavior.** New tests must fail without your change and pass with it. Don't add tests that only assert the implementation's shape.
7. **Follow the architecture.** Read `AGENTS.md`, `.agents/rules/` and the ADRs in `docs/adr/` before changing structure. Decisions that are costly to reverse need an ADR.
8. **No secrets or private data** in prompts, code, logs or fixtures.
9. **Disclose large generated changes.** If most of a PR was produced by an agent, say so in one line in the description.
10. **Name branches after the change.** Use `feat/`, `fix/`, `docs/`, `refactor/`, `test/` or `chore/` and a short description, never the name of an AI tool or a session (`claude/...`, `cursor/...`), even when the tool suggests it.

Maintainers may close PRs that ignore these rules without a detailed review.

## Submitting Changes

1. Make sure your code passes all tests and linting
2. Update documentation if necessary
3. Push your changes to your fork
4. Submit a pull request to the main repository
5. Ensure the CI/CD pipeline passes

## Pull Request Process

1. Update the relevant documentation in `docs/` with details of your changes
2. Add or update tests for any new functionality
3. Ensure your PR passes all CI checks
4. Wait for review and address any feedback

## Definitions

- **Node**: A single step in a workflow that can execute logic and validate its configuration
- **NodeProvider**: Component responsible for creating and managing nodes
- **Workflow**: Complete automation definition containing nodes and edges
- **Edge**: Connection between nodes, optionally with conditional logic
- **WorkflowEngine**: Component that orchestrates workflow execution
- **Schema**: Definition of structure for workflows, enabling validation

## License

By contributing to FUSE, you agree that your contributions will be licensed under the [Apache License 2.0](../LICENSE).

## Questions and Support

If you have questions or need support, please open an issue on GitHub or reach out to the maintainers.

Thank you for contributing to FUSE!
