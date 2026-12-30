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
| MySQL (alternative) | Optional | Instead of Postgres, set `DB_DRIVER=mysql` and `DB_MYSQL_DSN` to the attached MySQL 8 database (a `mysql://user:pass@host:3306/db` URL works). There is no `LISTEN/NOTIFY` on MySQL, so failover pickup waits for the claim sweep ([ADR-0040](../../docs/adr/0040-mysql-persistence-driver.md)). |
| Object storage bucket | Later | For externalized payloads ([ADR-0019](../../docs/adr/0019-object-store-payload-externalization.md)). Map the injected `AWS_*` variables to `OBJECT_STORE_S3_*`. |
| Valkey | No | Not used by the engine yet. |

`ocr/tesseract` is not available on Laravel Cloud, since the program it runs is only in the container
image. The PDF functions work, and `ocr/datalab` covers scans
([OCR package](../../docs/packages/ocr.md)).

The [media package](../../docs/packages/media.md) needs FFmpeg, and Chromium for `animate`. Put them on
[a machine that sleeps](#videos-on-a-machine-that-sleeps), or turn on the
[FFmpeg add-on](https://cloud.laravel.com/docs/build-add-ons) for the engine and deploy again.

## Environment variables

| Variable | Value | Why |
| --- | --- | --- |
| `DB_DRIVER` | `postgres` | Durable repositories instead of in-memory |
| `HA_ENABLED` | `true` | Workflow claims, heartbeats and failover through Postgres ([ADR-0018](../../docs/adr/0018-high-availability-and-clustering.md)) |
| `IDLE_AFTER` | `5m` (the default) | A single replica without work stops querying the database, so a serverless database can sleep ([ADR-0051](../../docs/adr/0051-idle-engine-stops-polling-the-database.md)) |
| `EXECUTION_RETENTION` | for example `720h` | Deletes ended executions, with their history and payloads, after that time. Without it they are kept forever ([ADR-0056](../../docs/adr/0056-execution-retention.md)) |
| `EXECUTION_ARCHIVE_AFTER` | for example `168h` | Moves the history of ended executions from the database to the bucket after that time, where it can still be read ([ADR-0117](../../docs/adr/0117-journal-archive.md)) |
| `CONVERSATION_RETENTION` | for example `2160h` | Deletes conversations with agents that nobody used for that long. Without it they are kept forever ([ADR-0072](../../docs/adr/0072-chat-with-agents.md)) |
| `AGENT_MEMORY_RETENTION` | for example `8760h` | Deletes what agents remember about a person when it is that old. Without it they remember forever ([ADR-0074](../../docs/adr/0074-memory-across-conversations.md)) |
| `CLUSTER_ENABLED` | `false` | Replicas cannot reach each other over TCP on Laravel Cloud, so the ergo mesh is off |
| `OBJECT_STORE_S3_REJECT_HTML` | `true` | Laravel Cloud buckets [do not accept `.html` or `.htm` files](https://cloud.laravel.com/docs/resources/object-storage#restricted-file-types) and delete them. A step that tries to save a web page fails with a clear error instead of uploading it |
| `LOG_FORMAT` | `json` | Structured logs in the platform log viewer |
| `FUSE_ENVIRONMENT` | `staging` or `production` | Selects the settings environment ([ADR-0031](../../docs/adr/0031-settings-secrets-and-environments.md)). Create it once with `PUT /v1/environments/<name>`; until then every trigger answers 400 `unknown environment` |
| `SECRETS_DRIVER`, `SECRETS_ENCRYPTION_KEY` | as needed | Set before storing real credentials. External managers such as `vault` or `aws-secrets-manager` keep them outside Fuse ([secrets](../../docs/DEPLOYMENT.md#secrets)) |
| `PUBLIC_URL` | `https://<your domain>` (with any base path) | Lets the engine register webhooks with providers such as Telegram, and build the links of [human approvals](../../docs/packages/approval.md) |
| `FAILURE_NOTIFY` | a JSON list, optional | Who to tell when a workflow without its own `onFailure` fails ([failure notices](../../docs/FAILURE-NOTICES.md)) |
| `RUN_END_NOTIFY` | a JSON list, optional | Which systems get a signed webhook when any run ends ([run end notices](../../docs/RUN-END-NOTICES.md)) |

`PORT` and `DATABASE_URL` are provided by the platform; do not set them.

## Access control

Turn on API keys ([ADR-0034](../../docs/adr/0034-api-keys-for-the-http-api.md)) in every
environment that is reachable from the internet:

| Variable | Value |
| -------- | ----- |
| `API_AUTH_ENABLED` | `true` |
| `API_AUTH_ADMIN_KEY` | a random value of at least 32 characters, as a secret; only to create the first keys |

Then create a key per caller with `POST /v1/api-keys` (admin key) or with
`fuse api-keys create <name> --scopes read,write` from a machine that can reach the
database, and remove `API_AUTH_ADMIN_KEY` once those keys exist. Platform basic auth is no
longer needed for the API; keep it only if you also want to hide `/docs`. It also asks for a
password on `/approvals/`, so the people asked to approve something cannot open their link.

AI agents connect to `/mcp` with the same keys; see the MCP section of [docs/API.md](../../docs/API.md).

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

## Videos on a machine that sleeps

A second environment of the same application can make the videos, so the engine stays small. It has
[Scale-to-Zero](https://cloud.laravel.com/docs/scale-to-zero) on: it wakes up with the first request of the engine, stays
awake while the engine asks about a video, and sleeps some minutes later. Asleep, it has no cost of compute. With one Flex
CPU, a second of vertical Full HD video took 7 to 10 seconds in all.

| Setting of the new environment | Value |
| --- | --- |
| Branch | The one of the engine |
| Build command | `bash scripts/laravel-cloud-build.sh` |
| Deploy command | None: it has no database |
| Start command | `./app media-worker` |
| Add-ons | FFmpeg and Puppeteer, which brings Chromium |
| Size | Flex, 2 GB, one replica without autoscaling |
| Scale-to-Zero | On, 2 minutes |
| Edge cache | Bypass |
| Object storage | The bucket of the engine |
| `OBJECT_STORE_DRIVER` | `s3` |
| `MEDIA_BROWSER_PATH` | `chromium` |
| `MEDIA_BROWSER_TABS` | `1`: there is one CPU |
| `MEDIA_WORKER_TOKEN` | A long random value, better as a secret of the organization |

Then give the engine the same `MEDIA_WORKER_TOKEN` and `MEDIA_WORKER_URL`, the address of the new environment, and deploy
it again.

- Deploy both at the same time: a worker that is older than the engine may not know a function.
- Anyone can wake up a public address, but gets nothing without the token. A spend alert tells you if it stays awake.

## Region

There is no South America region. `us-east-1` or `us-east-2` are the closest (about 120 ms
from Brazil).
