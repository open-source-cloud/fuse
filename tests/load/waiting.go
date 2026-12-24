package main

import (
	"context"
	"fmt"
	"time"
)

type waitingResult struct {
	startSeconds  float64
	cpu           float64 // cores used while everything waits
	memoryBefore  float64
	memoryWaiting float64
}

// measureWaiting starts count workflows that sleep and looks at the replicas while all of them are
// open at once. The sleep in the workflow has to outlast the start.
func (c *cluster) measureWaiting(ctx context.Context, count int, hold time.Duration) (waitingResult, error) {
	result := waitingResult{memoryBefore: c.base.memory}

	start := time.Now()
	if err := c.triggerMany(ctx, count); err != nil {
		return result, err
	}
	for {
		u, err := c.usage(ctx)
		if err != nil {
			return result, err
		}
		if u.finished > c.base.finished {
			return result, fmt.Errorf("the first workflows ended before all %d were open: use a smaller number", count)
		}
		if int(u.active) == count {
			break
		}
		time.Sleep(pollInterval)
	}
	result.startSeconds = time.Since(start).Seconds()

	time.Sleep(settleDelay)
	before, err := c.usage(ctx)
	if err != nil {
		return result, err
	}
	time.Sleep(hold)
	after, err := c.usage(ctx)
	if err != nil {
		return result, err
	}
	if int(after.active) != count {
		return result, fmt.Errorf("%v of %d workflows were open at the end of the hold", after.active, count)
	}
	result.cpu = (after.cpuSeconds - before.cpuSeconds) / hold.Seconds()
	result.memoryWaiting = after.memory

	if err := c.drain(ctx); err != nil {
		return result, err
	}
	return result, c.verify(ctx)
}
