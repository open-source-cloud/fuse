// Package approval holds the human approval domain: a request a workflow waits on, the people
// asked, and the secret links they answer with (ADR-0046).
package approval

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Status is the state of an approval.
type Status string

const (
	// StatusPending means nobody answered yet.
	StatusPending Status = "pending"
	// StatusApproved means a recipient approved.
	StatusApproved Status = "approved"
	// StatusRejected means a recipient rejected.
	StatusRejected Status = "rejected"
	// StatusExpired means the deadline passed without an answer.
	StatusExpired Status = "expired"
)

// Channel is how a recipient is asked.
type Channel string

const (
	// ChannelEmail asks by e-mail.
	ChannelEmail Channel = "email"
	// ChannelWhatsApp asks by WhatsApp message.
	ChannelWhatsApp Channel = "whatsapp"
)

// PathPrefix is the public path of the answer page; the recipient's token follows it.
const PathPrefix = "/approvals/"

// PackageID is the id of the function package that creates approvals.
const PackageID = "fuse/pkg/approval"

// RequestFunctionID is the id of the function that asks and waits.
const RequestFunctionID = "request"

// RequestFullFunctionID is the full id of that function.
const RequestFullFunctionID = PackageID + "/" + RequestFunctionID

type (
	// Approval is one request, created by one execution of a node. The first answer decides it.
	Approval struct {
		ID         string
		WorkflowID workflow.ID
		ExecID     workflow.ExecID
		Title      string
		Message    string
		Language   string
		// FailOnReject makes a rejection or an expiry fail the node.
		FailOnReject bool
		Status       Status
		CreatedAt    time.Time
		ExpiresAt    time.Time
		DecidedAt    *time.Time
		// DecidedBy is the position of the recipient whose link was used.
		DecidedBy  *int
		Comment    string
		Recipients []Recipient
	}

	// Recipient is a person asked. Only the hash of their token is kept.
	Recipient struct {
		Position   int
		Channel    Channel
		Address    string
		Name       string
		TokenHash  string
		NotifiedAt *time.Time
		// Error is why the last attempt to reach them failed.
		Error string
	}
)

// NewToken returns a random 256-bit token for a link and the hash to store.
func NewToken() (token, hash string) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails: crypto/rand aborts the program instead
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, HashToken(token)
}

// HashToken returns the stored form of a token. A plain SHA-256 is enough because the token is
// random, not a password.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Pending reports whether the approval can still be answered at now.
func (a *Approval) Pending(now time.Time) bool {
	return a.Status == StatusPending && now.Before(a.ExpiresAt)
}

// Decider returns the recipient who answered, or nil.
func (a *Approval) Decider() *Recipient {
	if a.DecidedBy == nil {
		return nil
	}
	return a.RecipientAt(*a.DecidedBy)
}

// RecipientAt returns the recipient at position, or nil.
func (a *Approval) RecipientAt(position int) *Recipient {
	for i := range a.Recipients {
		if a.Recipients[i].Position == position {
			return &a.Recipients[i]
		}
	}
	return nil
}

// Label is the name of the recipient, or the address when no name was given.
func (r *Recipient) Label() string {
	if r.Name != "" {
		return r.Name
	}
	return r.Address
}

// Output is the node result of a decided approval.
func (a *Approval) Output() workflow.FunctionOutput {
	data := map[string]any{
		"approvalId": a.ID,
		"approved":   a.Status == StatusApproved,
		"decision":   string(a.Status),
		"comment":    a.Comment,
		"decidedBy":  "",
		"decidedAt":  "",
	}
	if by := a.Decider(); by != nil {
		data["decidedBy"] = by.Address
	}
	if a.DecidedAt != nil {
		data["decidedAt"] = a.DecidedAt.UTC().Format(time.RFC3339)
	}
	if a.Status != StatusApproved && a.FailOnReject {
		data["error"] = "approval " + string(a.Status)
		return workflow.NewFunctionOutput(workflow.FunctionError, data)
	}
	return workflow.NewFunctionSuccessOutput(data)
}

// Clone returns a deep copy.
func (a *Approval) Clone() *Approval {
	c := *a
	if a.DecidedAt != nil {
		at := *a.DecidedAt
		c.DecidedAt = &at
	}
	if a.DecidedBy != nil {
		by := *a.DecidedBy
		c.DecidedBy = &by
	}
	c.Recipients = make([]Recipient, len(a.Recipients))
	for i, r := range a.Recipients {
		if r.NotifiedAt != nil {
			at := *r.NotifiedAt
			r.NotifiedAt = &at
		}
		c.Recipients[i] = r
	}
	return &c
}
