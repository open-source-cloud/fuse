# How many workflows a replica can run

These numbers come from containers on one 4 CPU machine. Use them to compare one replica with two and
to find what limits a deployment. They do not say what your server will do: run the test there, as
described at the end.

## Result

Measured on 2026-12-24 with the engine of commit `c99a859`, the release branch of v0.35.0. The bucket
takes 25 ms more per request, as a remote one would.

| Workflow | Database | One replica | Two replicas |
| --- | --- | --- | --- |
| 3 steps in a row | MySQL | 36 per second | 52 per second |
| 3 steps in a row | PostgreSQL | 42 per second | 66 per second |
| 10 steps, 4 branches | MySQL | 14 per second | 17 per second |
| 10 steps, 4 branches | PostgreSQL | 16 per second | 25 per second |

- **One replica is limited by its CPU.** It used all of its 0.5 CPU in every case, with a slow bucket and
  with a fast one.
- **A second replica added 21% to 57%.** The two replicas did not reach their CPU limit, because the
  database and the bucket share the machine with them. The test cannot show what a second replica adds
  when the storage runs elsewhere.
- **Waiting workflows are cheap.** One replica held 1,000 sleeping workflows with 200 MB of memory, up
  from 105 MB, and almost no CPU.
- **The bucket was the limit before v0.35.0.** At commit `41820ef`, with MySQL and the same 25 ms, one
  replica ended 9 workflows per second and two ended 17, with 3 steps or with 10. A replica started
  its workflows one at a time and waited for the bucket on each start.

## All the numbers

"Finished per second" is the lower of two measurements, with both in brackets. The times go from the
trigger request to the stored `finished` status, at 70% of the measured rate. CPU and memory are the
sum of the replicas.

| Database, bucket delay | Workflow | Replicas | Finished per second | Median time | p95 time | CPU used | Memory used |
| --- | --- | --- | --- | --- | --- | --- | --- |
| mysql, 0 ms | load-short | 1 | 37 (37 to 37) | 95 ms | 368 ms | 0.48 | 123 MB |
| mysql, 0 ms | load-parallel | 1 | 13 (13 to 14) | 177 ms | 444 ms | 0.48 | 127 MB |
| mysql, 0 ms | load-short | 2 | 55 (55 to 56) | 108 ms | 387 ms | 0.86 | 253 MB |
| mysql, 0 ms | load-parallel | 2 | 17 (17 to 18) | 217 ms | 508 ms | 0.77 | 301 MB |
| postgres, 0 ms | load-short | 1 | 42 (42 to 44) | 63 ms | 243 ms | 0.48 | 134 MB |
| postgres, 0 ms | load-parallel | 1 | 16 (16 to 18) | 161 ms | 411 ms | 0.48 | 143 MB |
| postgres, 0 ms | load-short | 2 | 60 (60 to 62) | 69 ms | 219 ms | 0.84 | 308 MB |
| postgres, 0 ms | load-parallel | 2 | 20 (20 to 20) | 149 ms | 272 ms | 0.77 | 369 MB |
| mysql, 25 ms | load-short | 1 | 36 (36 to 36) | 293 ms | 530 ms | 0.48 | 125 MB |
| mysql, 25 ms | load-parallel | 1 | 14 (14 to 14) | 1323 ms | 1882 ms | 0.48 | 133 MB |
| mysql, 25 ms | load-short | 2 | 52 (52 to 59) | 332 ms | 516 ms | 0.85 | 267 MB |
| mysql, 25 ms | load-parallel | 2 | 17 (17 to 18) | 773 ms | 1076 ms | 0.77 | 300 MB |
| postgres, 25 ms | load-short | 1 | 42 (42 to 43) | 254 ms | 461 ms | 0.48 | 134 MB |
| postgres, 25 ms | load-parallel | 1 | 16 (16 to 16) | 610 ms | 868 ms | 0.48 | 142 MB |
| postgres, 25 ms | load-short | 2 | 66 (66 to 72) | 277 ms | 415 ms | 0.85 | 309 MB |
| postgres, 25 ms | load-parallel | 2 | 25 (25 to 27) | 889 ms | 3118 ms | 0.79 | 350 MB |

One measurement of workflows that sleep for 2 minutes, all open at once:

| Database, bucket delay | Replicas | Waiting workflows | Time to start all | Memory before | Memory while waiting | CPU while waiting |
| --- | --- | --- | --- | --- | --- | --- |
| mysql, 0 ms | 1 | 1000 | 18 s | 105 MB | 200 MB | 0.00 |
| mysql, 0 ms | 2 | 1000 | 7 s | 210 MB | 305 MB | 0.00 |

## Known limits of these numbers

- **They move between runs.** The same engine ended 29 workflows per second in one session and 21 in
  another, two hours later, in the case with 10 steps, two replicas and MySQL. Do not read a
  difference of a few workflows per second as a change in the engine.
- **The slowest runs vary most.** In a trial of the bucket change alone, 10 steps on one replica had a
  p95 time of 16 s in one run and 4 s in the next. It was 1.9 s in the table above. The cause is not
  known.

## Method

- **Machine:** 4 CPUs (Intel Xeon, 2.8 GHz) and 16 GB of memory. The replicas, the database, the bucket
  and the load generator all run on it.
- **Replicas:** 0.5 CPU and 2 GB each, `HA_ENABLED=true`, clustering on through etcd, log level
  `info`. The rest are the engine's defaults. The CPU limit is low on purpose: with 1 CPU per replica
  the bucket and the database used up the machine, and a second replica added almost nothing.
- **Storage:** MySQL 8.4 or PostgreSQL 17 with their default settings, and RustFS as the S3
  bucket. A proxy adds the delay to each request to the bucket. The database gets no added delay.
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
