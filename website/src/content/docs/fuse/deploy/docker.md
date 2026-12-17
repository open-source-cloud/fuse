---
title: Docker
description: Run Fuse as a container, alone or with PostgreSQL, S3 and etcd.
---

Fuse ships as a small distroless image on Docker Hub:
[`uranustechnologies/fuse`](https://hub.docker.com/r/uranustechnologies/fuse).

## Run the image

```bash
docker run --rm -p 9090:9090 uranustechnologies/fuse:latest
```

The API is now on `http://localhost:9090`, with state in memory. Follow the
[Quickstart](/fuse/quickstart/) from step 2 to send it a workflow.

## Build from source

From a clone of the repository:

```bash
make dkb   # builds the image fuse-app:dev
make dkx   # runs it on port 9090
```

## With its dependencies

The repository has one `docker-compose.yml` with profiles:

| Command | What starts |
| ------- | ----------- |
| `make infra-up` | PostgreSQL, an S3-compatible store (rustfs) and etcd. Run Fuse on your host against them with `make run`. |
| `make ha-up` | The same infrastructure plus three Fuse nodes in a cluster, built from source. `make ha-down` stops it. |
| `docker compose --profile e2e up` | Three nodes from a pre-built image, with migrations applied first. |

## Configuration

Fuse is configured with environment variables. The ones you usually set in a container:

| Variable | Purpose |
| -------- | ------- |
| `PORT` | HTTP port (default `9090`). |
| `DB_DRIVER` | `memory` (default) or `postgres`. |
| `DB_POSTGRES_DSN` | PostgreSQL connection string. Falls back to `DATABASE_URL`, which most platforms set for you. |
| `OBJECT_STORE_DRIVER` | Where large payloads go: `memory` (default), `filesystem` or `s3`. |
| `OBJECT_STORE_FS_BASE_PATH` | Folder for the file system store. Use an absolute path on a mounted volume in production. |
| `LOG_FORMAT` | `json` (default) or `console` for readable local logs. |

With PostgreSQL, run the migrations once before starting the server: `fuse migrate`.

For Kubernetes, see [Kubernetes](/fuse/deploy/kubernetes/).
