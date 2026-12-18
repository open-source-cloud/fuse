# 0040. MySQL as a second durable persistence driver

- Status: Accepted
- Date: 2026-12-17
- Deciders: FUSE maintainers

## Context and Problem Statement

Durable persistence has only one SQL backend, PostgreSQL (`internal/repositories/postgres`).
Many teams already run MySQL, and some managed platforms (Laravel Cloud among them) offer MySQL
next to Postgres. The repository interfaces in `internal/repositories` already hide the storage
engine, so the question is how to add MySQL without weakening the guarantees the PostgreSQL
driver gives (atomic claims, append-only journal, encrypted secrets) and without forking the
domain code.

## Decision Drivers

- Same repository interfaces and behavior as the PostgreSQL driver; nothing above the
  repository layer may know which SQL engine is in use.
- Safe multi-node claiming (`FOR UPDATE SKIP LOCKED`).
- A normalized schema: no JSON or array columns.
- No new runtime dependencies beyond a SQL driver; migrations stay embedded and run on start.

## Considered Options

- A sibling `internal/repositories/mysql` package on `database/sql` + go-sql-driver/mysql,
  with its own embedded migrations
- A query-builder or ORM layer shared by both engines
- Running MySQL through a PostgreSQL wire-compatible proxy

## Decision Outcome

Chosen option: **a sibling `mysql` package**, because it keeps each driver's SQL explicit and
idiomatic for its engine, matches how the PostgreSQL driver is written, and adds only one
dependency. `DB_DRIVER=mysql` selects it; `DB_MYSQL_DSN` (falling back to `DATABASE_URL`)
accepts a go-sql-driver DSN or a `mysql://` URL. MySQL 8.0.19 or newer is required
(`SKIP LOCKED` and the `INSERT ... AS new ON DUPLICATE KEY UPDATE` row alias).

Engine differences and how they are handled:

| PostgreSQL | MySQL driver |
|---|---|
| `SMALLINT[]` parent threads, `TEXT[]` credential fields and API key scopes | Child tables `journal_entry_parent_threads`, `credential_fields` and `api_key_scopes` |
| `ENUM` types | Inline `ENUM` columns |
| `TIMESTAMPTZ` | `DATETIME(6)`, session `time_zone` forced to UTC |
| `UPDATE ... RETURNING` for workflow and signal claims | `SELECT ... FOR UPDATE SKIP LOCKED` then `UPDATE` in one transaction |
| `ON CONFLICT` | `ON DUPLICATE KEY UPDATE`; a duplicate signal key is detected by error 1062 |
| `JSONB` signal payload | Opaque `LONGBLOB`; the database never reads into it |
| `LISTEN/NOTIFY` fast pickup | Not available; HA nodes rely on the periodic claim sweep |
| READ COMMITTED (default) | READ COMMITTED set per session; deadlocked transactions are retried |

### Consequences

- Good: FUSE runs on MySQL with the same API, HA claiming and encrypted secret store.
- Good: the MySQL schema has no JSON or array columns.
- Bad: two migration sets must evolve together; every schema change now needs a PostgreSQL and a
  MySQL migration.
- Bad: on MySQL, HA failover pickup waits for the next claim sweep
  (`HA_CLAIM_SWEEP_INTERVAL`) instead of reacting to `NOTIFY`.
- Neutral: CI runs the MySQL repository tests against a MySQL 8.4 service (`make test-mysql`).

## Pros and Cons of the Options

### Sibling `mysql` package

- Good: explicit SQL per engine, easy to review, same shape as the PostgreSQL driver.
- Bad: some duplication between the two packages.

### Shared query builder or ORM

- Good: one code path for both engines.
- Bad: a new abstraction layer and dependency; dialect gaps (claims, upserts, arrays) would still
  need per-engine branches.

### PostgreSQL wire-compatible proxy

- Bad: adds an operational component and does not give real MySQL semantics.

## More Information

- Driver: `internal/repositories/mysql`, schema in `migrations/`: `000001` covers PostgreSQL
  migrations 000001 to 000011, and each later migration mirrors one PostgreSQL migration
  (`000002` API keys = 000012, `000003` workflow signals = 000013).
- Wiring: `internal/app/di/database.go`, `repos.go`, `idempotency.go`, `secrets.go`.
- Related: [ADR-0003](0003-in-memory-repositories-by-default.md) (in-memory by default),
  [ADR-0018](0018-high-availability-and-clustering.md) (workflow claims), [ADR-0031](0031-settings-secrets-and-environments.md)
  (secret store), [ADR-0034](0034-api-keys-for-the-http-api.md) (API keys),
  [ADR-0035](0035-cross-replica-signal-delivery.md) (signal queue).
