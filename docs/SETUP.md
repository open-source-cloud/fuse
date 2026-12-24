# Running FUSE from source

To only try the engine, the Docker image in the [README](../README.md#quick-start) is faster. This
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

The migrations run when the engine starts. `make infra-down` stops the services and deletes their
data. For MySQL 8.4 use `make mysql-up`, with `DB_DRIVER=mysql` and `DB_MYSQL_DSN`.

[`.env.example`](../.env.example) lists every setting.

## With Docker

```bash
cp .env.example .env
make dkb        # builds the image fuse-app:dev
make dkx        # runs it on port 9090 with the settings in .env
```

## Three nodes

```bash
make ha-up      # builds the image and starts 3 nodes, PostgreSQL, S3, etcd and a load balancer
make ha-down    # stops them and deletes their data
```

The load balancer answers on port 9090 and the nodes on 9091, 9092 and 9093.
