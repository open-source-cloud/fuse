# Docker Compose setup

Everything Docker needs is in one `docker-compose.yml`, split into profiles. For Kubernetes, see
[DEPLOYMENT.md](DEPLOYMENT.md) and [`deploy/helm/fuse/`](../deploy/helm/fuse/).

| Profile | What it starts | Command |
| --- | --- | --- |
| `infra` | PostgreSQL, S3 (rustfs) and etcd, for an engine on the host | `make infra-up` |
| `mysql` | MySQL 8.4 | `make mysql-up` |
| `ha` | Three engine nodes built from source, behind a load balancer | `make ha-up` |
| `e2e` | Three nodes from the `fuse-app:test` image, on PostgreSQL | `make e2e-up` |
| `e2e-mysql` | The same on MySQL | `make e2e-up E2E_DB_DRIVER=mysql` |
| `cloud` | Emulators of AWS, GCP and Azure | `make cloud-up` |

Each `-up` target has a `-down` that stops the containers and removes the volumes.

## End-to-end tests

```bash
make e2e-local                        # build the image, run every E2E test, tear down
make e2e-local E2E_DB_DRIVER=mysql    # the same on MySQL
```

With a stack that is already up, run one part: `make e2e-test`, `make e2e-multinode` or
`make e2e-restart`, which kills a node in the middle of a workflow.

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
