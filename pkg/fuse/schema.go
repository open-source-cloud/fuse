package fuse

import "encoding/json"

// Schema is a workflow graph schema, the body of PUT /v1/schemas/{schemaID}. It mirrors the
// engine's JSON format; durations are strings such as "30s" or "5m".
type Schema struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Nodes    []Node            `json:"nodes"`
	Edges    []Edge            `json:"edges"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Tags     map[string]string `json:"tags,omitempty"`
	// RunMetadata names what each run keeps, so that lists of runs can be filtered by it. In a value,
	// {{input.FIELD}} stands for a field of the trigger input.
	RunMetadata   map[string]string `json:"runMetadata,omitempty"`
	Timeout       *GraphTimeout     `json:"timeout,omitempty"`
	Concurrency   *Concurrency      `json:"concurrency,omitempty"`
	Debounce      *Debounce         `json:"debounce,omitempty"`
	SpendLimit    *SpendLimit       `json:"spendLimit,omitempty"`
	TriggerConfig *TriggerConfig    `json:"triggerConfig,omitempty"`
	// OnFailure says who is told when the workflow ends in error. Nil uses the engine default.
	OnFailure *OnFailure `json:"onFailure,omitempty"`
	// OnEnd says which systems get a signed webhook when a run ends, besides those of the engine.
	OnEnd *OnEnd      `json:"onEnd,omitempty"`
	A2A   *A2AConfig  `json:"a2a,omitempty"`
	Chat  *ChatConfig `json:"chat,omitempty"`
	// Input describes the trigger input, whatever starts the workflow.
	Input *DataContract `json:"input,omitempty"`
	// Output says what the result of the workflow is and what it must look like.
	Output *OutputContract `json:"output,omitempty"`
}

// OnFailure says who is told when a workflow ends in error. An empty Notify turns the notices off.
type OnFailure struct {
	Notify []FailureNotify `json:"notify"`
}

// FailureNotify is one destination of a failure notice.
type FailureNotify struct {
	Channel string         `json:"channel"` // email, telegram, whatsapp or webhook
	Input   map[string]any `json:"input"`
}

// OnEnd says which systems are told when a run ends, whatever its result.
type OnEnd struct {
	Notify []RunEndNotify `json:"notify"`
}

// RunEndNotify is a webhook that gets a signed POST.
type RunEndNotify struct {
	URL     string            `json:"url"`
	Secret  string            `json:"secret"` // signs the notice; whsec_ and base64, or any text
	Headers map[string]string `json:"headers,omitempty"`
}

// DataContract describes data with a saved data model or a JSON Schema written in place.
type DataContract struct {
	// Model is a saved data model, "id" or "id@version".
	Model string `json:"model,omitempty"`
	// Schema is a JSON Schema, used instead of Model.
	Schema json.RawMessage `json:"schema,omitempty"`
	// Strict refuses fields the schema does not list. It is on unless set to false.
	Strict *bool `json:"strict,omitempty"`
}

// OutputContract says what the result of a workflow is and what it must look like.
type OutputContract struct {
	DataContract
	// Value is where the result is, "node" or "node.field". Empty means the body of a
	// system/respond node, or the output of the nodes with nothing after them.
	Value string `json:"value,omitempty"`
}

// A2AConfig publishes a workflow as an agent that other agents call over the Agent2Agent
// protocol, at /a2a/{schemaID}.
type A2AConfig struct {
	Enabled bool `json:"enabled"`
	// Description tells other agents what this one does and when to use it.
	Description string `json:"description,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Output is the value the caller gets, "node" or "node.field". Empty means the output of the
	// nodes with nothing after them.
	Output    string        `json:"output,omitempty"`
	Questions []A2AQuestion `json:"questions,omitempty"`
}

// A2AQuestion is a system/wait node that the caller answers with its next message.
type A2AQuestion struct {
	Node   string `json:"node"`
	Prompt string `json:"prompt"`
}

// ChatConfig lets people and apps talk to the agents of a workflow, at /v1/chat/{schemaID}.
type ChatConfig struct {
	Enabled     bool   `json:"enabled"`
	Environment string `json:"environment,omitempty"`
	// ShowTools also gives the caller the tool calls of the agent, with their arguments and results.
	ShowTools bool `json:"showTools,omitempty"`
}

// Node is one step of a schema: it runs a function from a registered package.
type Node struct {
	ID string `json:"id"`
	// Function is the package function reference, for example "fuse/pkg/debug/nil".
	Function string       `json:"function"`
	Retry    *RetryPolicy `json:"retry,omitempty"`
	Timeout  *NodeTimeout `json:"timeout,omitempty"`
	Merge    *Merge       `json:"merge,omitempty"`
	// Undo runs when the workflow fails or is cancelled after this node ended.
	Undo *Undo `json:"undo,omitempty"`
}

// Undo is the function that undoes what a node did. The last node to end is undone first.
type Undo struct {
	Function string `json:"function"`
	// Input can read the output of the node and of the nodes before it.
	Input []InputMapping `json:"input,omitempty"`
	// Retry is 3 more tries when nil.
	Retry *RetryPolicy `json:"retry,omitempty"`
	// Timeout limits one try, to 5 minutes when nil.
	Timeout *NodeTimeout `json:"timeout,omitempty"`
	// EvenIfFailed also undoes a node that failed, or that ended in a way nobody knows.
	EvenIfFailed bool `json:"evenIfFailed,omitempty"`
}

// RetryPolicy controls how a failed node is retried.
type RetryPolicy struct {
	MaxAttempts int     `json:"maxAttempts"`
	Backoff     Backoff `json:"backoff"`
}

// Backoff is the wait between retries. Type is "fixed", "exponential" or "linear".
type Backoff struct {
	Type            string  `json:"type"`
	InitialInterval string  `json:"initialInterval"`
	MaxInterval     string  `json:"maxInterval"`
	Multiplier      float64 `json:"multiplier,omitempty"`
}

// NodeTimeout limits how long one node execution may run.
type NodeTimeout struct {
	Execution string `json:"execution,omitempty"`
}

// GraphTimeout limits how long a whole workflow execution may run.
type GraphTimeout struct {
	Total string `json:"total,omitempty"`
}

// Merge sets how a node joins the outputs of parallel branches. Strategy is "append",
// "merge", "first", "last" or "keyed".
type Merge struct {
	Strategy string `json:"strategy"`
}

// Concurrency caps concurrent executions of a schema, optionally per Key expression.
// Priority is an expression too: of those that wait, a higher number starts first.
type Concurrency struct {
	Limit    int    `json:"limit"`
	Key      string `json:"key,omitempty"`
	Priority string `json:"priority,omitempty"`
}

// Debounce joins events that repeat into one execution: only that of the latest event runs, once no
// other with the same Key arrived for Wait, or MaxWait after the first. Wait and MaxWait are Go
// durations such as "30s". Key is an expression over the trigger input.
type Debounce struct {
	Key     string `json:"key,omitempty"`
	Wait    string `json:"wait"`
	MaxWait string `json:"maxWait,omitempty"`
}

// SpendLimit caps what the AI nodes of a schema may spend, in US dollars: per run, per day and per
// calendar month (UTC). A nil limit does not apply.
type SpendLimit struct {
	RunUSD   *float64 `json:"runUsd,omitempty"`
	DayUSD   *float64 `json:"dayUsd,omitempty"`
	MonthUSD *float64 `json:"monthUsd,omitempty"`
}

// Edge connects two nodes, optionally with a condition and input mappings.
type Edge struct {
	ID          string         `json:"id"`
	From        string         `json:"from"`
	To          string         `json:"to"`
	Conditional *EdgeCondition `json:"conditional,omitempty"`
	Input       []InputMapping `json:"input,omitempty"`
	OnError     bool           `json:"onError,omitempty"`
}

// EdgeCondition gates an edge. Type is "exact" (default), "expression" or "default".
type EdgeCondition struct {
	Name       string `json:"name"`
	Type       string `json:"type,omitempty"`
	Value      any    `json:"value,omitempty"`
	Expression string `json:"expression,omitempty"`
}

// Input mapping sources.
const (
	SourceSchema     = "schema"
	SourceFlow       = "flow"
	SourceSecret     = "secret"
	SourceCredential = "credential"
)

// InputMapping maps a value into a node input field (MapTo). Source is one of the Source*
// constants: "schema" takes Value, "flow" reads Variable from earlier outputs, "secret" and
// "credential" resolve Variable from the secret store.
type InputMapping struct {
	Source   string `json:"source"`
	Variable string `json:"variable,omitempty"`
	Value    any    `json:"value,omitempty"`
	MapTo    string `json:"mapTo"`
}

// Trigger types.
const (
	TriggerHTTP    = "http"
	TriggerCron    = "cron"
	TriggerWebhook = "webhook"
	TriggerEvent   = "event"
	TriggerQueue   = "queue"
	TriggerEmail   = "email"
)

// TriggerConfig says how a schema starts. Type is one of the Trigger* constants.
type TriggerConfig struct {
	Type    string          `json:"type"`
	Cron    *CronTrigger    `json:"cron,omitempty"`
	Webhook *WebhookTrigger `json:"webhook,omitempty"`
	Event   *EventTrigger   `json:"event,omitempty"`
	Queue   *QueueTrigger   `json:"queue,omitempty"`
	Email   *EmailTrigger   `json:"email,omitempty"`
}

// CronTrigger runs a schema on a cron expression. {{schedule.date}} and {{schedule.time}} in Input
// become the time the run stands for. Overlap is one of the Overlap* constants and CatchUp one of
// the CatchUp* constants.
type CronTrigger struct {
	Expression    string         `json:"expression"`
	Timezone      string         `json:"timezone,omitempty"`
	Input         map[string]any `json:"input,omitempty"`
	Environment   string         `json:"environment,omitempty"`
	Overlap       string         `json:"overlap,omitempty"`
	CatchUp       string         `json:"catchUp,omitempty"`
	CatchUpWindow string         `json:"catchUpWindow,omitempty"`
}

// What a cron trigger does when the previous run is still going.
const (
	OverlapAllow  = "allow"  // start another one (default)
	OverlapSkip   = "skip"   // drop the new run
	OverlapWait   = "wait"   // start it after the previous one
	OverlapCancel = "cancel" // cancel the previous run
)

// What a cron trigger runs after the engine was down.
const (
	CatchUpNone = "none" // nothing (default)
	CatchUpLast = "last" // the latest missed run
	CatchUpAll  = "all"  // every missed run, oldest first
)

// WebhookTrigger runs a schema when a request reaches /v1/hooks/{Path}. Secret can hold a
// {{secret:NAME}} or {{credential:ID.FIELD}} reference, resolved in Environment.
type WebhookTrigger struct {
	Path        string            `json:"path"`
	Method      string            `json:"method,omitempty"`
	Secret      string            `json:"secret,omitempty"`
	Environment string            `json:"environment,omitempty"`
	Verify      *WebhookVerify    `json:"verify,omitempty"`
	Format      string            `json:"format,omitempty"`
	Challenge   *WebhookChallenge `json:"challenge,omitempty"`
	Response    *WebhookResponse  `json:"response,omitempty"`
	Telegram    *WebhookTelegram  `json:"telegram,omitempty"`
	// Auth, Request and Reply make the webhook an API: only its method, only JSON.
	Auth    *WebhookAuth    `json:"auth,omitempty"`
	Request *WebhookRequest `json:"request,omitempty"`
	Reply   *WebhookReply   `json:"reply,omitempty"`
}

// Webhook auth types for WebhookAuth.Type.
const (
	WebhookAuthNone      = "none"
	WebhookAuthAPIKey    = "apiKey"
	WebhookAuthBearer    = "bearer"
	WebhookAuthSignature = "signature"
)

// WebhookAuth says who may call a webhook.
type WebhookAuth struct {
	Type string `json:"type"`
	// Token is what a bearer caller must send, as a secret or credential reference.
	Token string `json:"token,omitempty"`
}

// WebhookRequest passes headers and query parameters to the workflow, as httpRequest.headers and
// httpRequest.query of the trigger input.
type WebhookRequest struct {
	Headers      *WebhookHeaders `json:"headers,omitempty"`
	Query        *DataContract   `json:"query,omitempty"`
	MaxBodyBytes int64           `json:"maxBodyBytes,omitempty"`
}

// WebhookHeaders chooses the headers a workflow gets.
type WebhookHeaders struct {
	Names []string `json:"names"`
	DataContract
}

// WebhookReply makes a webhook answer with the result of the workflow. Wait is a duration such as
// "10s".
type WebhookReply struct {
	Wait    string            `json:"wait,omitempty"`
	Status  int               `json:"status,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// WebhookTelegram makes the engine point a Telegram bot at the webhook route when the schema is
// saved, and delete the bot's webhook when the trigger goes away. Token is a credential reference.
type WebhookTelegram struct {
	Token              string   `json:"token"`
	AllowedUpdates     []string `json:"allowedUpdates,omitempty"`
	DropPendingUpdates bool     `json:"dropPendingUpdates,omitempty"`
}

// Webhook verification types for WebhookVerify.Type.
const (
	WebhookVerifyHMAC   = "hmac"
	WebhookVerifyStripe = "stripe"
	WebhookVerifySvix   = "svix"
	WebhookVerifyToken  = "token"
)

// WebhookVerify says how the webhook secret is checked.
type WebhookVerify struct {
	Type             string  `json:"type,omitempty"`
	Header           string  `json:"header,omitempty"`
	Prefix           *string `json:"prefix,omitempty"`
	Algorithm        string  `json:"algorithm,omitempty"`
	Encoding         string  `json:"encoding,omitempty"`
	ToleranceSeconds int     `json:"toleranceSeconds,omitempty"`
	Audience         string  `json:"audience,omitempty"`
	ServiceAccount   string  `json:"serviceAccount,omitempty"`
}

// WebhookChallenge answers the GET verification handshake used by Meta.
type WebhookChallenge struct {
	VerifyToken string `json:"verifyToken"`
}

// WebhookResponse replaces the default reply sent after the workflow is triggered.
type WebhookResponse struct {
	Status      int    `json:"status,omitempty"`
	Body        string `json:"body,omitempty"`
	ContentType string `json:"contentType,omitempty"`
}

// QueueTrigger runs a schema for each message on an SQS queue, a Pub/Sub subscription or a
// Service Bus queue or subscription. The message is the trigger input.
type QueueTrigger struct {
	Driver       string `json:"driver"`
	Queue        string `json:"queue,omitempty"`
	Subscription string `json:"subscription,omitempty"`
	Project      string `json:"project,omitempty"`
	Region       string `json:"region,omitempty"`
	Namespace    string `json:"namespace,omitempty"`
	Endpoint     string `json:"endpoint,omitempty"`
	Credential   string `json:"credential,omitempty"`
	Environment  string `json:"environment,omitempty"`
	Concurrency  int    `json:"concurrency,omitempty"`
}

// EmailTrigger runs a schema when the engine's SMTP receiver accepts a message for Address.
type EmailTrigger struct {
	Address     string `json:"address"`
	Environment string `json:"environment,omitempty"`
}

// EventTrigger runs a schema when an engine event of EventType happens.
type EventTrigger struct {
	EventType   string   `json:"eventType"`
	Workflows   []string `json:"workflows,omitempty"`
	Filter      string   `json:"filter,omitempty"`
	Environment string   `json:"environment,omitempty"`
}
