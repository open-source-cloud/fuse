package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	// A sampled workflow is asked for its status after a tenth of its age, at least this long. With a
	// fixed interval a slow replica gets more requests the slower it is, and never catches up.
	minLatencyPoll = 25 * time.Millisecond
	// samplesPerSecond keeps the status requests of the latency phase a small part of the load.
	samplesPerSecond = 2
	// refillInterval is short enough that a fast replica does not run out of open workflows in between.
	refillInterval = 50 * time.Millisecond
)

type throughputOptions struct {
	inFlight int // per replica
	warmup   time.Duration
	measure  time.Duration
	pace     float64
	repeat   int
}

// throughputResult holds one value per repetition, except the latencies, which are pooled.
type throughputResult struct {
	perSecond []float64
	latencies []time.Duration
	cpu       []float64 // cores used by all replicas
	memory    []float64 // bytes used by all replicas
}

type throughputSample struct {
	perSecond float64
	cpu       float64
	memory    float64
	latencies []time.Duration
}

// measureThroughput repeats the measurement and then checks every workflow it started.
func (c *cluster) measureThroughput(ctx context.Context, opts throughputOptions) (throughputResult, error) {
	var result throughputResult
	for range opts.repeat {
		sample, err := c.sampleThroughput(ctx, opts)
		if err != nil {
			return result, err
		}
		result.perSecond = append(result.perSecond, sample.perSecond)
		result.cpu = append(result.cpu, sample.cpu)
		result.memory = append(result.memory, sample.memory)
		result.latencies = append(result.latencies, sample.latencies...)
	}
	slices.Sort(result.perSecond)
	slices.Sort(result.cpu)
	slices.Sort(result.memory)
	slices.Sort(result.latencies)
	return result, c.verify(ctx)
}

// sampleThroughput keeps a fixed number of workflows open and counts how many end per second. Then
// it triggers at a part of that rate to measure how long one workflow takes.
func (c *cluster) sampleThroughput(ctx context.Context, opts throughputOptions) (throughputSample, error) {
	var result throughputSample
	target := opts.inFlight * len(c.engines)

	if err := c.keepOpen(ctx, target, opts.warmup); err != nil {
		return result, err
	}
	before, err := c.usage(ctx)
	if err != nil {
		return result, err
	}
	start := time.Now()
	if err := c.keepOpen(ctx, target, opts.measure); err != nil {
		return result, err
	}
	after, err := c.usage(ctx)
	if err != nil {
		return result, err
	}
	seconds := time.Since(start).Seconds()
	result.perSecond = (after.finished - before.finished) / seconds
	result.cpu = (after.cpuSeconds - before.cpuSeconds) / seconds
	result.memory = after.memory
	if err := c.drain(ctx); err != nil {
		return result, err
	}

	if rate := result.perSecond * opts.pace; rate > 0 {
		result.latencies, err = c.measureLatency(ctx, rate, opts.measure)
		if err != nil {
			return result, err
		}
		if err := c.drain(ctx); err != nil {
			return result, err
		}
	}
	return result, nil
}

// keepOpen tops the open workflows up to target until the time is over.
func (c *cluster) keepOpen(ctx context.Context, target int, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		u, err := c.usage(ctx)
		if err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		if missing := target - c.open(u); missing > 0 {
			if err := c.triggerMany(ctx, missing); err != nil {
				return err
			}
		}
		time.Sleep(refillInterval)
	}
}

// measureLatency triggers at a steady rate and follows a sample of the workflows from the request
// to the stored "finished" status.
func (c *cluster) measureLatency(ctx context.Context, rate float64, d time.Duration) ([]time.Duration, error) {
	var (
		mu        sync.Mutex
		latencies []time.Duration
	)
	sampleEvery := max(1, int(rate/samplesPerSecond))
	group, ctx := errgroup.WithContext(ctx)

	start := time.Now()
	total := int(rate * d.Seconds())
	for i := range total {
		time.Sleep(time.Until(start.Add(time.Duration(float64(i) / rate * float64(time.Second)))))
		group.Go(func() error {
			sent := time.Now()
			id, err := c.triggerOne(ctx)
			if err != nil || i%sampleEvery != 0 {
				return err
			}
			if err := c.waitFinished(ctx, id); err != nil {
				return err
			}
			mu.Lock()
			latencies = append(latencies, time.Since(sent))
			mu.Unlock()
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, fmt.Errorf("latency: %w", err)
	}
	return latencies, nil
}

func (c *cluster) waitFinished(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	start := time.Now()
	for {
		// The row is created after the trigger is answered, so an early request may not find it.
		status, err := c.engines[0].status(ctx, id)
		if err == nil && status == statusFinished {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(fmt.Errorf("workflow %s did not finish", id), err)
		case <-time.After(max(minLatencyPoll, time.Since(start)/10)):
		}
	}
}

// percentile takes sorted values.
func percentile[T ~int64 | ~float64](sorted []T, p float64) T {
	if len(sorted) == 0 {
		return 0
	}
	index := int(p*float64(len(sorted))+0.5) - 1
	return sorted[min(max(index, 0), len(sorted)-1)]
}
