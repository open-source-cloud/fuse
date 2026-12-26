package resend

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	// ErrNoCredentialStore is returned when the engine has nowhere to keep a new secret
	ErrNoCredentialStore = errors.New("the engine has no secret store, which keeps the new secret")
	// ErrBadPath is returned by request for a path outside Resend's API
	ErrBadPath = errors.New("path must start with / and stay inside Resend's API, such as /logs")
	// ErrSecretPath is returned by request for calls that answer with a new secret
	ErrSecretPath = errors.New("this call answers with a new secret, which would be stored with the execution: use api-keys/create or webhooks/create")
	// ErrBadMethod is returned by request for an HTTP method the API does not use
	ErrBadMethod = errors.New("method must be GET, POST, PUT, PATCH or DELETE")
)

func credentialParam(field string) param {
	return code("credentialId", typeString, "Id of the credential to save the secret in, as the field "+field+". It replaces one with this id").needed()
}

func domainOperations() []operation {
	domain := path("domainId", "Id of the domain")
	changes := []param{
		body("openTracking", typeBool, "open_tracking", "Count opened e-mails"),
		body("clickTracking", typeBool, "click_tracking", "Count clicked links"),
		body("trackingSubdomain", typeString, "tracking_subdomain", "Subdomain of the tracked links"),
		body("tls", typeString, "tls", "opportunistic (default), or enforced to send only over TLS").oneOf("opportunistic", "enforced"),
		body("capabilities", typeMap, "capabilities", "{\"sending\": \"enabled\", \"receiving\": \"disabled\"}"),
	}
	details := []output{
		idOutput("domain"), out("name", typeString, "name", "Name"), out("status", typeString, "status", "not_started, pending, verified, failed and so on"),
		out("records", typeList, "records", "DNS records to add: {record, name, type, value, ttl, priority, status}"),
		out("region", typeString, "region", "Region"), out("capabilities", typeMap, "capabilities", "Whether it sends and receives"),
	}
	create := post("create", "/domains", "domain", append([]param{
		body("name", typeString, "name", "The domain, such as mail.example.com").needed(),
		body("region", typeString, "region", "us-east-1 (default), eu-west-1, sa-east-1 (São Paulo) or ap-northeast-1. It cannot change later").oneOf("us-east-1", "eu-west-1", "sa-east-1", "ap-northeast-1"),
		body("customReturnPath", typeString, "custom_return_path", "Subdomain for bounces. Default: send"),
	}, changes...)...)
	create.outputs = details
	return []operation{
		create,
		get("get", "/domains/{domainId}", []param{domain}, details...),
		list("list", "/domains"),
		patch("update", "/domains/{domainId}", "domain", append([]param{domain}, changes...)...),
		post("verify", "/domains/{domainId}/verify", "domain. The check takes a while: read status with get", domain),
		get("connect-link", "/domains/{domainId}/connect-link", []param{domain},
			out("supported", typeBool, "supported", "Whether the DNS provider can add the records by a link"),
			out("provider", typeString, "dns_provider", "DNS provider"), out("links", typeList, "links", "Links that add the records, as {purpose, url}")),
		remove("delete", "/domains/{domainId}", "domain", domain),
	}
}

func webhookOperations() []operation {
	webhook := path("webhookId", "Id of the webhook")
	endpoint := body("endpoint", typeString, "endpoint", "Address that gets the events, such as https://fuse.example.com/v1/hooks/resend")
	events := body("events", typeStrings, "events", "Events, such as email.received, email.bounced, email.complained").with(textsOrOne)
	return []operation{
		{
			id: "create", method: http.MethodPost, path: "/webhooks",
			params:  []param{endpoint.needed(), events.needed(), credentialParam("signingSecret")},
			run:     createWebhook,
			outputs: []output{idOutput("webhook"), out("credentialId", typeString, "", "Credential that has the signing secret")},
		},
		get("get", "/webhooks/{webhookId}", []param{webhook}, idOutput("webhook"), out("endpoint", typeString, "endpoint", "Address"),
			out("events", typeStrings, "events", "Events"), out("status", typeString, "status", "enabled or disabled")),
		list("list", "/webhooks"),
		patch("update", "/webhooks/{webhookId}", "webhook", webhook, endpoint, events, body("status", typeString, "status", "enabled or disabled").oneOf("enabled", "disabled")),
		remove("delete", "/webhooks/{webhookId}", "webhook", webhook),
	}
}

func createWebhook(c *call) (map[string]any, error) {
	return c.createWithSecret("signing_secret", "signingSecret", "Resend webhook")
}

func apiKeyOperations() []operation {
	return []operation{
		{
			id: "create", method: http.MethodPost, path: "/api-keys",
			params: []param{
				body("name", typeString, "name", "Name of the key").needed(),
				body("permission", typeString, "permission", "sending_access can only send e-mails. full_access can do everything").needed(),
				body("domainId", typeString, "domain_id", "Domain that a sending_access key may send from"),
				credentialParam("apiKey"),
			},
			run:     func(c *call) (map[string]any, error) { return c.createWithSecret("token", "apiKey", "Resend API key") },
			outputs: []output{idOutput("key"), out("credentialId", typeString, "", "Credential that has the key")},
		},
		list("list", "/api-keys"),
		patch("update", "/api-keys/{keyId}", "key", path("keyId", "Id of the key"), body("name", typeString, "name", "New name").needed()),
		remove("delete", "/api-keys/{keyId}", "key", path("keyId", "Id of the key")),
	}
}

// createWithSecret makes something whose answer has a secret, and saves the secret as a credential
// instead of returning it. When it cannot be saved, what was made is deleted: nobody could use it.
func (c *call) createWithSecret(from, field, title string) (map[string]any, error) {
	if c.creds == nil {
		return nil, ErrNoCredentialStore
	}
	fields, err := c.fields(c.op.params, c.info.Input.Get)
	if err != nil {
		return nil, err
	}
	answer, err := c.send(request{method: c.op.method, path: c.op.path}, fields)
	if err != nil {
		return nil, err
	}
	id, _ := apikit.Lookup(answer, "id").(string)
	secret, _ := apikit.Lookup(answer, from).(string)
	credentialID := c.str("credentialId")
	if secret == "" {
		err = errors.New("resend: the answer has no secret")
	} else {
		cred := workflow.NewCredential(credentialID, "resend", title, []string{field})
		_, err = c.creds.Save(cred, map[string]string{field: secret}, c.info.Environment)
	}
	if err != nil {
		if _, undo := c.send(request{method: http.MethodDelete, path: c.op.path + "/" + url.PathEscape(id)}, nil); undo != nil {
			return nil, fmt.Errorf("save the secret of %s: %w (delete it in Resend: %w)", id, err, undo)
		}
		return nil, fmt.Errorf("save the secret: %w", err)
	}
	return map[string]any{"id": id, "credentialId": credentialID}, nil
}

func apiOperations() []operation {
	return []operation{
		{
			id: "request", run: callAPI,
			params: []param{
				code("path", typeString, "Path of the call, such as /logs").needed(),
				code("method", typeString, "GET (default), POST, PUT, PATCH or DELETE").oneOf(http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete),
				code("query", typeMap, "Query parameters"),
				code("body", typeAny, "JSON body, with the field names of Resend"),
			},
			outputs: []output{out("response", typeAny, "", "The answer, without secrets")},
		},
		get("usage", "/usage", nil, out("emails", typeMap, "emails", "E-mails sent today and this month, and the limits"),
			out("contacts", typeMap, "contacts", "Contacts and the limit"), out("domains", typeMap, "domains", "Domains and the limit"),
			out("segments", typeMap, "segments", "Segments and the limit"), out("rateLimit", typeMap, "rate_limit", "Calls allowed in a time")),
	}
}

// callAPI reaches the calls that have no function.
func callAPI(c *call) (map[string]any, error) {
	method := strings.ToUpper(c.str("method"))
	if method == "" {
		method = http.MethodGet
	}
	if !slices.Contains([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, method) {
		return nil, ErrBadMethod
	}
	address := c.str("path")
	if !strings.HasPrefix(address, "/") || strings.ContainsAny(address, "?#\\%") || slices.Contains(strings.Split(address, "/"), "..") {
		return nil, ErrBadPath
	}
	trimmed := strings.Trim(address, "/")
	if method == http.MethodPost && (trimmed == "api-keys" || trimmed == "webhooks" || strings.HasSuffix(trimmed, "/rotate")) {
		return nil, ErrSecretPath
	}
	given, err := c.value(code("query", typeMap, ""), c.info.Input.Get("query"))
	if err != nil {
		return nil, err
	}
	values := url.Values{}
	if object, ok := given.(map[string]any); ok {
		for name, value := range object {
			values.Set(name, fmt.Sprint(value))
		}
	}
	r := request{method: method, path: address, query: values}
	if method == http.MethodPost {
		r.key = c.info.StepKey
	}
	payload := apikit.Reveal(c.info.Input.Get("body"))
	answer, err := c.send(r, payload)
	if err != nil {
		return nil, err
	}
	hideSecrets(answer)
	return map[string]any{"response": answer}, nil
}
