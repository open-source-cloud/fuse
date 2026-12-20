package queue_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/stretchr/testify/assert"
)

func TestCheckAmbient(t *testing.T) {
	sqsURL := "https://sqs.us-east-1.amazonaws.com/123456789012/orders"
	keys := map[string]string{"accessKeyId": "AKIA", "secretAccessKey": "s"}
	tests := []struct {
		name    string
		cfg     queue.Config
		emu     string
		wantErr error
	}{
		{name: "explicit keys need nothing else", cfg: queue.Config{Driver: queue.DriverSQS, Queue: "http://localstack:4566/q", Endpoint: "http://localstack:4566", Credentials: keys}},
		{name: "no credential, ambient off", cfg: queue.Config{Driver: queue.DriverSQS, Queue: sqsURL}, wantErr: queue.ErrCredentialsRequired},
		{name: "no credential, ambient on", cfg: queue.Config{Driver: queue.DriverSQS, Queue: sqsURL, AllowAmbientCredentials: true}},
		{name: "ambient with a custom endpoint", cfg: queue.Config{Driver: queue.DriverSQS, Queue: sqsURL, Endpoint: "https://attacker.example", AllowAmbientCredentials: true}, wantErr: queue.ErrAmbientHost},
		{name: "ambient with a foreign queue URL", cfg: queue.Config{Driver: queue.DriverSQS, Queue: "https://amazonaws.com.attacker.example/q", AllowAmbientCredentials: true}, wantErr: queue.ErrAmbientHost},
		{name: "ambient Service Bus namespace", cfg: queue.Config{Driver: queue.DriverServiceBus, Queue: "q", Namespace: "acme.servicebus.windows.net", AllowAmbientCredentials: true}},
		{name: "ambient with a foreign namespace", cfg: queue.Config{Driver: queue.DriverServiceBus, Queue: "q", Namespace: "attacker.example", AllowAmbientCredentials: true}, wantErr: queue.ErrAmbientHost},
		{name: "namespace with a path", cfg: sbNamespace("evil.example/x.servicebus.windows.net"), wantErr: queue.ErrAmbientHost},
		{name: "namespace with a port and query", cfg: sbNamespace("evil.example:443?.servicebus.windows.net"), wantErr: queue.ErrAmbientHost},
		{name: "namespace with a fragment", cfg: sbNamespace("evil.example#.servicebus.windows.net"), wantErr: queue.ErrAmbientHost},
		{name: "namespace with user info", cfg: sbNamespace("u@evil.example/.servicebus.windows.net"), wantErr: queue.ErrAmbientHost},
		{name: "namespace in another Azure cloud", cfg: sbNamespace("acme.servicebus.usgovcloudapi.net")},
		{name: "ambient Pub/Sub with a custom endpoint", cfg: queue.Config{Driver: queue.DriverPubSub, Project: "p", Subscription: "s", Endpoint: "attacker.example:443", AllowAmbientCredentials: true}, wantErr: queue.ErrAmbientHost},
		{name: "Pub/Sub emulator set by the server", cfg: queue.Config{Driver: queue.DriverPubSub, Project: "p", Subscription: "s"}, emu: "localhost:8085"},
		{name: "Service Bus connection string", cfg: queue.Config{Driver: queue.DriverServiceBus, Queue: "q", Credentials: map[string]string{"connectionString": "Endpoint=sb://x/"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PUBSUB_EMULATOR_HOST", tt.emu)

			err := queue.CheckAmbientForTest(tt.cfg)

			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func sbNamespace(ns string) queue.Config {
	return queue.Config{Driver: queue.DriverServiceBus, Queue: "q", Namespace: ns, AllowAmbientCredentials: true}
}
