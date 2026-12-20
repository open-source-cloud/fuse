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
	// TriggerEmail triggers when the built-in SMTP receiver accepts a message
	TriggerEmail TriggerType = "email"
)

// TriggerConfig defines the trigger configuration for a workflow schema
type TriggerConfig struct {
	Type    TriggerType    `json:"type" validate:"required,oneof=http cron webhook event email"`
	Cron    *CronConfig    `json:"cron,omitempty"`
	Webhook *WebhookConfig `json:"webhook,omitempty"`
	Event   *EventConfig   `json:"event,omitempty"`
	Email   *EmailConfig   `json:"email,omitempty"`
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
	// Secret verifies the request signature. It can hold a {{secret:NAME}} or
	// {{credential:ID.FIELD}} reference, resolved in Environment, so the plaintext stays out of
	// the schema. A literal value still works.
	Secret string `json:"secret,omitempty"`
	// Environment scopes secret and credential references (ADR-0031). Empty means the engine's
	// default environment.
	Environment string `json:"environment,omitempty"`
	// Verify selects how Secret is checked. Default: HMAC-SHA256 in X-Hub-Signature-256.
	Verify *WebhookVerify `json:"verify,omitempty"`
	// Challenge answers the GET verification handshake used by Meta (WhatsApp, Instagram).
	Challenge *WebhookChallenge `json:"challenge,omitempty"`
	// Response replaces the default JSON reply, for providers that expect a specific answer.
	Response *WebhookResponse `json:"response,omitempty"`
}

// Webhook verification types
const (
	// WebhookVerifyHMAC checks an HMAC of the raw body sent in a header (GitHub, Meta, Shopify)
	WebhookVerifyHMAC = "hmac"
	// WebhookVerifyStripe checks a timestamped signature: header "t=<unix>,v1=<hex>" over "<t>.<body>"
	WebhookVerifyStripe = "stripe"
	// WebhookVerifyToken compares a header with the secret (Telegram X-Telegram-Bot-Api-Secret-Token)
	WebhookVerifyToken = "token"
)

// WebhookVerify configures how the webhook secret is checked
type WebhookVerify struct {
	// Type is hmac (default), stripe or token
	Type string `json:"type,omitempty" validate:"omitempty,oneof=hmac stripe token"`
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
	// ToleranceSeconds is how old a stripe timestamp may be (default 300)
	ToleranceSeconds int `json:"toleranceSeconds,omitempty" validate:"omitempty,min=1"`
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

// EventConfig defines event trigger parameters
type EventConfig struct {
	// EventType is the event name to listen for (e.g., "workflow.completed", "order.created")
	EventType string `json:"eventType" validate:"required"`
	// Filter is an optional expr-lang expression to filter matching events
	Filter string `json:"filter,omitempty"`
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
