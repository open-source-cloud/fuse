package fuse_test

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

func Example() {
	if err := runHello(); err != nil {
		log.Fatal(err)
	}
}

// runHello upserts a two-node schema, triggers it and waits for the result.
func runHello() error {
	client, err := fuse.NewClient("http://localhost:9090", fuse.WithAPIKey("fk_example"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	schema := fuse.Schema{
		Name: "Say hello",
		Nodes: []fuse.Node{
			{ID: "start", Function: "fuse/pkg/debug/nil"},
			{ID: "print", Function: "fuse/pkg/debug/print"},
		},
		Edges: []fuse.Edge{{
			ID: "start-print", From: "start", To: "print",
			Input: []fuse.InputMapping{{Source: fuse.SourceSchema, Value: "hello", MapTo: "message"}},
		}},
	}
	if _, err := client.UpsertSchema(ctx, "say-hello", schema); err != nil {
		return err
	}

	run, err := client.TriggerWorkflow(ctx, fuse.TriggerWorkflowRequest{SchemaID: "say-hello"})
	if err != nil {
		return err
	}
	status, err := client.WaitForWorkflow(ctx, run.WorkflowID, time.Second)
	if err != nil {
		return err
	}
	fmt.Println(status.Status)
	return nil
}

func ExampleIsNotFound() {
	client, _ := fuse.NewClient("http://localhost:9090")
	_, err := client.GetSchema(context.Background(), "missing")
	if fuse.IsNotFound(err) {
		fmt.Println("schema does not exist yet")
	}
}
