// Package resend has one FUSE package per resource of Resend: e-mails, templates, contacts,
// broadcasts, domains and so on, over Resend's REST API (ADR-0107). Every function takes the same
// apiKey, mapped from a credential (ADR-0031). To only send a message, fuse/pkg/email also has a
// Resend driver.
package resend

import (
	"net/http"
	"slices"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Prefix starts the id of every Resend package
const Prefix = "fuse/pkg/resend/"

const defaultTimeout = 2 * time.Minute

// CredentialSaver stores credential fields in the secret store (ADR-0031). The engine's
// CredentialService satisfies it.
type CredentialSaver interface {
	Save(cred *workflow.Credential, fieldValues map[string]string, environment string) (*workflow.Credential, error)
}

// Options are the engine settings of the packages
type Options struct {
	// Files reads attachments and contact files. Nil means no files.
	Files *files.Store
	// Credentials keeps what Resend shows only once: API keys and webhook signing secrets.
	Credentials CredentialSaver
	// HTTPClient makes every call. Tests use it to answer for Resend.
	HTTPClient *http.Client
	// Timeout of one step. Zero means two minutes.
	Timeout time.Duration
}

// kit is what the functions share
type kit struct {
	files   *files.Store
	creds   CredentialSaver
	client  *client
	timeout time.Duration
}

// New creates the Resend packages.
func New(opts Options) []*workflow.Package {
	k := &kit{files: opts.Files, creds: opts.Credentials, client: &client{http: opts.HTTPClient}, timeout: opts.Timeout}
	if k.client.http == nil {
		k.client.http = &http.Client{}
	}
	if k.timeout <= 0 {
		k.timeout = defaultTimeout
	}
	all := catalog()
	packages := make([]*workflow.Package, len(all))
	for i, g := range all {
		functions := make([]*workflow.PackagedFunction, len(g.operations))
		for j, op := range g.operations {
			functions[j] = k.function(op)
		}
		packages[i] = workflow.NewPackage(Prefix+g.name, functions...)
	}
	return packages
}

// group is the operations of one package
type group struct {
	name       string
	operations []operation
}

func catalog() []group {
	return []group{
		{"emails", emailOperations()},
		{"received", receivedOperations()},
		{"templates", templateOperations()},
		{"contacts", contactOperations()},
		{"contact-properties", contactPropertyOperations()},
		{"segments", segmentOperations()},
		{"topics", topicOperations()},
		{"broadcasts", broadcastOperations()},
		{"automations", automationOperations()},
		{"events", eventOperations()},
		{"suppressions", suppressionOperations()},
		{"inboxes", slices.Concat(inboxOperations(), threadOperations(), draftOperations())},
		{"domains", domainOperations()},
		{"webhooks", webhookOperations()},
		{"api-keys", apiKeyOperations()},
		{"api", apiOperations()},
	}
}
