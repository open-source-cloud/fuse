# Workers

A package can do its steps outside the engine, in a program that you write. There are two ways, and you
choose for each function:

| | The engine calls your program | Your program asks for work |
| --- | --- | --- |
| `transport` of the function | `http` | `pull` |
| Who opens the connection | The engine | Your program |
| Your program needs | An address that the engine reaches | Nothing: only a way out to the engine |
| Who decides how much runs at once | The engine | Your program |
| Good for | Services in the same network, short calls | A database or an ERP behind a firewall, long work, your own pace |
| Read | [Package workers](API.md#package-workers) | This page |

Whoever builds a workflow sees no difference: the node names the function, gives its inputs and uses its
outputs. One package can have functions of both kinds.

## Try it

[`examples/worker`](../examples/worker/README.md) has a package, a workflow and a worker that you can run
in a few minutes.

## Register the package

Give each function `"transport": "pull"`. The package needs no `endpoint`:

```json
{
  "id": "acme/erp",
  "functions": [
    {
      "id": "find-order",
      "metadata": {
        "transport": "pull",
        "input": { "parameters": [{ "name": "orderId", "type": "string", "required": true }] },
        "output": { "parameters": [{ "name": "total", "type": "float" }] }
      }
    }
  ]
}
```

Send it with `PUT /v1/packages/acme/erp`.

## Give the worker a key

With `API_AUTH_ENABLED=true`, create a key that can only take the steps of its packages:

```bash
fuse api-keys create erp-server --scopes worker --packages acme/erp
```

Over HTTP it is `POST /v1/api-keys` with
`{"name": "erp-server", "scopes": ["worker"], "packages": ["acme/erp"]}`. Such a key cannot read or start
workflows, nor take the steps of another package. A key with the `write` scope works for every package, so
do not leave one in a network that you do not control.

## Write the worker in Go

```go
client, err := fuse.NewClient(os.Getenv("FUSE_URL"), fuse.WithAPIKey(os.Getenv("FUSE_API_KEY")))
if err != nil {
	return err
}
worker := client.NewWorker("acme/erp", fuse.WorkerOptions{Concurrency: 4})
worker.Handle("find-order", func(ctx context.Context, task *fuse.Task) (map[string]any, error) {
	var input struct {
		OrderID string `json:"orderId"`
	}
	if err := task.DecodeInput(&input); err != nil {
		return nil, err
	}
	total, err := findOrder(ctx, input.OrderID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"total": total}, nil
})
return worker.Run(ctx)
```

`Run` works until `ctx` ends. It takes at most `Concurrency` steps at once, says that it is alive while a
step runs, repeats a result that did not arrive and waits longer between attempts when the engine is away.
When `ctx` ends it takes no more steps, gives those in progress `ShutdownTimeout` to finish and gives the
others back.

An error fails the step, and the engine then follows the `retry` of the node. The `ctx` of a handler ends
when the result does not matter any more, for example after a cancel.

## Write the worker in JavaScript

The [JavaScript SDK](https://github.com/open-source-cloud/fuse-sdk-js) works in Node.js and Bun, with any framework, and has a
package with decorators for NestJS. Install it with `npm install @opensourcecloud/fuse`, or
`npm install @opensourcecloud/fuse-nestjs` for NestJS.

```ts
const findOrder = step({
  id: 'find-order',
  input: { orderId: 'string' },
  output: { total: 'number' },
  run: async ({ orderId }) => ({ total: await findTotal(orderId) }),
});

const client = new FuseClient({ url: process.env.FUSE_URL!, apiKey: process.env.FUSE_API_KEY });
await new FuseWorker(client, definePackage({ id: 'acme/erp', steps: [findOrder] }), { concurrency: 4 }).run();
```

`registerPackage` sends the package to the engine, so you do not write its JSON by hand.

## Write the worker in another language

Every call is a `POST` with JSON and `Authorization: Bearer <key>`.

**1. Ask for steps.** `POST /v1/worker/take`

```json
{ "packageId": "acme/erp", "max": 4, "wait": "15s", "lease": "1m", "worker": "erp-server-1" }
```

| Field | Default | Meaning |
| --- | --- | --- |
| `packageId` | required | The package whose steps you do |
| `functionIds` | all | Only the steps of these functions |
| `max` | 1 | The most steps to get now, up to 100. Ask only for what you can start |
| `wait` | none | How long the engine holds the request when there is no step. `SYNC_MAX_WAIT` (15s) caps it |
| `lease` | `WORKER_TASKS_LEASE` | How long you have each step, from 1s to 1h |
| `worker` | empty | A name to find this worker by |

```json
{
  "lease": "1m0s",
  "tasks": [
    {
      "taskId": "42",
      "leaseToken": "...",
      "leaseExpiresAt": "2026-12-25T10:01:00Z",
      "packageId": "acme/erp",
      "functionId": "find-order",
      "workflowId": "550e8400-e29b-41d4-a716-446655440000",
      "execId": "000001a2-7b37-8000-bc3d-2805620a1b2c",
      "environment": "production",
      "input": { "orderId": "1001" },
      "retry": 0,
      "delivery": 1,
      "acceptsFiles": true
    }
  ]
}
```

`tasks` is empty when there is nothing to do. Ask again.

**2. Say that you are alive.** `POST /v1/worker/tasks/{taskId}/heartbeat` with
`{"leaseToken": "...", "lease": "1m"}`, about three times per lease. A step may take much longer than its
lease as long as you do this.

**3. Send the result.** `POST /v1/worker/tasks/{taskId}/result`

```json
{ "leaseToken": "...", "status": "success", "data": { "total": 120.5 } }
```

To fail the step, send `"status": "error"` and `"data": {"error": "what went wrong"}`. When you get no
answer, send the same result again: it counts once.

**4. Give a step back** when you stop before doing it: `POST /v1/worker/tasks/{taskId}/release` with
`{"leaseToken": "..."}`. Another worker gets it at once.

A `409` with the code `LEASE_LOST` means that the step is not yours any more: another worker has it, or the
workflow ended. Stop working on it and do not send its result again.

## What happens when

| | |
| --- | --- |
| A worker dies in the middle | Its lease ends and another worker gets the step |
| Three workers in a row take a step and never answer | The step fails. `WORKER_TASKS_MAX_DELIVERIES` changes the number |
| A result arrives twice | It counts once, and both requests get `200` |
| A result arrives after the lease ended | It counts if no other worker took the step. Otherwise `409` |
| No worker takes a step | It fails after `WORKER_TASKS_TAKE_TIMEOUT` (24h), or after the `timeout` of the node if that is shorter |
| The node has a `timeout` | It counts for each try, from when the step is ready, so the wait for a worker is part of it |
| The node has a `retry` | A failed step goes back to the workers as a new try |
| The workflow is canceled | Waiting steps leave the queue, and the next heartbeat of a worker gets `409` |
| The engine restarts, or a replica dies | The steps are in the database. Workers go on with any replica |

**A step can be done twice**, for example when a worker dies after it wrote to your database and before it
sent the result. `stepKey` is the same each time a step runs again, so save it with your work, and look for it
first, where doing it twice would do harm. [What Fuse guarantees](GUARANTEES.md)

## Secrets

An input can use a secret, such as `{{secret:ERP_PASSWORD}}`. The engine stores only the name with the step and
reads the value, in the environment of the workflow, when a worker takes the step. The worker gets the value
in plaintext, so use TLS between the two. A step whose secret no longer exists fails.

Often it is better to keep the password with the worker, in its own environment: then the engine never has
it.

## Files

A worker can save files with its result:

```json
{
  "leaseToken": "...",
  "data": { "file": "reports/orders.csv" },
  "files": [{ "file": "reports/orders.csv", "contentBase64": "..." }]
}
```

In Go, use `task.SaveFile`. The key must be one of the inputs of the step, so the workflow decides which file
is written, not the worker. A result with its files can have 16 MiB. When `acceptsFiles` is `false` the
step was asked for by an agent, which may not choose files.

A worker cannot download a file from the engine yet. Pass it a link, such as a presigned URL of a bucket.

## AI agents

An agent can use a `pull` function as a [slow tool](AI-AGENTS.md#slow-tools). Name it in the `allowedTools`
of the agent.

## Settings of the engine

| Variable | Default | Meaning |
| --- | --- | --- |
| `WORKER_TASKS_LEASE` | `1m` | How long a worker has a step when it does not ask for another time |
| `WORKER_TASKS_MAX_DELIVERIES` | `3` | How many workers may take one try of a step and not answer before it fails |
| `WORKER_TASKS_TAKE_TIMEOUT` | `24h` | How long a step may wait for a worker |
| `SYNC_MAX_WAIT` | `15s` | The longest that a request for steps is held. Keep it under the timeout of a proxy in front of the engine |

Steps survive a restart with MySQL or PostgreSQL. With the memory driver they are lost, as everything else.

A worker that is connected asks for steps all the time, so an engine or a database that sleeps when nobody
uses it stays awake.
