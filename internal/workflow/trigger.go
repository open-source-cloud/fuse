package workflow

// TriggerType classifies how a workflow is initiated
type TriggerType string

const (
	// TriggerHTTP is the default trigger type — explicit API call
	TriggerHTTP TriggerType = "http"
	// TriggerCron triggers on a cron schedule
	TriggerCron TriggerType = "cron"
	// TriggerWebhook triggers when a specific webhook URL is called
	TriggerWebhook TriggerType = "webhook"
	// TriggerEvent triggers when a matching internal event is emitted
	TriggerEvent TriggerType = "event"
	// TriggerQueue triggers for each message on a queue or subscription (ADR-0040)
	TriggerQueue TriggerType = "queue"
)

// TriggerConfig defines the trigger configuration for a workflow schema
type TriggerConfig struct {
	Type    TriggerType    `json:"type" validate:"required,oneof=http cron webhook event queue"`
	Cron    *CronConfig    `json:"cron,omitempty"`
	Webhook *WebhookConfig `json:"webhook,omitempty"`
	Event   *EventConfig   `json:"event,omitempty"`
	Queue   *QueueConfig   `json:"queue,omitempty"`
}

// CronConfig defines cron trigger parameters
type CronConfig struct {
	// Expression is a cron expression (e.g., "0 */5 * * *" for every 5 minutes)
	Expression string `json:"expression" validate:"required"`
	// Timezone for cron evaluation (e.g., "America/New_York")
	Timezone string `json:"timezone,omitempty"`
	// Input is static input data passed to the trigger node on each execution
	Input map[string]any `json:"input,omitempty"`
}

// WebhookConfig defines webhook trigger parameters
type WebhookConfig struct {
	// Path is the custom webhook path (e.g., "/hooks/github-push")
	Path string `json:"path" validate:"required"`
	// Method is the HTTP method to listen for (default: POST)
	Method string `json:"method,omitempty"`
	// Secret is an optional HMAC secret for webhook signature verification
	Secret string `json:"secret,omitempty"`
}

// EventConfig defines event trigger parameters
type EventConfig struct {
	// EventType is the event name to listen for (e.g., "workflow.completed", "order.created")
	EventType string `json:"eventType" validate:"required"`
	// Filter is an optional expr-lang expression to filter matching events
	Filter string `json:"filter,omitempty"`
}

// QueueConfig defines queue trigger parameters (ADR-0040). Each message starts one workflow
// whose trigger input is the message; the message is acked once the workflow is saved.
type QueueConfig struct {
	// Driver is "sqs", "pubsub" or "servicebus".
	Driver string `json:"driver" validate:"required,oneof=sqs pubsub servicebus"`
	// Queue is the SQS queue URL, or the Service Bus queue (or topic, with Subscription).
	Queue string `json:"queue,omitempty"`
	// Subscription is the Pub/Sub subscription, or the Service Bus topic subscription.
	Subscription string `json:"subscription,omitempty"`
	// Project is the GCP project (Pub/Sub).
	Project string `json:"project,omitempty"`
	// Region is the AWS region (SQS); empty uses the default chain.
	Region string `json:"region,omitempty"`
	// Namespace is the Service Bus namespace host, used when the credential has no connection string.
	Namespace string `json:"namespace,omitempty"`
	// Endpoint overrides the service endpoint (LocalStack, emulators).
	Endpoint string `json:"endpoint,omitempty"`
	// Credential is the id of the credential that holds the driver keys (ADR-0031). Empty uses
	// the SDK's default chain (instance roles, workload identity, environment).
	Credential string `json:"credential,omitempty"`
	// Environment is the secret and credential environment for the runs.
	Environment string `json:"environment,omitempty"`
	// Concurrency caps the messages handled at once by this trigger on one node (default 4).
	Concurrency int `json:"concurrency,omitempty" validate:"omitempty,min=1,max=100"`
}
