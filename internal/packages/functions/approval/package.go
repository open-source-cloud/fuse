// Package approval asks people to approve something by e-mail or WhatsApp and makes the
// workflow wait for the answer (ADR-0046).
package approval

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// PackageID is the id of the approval package
const PackageID = approval.PackageID

// Store is the part of the approval repository the package uses.
type Store interface {
	Create(a *approval.Approval) (bool, error)
	FindByExec(workflowID, execID string) (*approval.Approval, error)
	SetToken(approvalID string, position int, hash string) error
	RecordDelivery(approvalID string, position int, notifiedAt *time.Time, failure string) error
}

// Options are the engine services the package uses.
type Options struct {
	Store Store
	// PublicURL is the engine's address as the people asked see it (PUBLIC_URL).
	PublicURL string
	// SendEmail is email/send; SendWhatsAppText and SendWhatsAppTemplate are the whatsapp ones.
	SendEmail            workflow.Function
	SendWhatsAppText     workflow.Function
	SendWhatsAppTemplate workflow.Function
	Now                  func() time.Time
}

type approvalPkg struct {
	Options
}

// New creates the approval package.
func New(opts Options) *workflow.Package {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	p := &approvalPkg{Options: opts}
	return workflow.NewPackage(PackageID,
		workflow.NewFunction(approval.RequestFunctionID, requestMetadata(), p.request),
	)
}

func param(name, typ, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Default: def}
}

func requestMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "title", Type: "string", Required: true, Description: "What needs approval, in one line (up to 200 characters)"},
				param("message", "string", "Details the person needs to decide. Plain text, up to 10000 characters", nil),
				{Name: "approvers", Type: "any", Required: true, Description: "Who can answer; the first answer decides. A list of e-mails, phone numbers with country code, or {email or whatsapp, name}"},
				param("expiresIn", "string", "Time to answer, e.g. 30m, 72h. Up to 720h", defaultExpiresIn.String()),
				param("onReject", "string", "fail (default): a rejection or an expired request fails the node. continue: the node succeeds and its edges choose the path by approved", onRejectFail).OneOf(onRejectFail, onRejectContinue),
				param("language", "string", "Language of the messages and the page: en or pt-BR", approval.LanguageEnglish).OneOf("en", "pt-BR"),
				param("emailDriver", "string", "smtp (default), resend or cloudflare, as in email/send", nil).OneOf("smtp", "resend", "cloudflare"),
				param("emailFrom", "string", "Sender. Required to ask by e-mail", nil),
				param("emailHost", "string", "smtp: server host", nil),
				param("emailPort", "int", "smtp: port", nil),
				param("emailSecurity", "string", "smtp: starttls (default), tls or none", nil).OneOf("starttls", "tls", "none"),
				param("emailUsername", "string", "smtp: user. Map it from a credential", nil),
				param("emailPassword", "string", "smtp: password. Map it from a credential", nil),
				param("emailApiKey", "string", "resend: API key. Map it from a credential", nil),
				param("emailApiToken", "string", "cloudflare: API token. Map it from a credential", nil),
				param("emailAccountId", "string", "cloudflare: account id", nil),
				param("whatsappToken", "string", "Access token. Required to ask by WhatsApp. Map it from a credential", nil),
				param("whatsappPhoneNumberId", "string", "Business phone number id. Required to ask by WhatsApp", nil),
				param("whatsappTemplate", "string", "Approved template, needed when the person has not written in the last 24 hours. Its body gets the title as {{1}} and its first button is a link ending in {{1}}", nil),
				param("whatsappTemplateLanguage", "string", "Language code of the template, e.g. pt_BR", nil),
			},
			Edges: workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			ConditionalOutput:      true,
			ConditionalOutputField: "approved",
			Parameters: []workflow.ParameterSchema{
				param("approved", "bool", "True only when a person approved", nil),
				param("decision", "string", "approved, rejected or expired", nil),
				param("comment", "string", "What the person wrote with the answer", nil),
				param("decidedBy", "string", "E-mail or phone of the person whose link was used", nil),
				param("decidedAt", "string", "When it was decided, RFC 3339", nil),
				param("approvalId", "string", "Id of the approval", nil),
			},
			Edges: []workflow.OutputEdgeMetadata{
				{Name: "approved", ConditionalEdge: workflow.ConditionalEdgeMetadata{Value: true}},
				{Name: "not-approved", ConditionalEdge: workflow.ConditionalEdgeMetadata{Value: false}},
			},
		},
	}
}

// ErrNoStore is returned when the engine did not give the package a store.
var ErrNoStore = errors.New("approval: no approval store is configured")

// ErrNotDelivered is returned when nobody could be asked.
var ErrNotDelivered = errors.New("approval: nobody could be notified")

// request creates the approval, asks each person and leaves the node waiting. It is safe to run
// again for the same node execution (a retry, or a replay after a restart): the approval is
// kept, people already asked are not asked twice, and an answer already given is returned.
func (p *approvalPkg) request(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if p.Store == nil {
		return workflow.NewFunctionResultError(ErrNoStore)
	}
	a, err := p.Store.FindByExec(execInfo.WorkflowID.String(), execInfo.ExecID.String())
	if err == nil && a.Status != approval.StatusPending {
		return workflow.FunctionResult{Output: a.Output()}, nil
	}

	req, reqErr := p.parse(execInfo.Input)
	if reqErr != nil {
		return workflow.NewFunctionResultError(reqErr)
	}
	if err != nil {
		if a, err = p.create(execInfo, req); err != nil {
			return workflow.NewFunctionResultError(err)
		}
	}

	if err := p.notifyAll(a, req); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultAsync(), nil
}

func (p *approvalPkg) create(execInfo *workflow.ExecutionInfo, req *request) (*approval.Approval, error) {
	now := p.Now().UTC()
	a := &approval.Approval{
		ID:           uuid.New().String(),
		WorkflowID:   execInfo.WorkflowID,
		ExecID:       execInfo.ExecID,
		Title:        req.title,
		Message:      req.message,
		Language:     req.language,
		FailOnReject: req.failOnReject,
		Status:       approval.StatusPending,
		CreatedAt:    now,
		ExpiresAt:    now.Add(req.expiresIn),
		Recipients:   req.recipients,
	}
	created, err := p.Store.Create(a)
	if err != nil {
		return nil, err
	}
	if !created {
		return nil, fmt.Errorf("approval: node execution %s already has a request", execInfo.ExecID)
	}
	return a, nil
}

// notifyAll asks every person not asked yet. One reachable person is enough to keep waiting;
// the failures of the others are stored with the approval.
func (p *approvalPkg) notifyAll(a *approval.Approval, req *request) error {
	var failures []error
	reached := 0
	for _, r := range a.Recipients {
		if r.NotifiedAt != nil {
			reached++
			continue
		}
		token, hash := approval.NewToken()
		if err := p.Store.SetToken(a.ID, r.Position, hash); err != nil {
			return err
		}
		var notifiedAt *time.Time
		var failure string
		sendErr := p.notify(a, r, req, token)
		if sendErr == nil {
			now := p.Now().UTC()
			notifiedAt = &now
			reached++
		} else {
			failure = truncate(sendErr.Error(), maxError)
			failures = append(failures, fmt.Errorf("%s: %w", r.Address, sendErr))
			log.Warn().Str("approvalId", a.ID).Int("recipient", r.Position).Str("error", failure).
				Msg("approval: could not notify a recipient")
		}
		if err := p.Store.RecordDelivery(a.ID, r.Position, notifiedAt, failure); err != nil {
			return err
		}
	}
	if reached == 0 {
		return fmt.Errorf("%w: %w", ErrNotDelivered, errors.Join(failures...))
	}
	return nil
}
