// Package email sends e-mail over SMTP or a provider API (Resend, Cloudflare Email Sending) and
// parses raw messages, for example ones forwarded by an inbound webhook or received by the
// engine's own SMTP listener (trigger type "email").
package email

import (
	"errors"
	"net/http"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the email package
const PackageID = "fuse/pkg/email"

// SendFunctionID is the id of the send function
const SendFunctionID = "send"

// Provider API endpoints
const (
	DefaultResendBase     = "https://api.resend.com"
	DefaultCloudflareBase = "https://api.cloudflare.com/client/v4"
)

const defaultTimeout = 60 * time.Second

// Options configure the package. Every field may be left empty.
type Options struct {
	Files          *files.Store
	HTTPClient     *http.Client
	ResendBase     string
	CloudflareBase string
	Now            func() time.Time
}

type emailPkg struct {
	files          *files.Store
	http           *http.Client
	resendBase     string
	cloudflareBase string
	now            func() time.Time
}

// New creates the email package.
func New(opts Options) *workflow.Package {
	e := &emailPkg{files: opts.Files, http: opts.HTTPClient, resendBase: opts.ResendBase, cloudflareBase: opts.CloudflareBase, now: opts.Now}
	if e.http == nil {
		e.http = &http.Client{}
	}
	if e.resendBase == "" {
		e.resendBase = DefaultResendBase
	}
	if e.cloudflareBase == "" {
		e.cloudflareBase = DefaultCloudflareBase
	}
	if e.now == nil {
		e.now = time.Now
	}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(SendFunctionID, sendMetadata(), e.send),
		workflow.NewFunction("parse", parseMetadata(), e.parse),
	)
}

func p(name, typ, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Default: def}
}

func metadataWith(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: output, Edges: []workflow.OutputEdgeMetadata{}},
	}
}

func sendMetadata() workflow.FunctionMetadata {
	return metadataWith([]workflow.ParameterSchema{
		p("driver", "string", "smtp (default), resend or cloudflare", DriverSMTP).OneOf(DriverSMTP, DriverResend, DriverCloudflare),
		{Name: "from", Type: "string", Required: true, Description: "Sender, e.g. Loja <pedidos@loja.com.br>"},
		{Name: "to", Type: "any", Required: true, Description: "Recipients: a list, or a comma separated string"},
		p("cc", "any", "Cc recipients", nil),
		p("bcc", "any", "Bcc recipients (never shown in headers)", nil),
		p("replyTo", "any", "Reply-To addresses", nil),
		p("subject", "string", "Subject", nil),
		p("text", "string", "Plain text body", nil),
		p("html", "string", "HTML body", nil),
		p("attachments", "[]any", "Object store keys, or {file, filename, contentType}", nil),
		p("headers", "map", "Extra headers, e.g. In-Reply-To", nil),
		p("host", "string", "smtp: server host", nil),
		p("port", "int", "smtp: port (587 with starttls, 465 with tls)", nil),
		p("security", "string", "smtp: starttls, tls or none. By default tls on port 465 and starttls on any other", nil).OneOf("starttls", securityTLS, "none"),
		p("username", "string", "smtp: user. Map it from a credential", nil),
		p("password", "string", "smtp: password. Map it from a credential", nil),
		p("apiKey", "string", "resend: API key. Map it from a credential", nil),
		p("apiToken", "string", "cloudflare: API token with Email Sending permission", nil),
		p("accountId", "string", "cloudflare: account id", nil),
		p("timeout", "int", "Timeout in seconds", 60),
	}, []workflow.ParameterSchema{
		p("messageId", "string", "Message-ID, or the provider's id", nil),
		p("recipients", "int", "Number of recipients", nil),
		p("provider", "any", "The provider's answer, for resend and cloudflare", nil),
	})
}

func (e *emailPkg) send(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	d := defaultTimeout
	if s := input.GetInt("timeout"); s > 0 {
		d = time.Duration(s) * time.Second
	}
	ctx, cancel := contextWithTimeout(d)
	defer cancel()
	m, err := outgoingFrom(ctx, input, e.files)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	m.key = execInfo.StepKey
	res, err := e.deliver(ctx, input.GetStr("driver"), input, m)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{
		"messageId": res.messageID, "recipients": len(m.recipients()), "provider": res.provider,
	}), nil
}

func parseMetadata() workflow.FunctionMetadata {
	return metadataWith([]workflow.ParameterSchema{
		p("raw", "string", "The raw message (RFC 5322), e.g. from an inbound webhook", nil),
		p("rawBase64", "string", "The raw message as base64", nil),
		p("file", "string", "Object store key of a .eml file", nil),
	}, []workflow.ParameterSchema{
		p("from", "[]map", "Senders: name and address", nil),
		p("fromAddress", "string", "Address of the first sender", nil),
		p("to", "[]map", "Recipients", nil),
		p("cc", "[]map", "Cc recipients", nil),
		p("subject", "string", "Subject", nil),
		p("date", "string", "Date, RFC 3339", nil),
		p("messageId", "string", "Message-ID", nil),
		p("inReplyTo", "string", "In-Reply-To", nil),
		p("text", "string", "Plain text body", nil),
		p("html", "string", "HTML body", nil),
		p("attachments", "[]map", "filename, contentType, size and the object store file key", nil),
	})
}

// ErrNoMessage is returned when parse gets no message
var ErrNoMessage = errors.New("set raw, rawBase64 or file")

func (e *emailPkg) parse(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	ctx, cancel := contextWithTimeout(defaultTimeout)
	defer cancel()
	raw, err := e.files.Load(ctx, execInfo.Input.GetStr, files.Source{Key: "file", Text: "raw", Base64: "rawBase64"})
	if err != nil {
		if errors.Is(err, files.ErrNoSource) {
			err = ErrNoMessage
		}
		return workflow.NewFunctionResultError(err)
	}
	out, err := Parse(ctx, raw, e.files)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(out), nil
}
