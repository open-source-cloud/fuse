# Deploying Fuse on a cloud

Four step by step tutorials. Each one goes from an empty account to a Fuse server with an HTTPS address, a
database and file storage, and ends with the commands that delete everything.

| Tutorial | Runs on | Database | File storage |
| --- | --- | --- | --- |
| [AWS](aws.md) | ECS Express Mode (Fargate) | RDS for PostgreSQL | S3, with an IAM role |
| [Google Cloud](google-cloud.md) | Cloud Run | Cloud SQL for PostgreSQL | Cloud Storage, with an HMAC key |
| [Azure](azure.md) | Container Apps | Azure Database for PostgreSQL | Azure Files |
| [DigitalOcean](digitalocean.md) | App Platform | Managed PostgreSQL | Spaces |

Already on Kubernetes (EKS, GKE, AKS, DOKS or your own)? Use the [Helm chart](../DEPLOYMENT.md). For Laravel
Cloud, see its [runbook](../../deploy/laravel-cloud/README.md).

The commands were checked with the command line tool of each cloud, and the Fuse settings with local
containers. They have not been run from start to finish in a real account yet. If a step fails for you,
please [open an issue](https://github.com/open-source-cloud/fuse/issues).

## What every deployment needs

- **One container that is always on.** Fuse keeps timers and schedules in memory, so a platform that stops
  idle containers would stop them too. The tutorials keep at least one running.
- **A PostgreSQL or MySQL database**, which holds the executions. Fuse creates its tables when it starts.
- **File storage that outlives the container**, for workflow definitions and large results. Without it they
  are lost at every restart.

The tutorials use the same settings everywhere:

| Setting | Why |
| --- | --- |
| `HA_ENABLED=true` | Another replica takes over the workflows of one that stops, also during an update |
| `API_AUTH_ENABLED=true` | The address is public, so every call needs a key |
| `API_AUTH_ADMIN_KEY` | Creates the first key. Remove it afterwards |
| `SECRETS_DRIVER=postgres`, `SECRETS_ENCRYPTION_KEY` | Keeps the secrets of your workflows encrypted in the database. Keep a copy of this key: without it they cannot be read |
| `EXECUTION_RETENTION=720h` | Deletes ended executions after 30 days |
| `EXECUTION_ARCHIVE_AFTER=168h` | Moves the history of ended executions from the database to the bucket after 7 days. It can still be read ([ADR-0117](../adr/0117-journal-archive.md)) |
| `DB_MAX_OPEN_CONNS=8` | Small databases accept few connections. See [more than one replica](#more-than-one-replica) |
| `METRICS_ENDPOINT_ENABLED=false` | `/metrics` needs no key, so it is off on a public address |
| `PUBLIC_URL` | Used in the links of [approvals](../packages/approval.md) and to register webhooks |

## Check the deployment

Every tutorial leaves two variables in your terminal: `FUSE_URL` and `ADMIN_KEY`. You also need `curl` and
[`jq`](https://jqlang.org).

1. Is it up?

   ```bash
   curl "$FUSE_URL/health"
   ```

   It answers `{"message":"OK"}`.

2. Create your own key. It is shown only once, so save it:

   ```bash
   FUSE_KEY=$(curl -s -X POST "$FUSE_URL/v1/api-keys" \
     -H "Authorization: Bearer $ADMIN_KEY" -H "Content-Type: application/json" \
     -d '{"name": "me", "scopes": ["read", "write"]}' | jq -r .key)
   echo "$FUSE_KEY"
   ```

3. Save a workflow that adds two numbers:

   ```bash
   curl -X PUT "$FUSE_URL/v1/schemas/hello" \
     -H "Authorization: Bearer $FUSE_KEY" -H "Content-Type: application/json" \
     -d '{
       "id": "hello",
       "name": "Hello",
       "nodes": [
         {"id": "start", "function": "fuse/pkg/debug/nil"},
         {"id": "sum", "function": "fuse/pkg/logic/sum"}
       ],
       "edges": [
         {"id": "start-to-sum", "from": "start", "to": "sum",
          "input": [{"source": "schema", "value": [40, 2], "mapTo": "values"}]}
       ]
     }'
   ```

4. Run it, and look at the result:

   ```bash
   RUN=$(curl -s -X POST "$FUSE_URL/v1/workflows/trigger" \
     -H "Authorization: Bearer $FUSE_KEY" -H "Content-Type: application/json" \
     -d '{"schemaID": "hello"}' | jq -r .workflowId)
   sleep 2
   curl "$FUSE_URL/v1/workflows/$RUN" -H "Authorization: Bearer $FUSE_KEY"
   ```

   The status is `finished`.

To use Fuse from an AI agent, connect it to `$FUSE_URL/mcp` with the same key
([MCP server](../API.md#mcp-server)).

## More than one replica

Start with one. Add a second one when you want Fuse to keep answering while a machine fails, or when one
replica is [short of CPU](../CAPACITY.md).

Replicas share their work through the database, so they do not need to reach each other. What they need is
enough database connections. A replica uses up to `DB_MAX_OPEN_CONNS` plus one, and an update runs the old
and the new replicas side by side for a moment:

```
connections = (DB_MAX_OPEN_CONNS + 1) x replicas x 2
```

With the settings of the tutorials, one replica needs 18 and two need 36. When the database has fewer, Fuse
logs `too many clients already` or `remaining connection slots are reserved`.

## Before real use

- Use your own domain, and set `PUBLIC_URL` to it.
- Remove `API_AUTH_ADMIN_KEY` once you have your keys.
- Choose a database size with a standby, and check that its backups are on.
- Send [traces and metrics](../DEPLOYMENT.md#sending-traces-and-metrics) to your monitoring.
- Set [who to tell when a workflow fails](../FAILURE-NOTICES.md).
