package resend

import (
	"net/http"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
)

func templateParams() []param {
	return []param{
		body("name", typeString, "name", "Name of the template"),
		body("html", typeString, "html", "HTML. Write a variable as {{{NAME}}}"),
		body("alias", typeString, "alias", "A name of your choice that send takes instead of the id"),
		body("from", typeString, "from", "Default sender").with(address),
		body("subject", typeString, "subject", "Default subject. It can have variables"),
		body("replyTo", typeAny, "reply_to", "Default Reply-To addresses").with(addresses),
		body("text", typeString, "text", "Plain text. Without it, Resend makes one from html"),
		body("variables", typeList, "variables", "Variables used in the template: {key, type, fallback_value}. Type is string, number, boolean, object or list"),
	}
}

func templateOperations() []operation {
	template := path("template", "Id or alias of the template")
	create := templateParams()
	create[0], create[1] = create[0].needed(), create[1].needed()
	save := templateParams()
	save[0], save[1], save[2] = save[0].needed(), save[1].needed(), save[2].needed()
	return []operation{
		post("create", "/templates", "template", create...),
		{
			id:     "save",
			params: append(save, code("draft", typeBool, "true leaves the change as a draft. Otherwise it is published, and send uses it at once")),
			run:    saveTemplate,
			outputs: []output{
				idOutput("template"), out("created", typeBool, "", "Whether the template is new"),
				out("published", typeBool, "", "Whether it was published"),
			},
		},
		get("get", "/templates/{template}", []param{template}, idOutput("template"), out("name", typeString, "name", "Name"),
			out("alias", typeString, "alias", "Alias"), out("status", typeString, "status", "draft or published"), out("from", typeString, "from", "Default sender"),
			out("subject", typeString, "subject", "Default subject"), out("replyTo", typeStrings, "reply_to", "Default Reply-To addresses"),
			out("html", typeString, "html", "HTML"), out("text", typeString, "text", "Plain text"), out("variables", typeList, "variables", "Variables"),
			out("hasUnpublished", typeBool, "has_unpublished_versions", "Whether it has changes that are not published"),
			out("publishedAt", typeString, "published_at", "When it was published")),
		list("list", "/templates"),
		patch("update", "/templates/{template}", "template", append([]param{template}, templateParams()...)...),
		post("publish", "/templates/{template}/publish", "template", template),
		post("duplicate", "/templates/{template}/duplicate", "new template", template),
		remove("delete", "/templates/{template}", "template", template),
	}
}

// saveTemplate creates the template that has the alias, or changes it, and publishes it. A step that
// runs again finds the template it made.
func saveTemplate(c *call) (map[string]any, error) {
	fields, err := c.fields(c.op.params, c.info.Input.Get)
	if err != nil {
		return nil, err
	}
	draft, err := c.value(code("draft", typeBool, ""), c.info.Input.Get("draft"))
	if err != nil {
		return nil, err
	}
	address, err := apikit.Expand("/templates/{alias}", c.str)
	if err != nil {
		return nil, err
	}
	answer, err := c.send(request{method: http.MethodGet, path: address}, nil)
	created := isNotFound(err)
	switch {
	case created:
		answer, err = c.send(request{method: http.MethodPost, path: "/templates"}, fields)
	case err == nil:
		_, err = c.send(request{method: http.MethodPatch, path: address}, fields)
	}
	if err != nil {
		return nil, err
	}
	publish := draft != true
	if publish {
		if _, err := c.send(request{method: http.MethodPost, path: address + "/publish"}, map[string]any{}); err != nil {
			return nil, err
		}
	}
	return map[string]any{"id": apikit.Lookup(answer, "id"), "created": created, "published": publish}, nil
}

func broadcastOperations() []operation {
	broadcast := path("broadcastId", "Id of the broadcast")
	fields := []param{
		body("segmentId", typeString, "segment_id", "Segment that gets it"),
		body("from", typeString, "from", "Sender, on a verified domain").with(address),
		body("subject", typeString, "subject", "Subject"),
		body("html", typeString, "html", "HTML. Put {{{RESEND_UNSUBSCRIBE_URL}}} in a link, so that people can leave"),
		body("text", typeString, "text", "Plain text"),
		body("name", typeString, "name", "Name that only you see"),
		body("previewText", typeString, "preview_text", "Text that mail apps show after the subject"),
		body("replyTo", typeAny, "reply_to", "Reply-To addresses").with(addresses),
		body("topicId", typeString, "topic_id", "Topic. People who left the topic do not get it"),
	}
	create := append([]param{fields[0].needed(), fields[1].needed(), fields[2].needed()}, fields[3:]...)
	return []operation{
		// Resend can also send in the same call. It is left out: it takes no key for this call, so a step
		// that runs again would write to the whole segment twice.
		post("create", "/broadcasts", "broadcast, a draft until send", create...),
		post("send", "/broadcasts/{broadcastId}/send", "broadcast", broadcast,
			body("scheduledAt", typeString, "scheduled_at", "When to send it: a date and time in ISO 8601, or words such as in 1 hour. Default: now")),
		post("cancel", "/broadcasts/{broadcastId}/cancel", "broadcast", broadcast),
		get("get", "/broadcasts/{broadcastId}", []param{broadcast}, idOutput("broadcast"), out("name", typeString, "name", "Name"),
			out("status", typeString, "status", "Status, such as draft or sent"), out("segmentId", typeString, "segment_id", "Segment"),
			out("from", typeString, "from", "Sender"), out("subject", typeString, "subject", "Subject"), out("html", typeString, "html", "HTML"),
			out("text", typeString, "text", "Plain text"), out("scheduledAt", typeString, "scheduled_at", "When it is to be sent"),
			out("sentAt", typeString, "sent_at", "When it was sent")),
		list("list", "/broadcasts"),
		patch("update", "/broadcasts/{broadcastId}", "broadcast", append([]param{broadcast}, fields...)...),
		post("duplicate", "/broadcasts/{broadcastId}/duplicate", "new broadcast", broadcast),
		remove("delete", "/broadcasts/{broadcastId}", "broadcast", broadcast),
		list("list-recipients", "/broadcasts/{broadcastId}/recipients", broadcast,
			query("type", typeString, "type", "sent, delivered, opened, clicked, bounced, complained, unsubscribed or suppressed").oneOf("sent", "delivered", "opened", "clicked", "bounced", "complained", "unsubscribed", "suppressed").needed(),
			query("email", typeString, "email", "Only this address"),
			query("bounceType", typeString, "bounce_type", "permanent, transient or undetermined").oneOf("permanent", "transient", "undetermined")),
		list("list-clicked-links", "/broadcasts/{broadcastId}/clicked-links", broadcast),
	}
}

func automationOperations() []operation {
	automation := path("automationId", "Id of the automation")
	run := path("runId", "Id of the run")
	name := body("name", typeString, "name", "Name of the automation")
	steps := body("steps", typeList, "steps", "Steps, as {key, type, config}. The first has the type trigger")
	connections := body("connections", typeList, "connections", "What follows what, as {from, to, type}")
	status := body("status", typeString, "status", "enabled or disabled (default)").oneOf("enabled", "disabled")
	return []operation{
		post("create", "/automations", "automation", name.needed(), steps.needed(), connections.needed(), status),
		get("get", "/automations/{automationId}", []param{automation}, idOutput("automation"), out("name", typeString, "name", "Name"),
			out("status", typeString, "status", "enabled, disabled or draining"), out("steps", typeList, "steps", "Steps"),
			out("connections", typeList, "connections", "What follows what")),
		list("list", "/automations", query("status", typeString, "status", "enabled, disabled or draining").oneOf("enabled", "disabled", "draining")),
		patch("update", "/automations/{automationId}", "automation", automation, name, status, steps, connections),
		withOutputs(post("stop", "/automations/{automationId}/stop", "automation", automation,
			body("drain", typeBool, "drain", "true lets the runs in progress finish. Otherwise they are cancelled")),
			out("status", typeString, "status", "disabled or draining")),
		post("duplicate", "/automations/{automationId}/duplicate", "new automation", automation),
		remove("delete", "/automations/{automationId}", "automation", automation),
		list("list-runs", "/automations/{automationId}/runs", automation, query("status", typeString, "status", "Status of the run, such as running or failed")),
		get("get-run", "/automations/{automationId}/runs/{runId}", []param{automation, run}, idOutput("run"),
			out("status", typeString, "status", "running, completed, failed, cancelled, quota_exceeded or skipped"),
			out("reason", typeString, "status_reason", "Why it has the status"), out("steps", typeList, "steps", "Steps that ran, with their result")),
		post("cancel-run", "/automations/{automationId}/runs/{runId}/cancel", "run", automation, run),
		post("retry-run", "/automations/{automationId}/runs/{runId}/retry", "run", automation, run),
	}
}

func eventOperations() []operation {
	event := path("event", "Id or name of the event")
	schema := body("schema", typeMap, "schema", "Fields of the event and their types, such as {\"plan\": \"string\"}. Types are string, number, boolean and date")
	return []operation{
		{
			id: "send", method: http.MethodPost, path: "/events/send", once: true,
			params: []param{
				body("event", typeString, "event", "Name of the event. It starts the automations that wait for it").needed(),
				body("email", typeString, "email", "Address of the person. Set it or contactId"),
				body("contactId", typeString, "contact_id", "Id of the contact. Set it or email"),
				body("payload", typeMap, "payload", "Data of the event, which the automation can use"),
			},
			outputs: []output{out("event", typeString, "event", "Name of the event")},
		},
		post("create", "/events", "event", body("name", typeString, "name", "Name, such as user.created").needed(), schema),
		get("get", "/events/{event}", []param{event}, idOutput("event"), out("name", typeString, "name", "Name"), out("schema", typeMap, "schema", "Fields and types")),
		list("list", "/events"),
		patch("update", "/events/{event}", "event", event, schema.needed()),
		remove("delete", "/events/{event}", "event", event),
	}
}
