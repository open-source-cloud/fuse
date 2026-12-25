package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	pollInterval     = 250 * time.Millisecond
	drainTimeout     = 5 * time.Minute
	verifyWorkers    = 8
	triggerWorkers   = 32
	settleDelay      = 2 * time.Second
	statusFinished   = "finished"
	bytesPerMegabyte = 1 << 20
)

// cluster is the set of replicas under test. Triggers go to them in turn, as a load balancer does.
type cluster struct {
	engines  []*engine
	schemaID string
	base     usage
	next     atomic.Uint64

	mu  sync.Mutex
	ids []string
}

func newCluster(ctx context.Context, urls []string, schemaID string, definition []byte) (*cluster, error) {
	c := &cluster{schemaID: schemaID}
	for _, url := range urls {
		c.engines = append(c.engines, newEngine(url))
	}
	if err := c.engines[0].saveSchema(ctx, schemaID, definition); err != nil {
		return nil, fmt.Errorf("save workflow: %w", err)
	}
	base, err := c.usage(ctx)
	if err != nil {
		return nil, err
	}
	if base.active != 0 {
		return nil, fmt.Errorf("%v workflows are already running: start from an idle engine", base.active)
	}
	c.base = base
	return c, nil
}

// usage adds up the replicas. Memory is the sum too.
func (c *cluster) usage(ctx context.Context) (usage, error) {
	var total usage
	for _, e := range c.engines {
		u, err := e.usage(ctx)
		if err != nil {
			return usage{}, err
		}
		total.finished += u.finished
		total.failed += u.failed
		total.active += u.active
		total.cpuSeconds += u.cpuSeconds
		total.memory += u.memory
	}
	return total, nil
}

func (c *cluster) triggered() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.ids)
}

// open is how many workflows were accepted and have not ended.
func (c *cluster) open(u usage) int {
	return c.triggered() - int(u.finished-c.base.finished) - int(u.failed-c.base.failed)
}

func (c *cluster) triggerOne(ctx context.Context) (string, error) {
	e := c.engines[c.next.Add(1)%uint64(len(c.engines))]
	id, err := e.trigger(ctx, c.schemaID)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.ids = append(c.ids, id)
	c.mu.Unlock()
	return id, nil
}

func (c *cluster) triggerMany(ctx context.Context, n int) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(triggerWorkers)
	for range n {
		group.Go(func() error {
			_, err := c.triggerOne(ctx)
			return err
		})
	}
	return group.Wait()
}

// drain waits until nothing is open.
func (c *cluster) drain(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	for {
		u, err := c.usage(ctx)
		if err != nil {
			return fmt.Errorf("drain: %w", err)
		}
		if c.open(u) <= 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("drain: %d workflows did not end", c.open(u))
		case <-time.After(pollInterval):
		}
	}
}

// verify reads the stored status of every triggered workflow. The metrics alone would hide a
// workflow that ran twice, or one that ended without being saved.
func (c *cluster) verify(ctx context.Context) error {
	// The metric goes up just before the last state is saved.
	time.Sleep(settleDelay)
	var bad atomic.Int64
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(verifyWorkers)
	for i, id := range c.ids {
		group.Go(func() error {
			status, err := c.engines[i%len(c.engines)].status(ctx, id)
			if err == nil && status != statusFinished {
				bad.Add(1)
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	u, err := c.usage(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	if bad.Load() > 0 {
		return fmt.Errorf("verify: %d of %d workflows are not finished", bad.Load(), len(c.ids))
	}
	if err == nil && int(u.finished-c.base.finished) != len(c.ids) {
		return fmt.Errorf("verify: %d workflows triggered, %d runs finished", len(c.ids), int(u.finished-c.base.finished))
	}
	return nil
}
