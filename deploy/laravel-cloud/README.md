# Deploying FUSE on Laravel Cloud

This runbook deploys the engine as a Go application on [Laravel Cloud](https://cloud.laravel.com).
It targets a single replica first; read [Scaling beyond one replica](#scaling-beyond-one-replica)
before raising the replica count.

## What Laravel Cloud expects from a Go app

- A build command that produces a binary; the platform starts it with the start command.
- An HTTP listener on `PORT`, reachable over **IPv6**. FUSE listens on every interface by
  default (`HOST` empty). Do not set `HOST=0.0.0.0`: in Go that binds IPv4 only and the
  platform cannot reach the app.
- Graceful shutdown on `SIGTERM` within the environment's shutdown timeout
  (`SHUTDOWN_TIMEOUT`, default 30s).
- Attached resources are injected as environment variables (`DATABASE_URL`, `REDIS_URL`,
  `AWS_*`). FUSE reads `DATABASE_URL` directly when `DB_POSTGRES_DSN` is unset.

## Application settings

| Setting | Value |
| --- | --- |
| Repository | `open-source-cloud/fuse` (repository root, no root directory) |
| Serving mode | Process |
| Build command | `bash scripts/laravel-cloud-build.sh` |
| Deploy command | `./app migrate` |
| Start command | `./app server` |
| Readiness probe | `GET /readyz` |
| Liveness probe | `GET /healthz` |
| Hibernation (Scale-to-Zero) | Off: in-memory actors, timers and sleeps do not survive it |
| Edge cache | Bypass: every response is dynamic |

The build script generates the Swagger package under `docs/` (git-ignored) and then builds a
static `./app` binary. A plain `go build ./cmd/fuse` fails on a fresh clone without it.

## Resources

| Resource | Needed | Notes |
| --- | --- | --- |
| Serverless Postgres | Yes | Attach the database to the environment; it injects `DATABASE_URL`. Use the direct (non-pooled) endpoint: the engine relies on `LISTEN/NOTIFY`, which a transaction-mode pooler breaks. |
| Object storage bucket | Later | For externalized payloads ([ADR-0019](../../docs/adr/0019-object-store-payload-externalization.md)). Map the injected `AWS_*` variables to `OBJECT_STORE_S3_*`. |
| Valkey | No | Not used by the engine yet. |

## Environment variables

| Variable | Value | Why |
| --- | --- | --- |
| `DB_DRIVER` | `postgres` | Durable repositories instead of in-memory |
| `HA_ENABLED` | `true` | Workflow claims, heartbeats and failover through Postgres ([ADR-0018](../../docs/adr/0018-high-availability-and-clustering.md)) |
| `CLUSTER_ENABLED` | `false` | Replicas cannot reach each other over TCP on Laravel Cloud, so the ergo mesh is off |
| `LOG_FORMAT` | `json` | Structured logs in the platform log viewer |
| `FUSE_ENVIRONMENT` | `staging` or `production` | Selects the settings environment ([ADR-0031](../../docs/adr/0031-settings-secrets-and-environments.md)) |
| `SECRETS_DRIVER`, `SECRETS_ENCRYPTION_KEY` | as needed | Set before storing real credentials |

`PORT` and `DATABASE_URL` are provided by the platform; do not set them.

## Access control

The engine has no API authentication yet (planned: API keys). Until then, protect any
public environment with the environment's HTTP basic authentication and do not store
production secrets in it.

## Scaling beyond one replica

The engine runs on more than one replica. Workflow ownership works across replicas through
Postgres claims (`HA_ENABLED=true`), and signals that arrive over HTTP reach the replica that
runs the workflow through the `workflow_signals` table (#103):

- `POST /v1/workflows/{workflowID}/execs/{execID}` (async function results)
- `POST /v1/awakeables/{awakeableID}/resolve`

A signal that lands on the replica running the workflow is delivered at once; otherwise the
owning replica picks it up within `SIGNALS_POLL_INTERVAL` (default `1s`). A retried request
with the same execution or awakeable is accepted once.

Keep `HA_ENABLED=true` and leave `HA_NODE_ID` empty so each replica uses its hostname.

The multi-node E2E test covers it:

```bash
docker compose --profile e2e up -d --wait
make e2e-multinode
```

## Region

There is no South America region. `us-east-1` or `us-east-2` are the closest (about 120 ms
from Brazil).
