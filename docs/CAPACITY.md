# How many workflows a replica can run

These numbers come from containers on one 4 CPU machine. Use them to compare one replica with two and
to find what limits a deployment. They do not say what your server will do: run the test there, as
described at the end.

## Result

Measured on 2026-12-24 at commit `41820ef` (v0.34.0 plus the first commits of v0.35.0), with MySQL 8.4.

| Bucket delay | Workflow | One replica | Two replicas |
| --- | --- | --- | --- |
| 0 ms | 3 steps in a row | 38 per second | 62 per second |
| 0 ms | 10 steps, 4 branches | 16 per second | 29 per second |
| 25 ms | 3 steps in a row | 9 per second | 17 per second |
| 25 ms | 10 steps, 4 branches | 9 per second | 16 per second |

- **A second replica nearly doubles the work** as long as the database and the bucket keep up.
- **The time of a bucket request matters more than CPU.** The engine writes the input and the result of
  each step to the object store. With 25 ms added to each request, a replica ends 9 workflows per
  second and uses 0.16 to 0.31 of its 0.5 CPU.
- **At 25 ms the limit is starting workflows.** The rate is the same with 3 steps and with 10. A replica
  starts its workflows one at a time, and each start waits for the bucket.
- **Waiting workflows are cheap.** One replica held 1,000 sleeping workflows with 170 MB of memory,
  up from 97 MB, and almost no CPU.

## All the numbers

"Finished per second" is the median of two measurements, with the lowest and the highest. The times go
from the trigger request to the stored `finished` status, at 70% of that rate. CPU and memory are the
sum of the replicas.

| Database, bucket delay | Workflow | Replicas | Finished per second | Median time | p95 time | CPU used | Memory used |
| --- | --- | --- | --- | --- | --- | --- | --- |
| mysql, 0 ms | load-short | 1 | 38 (38 to 39) | 92 ms | 205 ms | 0.48 | 108 MB |
| mysql, 0 ms | load-parallel | 1 | 16 (16 to 17) | 183 ms | 377 ms | 0.48 | 110 MB |
| mysql, 0 ms | load-short | 2 | 62 (62 to 65) | 95 ms | 213 ms | 0.82 | 215 MB |
| mysql, 0 ms | load-parallel | 2 | 29 (29 to 30) | 285 ms | 470 ms | 0.87 | 218 MB |
| mysql, 25 ms | load-short | 1 | 9 (9 to 9) | 688 ms | 749 ms | 0.16 | 109 MB |
| mysql, 25 ms | load-parallel | 1 | 9 (9 to 9) | 1573 ms | 1902 ms | 0.31 | 111 MB |
| mysql, 25 ms | load-short | 2 | 17 (17 to 18) | 686 ms | 745 ms | 0.29 | 218 MB |
| mysql, 25 ms | load-parallel | 2 | 16 (16 to 16) | 1653 ms | 2043 ms | 0.59 | 222 MB |

One measurement of workflows that sleep for 3 minutes, all open at once:

| Database, bucket delay | Replicas | Waiting workflows | Time to start all | Memory before | Memory while waiting | CPU while waiting |
| --- | --- | --- | --- | --- | --- | --- |
| mysql, 0 ms | 1 | 1000 | 21 s | 97 MB | 170 MB | 0.00 |
| mysql, 0 ms | 2 | 1000 | 11 s | 192 MB | 275 MB | 0.01 |

## Method

- **Machine:** 4 CPUs (Intel Xeon, 2.8 GHz) and 16 GB of memory. The replicas, the database, the bucket
  and the load generator all run on it.
- **Replicas:** 0.5 CPU and 2 GB each, `HA_ENABLED=true`, clustering on through etcd, log level `info`. The rest
  are the engine's defaults.
  The CPU limit is low on purpose. With 1 CPU per replica the bucket and the database used up the
  machine, and a second replica added little (57 per second with one, 59 to 65 with two).
- **Storage:** MySQL 8.4 with its default settings, and RustFS as the S3 bucket. A proxy adds the delay to each
  request to the bucket. The database gets no added delay.
- **Load:** the generator triggers workflows on the replicas in turn and keeps 50 open per replica. After
  10 seconds it counts for 20 seconds how many end. Then it triggers at 70% of that rate for 20 seconds
  and follows about 5 workflows per second to their end.
- **Check:** at the end it reads the status of every workflow it started. The run fails if one is not
  `finished`, or if the engines report more or fewer runs than were started.
- **Workflows:** they are in [`tests/load/workflows`](../tests/load/workflows). Their steps do no real
  work, so this is the cost of the engine. A step that calls an API or a model adds its own time.

What it does not cover: a database with network delay, large inputs and outputs, API keys, more than
two replicas, and runs longer than a few minutes.

## Run it yourself

With Docker and Go:

```bash
make load-test
```

It builds the image, starts an empty stack for each case and prints the tables. Every case takes about an
hour and a half. To pick a few, build the image once and call the script:

```bash
LOAD_DATABASES=mysql LOAD_WORKFLOWS=short LOAD_WAITING="" ./scripts/load-test.sh
```

The other settings are at the top of [`scripts/load-test.sh`](../scripts/load-test.sh).

To measure replicas that are already running, use the generator alone. It needs `/metrics` and an API
without keys. It saves a workflow and starts thousands of runs, so never point it at a server in use.

```bash
go run ./tests/load -urls http://replica-1:9090,http://replica-2:9090
```
