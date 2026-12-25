# How many workflows a replica can run

Most of these numbers come from containers on one 4 CPU machine; one section has the rates measured on a
cloud, with up to four replicas. Use them to compare one replica with more and to find what limits a
deployment. They do not say what your server will do: run the test there, as
described at the end.

## Result

Measured on 2026-12-25 with the engine of commit `be1b45d`, the release branch of v0.35.0. The bucket
takes 25 ms more per request, as a remote one would.

| Workflow | Database | One replica | Two replicas |
| --- | --- | --- | --- |
| 3 steps in a row | MySQL | 40 per second | 77 per second |
| 3 steps in a row | PostgreSQL | 58 per second | 75 per second |
| 10 steps, 4 branches | MySQL | 15 per second | 28 per second |
| 10 steps, 4 branches | PostgreSQL | 20 per second | 23 per second |

- **One replica is limited by its CPU.** It used all of its 0.5 CPU in every case, with a slow bucket and
  with a fast one.
- **A second replica added 15% to 93%.** The two replicas did not reach their CPU limit, because the
  database and the bucket share the machine with them. The test cannot show what a second replica adds
  when the storage runs elsewhere.
- **Plan for half of these rates.** At half of the rate, 10 steps took 0.5 s with the slow bucket. At 70%
  they took 8 s (median) in a test with one replica and PostgreSQL. A replica uses more CPU per workflow
  when they arrive one by one, so at 70% it has almost none left and a queue forms.
- **Waiting workflows are cheap.** At commit `c99a859`, one replica held 1,000 sleeping
  workflows with 200 MB of memory, up from 105 MB, and almost no CPU.
- **The bucket was the limit before v0.35.0.** At commit `41820ef`, with MySQL and the same 25 ms, one
  replica ended 9 workflows per second and two ended 17, with 3 steps or with 10. A replica started
  its workflows one at a time and waited for the bucket on each start.

## All the numbers

"Finished per second" is the lower of two measurements, with both in brackets. The times go from the
trigger request to the stored `finished` status, at half of the measured rate. CPU and memory are the
sum of the replicas.

| Database, bucket delay | Workflow | Replicas | Finished per second | Median time | p95 time | CPU used | Memory used |
| --- | --- | --- | --- | --- | --- | --- | --- |
| mysql, 0 ms | load-short | 1 | 32 (32 to 33) | 68 ms | 140 ms | 0.48 | 121 MB |
| mysql, 0 ms | load-parallel | 1 | 12 (12 to 13) | 151 ms | 258 ms | 0.48 | 125 MB |
| mysql, 0 ms | load-short | 2 | 56 (56 to 58) | 68 ms | 144 ms | 0.87 | 247 MB |
| mysql, 0 ms | load-parallel | 2 | 20 (20 to 22) | 153 ms | 271 ms | 0.79 | 300 MB |
| postgres, 0 ms | load-short | 1 | 41 (41 to 42) | 62 ms | 106 ms | 0.48 | 133 MB |
| postgres, 0 ms | load-parallel | 1 | 19 (19 to 21) | 91 ms | 174 ms | 0.48 | 141 MB |
| postgres, 0 ms | load-short | 2 | 72 (72 to 87) | 62 ms | 111 ms | 0.85 | 272 MB |
| postgres, 0 ms | load-parallel | 2 | 23 (23 to 25) | 117 ms | 234 ms | 0.78 | 340 MB |
| mysql, 25 ms | load-short | 1 | 40 (40 to 45) | 253 ms | 403 ms | 0.48 | 129 MB |
| mysql, 25 ms | load-parallel | 1 | 15 (15 to 18) | 542 ms | 685 ms | 0.48 | 135 MB |
| mysql, 25 ms | load-short | 2 | 77 (77 to 80) | 252 ms | 343 ms | 0.86 | 271 MB |
| mysql, 25 ms | load-parallel | 2 | 28 (28 to 29) | 519 ms | 605 ms | 0.80 | 314 MB |
| postgres, 25 ms | load-short | 1 | 58 (58 to 62) | 217 ms | 284 ms | 0.48 | 136 MB |
| postgres, 25 ms | load-parallel | 1 | 20 (20 to 24) | 496 ms | 614 ms | 0.48 | 142 MB |
| postgres, 25 ms | load-short | 2 | 75 (75 to 77) | 251 ms | 341 ms | 0.85 | 271 MB |
| postgres, 25 ms | load-parallel | 2 | 23 (23 to 24) | 588 ms | 751 ms | 0.77 | 325 MB |

One measurement, at commit `c99a859`, of workflows that sleep for 2 minutes, all open at once:

| Database, bucket delay | Replicas | Waiting workflows | Time to start all | Memory before | Memory while waiting | CPU while waiting |
| --- | --- | --- | --- | --- | --- | --- |
| mysql, 0 ms | 1 | 1000 | 18 s | 105 MB | 200 MB | 0.00 |
| mysql, 0 ms | 2 | 1000 | 7 s | 210 MB | 305 MB | 0.00 |

## On a cloud, with 1, 2 and 4 replicas

Measured on 2026-12-25 with the engine of commit `119a23d`, a release candidate of v0.35.0, on Laravel
Cloud. The replicas, the MySQL database, the bucket and the load generator run apart, over the network. Each
replica has 1 vCPU and 2 GB and up to 10 database connections, and no network to the other replicas.
The workflow is the one with 3 steps in a row.

| Replicas | Database | Highest rate without a growing queue | A queue grows at | First limit |
| --- | --- | --- | --- | --- |
| 1 | 2 GB | 40 per second | 50 per second | CPU of the replica |
| 2 | 2 GB | 80 per second | 100 per second | Not isolated; database CPU at 76% |
| 4 | 2 GB | 90 per second | 140 per second | Database CPU, at 99% |
| 4 | 4 GB | 120 per second | 160 per second | Database CPU, at 96% |

- **The second replica doubles the rate. After that the database is the limit.** With four replicas a larger
  database raised the rate from 90 to 120 per second.
- **More connections do not help a replica that has no CPU left.** One replica with 40 connections, on the
  4 GB database, ended 36 workflows per second when 50 arrived, with its CPU at 100%.
- **At these rates a run takes seconds, not milliseconds.** At half of the highest rate, or the nearest
  rate measured, half of the runs ended within 1.4 s with one replica and 1.5 s with two.
- **Past the limit nothing is lost, it waits.** All 134,193 runs ended with exactly 3 steps, and no trigger
  was refused. At 220 per second on four replicas, half of the runs took more than 54 s.

| Replicas, database | Started per second | Ended per second | Open at the end | Median time | p95 time |
| --- | --- | --- | --- | --- | --- |
| 1, 2 GB | 20 | 19.7 | 21 | 1.4 s | 1.8 s |
| 1, 2 GB | 40 | 38.7 | 99 | 1.6 s | 2.6 s |
| 1, 2 GB | 50 | 44.8 | 394 | 4.4 s | 8.4 s |
| 1, 2 GB | 60 | 36.4 | 1,771 | 23.6 s | 36.2 s |
| 2, 2 GB | 40 | 39.4 | 49 | 1.5 s | 3.6 s |
| 2, 2 GB | 80 | 78.7 | 95 | 1.6 s | 6.1 s |
| 2, 2 GB | 90 | 83.6 | 431 | 5.5 s | 12.0 s |
| 2, 2 GB | 100 | 87.2 | 884 | 4.7 s | 14.6 s |
| 2, 2 GB | 120 | 80.1 | 2,825 | 19.1 s | 32.6 s |
| 4, 2 GB | 90 | 88.6 | 103 | 1.6 s | 2.2 s |
| 4, 2 GB | 140 | 111.9 | 2,105 | 9.4 s | 20.9 s |
| 4, 2 GB | 180 | 94.1 | 6,446 | 28.5 s | 45.6 s |
| 4, 2 GB | 220 | 53.1 | 12,515 | 54.2 s | 63 s |
| 4, 4 GB | 120 | 115.2 | 357 | 2.5 s | 5.3 s |
| 4, 4 GB | 160 | 96.8 | 4,741 | 24.1 s | 40.1 s |

"Ended per second" counts the runs that ended while their rate lasted. The times are those of about two
runs per second, followed from the trigger to the stored end; runs still open after 60 s are left out,
so the slowest rows show less than the real time.

Each rate ran once, for 75 seconds. The CPU inside a replica was read only in the test with 40
connections; for the first row it is a conclusion, from the same ceiling and a database with CPU to
spare. A run of 3 steps writes 12 objects to the bucket, so a bucket that charges per write adds to
the cost of each run.

## Known limits of these numbers

- **They move between runs.** The same engine ended 29 workflows per second in one session and 21 in
  another, two hours later, in the case with 10 steps, two replicas and MySQL. Do not read a
  difference of a few workflows per second as a change in the engine. The same noise makes some cases
  above look faster with the slow bucket than with the fast one.

## Method

- **Machine:** 4 CPUs (Intel Xeon, 2.8 GHz) and 16 GB of memory. The replicas, the database, the bucket
  and the load generator all run on it.
- **Replicas:** 0.5 CPU and 2 GB each, `HA_ENABLED=true`, clustering on through etcd, log level
  `info`. The rest are the engine's defaults. The CPU limit is low on purpose: with 1 CPU per replica
  the bucket and the database used up the machine, and a second replica added almost nothing.
- **Storage:** MySQL 8.4 or PostgreSQL 17 with their default settings, and RustFS as the S3
  bucket. A proxy adds the delay to each request to the bucket. The database gets no added delay.
- **Load:** the generator triggers workflows on the replicas in turn and keeps 50 open per replica. After
  10 seconds it counts for 20 seconds how many end. Then it triggers at half of that rate for 20
  seconds and follows a few workflows per second to their end.
- **Check:** at the end it reads the status of every workflow it started. The run fails if one is not
  `finished`, or if the engines report more or fewer runs than were started.
- **Workflows:** they are in [`tests/load/workflows`](../tests/load/workflows). Their steps do no real
  work, so this is the cost of the engine. A step that calls an API or a model adds its own time.

What the container test does not cover: a database with network delay, large inputs and outputs, API keys, more than
two replicas, and runs longer than a few minutes.

## Run it yourself

With Docker and Go:

```bash
make load-test
```

It builds the image, starts an empty stack for each case and prints the tables. Every case takes about an
hour and a quarter. To pick a few, build the image once and call the script:

```bash
LOAD_DATABASES=mysql LOAD_WORKFLOWS=short LOAD_WAITING="" ./scripts/load-test.sh
```

The other settings are at the top of [`scripts/load-test.sh`](../scripts/load-test.sh).

To measure replicas that are already running, use the generator alone. It needs `/metrics` and an API
without keys. It saves a workflow and starts thousands of runs, so never point it at a server in use.

```bash
go run ./tests/load -urls http://replica-1:9090,http://replica-2:9090
```

To find the highest rate a deployment behind an address holds, use the
[k6](https://grafana.com/docs/k6/) scenario. It needs only the API, takes a key, and keeps triggering at a
fixed rate when the engine slows down, as real callers do. It starts thousands of runs too, so the same
warning applies.

```bash
k6 run -e BASE_URL=https://fuse.example.com -e API_KEY=$FUSE_API_KEY -e RATES=20,40,80 \
  tests/load/k6/throughput.js
```
