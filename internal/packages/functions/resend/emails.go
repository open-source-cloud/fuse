package resend

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
)

const (
	inputTemplate  = "template"
	inputVariables = "variables"
	// maxBatch is how many e-mails, or suppressed addresses, Resend takes in one call
	maxBatch = 100
)

var (
	errTemplateAndBody = errors.New("set template, or html and text, not both")
	errNoContent       = errors.New("set html, text or template")
	errBatchFiles      = errors.New("no attachments in a batch: use send for e-mails with files")
)

// messageParams are the inputs of one e-mail.
func messageParams() []param {
	return []param{
		body("to", typeAny, "to", "Recipients: a list, or a comma separated text. At most 50").with(addresses),
		body("from", typeString, "from", "Sender, such as Loja <pedidos@loja.com.br>, on a verified domain. A template can have its own").with(address),
		body("subject", typeString, "subject", "Subject. A template can have its own"),
		body("html", typeString, "html", "HTML body"),
		body("text", typeString, "text", "Plain text body. Without it, Resend makes one from html"),
		code(inputTemplate, typeString, "Id or alias of a published template, instead of html and text"),
		code(inputVariables, typeMap, "Values for the variables of the template"),
		body("cc", typeAny, "cc", "Cc recipients").with(addresses),
		body("bcc", typeAny, "bcc", "Bcc recipients").with(addresses),
		body("replyTo", typeAny, "reply_to", "Addresses that get the answer").with(addresses),
		body("attachments", typeList, "attachments", "Object store keys, or {file or url, filename, contentType, contentId}. Show an image in html with cid:contentId").with(attachments),
		body("headers", typeMap, "headers", "Extra headers"),
		body("tags", typeAny, "tags", "Names and values to find the e-mail by, as an object").with(pairs("name", "value")),
		body("topicId", typeString, "topic_id", "Topic of the e-mail. People who left the topic do not get it"),
		body("scheduledAt", typeString, "scheduled_at", "When to send it: a date and time in ISO 8601, or words such as in 1 hour"),
	}
}

func emailOperations() []operation {
	email := path("emailId", "Id of the e-mail")
	send := messageParams()
	send[0] = send[0].needed()
	batch := append([]param{code("emails", typeList,
		"The e-mails: a list of objects with the inputs of send, each with its own to. The inputs below fill in what an e-mail does not set").needed()},
		messageParams()[1:]...)
	return []operation{
		{
			id: "send", method: http.MethodPost, path: "/emails", params: send, once: true,
			payload: func(c *call) (any, error) { return c.message(c.info.Input.Get) },
			outputs: []output{idOutput("e-mail")},
		},
		{
			id: "send-batch", params: batch, run: sendBatch,
			outputs: []output{
				out("ids", typeStrings, "", "Id of each e-mail, in the order of emails"),
				out("count", typeInt, "", "How many e-mails were sent"),
			},
		},
		list("list", "/emails"),
		get("get", "/emails/{emailId}", []param{email},
			idOutput("e-mail"), out("status", typeString, "last_event", "The last thing that happened: queued, sent, delivered, opened, bounced and so on"),
			out("from", typeString, "from", "Sender"), out("to", typeStrings, "to", "Recipients"), out("cc", typeStrings, "cc", "Cc recipients"),
			out("bcc", typeStrings, "bcc", "Bcc recipients"), out("replyTo", typeStrings, "reply_to", "Reply-To addresses"),
			out("subject", typeString, "subject", "Subject"), out("html", typeString, "html", "HTML body"), out("text", typeString, "text", "Plain text body"),
			out("messageId", typeString, "message_id", "Message-ID header"), out("tags", typeList, "tags", "Tags, as {name, value}"),
			out("scheduledAt", typeString, "scheduled_at", "When it is to be sent"), out("createdAt", typeString, "created_at", "When it was created")),
		patch("reschedule", "/emails/{emailId}", "e-mail", email, body("scheduledAt", typeString, "scheduled_at", "New date and time").needed()),
		post("cancel", "/emails/{emailId}/cancel", "e-mail", email),
		withOutputs(post("share", "/emails/{emailId}/share", "e-mail", email,
			body("expiresIn", typeString, "expires_in", "How long the link works, such as 10m or 1 day. At most, and by default, 48h")),
			out("url", typeString, "url", "Link that shows the e-mail to anyone who has it")),
		list("list-attachments", "/emails/{emailId}/attachments", email),
		attachmentOperation("/emails/{emailId}/attachments/{attachmentId}", email),
		get("metrics", "/emails/metrics", []param{
			query("startDate", typeString, "start_date", "First day, such as 2026-12-01. Default: 6 days before the last"),
			query("endDate", typeString, "end_date", "Last day. Default: today"),
			query("timezone", typeString, "timezone", "Time zone of the periods, such as America/Sao_Paulo"),
			query("granularity", typeString, "granularity", "hourly, daily, weekly or monthly, with period in dimensions").oneOf("hourly", "daily", "weekly", "monthly"),
			query("metrics", typeStrings, "metrics", "Which numbers, such as delivered, opened, bounced. Default: all"),
			query("dimensions", typeStrings, "dimensions", "Split by period, domain, email or broadcast"),
			query("domainIds", typeStrings, "domain_id", "Only these domains"),
			query("emailIds", typeStrings, "email_id", "Only these e-mails"),
			query("broadcastIds", typeStrings, "broadcast_id", "Only these broadcasts"),
		}, out("totals", typeMap, "totals", "The numbers of the whole time"), out("items", typeList, "data", "The numbers by dimension"),
			out("startDate", typeString, "start_date", "First day"), out("endDate", typeString, "end_date", "Last day")),
	}
}

func withOutputs(op operation, more ...output) operation {
	op.outputs = append(op.outputs, more...)
	return op
}

func attachmentOperation(address string, email param) operation {
	return get("get-attachment", address, []param{email, path("attachmentId", "Id of the attachment")},
		idOutput("attachment"), out("downloadUrl", typeString, "download_url", "Address to download the file for a short time. Give it to http/download"),
		out("expiresAt", typeString, "expires_at", "When the address stops working"), out("filename", typeString, "filename", "File name"),
		out("contentType", typeString, "content_type", "Content type"), out("size", typeInt, "size", "Size in bytes"))
}

// message builds one e-mail and refuses what Resend would, with a text that names the inputs.
func (c *call) message(get func(string) any) (map[string]any, error) {
	fields, err := c.fields(messageParams(), get)
	if err != nil {
		return nil, err
	}
	template, err := c.value(code(inputTemplate, typeString, ""), get(inputTemplate))
	if err != nil {
		return nil, err
	}
	variables, err := c.value(code(inputVariables, typeMap, ""), get(inputVariables))
	if err != nil {
		return nil, err
	}
	if fields["to"] == nil {
		return nil, errors.New("to is required")
	}
	hasBody := fields["html"] != nil || fields["text"] != nil
	switch {
	case template != nil && hasBody:
		return nil, errTemplateAndBody
	case template != nil:
		content := map[string]any{"id": template}
		if variables != nil {
			content["variables"] = variables
		}
		fields["template"] = content
		return fields, nil
	case !hasBody:
		return nil, errNoContent
	}
	for _, name := range []string{"from", "subject"} {
		if fields[name] == nil {
			return nil, fmt.Errorf("%s is required without a template", name)
		}
	}
	return fields, nil
}

// sendBatch sends any number of e-mails, 100 with each call. All of them are checked before the first
// call. Each call has its own key, so a step that runs again does not repeat the calls that worked.
func sendBatch(c *call) (map[string]any, error) {
	given, err := c.value(code("emails", typeList, ""), c.info.Input.Get("emails"))
	if err != nil {
		return nil, err
	}
	items, err := apikit.List(given)
	if err != nil {
		return nil, err
	}
	messages := make([]any, len(items))
	for i, item := range items {
		if messages[i], err = c.batchMessage(item); err != nil {
			return nil, fmt.Errorf("e-mail %d: %w", i, err)
		}
	}
	sent := make([]string, 0, len(messages))
	err = c.inParts(messages, func(part []any, key string) error {
		answer, err := c.send(request{method: http.MethodPost, path: "/emails/batch", key: key}, part)
		if err != nil {
			return err
		}
		done, _ := apikit.Lookup(answer, "data").([]any)
		for _, item := range done {
			id, _ := apikit.Lookup(item, "id").(string)
			sent = append(sent, id)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%d of %d e-mails were sent: %w", len(sent), len(messages), err)
	}
	return map[string]any{"ids": sent, "count": len(sent)}, nil
}

func (c *call) batchMessage(item any) (map[string]any, error) {
	own, ok := item.(map[string]any)
	if !ok {
		return nil, errors.New("must be an object")
	}
	message, err := c.message(func(name string) any {
		if name == "to" {
			return own[name]
		}
		shared := c.info.Input.Get(name)
		if name == inputVariables {
			return merged(shared, own[name])
		}
		if value, set := own[name]; set {
			return value
		}
		return shared
	})
	if err == nil && message["attachments"] != nil {
		return nil, errBatchFiles
	}
	return message, err
}

// merged joins the variables of all e-mails with the ones of one e-mail, which win.
func merged(shared, own any) any {
	a, isMap := shared.(map[string]any)
	b, ownIsMap := own.(map[string]any)
	switch {
	case own == nil:
		return shared
	case !isMap || !ownIsMap:
		return own
	}
	all := maps.Clone(a)
	maps.Copy(all, b)
	return all
}

// inParts calls fn for each part of at most maxBatch items, with a key of its own.
func (c *call) inParts(items []any, fn func(part []any, key string) error) error {
	for start := 0; start < len(items); start += maxBatch {
		key := c.info.StepKey
		if key != "" && start > 0 {
			key += "-" + strconv.Itoa(start/maxBatch)
		}
		if err := fn(items[start:min(start+maxBatch, len(items))], key); err != nil {
			return err
		}
	}
	return nil
}

func receivedOperations() []operation {
	email := path("emailId", "Id of the received e-mail, such as data.email_id of an email.received event")
	return []operation{
		list("list", "/emails/receiving",
			query("to", typeStrings, "to", "Only e-mails to these addresses"),
			query("startDate", typeString, "start_date", "Received on or after this day or time"),
			query("endDate", typeString, "end_date", "Received on or before this day or time")),
		get("get", "/emails/receiving/{emailId}", []param{email,
			query("htmlFormat", typeString, "html_format", "How html shows its images: data_uri or cid").oneOf("data_uri", "cid")},
			idOutput("e-mail"), out("from", typeString, "from", "Sender"), out("to", typeStrings, "to", "Recipients"),
			out("cc", typeStrings, "cc", "Cc recipients"), out("replyTo", typeStrings, "reply_to", "Reply-To addresses"),
			out("subject", typeString, "subject", "Subject"), out("html", typeString, "html", "HTML body"), out("text", typeString, "text", "Plain text body"),
			out("headers", typeMap, "headers", "Headers"), out("messageId", typeString, "message_id", "Message-ID header"),
			out("authentication", typeMap, "authentication", "Results of spf, dkim and dmarc. Check them before you trust the sender"),
			out("attachments", typeList, "attachments", "The files, without their content. Use get-attachment"),
			out("rawUrl", typeString, "raw.download_url", "Address of the raw message for a short time. Give it to http/download"),
			out("createdAt", typeString, "created_at", "When it came")),
		list("list-attachments", "/emails/receiving/{emailId}/attachments", email),
		attachmentOperation("/emails/receiving/{emailId}/attachments/{attachmentId}", email),
	}
}
