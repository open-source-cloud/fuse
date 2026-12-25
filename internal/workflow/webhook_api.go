package workflow

import (
	"fmt"
	"net/http"
	"net/textproto"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"golang.org/x/net/http/httpguts"
)

// Webhook auth types
const (
	// WebhookAuthNone lets anyone call the webhook
	WebhookAuthNone = "none"
	// WebhookAuthAPIKey asks for a Fuse API key with the write scope
	WebhookAuthAPIKey = "apiKey"
	// WebhookAuthBearer asks for a token of this webhook, kept as a secret
	WebhookAuthBearer = "bearer"
	// WebhookAuthSignature asks for the signature that secret and verify describe
	WebhookAuthSignature = "signature"
)

// WebhookAuth says who may call a webhook. A refused call gets a 401.
type WebhookAuth struct {
	Type string `json:"type" validate:"required,oneof=none apiKey bearer signature"`
	// Token is what a bearer caller must send, as a {{secret:NAME}} or {{credential:ID.FIELD}}
	// reference.
	Token string `json:"token,omitempty"`
}

// WebhookRequest passes more than the body to the workflow: what it names arrives in the trigger
// input as httpRequest.headers and httpRequest.query. The body must be JSON.
type WebhookRequest struct {
	Headers *WebhookHeaders `json:"headers,omitempty"`
	// Query describes the query parameters. Each is read as the type it declares, and a list takes
	// a repeated name. Without it every parameter is passed on as text.
	Query *DataContract `json:"query,omitempty"`
	// MaxBodyBytes is the largest body accepted. The default is 1 MiB and the most is 10 MiB.
	MaxBodyBytes int64 `json:"maxBodyBytes,omitempty" validate:"omitempty,min=1,max=10485760"`
}

// WebhookHeaders chooses the headers a workflow gets. The others are never passed on or stored.
type WebhookHeaders struct {
	// Names are the headers to pass on. A header that carries a credential cannot be one of them.
	Names []string `json:"names" validate:"required,min=1,max=50"`
	DataContract
}

// WebhookReply makes the webhook answer with the result of the workflow.
type WebhookReply struct {
	// Wait is how long the caller waits for the result. It is capped by SYNC_MAX_WAIT, which is also
	// the default.
	Wait FlexibleDuration `json:"wait,omitempty" swaggertype:"string" example:"10s"`
	// Status is the status of a good result (default 200).
	Status int `json:"status,omitempty" validate:"omitempty,min=200,max=299"`
	// Headers are added to the reply of a good result.
	Headers map[string]string `json:"headers,omitempty"`
}

const (
	defaultAPIBody = 1 << 20
	// legacyBody only protects the memory of the engine. Webhooks had no limit before.
	legacyBody = 100 << 20
)

// IsAPI reports whether the webhook uses anything that makes it an API. Only then are its method and
// content type enforced: webhooks made before keep answering as they always did.
func (c *WebhookConfig) IsAPI(typedInput bool) bool {
	return typedInput || c.Auth != nil || c.Request != nil || c.Reply != nil
}

// EffectiveMethod is the HTTP method of the webhook.
func (c *WebhookConfig) EffectiveMethod() string {
	if c.Method == "" {
		return http.MethodPost
	}
	return strings.ToUpper(c.Method)
}

// BodyLimit is the largest body the webhook accepts.
func (c *WebhookConfig) BodyLimit(typedInput bool) int64 {
	switch {
	case c.Request != nil && c.Request.MaxBodyBytes > 0:
		return c.Request.MaxBodyBytes
	case c.IsAPI(typedInput):
		return defaultAPIBody
	default:
		return legacyBody
	}
}

// MaxWebhookBody is the largest body any webhook may accept.
const MaxWebhookBody = legacyBody

// sensitiveWords mark a name that may carry a credential.
var sensitiveWords = []string{"authorization", "cookie", "token", "secret", "signature", "password", "passwd", "credential", "api-key", "apikey", "api_key", "x-amz-security"}

// IsSensitiveName reports whether a header or a query parameter may carry a credential. Its value
// never reaches a workflow, because everything that does is kept in the history of the execution.
func IsSensitiveName(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(sensitiveWords, func(word string) bool { return strings.Contains(name, word) })
}

func (c *WebhookConfig) checkAPI(typedInput bool) error {
	if !c.IsAPI(typedInput) {
		return nil
	}
	method := c.EffectiveMethod()
	if !slices.Contains([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, method) {
		return fmt.Errorf("%w: webhook method %q is not one of GET, POST, PUT, PATCH and DELETE", ErrInvalidContract, c.Method)
	}
	if method == http.MethodGet {
		if typedInput {
			return fmt.Errorf("%w: a GET webhook has no body, so describe its parameters in request.query instead of input", ErrInvalidContract)
		}
		if c.Challenge != nil {
			return fmt.Errorf("%w: a webhook with a challenge already answers GET", ErrInvalidContract)
		}
	}
	if c.Format == WebhookFormatPubSub && (method != http.MethodPost || c.Request != nil || c.Reply != nil) {
		return fmt.Errorf("%w: a webhook with the format pubsub takes POST and has no request or reply", ErrInvalidContract)
	}
	if err := c.checkAuth(); err != nil {
		return err
	}
	if c.Request != nil {
		if err := c.Request.check(); err != nil {
			return err
		}
	}
	return c.checkReply()
}

func (c *WebhookConfig) checkAuth() error {
	if c.Auth == nil {
		return nil
	}
	google := c.Verify != nil && c.Verify.Type == WebhookVerifyGoogle
	if google && c.Auth.Type != WebhookAuthSignature {
		return fmt.Errorf("%w: a webhook that verifies a Google token has auth type signature", ErrInvalidContract)
	}
	switch c.Auth.Type {
	case WebhookAuthBearer:
		if !secrets.HasSecretRef(c.Auth.Token) && !secrets.HasCredentialRef(c.Auth.Token) {
			return fmt.Errorf("%w: auth.token must be a {{secret:NAME}} or {{credential:ID.FIELD}} reference", ErrInvalidContract)
		}
	case WebhookAuthSignature:
		if c.Secret == "" && !google {
			return fmt.Errorf("%w: auth type signature needs the webhook's secret, and verify when it is not the default signature", ErrInvalidContract)
		}
	case WebhookAuthNone, WebhookAuthAPIKey:
	default:
		return fmt.Errorf("%w: auth.type %q is not one of none, apiKey, bearer and signature", ErrInvalidContract, c.Auth.Type)
	}
	if c.Auth.Type == WebhookAuthNone && c.Secret != "" {
		return fmt.Errorf("%w: auth type none cannot have a secret, use signature", ErrInvalidContract)
	}
	if c.Auth.Type != WebhookAuthBearer && c.Auth.Token != "" {
		return fmt.Errorf("%w: auth.token is only for auth type bearer", ErrInvalidContract)
	}
	return nil
}

func (r *WebhookRequest) check() error {
	if r.Query != nil {
		if err := r.Query.check("webhook request.query"); err != nil {
			return err
		}
	}
	if r.Headers == nil {
		return nil
	}
	for _, name := range r.Headers.Names {
		if !httpguts.ValidHeaderFieldName(name) {
			return fmt.Errorf("%w: %q is not a header name", ErrInvalidContract, name)
		}
		if IsSensitiveName(name) {
			return fmt.Errorf("%w: header %q may carry a credential, which would be stored with the execution", ErrInvalidContract, name)
		}
	}
	if r.Headers.Declared() {
		return r.Headers.check("webhook request.headers")
	}
	return nil
}

func (c *WebhookConfig) checkReply() error {
	if c.Reply == nil {
		return nil
	}
	if c.Response != nil {
		return fmt.Errorf("%w: a webhook has either a fixed response or a reply with the result", ErrInvalidContract)
	}
	for name, value := range c.Reply.Headers {
		if !IsReplyHeader(name, value) {
			return fmt.Errorf("%w: reply header %q cannot be set", ErrInvalidContract, name)
		}
	}
	return nil
}

// ownHeaders are set by the engine and the HTTP server.
var ownHeaders = []string{"Connection", "Content-Length", "Transfer-Encoding", "Upgrade", "Trailer", "Date"}

// IsReplyHeader reports whether a workflow may set a header of its reply.
func IsReplyHeader(name, value string) bool {
	return httpguts.ValidHeaderFieldName(name) && httpguts.ValidHeaderFieldValue(value) &&
		!slices.Contains(ownHeaders, textproto.CanonicalMIMEHeaderKey(name))
}

func (c *WebhookConfig) cloneAPI() *WebhookConfig {
	if c == nil {
		return nil
	}
	clone := *c
	if c.Auth != nil {
		auth := *c.Auth
		clone.Auth = &auth
	}
	if c.Request != nil {
		request := *c.Request
		request.Query = c.Request.Query.clone()
		if c.Request.Headers != nil {
			request.Headers = &WebhookHeaders{
				Names:        slices.Clone(c.Request.Headers.Names),
				DataContract: *c.Request.Headers.clone(),
			}
		}
		clone.Request = &request
	}
	if c.Reply != nil {
		reply := *c.Reply
		clone.Reply = &reply
	}
	return &clone
}
