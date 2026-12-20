package queue

import (
	"time"

	"cloud.google.com/go/pubsub/v2"
)

func NewSQSConsumerForTest(api sqsAPI, queueURL string, concurrency int) Consumer {
	c := newSQSConsumer(api, queueURL, concurrency)
	c.wait = 0
	c.retryDelay = time.Second
	return c
}

func NewSQSConsumerWithLogForTest(api sqsAPI, logf func(string, ...any)) Consumer {
	c := newSQSConsumer(api, "https://sqs.local/q", 1)
	c.wait = 0
	c.retryDelay = time.Second
	c.logf = logf
	return c
}

func NewServiceBusConsumerForTest(r sbReceiver, concurrency int) Consumer {
	return newServiceBusConsumer(r, concurrency)
}

func NewPubSubConsumerForTest(client *pubsub.Client, subscription string, concurrency int) Consumer {
	return newPubSubConsumer(client, subscription, concurrency)
}

var CheckAmbientForTest = checkAmbient
