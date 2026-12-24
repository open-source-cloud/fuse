# 0062. E2E tests on MySQL and cloud packages against emulators

- Status: Accepted
- Date: 2026-12-24
- Deciders: Gustavo Bertoi

## Context and Problem Statement

The engine runs on PostgreSQL and on MySQL ([ADR-0040](0040-mysql-persistence-driver.md)), but the
end-to-end suite only ran on PostgreSQL. Journal entries that MySQL refused were found in a deployed
engine, not in CI. The cloud packages and queue triggers ([ADR-0041](0041-queue-triggers.md)) were
only tested against in-process fakes, which do not have FIFO queues, dead letter queues or SNS
delivering to SQS. How do both get real tests in CI?

## Decision Drivers

- A pull request must show a failure, before it is merged.
- The repository is public: a pull request from a fork has no secrets, so nothing may need a login.
- The same commands work on a developer's machine.

## Considered Options

For the emulators, checked on 2026-12-24:

- **LocalStack**: since version 2026.03 the image needs an account and an auth token, in CI too. The
  last image without a token gets no more fixes.
- **Floci**: MIT, no account and no token, with images for AWS, GCP and Azure.
- **fakecloud**: AGPL-3.0, no token, AWS only.
- **Moto**: made for Python tests. As a server it covers AWS only.
- Real cloud accounts: need secrets, cost money and leave resources behind.

For MySQL: a second leg in `e2e.yml`, or a job in `ci.yml`.

## Decision Outcome

**Floci, with pinned versions**, in the `cloud` profile of `docker-compose.yml`. `make test-cloud`
runs `tests/cloud` against it. The `e2e` stacks include the AWS image, and one test there goes from
an SQS message to a workflow, to an SNS topic, to a second queue.

**The MySQL suite is a job of `ci.yml`**. `e2e.yml` is started by `workflow_run`, which always uses
the file on `main` and reports there, so it cannot check a pull request. It keeps PostgreSQL and the
release order CI, E2E, CD. The stack is the same: the `e2e-mysql` profile with
`E2E_DB_DRIVER=mysql`.

Both databases also run a test that kills the node in the middle of a workflow and checks that
another node finishes it.

### Consequences

- Good: each pull request runs the whole suite on MySQL 8.4, and the cloud packages on real protocols.
- Good: tests of a new cloud function only need a new file in `tests/cloud`.
- Bad: an emulator is not the cloud. Permissions, quotas and exact error texts are not covered.
- Bad: CI takes a few more minutes.
- Neutral: Azure Service Bus is still tested with a fake. The emulator starts a second container
  through the Docker socket for it. Signed URLs of Cloud Storage are not sent to a server, because
  the client always signs them for `storage.googleapis.com`.

## More Information

- `docker-compose.yml`, `tests/cloud/`, `tests/e2e/queue_trigger_e2e_test.go`,
  `tests/e2e/restart_e2e_test.go`, `.github/workflows/ci.yml`
- LocalStack: <https://blog.localstack.cloud/localstack-single-image-next-steps/>
- Floci: <https://github.com/floci-io/floci>
