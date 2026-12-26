# Running FUSE from source

To only try the engine, [install it](INSTALL.md) or use the Docker image, which is faster. This
page is for working on the code. For a cluster, see [DEPLOYMENT.md](DEPLOYMENT.md).

You need Go 1.27 or later and Make. Docker is needed only for the databases and the cluster below.

## Build and run

```bash
git clone https://github.com/open-source-cloud/fuse.git
cd fuse
make swagger    # generates docs/docs.go, which the build needs and git does not keep
make run        # builds bin/fuse and starts it on port 9090 with debug logs
```

The API answers at `http://localhost:9090`, and Swagger UI at `http://localhost:9090/docs`.
Everything is kept in memory until you choose a database.

Upload an example and run it:

```bash
curl -X PUT http://localhost:9090/v1/schemas/small-test \
  -H "Content-Type: application/json" \
  -d @examples/workflows/small-test.json

curl -X POST http://localhost:9090/v1/workflows/trigger \
  -H "Content-Type: application/json" \
  -d '{"schemaID": "small-test"}'
```

## With PostgreSQL and S3

`make infra-up` starts PostgreSQL 17, S3 storage (rustfs) and etcd in Docker. The engine keeps using
memory unless you point it at them:

```bash
make infra-up

export DB_DRIVER=postgres
export DB_POSTGRES_DSN='postgres://fuse:fuse@localhost:5432/fuse?sslmode=disable'
export OBJECT_STORE_DRIVER=s3
export OBJECT_STORE_S3_BUCKET=fuse-data
export OBJECT_STORE_S3_ENDPOINT=localhost:9000
export OBJECT_STORE_S3_REGION=us-east-1
export OBJECT_STORE_S3_ACCESS_KEY=rustfsadmin
export OBJECT_STORE_S3_SECRET_KEY=rustfsadmin
export OBJECT_STORE_S3_USE_SSL=false
make run
```

On a bucket of your own, add a lifecycle rule that aborts incomplete multipart uploads after a day or
two. Large files are uploaded in parts, and a server that stops half way leaves those parts behind.

The migrations run when the engine starts. `make infra-down` stops the services and deletes their
data. For MySQL 8.4 use `make mysql-up`, with `DB_DRIVER=mysql` and `DB_MYSQL_DSN`.

[`.env.example`](../.env.example) lists every setting.

## With Docker

```bash
cp .env.example .env
make dkb        # builds the image fuse-app:dev (make dkb-media adds FFmpeg, as fuse-app:media)
make dkx        # runs it on port 9090 with the settings in .env
```

## Three nodes

```bash
make ha-up      # builds the image and starts 3 nodes, PostgreSQL, S3, etcd and a load balancer
make ha-down    # stops them and deletes their data
```

The load balancer answers on port 9090 and the nodes on 9091, 9092 and 9093.

## Compose profiles

Everything Docker needs is in one `docker-compose.yml`, split into profiles:

| Profile | What it starts | Command |
| --- | --- | --- |
| `infra` | PostgreSQL, S3 (rustfs) and etcd, for an engine on the host | `make infra-up` |
| `mysql` | MySQL 8.4 | `make mysql-up` |
| `ha` | Three engine nodes built from source, behind a load balancer | `make ha-up` |
| `e2e` | Three nodes from the `fuse-app:test` image, on PostgreSQL | `make e2e-up` |
| `e2e-mysql` | The same on MySQL | `make e2e-up E2E_DB_DRIVER=mysql` |
| `rehearsal` | Two copies from the same image, set up as in production (below) | `make rehearsal-up` |
| `cloud` | Emulators of AWS, GCP and Azure | `make cloud-up` |

Each `-up` target has a `-down` that stops the containers and removes the volumes.

## End-to-end tests

```bash
make e2e-local                        # build the image, run every E2E test, tear down
make e2e-local E2E_DB_DRIVER=mysql    # the same on MySQL
```

With a stack that is already up, run one part: `make e2e-test`, `make e2e-multinode` or
`make e2e-restart`, which kills a node in the middle of a workflow.

The e2e stacks have a mail server, [Mailpit](https://mailpit.axllent.org), that keeps every message
and delivers none. Read them at `http://localhost:8025`.

## Rehearsal of a production deployment

`make rehearsal-up` starts two copies of the `fuse-app:test` image on MySQL and S3. They have no
network between them, enforce API keys, refuse HTML in the bucket and delete old executions.
`make rehearsal-test` runs the E2E suite there, and then keeps starting workflows on both copies
while it kills one of them now and then. At the end every accepted workflow must have ended as it
should and written its row in a customer database.

```bash
docker build -t fuse-app:test .
make rehearsal-up
make rehearsal-test                                            # 5 minutes of load
make rehearsal-test REHEARSAL_DURATION=4h REHEARSAL_RATE=10    # before a release
make rehearsal-down
```

To rehearse a published image, pull it and tag it as `fuse-app:test`. The `Rehearsal` workflow does
the same on GitHub, with a duration of your choice.

## Cloud emulators

```bash
make cloud-up && make test-cloud && make cloud-down
```

The emulators are [Floci](https://github.com/floci-io/floci) images. They need no account and no
token ([ADR-0062](adr/0062-e2e-on-mysql-and-cloud-emulators.md)). Any non-empty key works:

| Provider | Address | How a workflow uses it |
| --- | --- | --- |
| AWS | `http://localhost:4566` | `endpoint` on the node or queue trigger, with `forcePathStyle` for S3 |
| GCP | `localhost:4588` | `STORAGE_EMULATOR_HOST` and `PUBSUB_EMULATOR_HOST` on the engine |
| Azure Blob | `http://127.0.0.1:4577/devstoreaccount1` | `BlobEndpoint` in the connection string |

From a container of the stack, the host is the service name, for example `http://aws:4566`.
