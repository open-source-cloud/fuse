# A worker that takes its own work

This program looks up orders for a workflow. It runs where the data is and asks the engine for steps, so
the engine needs no way in: no public address, no open port. [Workers](../../docs/WORKERS.md) explains how
it works.

Start the engine with `make run`. Then, from the root of the repository:

```bash
export FUSE_URL=http://localhost:9090

# 1. Tell the engine about the package and the workflow that uses it.
curl -X PUT $FUSE_URL/v1/packages/example/orders -H 'Content-Type: application/json' -d @examples/worker/package.json
curl -X PUT $FUSE_URL/v1/schemas/order-lookup -H 'Content-Type: application/json' -d @examples/worker/workflow.json

# 2. Start the worker, in another terminal.
go run ./examples/worker

# 3. Run the workflow and read what the worker answered.
curl -X POST $FUSE_URL/v1/workflows/trigger -H 'Content-Type: application/json' \
  -d '{"schemaID": "order-lookup", "input": {"orderId": "1001"}}'
curl "$FUSE_URL/v1/workflows/<workflowId>/result?wait=10s"
```

Try step 3 before step 2: the workflow waits, and goes on when the worker starts.

With `API_AUTH_ENABLED=true`, steps 1 and 3 need a key with the `write` scope. The worker needs its own,
which can do nothing but these steps:

```bash
fuse api-keys create orders-worker --scopes worker --packages example/orders
export FUSE_API_KEY=fuse_...
```
