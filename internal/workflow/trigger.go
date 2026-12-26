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
	// TriggerQueue triggers for each message on a queue or subscription (ADR-0041)
	TriggerQueue TriggerType = "queue"
	// TriggerEmail triggers when the built-in SMTP receiver accepts a message
	TriggerEmail TriggerType = "email"
)

// TriggerConfig defines the trigger configuration for a workflow schema
type TriggerConfig struct {
	Type    TriggerType    `json:"type" validate:"required,oneof=http cron webhook event queue email"`
	Cron    *CronConfig    `json:"cron,omitempty"`
	Webhook *WebhookConfig `json:"webhook,omitempty"`
	Event   *EventConfig   `json:"event,omitempty"`
	Queue   *QueueConfig   `json:"queue,omitempty"`
	Email   *EmailConfig   `json:"email,omitempty"`
}

// CronConfig defines cron trigger parameters
type CronConfig struct {
	// Expression is a cron expression (e.g., "*/5 * * * *" for every 5 minutes)
	Expression string `json:"expression" validate:"required"`
	// Timezone for cron evaluation (e.g., "America/New_York")
	Timezone string `json:"timezone,omitempty"`
	// Input is input data passed to the trigger node on each execution. {{schedule.date}} and
	// {{schedule.time}} in it become the time the run stands for (ADR-0081).
	Input map[string]any `json:"input,omitempty"`
	// Environment is the secret and credential environment for the runs. Empty means the engine's
	// default environment.
	Environment string `json:"environment,omitempty"`
	// Overlap says what to do when the previous run is still going: allow (default) starts another
	// one, skip drops the new one, wait starts it after the previous one, cancel stops the previous one.
	Overlap string `json:"overlap,omitempty" validate:"omitempty,oneof=allow skip wait cancel"`
	// CatchUp says what to run after the engine was down: none (default), last or all of the runs
	// it missed.
	CatchUp string `json:"catchUp,omitempty" validate:"omitempty,oneof=none last all"`
	// CatchUpWindow is how far back CatchUp looks (default 168h, at most 8760h).
	CatchUpWindow FlexibleDuration `json:"catchUpWindow,omitempty" swaggertype:"string" example:"168h" validate:"omitempty,min=0,max=31536000000000000"`
}

// Overlap policies of a cron trigger
const (
	// OverlapAllow starts the new run beside the previous one
	OverlapAllow = "allow"
	// OverlapSkip drops the new run
	OverlapSkip = "skip"
	// OverlapWait starts the new run when the previous one ended
	OverlapWait = "wait"
	// OverlapCancel cancels the previous run
	OverlapCancel = "cancel"
)

// Catch-up policies of a cron trigger
const (
	// CatchUpNone leaves missed runs out
	CatchUpNone = "none"
	// CatchUpLast runs the latest missed run
	CatchUpLast = "last"
	// CatchUpAll runs every missed run, oldest first
	CatchUpAll = "all"
)

// Spec is the schedule in the form robfig/cron reads, with the timezone in front.
func (c *CronConfig) Spec() string {
	if c.Timezone == "" {
		return c.Expression
	}
	return "CRON_TZ=" + c.Timezone + " " + c.Expression
}

// WebhookConfig defines webhook trigger parameters
type WebhookConfig struct {
	// Path is the custom webhook path (e.g., "/hooks/github-push")
	Path string `json:"path" validate:"required"`
	// Method is the HTTP method to listen for (default: POST). It is only enforced on a webhook with
	// auth, request or reply, or whose workflow has an input contract.
	Method string `json:"method,omitempty"`
	// Secret verifies the request signature. It can hold a {{secret:NAME}} or
	// {{credential:ID.FIELD}} reference, resolved in Environment, so the plaintext stays out of
	// the schema. A literal value still works.
	Secret string `json:"secret,omitempty"`
	// Environment scopes secret and credential references (ADR-0031). Empty means the engine's
	// default environment.
	Environment string `json:"environment,omitempty"`
	// Verify selects how the request is checked. Default: HMAC-SHA256 of Secret in
	// X-Hub-Signature-256. The google type needs no Secret.
	Verify *WebhookVerify `json:"verify,omitempty"`
	// Format is "pubsub" for a Pub/Sub push subscription: the message is unpacked into the input a
	// queue trigger gives, and a message that comes again does not start a second run.
	Format string `json:"format,omitempty" validate:"omitempty,oneof=pubsub"`
	// Challenge answers the GET verification handshake used by Meta (WhatsApp, Instagram).
	Challenge *WebhookChallenge `json:"challenge,omitempty"`
	// Response replaces the default JSON reply, for providers that expect a specific answer.
	Response *WebhookResponse `json:"response,omitempty"`
	// Telegram, when set, makes the engine point the bot at this route when the schema is saved
	// or a version is activated, and remove it when the trigger goes away (issue #158).
	Telegram *WebhookTelegram `json:"telegram,omitempty"`
	// Auth says who may call the webhook. Without it, Secret alone decides.
	Auth *WebhookAuth `json:"auth,omitempty"`
	// Request passes headers and query parameters to the workflow.
	Request *WebhookRequest `json:"request,omitempty"`
	// Reply answers with the result of the workflow, instead of with its id.
	Reply *WebhookReply `json:"reply,omitempty"`
}

// WebhookTelegram sets a Telegram bot's webhook to the trigger's route. The trigger's Secret is
// sent as the bot's secret_token, so Verify should be {"type": "token"}.
type WebhookTelegram struct {
	// Token is the bot token, as a {{credential:ID.FIELD}} reference.
	Token string `json:"token" validate:"required"`
	// AllowedUpdates limits the update types Telegram sends (e.g. ["message", "callback_query"]).
	AllowedUpdates []string `json:"allowedUpdates,omitempty"`
	// DropPendingUpdates drops updates queued while no webhook was set.
	DropPendingUpdates bool `json:"dropPendingUpdates,omitempty"`
}

// Webhook verification types
const (
	// WebhookVerifyHMAC checks an HMAC of the raw body sent in a header (GitHub, Meta, Shopify)
	WebhookVerifyHMAC = "hmac"
	// WebhookVerifyStripe checks a timestamped signature: header "t=<unix>,v1=<hex>" over "<t>.<body>"
	WebhookVerifyStripe = "stripe"
	// WebhookVerifyToken compares a header with the secret (Telegram X-Telegram-Bot-Api-Secret-Token)
	WebhookVerifyToken = "token"
	// WebhookVerifySvix checks the signature of services that send webhooks through Svix, such as
	// Resend and Clerk, or by the Standard Webhooks specification. A webhook that comes again does not
	// start a second workflow.
	WebhookVerifySvix = "svix"
	// WebhookVerifyGoogle checks the ID token that Google sends as a bearer token (Pub/Sub push,
	// Cloud Scheduler, Cloud Tasks, Eventarc)
	WebhookVerifyGoogle = "google"
)

// WebhookVerify configures how the webhook secret is checked
type WebhookVerify struct {
	// Type is hmac (default), stripe, svix, token or google
	Type string `json:"type,omitempty" validate:"omitempty,oneof=hmac stripe svix token google"`
	// Header carrying the signature or token. Defaults: X-Hub-Signature-256 (hmac),
	// Stripe-Signature (stripe), X-Telegram-Bot-Api-Secret-Token (token)
	Header string `json:"header,omitempty"`
	// Prefix before the signature in the header, for hmac (default "sha256=" with the default
	// header, none otherwise)
	Prefix *string `json:"prefix,omitempty"`
	// Algorithm for hmac: sha256 (default), sha1 or sha512
	Algorithm string `json:"algorithm,omitempty" validate:"omitempty,oneof=sha256 sha1 sha512"`
	// Encoding of the hmac signature: hex (default) or base64
	Encoding string `json:"encoding,omitempty" validate:"omitempty,oneof=hex base64"`
	// ToleranceSeconds is how old a stripe or svix timestamp may be (default 300)
	ToleranceSeconds int `json:"toleranceSeconds,omitempty" validate:"omitempty,min=1"`
	// Audience the google token must be made for. Pub/Sub uses the push endpoint URL by default.
	Audience string `json:"audience,omitempty" validate:"required_if=Type google"`
	// ServiceAccount is the e-mail of the service account that must have signed the google token.
	ServiceAccount string `json:"serviceAccount,omitempty" validate:"required_if=Type google"`
}

// WebhookChallenge configures the GET verification handshake: GET <path>?hub.mode=subscribe&
// hub.verify_token=<token>&hub.challenge=<value> is answered with <value> when the token matches.
type WebhookChallenge struct {
	// VerifyToken is the expected hub.verify_token. It can hold a secret or credential reference.
	VerifyToken string `json:"verifyToken" validate:"required"`
}

// WebhookResponse is the reply sent after the workflow is triggered
type WebhookResponse struct {
	// Status code (default 200)
	Status int `json:"status,omitempty" validate:"omitempty,min=100,max=599"`
	// Body sent as is
	Body string `json:"body,omitempty"`
	// ContentType of Body (default text/plain; charset=utf-8)
	ContentType string `json:"contentType,omitempty"`
}

// WebhookFormatPubSub is the envelope of a Pub/Sub push subscription
const WebhookFormatPubSub = "pubsub"

// EventConfig defines event trigger parameters
type EventConfig struct {
	// EventType is the event to listen for: "workflow.completed", "workflow.failed",
	// "workflow.cancelled", or "workflow.ended" for any of the three.
	EventType string `json:"eventType" validate:"required"`
	// Workflows are the ids of the workflows to follow. Empty follows all the others, and the input
	// then says which one ended and not what it gave (ADR-0113).
	Workflows []string `json:"workflows,omitempty" validate:"omitempty,max=100,dive,required"`
	// Filter is an optional expr-lang expression over the fields of the event
	Filter string `json:"filter,omitempty"`
	// Environment is the secret and credential environment for the runs. Empty means the engine's
	// default environment.
	Environment string `json:"environment,omitempty"`
}

// QueueConfig defines queue trigger parameters (ADR-0041). Each message starts one workflow
// whose trigger input is the message; the message is acked once the workflow is saved.
type QueueConfig struct {
	// Driver is "sqs", "pubsub", "servicebus", "kafka", "rabbitmq" or "nats".
	Driver string `json:"driver" validate:"required,oneof=sqs pubsub servicebus kafka rabbitmq nats"`
	// Queue is the SQS queue URL, the Service Bus queue (or topic, with Subscription), the Kafka
	// topic, the RabbitMQ queue or the NATS stream.
	Queue string `json:"queue,omitempty"`
	// Subscription is the Pub/Sub subscription, the Service Bus topic subscription, the Kafka
	// consumer group or the NATS durable consumer.
	Subscription string `json:"subscription,omitempty"`
	// Project is the GCP project (Pub/Sub).
	Project string `json:"project,omitempty"`
	// Region is the AWS region (SQS); empty uses the default chain.
	Region string `json:"region,omitempty"`
	// Namespace is the Service Bus namespace host, used when the credential has no connection string.
	Namespace string `json:"namespace,omitempty"`
	// Endpoint is the address of the Kafka, RabbitMQ or NATS servers. For the cloud services it
	// overrides the service endpoint (LocalStack, emulators).
	Endpoint string `json:"endpoint,omitempty"`
	// Credential is the id of the credential that holds the driver keys (ADR-0031). Empty uses
	// the SDK's default chain (instance roles, workload identity, environment).
	Credential string `json:"credential,omitempty"`
	// Environment is the secret and credential environment for the runs.
	Environment string `json:"environment,omitempty"`
	// Concurrency caps the messages handled at once by this trigger on one node (default 4).
	Concurrency int `json:"concurrency,omitempty" validate:"omitempty,min=1,max=100"`
}

// EmailConfig defines e-mail trigger parameters. The built-in SMTP receiver
// (EMAIL_SMTP_ADDR) starts a workflow for each message sent to Address.
type EmailConfig struct {
	// Address is the recipient that starts the workflow: a full address
	// ("orders@in.example.com") or a whole domain ("@in.example.com").
	Address string `json:"address" validate:"required"`
	// Environment is the secret and credential environment for the run.
	Environment string `json:"environment,omitempty"`
}
