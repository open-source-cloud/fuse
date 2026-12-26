# How many workflows a replica can run

On a cloud, v0.38.0 held 400 workflows of three steps per second with one replica, 1,200 with four and 2,000 with
ten, for 35 to 45 seconds each. In four hours of changing load it ran 5.3 million workflows and lost none. Those tests are
in the [first section](#highest-rate-on-a-cloud-with-v0380).

Most of the other numbers come from containers on one 4 CPU machine. Use them to compare one replica with more and to find what
limits a deployment. They do not say what your server will do: run the test there, as described at the end.

## Highest rate on a cloud with v0.38.0

Measured on 2026-12-26 with the engine of v0.38.0 on Laravel Cloud. The replicas, the MySQL 8.4 database and the load
generator run apart, over the network, and the replicas have no network between them. Each replica has 1 vCPU and 2 GB,
and up to 25 database connections. The workflow has 3 steps in a row that do no real work, so this is the
cost of the engine. A step that calls an API or a model adds its own time.

The generator sends at a fixed rate, whether the engine keeps up or not. Each rate was held for 35 to 45 seconds and ran once.

| Replicas | Database | Rate that holds | A queue grows at | First limit |
| --- | --- | --- | --- | --- |
| 1 | 1 vCPU, 4 GB | 400 per second | 500 per second | CPU of the replica |
| 2 | 1 vCPU, 4 GB | 500 per second | 650 per second | Database CPU, up to 89% |
| 4 | 4 vCPU, 16 GB | 1,200 per second | 1,500 per second | Not isolated; CPU of the replicas at 67% |
| 10 | 4 vCPU, 16 GB | 2,000 per second | 2,500 per second | Database |

| Replicas | Sent per second | Accepted per second | Ended per second | Open at the end | Median time | p95 time |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 400 | 400 | 398 | 67 | 0.5 s | 0.8 s |
| 1 | 500 | 428 | 374 | 2,419 | 5.0 s | 12.6 s |
| 2 | 500 | 500 | 497 | 113 | 0.4 s | 0.5 s |
| 2 | 650 | 639 | 592 | 2,105 | 1.8 s | 7.4 s |
| 2 | 1,000 | 646 | 597 | 1,970 | 6.7 s | 8.6 s |
| 4 | 1,200 | 1,198 | 1,188 | 402 | 0.5 s | 0.7 s |
| 4 | 1,500 | 1,467 | 1,442 | 1,004 | 1.7 s | 2.8 s |
| 10 | 2,000 | 1,996 | 1,977 | 655 | 0.6 s | 0.8 s |
| 10 | 2,500 | 2,001 | 1,864 | 4,797 | 1.7 s | 4.7 s |

One replica refused 1,225 triggers when 500 per second arrived, with a `500` or a `503`. None of the refused was stored.
All 640,667 accepted runs ended once, with 3 steps and no gap in the history.

**Do not read this as a gain over v0.35.0 alone.** The [test of v0.35.0](#result-with-v0350-on-a-cloud-with-1-2-and-4-replicas) held 40
per second with one replica and 120 with four, but its databases had 2 and 4 GB, its rates lasted 75 seconds and another
program sent the load. The [comparison on one machine](#result-with-v0380) is the one to use between versions.

### Four hours of changing load, with 2 to 10 replicas

The same workflow, with the 16 GB database. The platform added a replica when the CPU went over 50% and removed it
when it fell, between 2 and 10. The load had 8 cycles of 30 minutes. Each goes from 100 per second up to a peak in four
minutes, stays there for two minutes, and goes back. Then come sudden jumps from 100 per second to as much as 2,500.

| What was counted | Result |
| --- | --- |
| Workflows accepted | 5,333,480 |
| Finished, with 3 steps and no gap in the history | All of them |
| Lost, left open, or ended twice | 0 |
| Triggers refused | 10 of 5,333,490 |
| Size of the database | About 9 KB for each run |

Of the 10 refused triggers, 5 had started a workflow and only the answer was lost. An `idempotencyKey` makes
such a trigger safe to send again.

| Peak, for 2 minutes | Accepted per second | Replicas | Median time | p95 time | Held |
| --- | --- | --- | --- | --- | --- |
| 800 per second | 800 | 4 | 0.3 s | 1.5 s | Yes |
| 1,000 per second | 1,000 | 4 to 5 | 0.4 s | 3.2 s | Yes |
| 1,200 per second | 1,200 | 5 to 6 | 0.4 s | 3.2 s | Yes |
| 1,400 per second | 1,400 | 6 to 7 | 0.4 s | 1.8 s | Yes |
| 1,600 per second | 1,005 | 6 to 8 | 8.3 s | 49.6 s | No |
| 1,800 per second | 1,798 | 7 to 9 | 0.4 s | 3.3 s | Yes |
| 2,000 per second | 1,723 | 9 | 0.5 s | 5.2 s | For about 90 seconds |
| 2,400 per second | 1,866 | 9 to 10 | 3.4 s | 16.6 s | No |

The generator keeps a limited number of requests open. When a peak did not hold it reached that limit of 3,000, so
part of the load was never sent: 267,343 triggers in the whole test. They are not in the count of refused ones.

- **The database is the limit at these rates.** In the four hours its CPU was at 94% to 100% in the peaks from 1,600 per second on, while the
  replicas used about half of theirs or less. More replicas do not help there. A larger database might, which was not tested.
- **On MySQL, one query of v0.38.0 made peaks worse.** Every 5 seconds each replica looks for workflows without an owner, and
  MySQL could read the whole table for it. The slowest one took 224 seconds. The fix comes after v0.38.0
  ([#325](https://github.com/open-source-cloud/fuse/pull/325)). Two peaks ran again with it, once, with about 7 million runs stored:

  | Peak, for 2 minutes | Accepted per second before | With the fix | Median time with the fix | p95 time with the fix | Replicas |
  | --- | --- | --- | --- | --- | --- |
  | 1,600 per second | 1,005 | 1,600 | 0.4 s | 1.1 s | 8 |
  | 2,000 per second | 1,723 | 1,999 | 0.4 s | 1.8 s | 8 to 10 |

  All 710,331 runs of that test ended once. Without the fix a peak of 1,800 also held, so one run shows that it helps and not how
  much. A peak of 2,400 was not repeated.
- **The p95 comes mostly from one slow moment per minute.** At the start of every minute the database answered slowly for
  about 2.5 seconds, also to a query that did not come from Fuse. Runs waited and went on. The cause is outside Fuse and was
  not found.
- **Adding a replica takes about a minute.** A jump from 100 to 1,000 per second on 3 replicas was accepted at 921 per second,
  and the queue was gone seconds after it.
- **Plan for half of these rates**, and test with your own workflows.

## Result with v0.38.0

Measured on 2026-12-25 against the release branch of v0.37.0, one after the other on the same machine. Each
request to the bucket takes 25 ms more and each one to the database 1 ms more. Each replica has 0.5 CPU.

| Workflow | Database | Replicas | v0.37.0 | v0.38.0 | Median time | p95 time |
| --- | --- | --- | --- | --- | --- | --- |
| 3 steps in a row | MySQL | 1 | 54 per second | 299 per second | 380 to 65 ms | 394 to 181 ms |
| 3 steps in a row | PostgreSQL | 1 | 62 per second | 290 per second | 289 to 119 ms | 333 to 172 ms |
| 3 steps in a row | MySQL | 2 | 76 per second | 566 per second | 407 to 178 ms | 480 to 193 ms |
| 3 steps in a row | PostgreSQL | 2 | 88 per second | 551 per second | 328 to 146 ms | 547 to 186 ms |
| 10 steps, 4 branches | MySQL | 2 | 23 per second | 333 per second | 878 to 211 ms | 945 to 315 ms |
| 10 steps, 4 branches | PostgreSQL | 2 | 32 per second | 338 per second | 739 to 106 ms | 801 to 187 ms |

The times are at half of the rate of each version, so v0.38.0 has them with several times the load.

What each change gave, with 3 steps and one replica. Each row has the changes of the rows above it:

| Change | MySQL, per second | PostgreSQL, per second | CPU per run in Fuse and MySQL | Fuse and PostgreSQL | Bucket writes per run |
| --- | --- | --- | --- | --- | --- |
| v0.37.0 | 54 | 62 | 11.8 and 16.8 ms | 10.1 and 9.0 ms | 12 |
| Fewer round trips to MySQL | 68 | 65 | 9.1 and 11.3 ms | 9.6 and 9.0 ms | 12 |
| Trace from the journal, shorter start | 113 | 112 | 6.0 and 7.0 ms | 6.2 and 4.8 ms | 6 |
| Small payloads in the row | 254 | 243 | 3.0 and 5.9 ms | 3.2 and 4.1 ms | 0 |
| Shared commits, 8 lanes | 267 | 264 | 3.0 and 4.9 ms | 3.1 and 3.3 ms | 0 |
| Lanes that follow the database | 299 | 290 | 2.9 and 4.0 ms | 2.9 and 2.4 ms | 0 |

With the database as the limit (0.6 CPU for it, two replicas of 1 CPU, 3 steps):

| Lanes | MySQL, per second | PostgreSQL, per second |
| --- | --- | --- |
| 0, one commit for each write | 131 | 175 |
| 8, fixed | 215 | 304 |
| 2, fixed | 339 | 437 |
| Following the database (default) | 340 | 449 |

- **Sharing commits costs time at medium load.** Without it the p95 of 3 steps was 63 ms on MySQL and
  108 ms on PostgreSQL, at half of a lower rate. `DB_WRITE_LANES=0` gives that back.
- **The database grows by what the bucket no longer gets.** With almost no data a run took about 6 KB in MySQL
  and 5 KB in PostgreSQL. With 6 KB in each input and result it took about 40 KB.
- **Plan for half of these rates**, as below.

### Faults

With 60 workflows of three steps per second on two replicas. "Repeated" counts steps that ran twice,
because the replica was killed between doing the step and storing its result:

| Fault | Database | Runs | Lost | Left open | Steps repeated |
| --- | --- | --- | --- | --- | --- |
| A replica killed 3 times | MySQL | 1,680 | 0 | 0 | 4 of 5,040 |
| A replica killed 3 times | PostgreSQL | 1,680 | 0 | 0 | 6 of 5,040 |
| The same, one replica with v0.37.0 | MySQL | 1,200 | 0 | 0 | 21 of 3,600 |
| The same, one replica with v0.37.0 | PostgreSQL | 1,200 | 0 | 0 | 8 of 3,600 |
| Database killed twice, v0.37.0 | MySQL | 1,200 | 0 | 62 | 13 of 3,600 |
| Database killed twice, v0.37.0 | PostgreSQL | 1,200 | 0 | 7 | 0 of 3,600 |
| Database killed twice, v0.38.0 | MySQL | 2,400 | 0 | 0 | 0 of 7,200 |
| Database killed twice, v0.38.0 | PostgreSQL | 1,200 | 0 | 0 | 0 of 3,600 |

With the database killed for 45 seconds, longer than the lease of 30 seconds, and 40 workflows per second. "Too early"
counts the runs that did more than the step in progress while the database was away. Every request carried the key of its step:

| Fault | Database | Runs | Lost | Left open | Too early | Steps repeated |
| --- | --- | --- | --- | --- | --- | --- |
| Database away for 45 seconds | MySQL | 2,800 | 0 | 0 | 0 | 1 of 8,400 |
| Database away for 45 seconds | PostgreSQL | 2,800 | 0 | 0 | 0 | 0 of 8,400 |
| The same, and a replica killed in the middle of it | MySQL | 2,800 | 0 | 0 | 0 | 0 of 8,400 |
| The same, and a replica killed in the middle of it | PostgreSQL | 2,800 | 0 | 0 | 0 | 1 of 8,400 |

A replica that starts while the database is away stops again at once. The platform has to restart it until the
database is back.

### Four hours on a cloud, with faults

Measured on 2026-12-25 with a release candidate of v0.38.0 on Laravel Cloud: four replicas of 1 vCPU and 2 GB
with no network between them, MySQL 8.4 with 2 GB, and a bucket. The load was 40 workflows per second for
four hours, sent and checked by a program of its own. Of the workflows, 92% had three HTTP steps in a row, 5% slept
between steps, 2% waited for a sub-workflow and 1% passed data that goes to the bucket.

In that time a replica was killed 12 times with `kill -9`, the connection to the database was cut three times (30 seconds,
2 minutes, and 2 minutes with two of the kills), the database itself was stopped for 11 minutes, and the engine was
updated once.

| What was counted | Result |
| --- | --- |
| Workflows accepted | 538,900 |
| Finished | 538,900 |
| Lost, left open, or ended twice | 0 |
| With a gap in the history, or without history | 0 |
| Steps that ran twice, each time with the same key | 11 of 1,616,700 |
| Steps repeated by the update | 0 |
| Size of the database at the end | 7 GB, about 12 KB for each run |

- **While the database was stopped nothing moved, and all went on by itself.** By the clock of the database, no run changed
  until it was back.
- **The test program flagged 182 runs as working without the database.** They ran in the 3 seconds between the return
  of the database and the moment the program noticed it: the database had already stored runs of those seconds,
  with its own time.
- **This was not a search for the highest rate.** That test is in the
  [first section](#highest-rate-on-a-cloud-with-v0380).

The containers above and the cloud differ in one more thing: a cloud can have a proxy in front of the database that keeps
connections open while the database is stopped. Queries then fail after some seconds, and Fuse waits in the same way.

The measurements in containers are of 10 to 12 seconds each, with 100 to 200 workflows open per replica. The rest of
the method is the one below.

## Result with v0.35.0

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

## Result with v0.35.0 on a cloud, with 1, 2 and 4 replicas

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
spare. In that version a run of 3 steps writes 12 objects to the bucket, so a bucket that charges per write adds to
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

What the container test does not cover: API keys, more than two replicas, and runs longer than a few minutes.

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
