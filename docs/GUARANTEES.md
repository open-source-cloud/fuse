# What Fuse guarantees

Fuse puts a correct history before speed. When it cannot store what happened, it waits.

## In short

- **A run that Fuse accepted is not lost.** It is in the database before the client gets the answer.
- **A step starts only after everything before it is stored.** No setting changes this.
- **A run ends once**, and its history is complete.
- **A step can run more than once.** This is rare, but plan for it where it costs money or reaches a person.

## When a step runs twice

A step calls a payment service. The service charges the card, and the server that runs Fuse loses power before
the answer is stored. Nobody can know from the history if the card was charged, so Fuse runs the step again.
Every engine that calls other systems has this problem. It happens when:

- a replica is killed, or runs out of memory, while a step runs or in the moment before its result is stored;
- a replica cannot reach the database for longer than `HA_LEASE_TIMEOUT`, and another one takes its runs;
- the step failed and has a `retry`, or somebody retries it by hand.

Steps that ended and are stored do not run again. An interrupted loop goes on with the items that did not finish.

## How a repeated step does its work once

Every step has a **key**. It is the same each time that step of that run is repeated: after an error, after a
restart, on another replica, or by hand. A service that receives the same key twice does the work once and gives the first
answer again.

| Step | What Fuse sends | What you do |
| --- | --- | --- |
| HTTP request with `POST` or `PATCH` | Header `Idempotency-Key` | Nothing, if the service knows it, as Stripe does. For another name, set `idempotencyHeader`: `X-Idempotency-Key` for Mercado Pago, `PayPal-Request-Id` for PayPal |
| Function made from an OpenAPI document | The same, under the name that the document gives | Nothing |
| E-mail through Resend | Header `Idempotency-Key` | Nothing. Resend remembers it for 24 hours |
| Other [Resend functions](packages/resend.md#when-a-step-runs-again) | The same header, for replies, drafts and events | Use `save` instead of `create` for templates and contacts. Resend knows no key for the others |
| [Higgsfield](packages/higgsfield.md) | Header `Idempotency-Key` | Nothing. The step gets the file that was already paid for |
| [ElevenLabs](packages/elevenlabs.md) | Nothing | A step cut by a restart makes the audio again, and pays for it again |
| E-mail over SMTP or Cloudflare | The same `Message-ID` | A second copy can still arrive. Some mailboxes hide it |
| SQS and SNS, queues with `.fifo` | The deduplication id | Nothing. AWS remembers it for 5 minutes |
| Azure Service Bus | The message id | Turn on duplicate detection on the queue |
| Your own worker | `stepKey` in the request | Save it with what you write, and look for it first |
| SQL | Nothing | Write so that a second time changes nothing: a unique column, `INSERT ... ON CONFLICT DO NOTHING`, `UPDATE ... WHERE status = 'open'` |
| WhatsApp, Telegram, Pub/Sub, files over SFTP or SSH | Nothing | See below |

**Where the other side knows no key**, choose which mistake is better:

- Doing it twice is better, such as a reminder: leave it as it is.
- Look first: add a step before it that asks the service if the work is done, for example by your order number, and a
  condition that skips it. This leaves only the short time between the question and the work.
- Let something in between remember: send it from your own worker, which saves `stepKey` before it sends.

Two things to know about keys:

- Some services also remember a **failure**. Stripe answers a repeated key with the first answer, even an error `500`. To
  try again as a new request, [replay](REPLAY.md) the run from that step, which gives it a new key. First check
  that the payment was not made.
- A key protects for as long as the service remembers it, often 24 hours.

AI agents: Fuse does not repeat a tool call that was cut off, unless you say that the tool may repeat. The agent is told that
the outcome is unknown. [AI agents](AI-AGENTS.md)

## When the database is away

| | |
| --- | --- |
| Runs in progress | They wait where they are, however long it takes, and go on by themselves. A step that already started may end, and its result waits in memory |
| New requests | They get an error. Send them again with the same `idempotencyKey`, and the workflow starts once |
| Schedules and queues | They start nothing. A message of a queue stays in the queue |
| A replica that restarts in the meantime | It cannot start until the database answers, so let the platform restart it. Its steps in progress run again |
| Workers | Requests for steps and results get an error. `fuse.Worker` sends them again |

This is a choice. A system on several servers that lose contact can go on, and later find that they
disagree, or it can wait. The CAP theorem calls these availability and consistency. **Fuse waits.** So the
availability of your database is the availability of Fuse: for less downtime, use a database with a standby that takes over.

If the bucket is away, only runs with data above `DB_ROW_PAYLOAD_LIMIT` wait. Steps that read or write files, and steps for
workers, fail as with any other error, so give them a `retry`.

## What you have to provide

- **A database that keeps what it committed.** With `innodb_flush_log_at_trx_commit=2` in MySQL or
  `synchronous_commit=off` in PostgreSQL, a power cut loses the last moments, and Fuse cannot see it. The same
  is true for a standby that was behind when it took over.
- **A backup.** Fuse has no second copy.
- **`DB_DRIVER=memory`, the default for a first try, keeps nothing** after a restart. Use MySQL or PostgreSQL for work that
  matters.
- **`HA_ENABLED=true` with more than one replica.** Without it two replicas can run the same workflow.

## What each setting trades

| Setting | Default | More | Less |
| --- | --- | --- | --- |
| `DB_WRITE_LANES` | 8 | How many commits a replica makes at once. Runs share a commit when the database is busy | `0`: each write has its own commit. Fewer runs per second, and less waiting at medium load |
| `DB_ROW_PAYLOAD_LIMIT` | 8192 | Bytes of an input or result that stay in the database. Fewer writes to the bucket, a larger database | `0`: everything goes to the bucket, as before v0.38.0 |
| `HA_LEASE_TIMEOUT` | 30s | A slow replica keeps its runs, and those of a dead one wait longer | Others take over sooner, and a pause of the network or the machine more often makes a step run twice |

None of them changes the guarantees above. There is no setting that goes on before the commit, because a
payment that nobody wrote down could then be made again without a trace.

## How we test it

Two replicas run workflows of three steps while the test kills a replica, or the database, with `kill -9`. Then it
counts the runs that were lost, stayed open or ended twice, and the steps that ran too early or twice. The results are
in [Capacity](CAPACITY.md#faults). The same ran for four hours on a cloud with four replicas: 538,900 runs, none lost
([result](CAPACITY.md#four-hours-on-a-cloud-with-faults)). CI also takes the database away for 5 and for 45 seconds, and replaces the replicas by
a new version and back, on MySQL and PostgreSQL. [Every promise and its tests](../tests/behavior/catalog.go). The reasons are in [ADR-0105](adr/0105-no-step-before-the-commit.md) and
[ADR-0106](adr/0106-step-keys.md).
