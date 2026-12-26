# Deploying FUSE on Kubernetes

FUSE ships a Helm chart under [`deploy/helm/fuse/`](../deploy/helm/fuse/). It targets any CNCF-compatible cluster (EKS, GKE, AKS, on-prem, etc.); wire your own Ingress or cloud load balancer in front of the Service.

For a cloud without Kubernetes, there are step by step tutorials for
[AWS, Google Cloud, Azure and DigitalOcean](deploy/README.md).

## Prerequisites

- Kubernetes 1.24+ (typical; align with your platform)
- Helm 3
- A container image (chart default: `uranustechnologies/fuse` on Docker Hub — override `image.repository` / `image.tag` in `values.yaml`)
- **Registry layout:** the app image and the Helm chart are **different** repositories. Images: `docker.io/<org>/fuse:<tag>`. Chart (OCI): `docker.io/<org>/fuse-chart:<chart-version>`. Installing by OCI pulls only the chart; the chart still references the image above.

## Install

From the repository root:

```bash
helm install fuse ./deploy/helm/fuse \
  --namespace fuse --create-namespace \
  --set image.tag=<your-tag>
```

### Install from OCI (Docker Hub)

After a release, the chart is published as an OCI artifact (not the container image):

```bash
helm install fuse oci://docker.io/uranustechnologies/fuse-chart \
  --version <chart-version> \
  --namespace fuse --create-namespace
```

Pin `image.tag` to the same application version if you do not rely on chart defaults.

See `deploy/helm/fuse/values.yaml` for all options.

## Modes: `standalone` vs `cluster`

| `values.yaml` `mode` | Workload | Use case |
| -------------------- | -------- | -------- |
| `standalone` (default) | `Deployment` | Single-process style HTTP server; scale with `replicaCount` only when you understand data placement (see HA below). |
| `cluster` | `StatefulSet` | Ergo clustering: inter-node acceptor port (`cluster.acceptorPort`, default `15000`), headless Service, shared `cluster.cookie` for cluster auth. |

Switch mode:

```yaml
mode: cluster
replicaCount: 3
cluster:
  enabled: true
  cookie: "replace-with-a-long-random-secret"
```

**Secrets:** set `cluster.cookie` (and any registry credentials) via Helm values from a secret manager or `helm install --set-file` / external secrets operator—do not commit real cookies.

### Cluster discovery: `static` vs `etcd` (cluster mode)

| `cluster.discoveryMode` | Peer list | Autoscale (HPA) |
| ----------------------- | --------- | ----------------- |
| `static` (default) | Helm generates `CLUSTER_PEER_NODES` from fixed `replicaCount` | Not supported (chart fails if `autoscaling.enabled` is true) |
| `etcd` | [ergo etcd registrar](https://docs.ergo.services/networking/service-discovering); peers from the nodes registered there | Supported via `autoscaling` values (BYO etcd) |

Common env vars in cluster mode:

- `CLUSTER_HEADLESS_SERVICE_FQDN` — headless Service DNS suffix (`<fullname>-headless.<namespace>.svc.cluster.local`) for stable ergo node names.
- **Static:** `CLUSTER_PEER_NODES` — comma-separated ergo node names for all StatefulSet ordinals, matching `fuse-<POD_NAME>@<POD_NAME>.<headless FQDN>`.
- **Etcd:** `CLUSTER_DISCOVERY_MODE=etcd`, `CLUSTER_ETCD_CLUSTER`, and `CLUSTER_ETCD_ENDPOINTS` (comma-separated client URLs, e.g. `http://etcd-client:2379`). Optional: mount endpoints from a Kubernetes Secret via `cluster.etcd.existingSecret` / `cluster.etcd.existingSecretKey` in `values.yaml` instead of putting URLs in the ConfigMap.

Example (etcd discovery + HPA):

```yaml
mode: cluster
cluster:
  enabled: true
  cookie: "replace-with-a-long-random-secret"
  discoveryMode: etcd
  etcd:
    cluster: fuse-prod
    endpoints:
      - "http://etcd-client.etcd.svc.cluster.local:2379"
autoscaling:
  enabled: true
  minReplicas: 2
  maxReplicas: 10
  targetCPUUtilizationPercentage: 80
```

You must run a reachable **etcd** cluster yourself, version **3.6 or newer**; the chart does not deploy etcd. Fuse does not start with an older etcd, and says so in the error. Secure etcd with TLS and ACLs in production.

A node that dies without shutting down keeps its name in etcd until its lease ends (`CLUSTER_ETCD_LEASE_TTL_SEC`, 10 seconds by default). Until then, a node that starts with the same name stops with `unable to register node: resource is taken`, so it needs a restart policy. Kubernetes has one by default.

### Without Helm

For non-Helm deployments, set variables so peer names match each node’s actual ergo name (`CLUSTER_NODE_NAME` is only used when it contains `@`; otherwise the node name is derived from `POD_NAME` + `CLUSTER_HEADLESS_SERVICE_FQDN` or `POD_IP`). For etcd discovery, set `CLUSTER_ETCD_ENDPOINTS` and use the same application name (`fuse_app`) across nodes.

The other discovery modes (`database`, `dns`, `redis`) are described below. The chart does not set them.

## Several replicas on container platforms

Start with this on every replica. It needs no network between them and no extra service:

```bash
HA_ENABLED=true
DB_DRIVER=mysql            # or postgres, the same database for all
OBJECT_STORE_DRIVER=s3     # the same bucket for all
```

Any replica can then take any request, and when one dies the others take over its workflows after
`HA_LEASE_TIMEOUT` (30s). A cancel or a result that lands on another replica waits for the next poll
of the database, up to `SIGNALS_POLL_INTERVAL` (1s).

To remove that wait, let the replicas tell each other. Pick a mode by what the platform allows:

| Platform | Replicas reach each other? | Use |
| --- | --- | --- |
| Kubernetes (EKS, GKE, AKS, DOKS) | Yes, by pod IP | `database`, or `dns` with a headless Service |
| AWS ECS and Fargate (`awsvpc`) | Yes, by task IP, when the security group allows the port ([docs](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/service-discovery.html)) | `database`, or `dns` with Cloud Map |
| Google Cloud Run worker pools | Yes, with Direct VPC ingress ([docs](https://docs.cloud.google.com/run/docs/configuring/vpc-direct-vpc)) | `database`. A worker pool has no public URL |
| Google Cloud Run services | No | `redis`, or no discovery |
| Azure Container Apps | Not officially supported ([discussion](https://github.com/microsoft/azure-container-apps/issues/531)) | `redis`, or no discovery |
| DigitalOcean App Platform | No, clustering is not supported ([limits](https://docs.digitalocean.com/products/app-platform/details/limits/)) | `redis`, or no discovery |
| Laravel Cloud | No | `redis`, or no discovery |
| Virtual machines, Docker Compose | Yes | `database` |

These modes were tested with containers on one machine, not on each of these clouds.

```bash
CLUSTER_ENABLED=true

# Nodes find each other through the database they already share
CLUSTER_DISCOVERY_MODE=database
CLUSTER_COOKIE=<a long random secret, the same for all>

# Or through a name with one A record per node
CLUSTER_DISCOVERY_MODE=dns
CLUSTER_DNS_NAME=fuse.internal.example
CLUSTER_COOKIE=<a long random secret, the same for all>

# Or through Valkey or Redis, with no connection between nodes
CLUSTER_DISCOVERY_MODE=redis
CLUSTER_REDIS_URL=redis://user:password@host:6379   # falls back to REDIS_URL
```

- `database` and `dns` need TCP port `CLUSTER_ACCEPTOR_PORT` (15000) open between replicas. The
  traffic is not encrypted, so keep it on a private network.
- A replica finds its own address. If the others cannot reach it there, set `CLUSTER_ADVERTISE_HOST`.
- With Redis, use a separate `CLUSTER_REDIS_CHANNEL` for each environment that shares the server.
- If discovery or Redis fails, work still arrives through the database.
- `HA_NODE_ID` must differ between replicas. Leave it empty unless each replica can get its own value.
- Each replica opens up to `DB_MAX_OPEN_CONNS` (25) connections. Four replicas can fill a PostgreSQL
  with the default limit of 100, so lower it or raise the limit of the database.
- On Cloud Run, choose instance-based billing and at least one instance: workflows run outside
  requests. It gives 10 seconds to stop, so set `SHUTDOWN_TIMEOUT` below that.

## Configuration and probes

Environment variables are injected from a ConfigMap (`values.yaml` key `env`). Defaults include `LOG_LEVEL`, `SHUTDOWN_TIMEOUT`.

Probes (defaults in `values.yaml`):

- **Liveness:** `GET /health` on the HTTP port  
- **Readiness:** `GET /readyz` on the HTTP port, 503 until the node can start workflows and reach its database  

Tune `initialDelaySeconds`, `resources`, and `affinity` for your SLOs.

## Secrets

`SECRETS_DRIVER` picks where `{{secret:NAME}}` and credentials are read from
([ADR-0031](adr/0031-settings-secrets-and-environments.md)):

| Driver | Where the values live |
| --- | --- |
| `memory` (default) | The process, seeded from `FUSE_SECRET_<NAME>` variables. For development |
| `postgres`, `mysql` | The Fuse database, encrypted with `SECRETS_ENCRYPTION_KEY` (a base64 key of 32 bytes) |
| `vault` | HashiCorp Vault or OpenBao, in a KV version 2 engine. Read-only |
| `infisical` | An Infisical project. Read-only |
| `aws-secrets-manager` | AWS Secrets Manager. Read-only |
| `aws-parameter-store` | AWS Systems Manager Parameter Store. Read-only |
| `gcp-secret-manager` | Google Cloud Secret Manager. Read-only |
| `azure-key-vault` | Azure Key Vault. Read-only |

With the read-only ones, you create and rotate values in the external service, and Fuse only reads them. A
value is kept in memory for `SECRETS_CACHE_TTL` (`30s`), so a rotated secret reaches new runs within
that time. When the service cannot be reached and the value is not in memory, the workflow step that needs it fails.

With every driver, a name that the chosen place does not have is looked up in the `FUSE_SECRET_<NAME>`
variables, in the environment `FUSE_ENVIRONMENT`. So you can move secrets one by one. When both have it, the
chosen place wins. A secret deleted there is read from its variable again: remove the variable too. An error,
such as a wrong `SECRETS_ENCRYPTION_KEY`, does not use the variable.

With an external service, the names of environments, secrets and credentials may only have letters,
digits and `_ . @ + = -`. Any other name is refused before the service is asked, so a workflow cannot
use a name such as `../staging/API_KEY` to read another environment.

### Vault

A secret is at `<mount>/<prefix>/<environment>/<NAME>` under the key `value`. A credential is one
secret at `<mount>/<prefix>/<environment>/cred/<id>`, with one key per field:

```bash
vault kv put secret/fuse/production/API_KEY value=...
vault kv put secret/fuse/production/cred/smtp host=... user=... password=...
```

The token needs only `read` on `<mount>/data/<prefix>/*`.

| Variable | Value |
| --- | --- |
| `VAULT_ADDR`, `VAULT_NAMESPACE`, `VAULT_CACERT` | Read by the Vault client as usual |
| `VAULT_TOKEN` | A fixed token. Fuse does not renew it, so prefer one of the next two |
| `SECRETS_VAULT_ROLE_ID`, `SECRETS_VAULT_SECRET_ID` | Sign in with AppRole |
| `SECRETS_VAULT_KUBERNETES_ROLE` | Sign in with the service account of the pod |
| `SECRETS_VAULT_MOUNT` | `secret` by default |
| `SECRETS_PREFIX` | `fuse` by default |

### Infisical

Create a machine identity with Universal Auth and give it read access to the project. A secret is in
the folder `SECRETS_INFISICAL_PATH`, and a credential is the folder `cred/<id>` inside it, with one
secret per field.

| Variable | Value |
| --- | --- |
| `SECRETS_INFISICAL_PROJECT_ID` | The project |
| `SECRETS_INFISICAL_CLIENT_ID`, `SECRETS_INFISICAL_CLIENT_SECRET` | The machine identity |
| `SECRETS_INFISICAL_PATH` | `/` by default |
| `SECRETS_INFISICAL_ENVIRONMENTS` | Which Infisical environment each Fuse environment reads, as in `default:prod,production:prod`. One that is not listed has the same name in both |
| `SECRETS_INFISICAL_SITE_URL` | Only for a self-hosted server |

### AWS, Google Cloud and Azure

Fuse uses the identity of the machine it runs on, the way each cloud's own tools do: an IAM role, a
workload identity or a managed identity. No key is needed inside that cloud. Outside it, set the
usual variables, such as `AWS_ACCESS_KEY_ID`, `GOOGLE_APPLICATION_CREDENTIALS` or `AZURE_CLIENT_ID`.

Where the secret `API_KEY` and the credential `smtp` of the environment `production` live:

| Driver | Secret | Credential |
| --- | --- | --- |
| `aws-secrets-manager` | `fuse/production/API_KEY` | `fuse/production/cred/smtp` |
| `aws-parameter-store` | `/fuse/production/API_KEY` | `/fuse/production/cred/smtp/<field>`, one per field |
| `gcp-secret-manager` | `fuse--production--API_KEY` | `fuse--production--cred--smtp` |
| `azure-key-vault` | `fuse--production--API-KEY` | `fuse--production--cred--smtp` |

- Except in Parameter Store, a credential is one secret with a JSON object, as in
  `{"host": "...", "user": "...", "password": "..."}`.
- Google and Azure allow fewer characters. A `.` becomes `_` on Google, and `_` and `.` become `-` on
  Azure. An environment name with one of those characters, or with `--`, is refused there, because two
  environments could end up with the same name.
- `fuse` is `SECRETS_PREFIX`.

| Driver | Settings | Permission |
| --- | --- | --- |
| `aws-secrets-manager` | `AWS_REGION` | `secretsmanager:GetSecretValue` on `secret:fuse/*`, and `kms:Decrypt` with your own key |
| `aws-parameter-store` | `AWS_REGION` | `ssm:GetParameter` on `parameter/fuse/*`, and `kms:Decrypt` with your own key |
| `gcp-secret-manager` | `SECRETS_GCP_PROJECT` | Secret Manager Secret Accessor on the project. Granted per secret, a missing one answers as forbidden and the `FUSE_SECRET_*` value is not used |
| `azure-key-vault` | `SECRETS_AZURE_VAULT_URL` | Key Vault Secrets User |

## Running on AWS with a role

On AWS, Fuse can use the IAM role of its ECS task, EKS pod or EC2 instance, with no access keys. AWS
renews the credentials of a role every few hours, and Fuse follows without a restart.

| Part | How to use the role |
| --- | --- |
| File storage (`OBJECT_STORE_DRIVER=s3`) | Leave `OBJECT_STORE_S3_ACCESS_KEY` and `OBJECT_STORE_S3_SECRET_KEY` unset |
| Secrets (`aws-secrets-manager`, `aws-parameter-store`) | Nothing to set |
| Nodes for S3, SQS and SNS, and the SQS trigger | `CLOUD_ALLOW_AMBIENT_CREDENTIALS=true`, and no credential in the workflow |

The switch in the last row is off by default, because it lets everyone who can save a workflow use the
role. See [cloud packages](packages/cloud.md#credentials) before you turn it on.

Keys win over the role: check that `AWS_ACCESS_KEY_ID` is not set either. The database still uses the
user and password of its connection string. Signing in to RDS with a role is not supported.

### Settings

```bash
AWS_REGION=us-east-1
OBJECT_STORE_DRIVER=s3
OBJECT_STORE_S3_BUCKET=my-fuse-bucket
```

- Leave `OBJECT_STORE_S3_ENDPOINT` unset. Fuse then uses AWS S3 in the region, over TLS.
- Fargate and EKS roles for service accounts set `AWS_REGION` by themselves. Set it yourself elsewhere.
- Create the bucket first. Fuse creates a missing one only when the role has `s3:CreateBucket`.

### Permissions

The file storage needs this policy:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::my-fuse-bucket"},
    {
      "Effect": "Allow",
      "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload"],
      "Resource": "arn:aws:s3:::my-fuse-bucket/*"
    }
  ]
}
```

Add only what you use:

| For | Actions |
| --- | --- |
| A bucket encrypted with your own KMS key | `kms:GenerateDataKey` and `kms:Decrypt` on the key |
| Secrets | See [the table above](#aws-google-cloud-and-azure) |
| SQS trigger | `sqs:ReceiveMessage`, `sqs:DeleteMessage` and `sqs:ChangeMessageVisibility` on the queue |
| `sqs-send`, `sns-publish` | `sqs:SendMessage` on the queue, `sns:Publish` on the topic |
| S3 nodes | `s3:GetObject`, `s3:PutObject` and `s3:ListBucket` on the buckets they use |

### Where the role goes

- **ECS (Fargate or EC2):** put it in `taskRoleArn` of the task definition. `executionRoleArn` is another
  role: ECS uses it to pull the image and write logs, and Fuse never sees it.
- **EKS, role for the service account (IRSA):** annotate the service account of the chart.

  ```yaml
  serviceAccount:
    annotations:
      eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/fuse
  objectStore:
    driver: s3
    s3Bucket: my-fuse-bucket
    s3Region: us-east-1
  ```

- **EKS Pod Identity:** install the Pod Identity agent and associate the role with the namespace and the
  service account of the chart. No annotation is needed. Set `AWS_REGION` in `env` of the chart.
- **EC2:** attach an instance profile. Docker with a bridge network is one hop further from the
  metadata service, so set the hop limit of the instance metadata options to 2.

On EC2, an HTTP step of a workflow can also reach the metadata service and read the credentials of the
role, even with `CLOUD_ALLOW_AMBIENT_CREDENTIALS` off. Give the role only what every workflow author may
use, or run Fuse on ECS or EKS.

### When it does not work

Fuse checks the bucket when it starts, so a wrong role stops it with a message in the log:

| Message | Cause |
| --- | --- |
| `no access key is set and no AWS role was found` | The task, pod or instance has no role, or the container cannot reach the metadata service |
| `check bucket ...: Access Denied` | The role has no `s3:ListBucket` on the bucket, or the bucket belongs to another account |
| `set both the access key and the secret key` | Only one of the two is set |

## Service

Default Service type is `ClusterIP` on port `9090` (`service.port`). Expose with Ingress, Gateway API, or a cloud LB as you would for any HTTP service.

## Production and HA checklist

[What Fuse guarantees](GUARANTEES.md) says what happens when a replica or the database fails, and what each setting trades.

1. **Shared state:** For multi-replica deployments, configure PostgreSQL (`database.driver: postgres`) and S3 (`objectStore.driver: s3`) so all nodes share durable state.
2. **Discovery:** Optional. It makes replicas react faster, and the work itself always goes through the database ([ADR-0065](adr/0065-node-discovery-is-optional-and-only-carries-notices.md)).
3. **Replicas that cannot reach each other:** Set `HA_ENABLED=true` with a shared database and bucket. Triggers, cancels, retries, async results and packages then work on any replica, with no network between them. Each replica needs its own `HA_NODE_ID`; leave it empty to use the hostname.
4. **Idempotency:** Use `idempotencyKey` on trigger requests to prevent duplicate workflow executions. How long
   each kind of trigger remembers what it started is set with `IDEMPOTENCY_TTL` (HTTP, `24h`),
   `IDEMPOTENCY_CRON_TTL` (`1h`), `IDEMPOTENCY_EVENT_TTL` (`10m`) and `IDEMPOTENCY_EMAIL_TTL` (`24h`).
   A cron schedule also keeps its runs in the database, see [Cron triggers](triggers/schedule.md).
5. **Observability:** Use pod logs, structured logging (zerolog), and execution traces via the API. To send traces and metrics to Grafana Cloud or another OpenTelemetry service, see below.

### Go back to the version before

Start the program of the version before. From v0.36.0 on it leaves the tables of the newer version as they
are and logs `a newer version migrated the database`, also when a replica of the old version restarts in the
middle of an update. What only the newer version does stops working: a trigger or setting that the old one
does not know has no effect.

v0.35.1 and older do not start on a database that a newer version migrated. The error is
`no migration found for version`. Stop all replicas and restore the backup, or take the newer migrations
back with [golang-migrate](https://github.com/golang-migrate/migrate/tree/master/cmd/migrate) and the files of
the newer version. This deletes what those tables hold. From v0.36.0 to v0.35.1:

```bash
git clone --depth 1 --branch v0.36.0 https://github.com/open-source-cloud/fuse && cd fuse
# MySQL
migrate -path internal/repositories/mysql/migrations -database 'mysql://fuse:password@tcp(localhost:3306)/fuse?multiStatements=true' goto 10
# PostgreSQL
migrate -path internal/repositories/postgres/migrations -database 'pgx5://fuse:password@localhost:5432/fuse' goto 20
```

### Limits of simultaneous runs

The `concurrency` of a workflow ([API.md](API.md#limit-simultaneous-runs)) counts across all replicas
that share a database. It needs no other service. A slot freed on a replica is given out at once by
that replica. The others look every `CONCURRENCY_POLL_INTERVAL` (default `1s`), which matters when a
replica dies: its executions go on elsewhere after `HA_LEASE_TIMEOUT`, with their slots. The same
interval decides how late a [debounce](API.md#join-repeated-events) can start its execution.

Upgrade note: while old and new replicas run together, the old ones still count on their own.

## Reading the logs

At the `info` level each run writes one line when it starts and one when it ends, with the state, the
time it took and the number of steps. A step that fails adds a warning with its name and function. In
JSON those lines have the fields `workflow` and `schema`, so you can filter one run or one workflow.

The log does not hold the inputs, the results or the error text of a step: read them in the execution
trace, `GET /v1/workflows/{workflowID}/trace`. The exception is `fuse/pkg/debug/print`, which prints its
message. `LOG_LEVEL=debug` adds the requests, the messages between actors and the start of each part.

## Sending traces and metrics

| Variable | Value |
| --- | --- |
| `OTEL_ENABLED` | `true` |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf`, or `grpc` (default) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | With HTTP the base URL, for example `https://otlp-gateway-<zone>.grafana.net/otlp`. With gRPC `host:port` |
| `OTEL_EXPORTER_OTLP_HEADERS` | The key, for example `Authorization=Basic%20<token>`. Keep it in a secret |
| `OTEL_METRICS_EXPORTER` | `otlp` to send the metrics too (default `none`) |
| `OTEL_SERVICE_NAME` | Default `fuse` |
| `OTEL_RESOURCE_ATTRIBUTES` | For example `deployment.environment.name=production` |
| `OTEL_EXPORTER_OTLP_INSECURE` | gRPC only, default `true`. Set `false` for TLS |
| `METRICS_ENDPOINT_ENABLED` | `false` removes the open `/metrics` endpoint |

Inputs, outputs, prompts and the text of errors are not sent
([ADR-0020](adr/0020-observability-metrics-tracing-execution-traces.md)).

## Vertical scaling

Increase `resources.limits` / `requests` and tune worker pool sizes in application config when those knobs are exposed for your build. Roadmap Phase 3 adds concurrency and rate-limit metadata on functions/workflows.

## Uninstall

```bash
helm uninstall fuse --namespace fuse
```
