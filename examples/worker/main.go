// Command worker does the steps of the package in package.json. It runs where the data is, such as the
// network of a company, and only needs to reach the engine.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

type order struct {
	customer string
	total    float64
}

// orders stands for a database that the engine cannot reach.
var orders = map[string]order{
	"1001": {customer: "Ana", total: 120.5},
	"1002": {customer: "Bruno", total: 89.9},
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	client, err := fuse.NewClient(os.Getenv("FUSE_URL"), fuse.WithAPIKey(os.Getenv("FUSE_API_KEY")))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	worker := client.NewWorker("example/orders", fuse.WorkerOptions{Concurrency: 4})
	worker.Handle("find-order", findOrder)
	log.Print("waiting for steps")
	return worker.Run(ctx)
}

func findOrder(_ context.Context, task *fuse.Task) (map[string]any, error) {
	var input struct {
		OrderID string `json:"orderId"`
	}
	if err := task.DecodeInput(&input); err != nil {
		return nil, err
	}
	found, ok := orders[input.OrderID]
	if !ok {
		return nil, fmt.Errorf("there is no order %s", input.OrderID)
	}
	return map[string]any{"customer": found.customer, "total": found.total}, nil
}
