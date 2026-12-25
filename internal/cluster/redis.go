package cluster

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
)

const redisPublishTimeout = 2 * time.Second

// RedisBus carries notices through Valkey or Redis pub/sub, for nodes that cannot reach each other.
type RedisBus struct {
	client  *redis.Client
	channel string
}

// NewRedisBus does not connect yet.
func NewRedisBus(url, channel string) (*RedisBus, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	return &RedisBus{client: redis.NewClient(opts), channel: channel}, nil
}

// Publish sends a notice to every subscriber, this node included.
func (b *RedisBus) Publish(notice Notice) error {
	raw, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), redisPublishTimeout)
	defer cancel()
	return b.client.Publish(ctx, b.channel, raw).Err()
}

// Subscribe calls handle for each notice until ctx ends. The client reconnects by itself.
func (b *RedisBus) Subscribe(ctx context.Context, handle func(Notice)) {
	sub := b.client.Subscribe(ctx, b.channel)
	defer func() { _ = sub.Close() }()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-sub.Channel():
			if !ok {
				return
			}
			var notice Notice
			if err := json.Unmarshal([]byte(msg.Payload), &notice); err == nil {
				handle(notice)
			}
		}
	}
}

// Close ends the connections.
func (b *RedisBus) Close() error { return b.client.Close() }
