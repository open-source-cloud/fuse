// Package fuse is the Go SDK for the FUSE HTTP API.
//
// It lets other Go applications manage workflow schemas, packages, environments,
// credentials and API keys, trigger workflows, follow their executions and send results back to the
// engine (async function results and awakeables). It talks to the engine over the same
// HTTP/JSON API that the Swagger docs describe, and depends only on the standard library.
//
// A minimal program:
//
//	client, err := fuse.NewClient("https://fuse.example.com", fuse.WithAPIKey(os.Getenv("FUSE_API_KEY")))
//	if err != nil {
//		return err
//	}
//	run, err := client.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: "orders"})
//	if err != nil {
//		return err
//	}
//	ctx, cancel := context.WithTimeout(ctx, time.Minute)
//	defer cancel()
//	status, err := client.WaitForWorkflow(ctx, run.WorkflowID, time.Second)
//
// A program can also do the steps of a package itself, from a network that the engine cannot reach. It
// asks the engine for work and sends the results back:
//
//	worker := client.NewWorker("acme/erp", fuse.WorkerOptions{Concurrency: 4})
//	worker.Handle("find-order", func(ctx context.Context, task *fuse.Task) (map[string]any, error) {
//		return findOrder(ctx, task.Input["orderId"])
//	})
//	err := worker.Run(ctx)
//
// Every method returns an *APIError when the engine answers with a non-2xx status, so callers
// can branch with IsNotFound, IsBadRequest, IsUnauthorized, IsForbidden or errors.As. The
// client sends each request once and does no retries; retry in the caller where an operation
// is safe to repeat. WaitForWorkflow polls until the workflow ends, so give its context a
// deadline.
//
// Application code that wants to mock the engine can depend on the API interface, which
// *Client implements. API may gain methods before v1, which breaks types outside this package
// that implement it; embed API in a fake to stay compatible.
package fuse
