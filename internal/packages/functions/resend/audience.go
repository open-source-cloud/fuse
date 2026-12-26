package resend

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
)

func contactParams() []param {
	return []param{
		body("firstName", typeString, "first_name", "First name"),
		body("lastName", typeString, "last_name", "Last name"),
		body("unsubscribed", typeBool, "unsubscribed", "true stops every broadcast to this person"),
		body("properties", typeMap, "properties", "Values of your own properties, which contact-properties/create makes first"),
	}
}

func contactOperations() []operation {
	contact := path("contact", "Id or e-mail address of the contact")
	email := body("email", typeString, "email", "E-mail address")
	segments := body("segments", typeList, "segments", "Ids of the segments to add the contact to").with(ids)
	topics := body("topics", typeAny, "topics", "Topics by id, such as {\"<id>\": \"opt_in\"}, or opt_out").with(pairs("id", "subscription"))
	create := append(append([]param{email.needed()}, contactParams()...), segments, topics)
	return []operation{
		post("create", "/contacts", "contact", create...),
		{
			id: "save", params: create, run: saveContact,
			outputs: []output{idOutput("contact"), out("created", typeBool, "", "Whether the contact is new")},
		},
		get("get", "/contacts/{contact}", []param{contact},
			idOutput("contact"), out("email", typeString, "email", "E-mail address"), out("firstName", typeString, "first_name", "First name"),
			out("lastName", typeString, "last_name", "Last name"), out("unsubscribed", typeBool, "unsubscribed", "Whether broadcasts are stopped"),
			out("properties", typeMap, "properties", "Your own properties"), out("createdAt", typeString, "created_at", "When it was created")),
		list("list", "/contacts"),
		patch("update", "/contacts/{contact}", "contact", append([]param{contact, body("email", typeString, "email", "New e-mail address")}, contactParams()...)...),
		{
			id: "delete", method: http.MethodDelete, path: "/contacts/{contact}", params: []param{contact},
			outputs: []output{out("contact", typeString, "contact", "Id or address of the contact"), out("deleted", typeBool, "deleted", "Whether it was deleted")},
		},
		{
			id: "import", params: []param{
				code("file", typeString, "Object store key of a CSV file, such as one from sheet/csv-write"),
				code("content", typeString, "The CSV as text, used when file is not set"),
				code("contentBase64", typeString, "The CSV as base64, used when file and content are not set"),
				body("columns", typeMap, "column_map", "Which column has what: {\"email\": \"E-mail\", \"first_name\": \"Nome\", \"properties\": {\"plan\": {\"column\": \"Plano\", \"type\": \"string\"}}}"),
				body("onConflict", typeString, "on_conflict", "upsert (default) updates a contact that exists, skip leaves it").oneOf("upsert", "skip"),
				segments, topics,
			},
			run: importContacts, outputs: []output{idOutput("import. Give it to get-import to follow it")},
		},
		get("get-import", "/contacts/imports/{importId}", []param{path("importId", "Id of the import")},
			idOutput("import"), out("status", typeString, "status", "queued, in_progress, completed or failed"),
			out("counts", typeMap, "counts", "total, created, updated, skipped and failed"), out("completedAt", typeString, "completed_at", "When it ended")),
		list("list-imports", "/contacts/imports", query("status", typeString, "status", "queued, in_progress, completed or failed").oneOf("queued", "in_progress", "completed", "failed")),
		post("add-to-segment", "/contacts/{contact}/segments/{segmentId}", "contact", contact, path("segmentId", "Id of the segment")),
		remove("remove-from-segment", "/contacts/{contact}/segments/{segmentId}", "contact", contact, path("segmentId", "Id of the segment")),
		list("list-segments", "/contacts/{contact}/segments", contact),
		{
			id: "set-topics", method: http.MethodPatch, path: "/contacts/{contact}/topics", params: []param{contact, topics.needed()},
			payload: func(c *call) (any, error) { return c.value(topics, c.info.Input.Get(topics.Name)) },
			outputs: []output{idOutput("contact")},
		},
		list("list-topics", "/contacts/{contact}/topics", contact),
	}
}

// saveContact creates a contact, or updates the one that has the address. A step that runs again
// finds the contact it made.
func saveContact(c *call) (map[string]any, error) {
	fields, err := c.fields(c.op.params, c.info.Input.Get)
	if err != nil {
		return nil, err
	}
	address, err := apikit.Expand("/contacts/{email}", c.str)
	if err != nil {
		return nil, err
	}
	found, err := c.send(request{method: http.MethodGet, path: address}, nil)
	if isNotFound(err) {
		created, err := c.send(request{method: http.MethodPost, path: "/contacts"}, fields)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": apikit.Lookup(created, "id"), "created": true}, nil
	}
	if err != nil {
		return nil, err
	}
	segments, _ := fields["segments"].([]any)
	topics := fields["topics"]
	for _, name := range []string{"email", "segments", "topics"} {
		delete(fields, name)
	}
	if len(fields) > 0 {
		if _, err := c.send(request{method: http.MethodPatch, path: address}, fields); err != nil {
			return nil, err
		}
	}
	if err := c.joinSegments(address, segments); err != nil {
		return nil, err
	}
	if topics != nil {
		if _, err := c.send(request{method: http.MethodPatch, path: address + "/topics"}, topics); err != nil {
			return nil, err
		}
	}
	return map[string]any{"id": apikit.Lookup(found, "id"), "created": false}, nil
}

func (c *call) joinSegments(contact string, segments []any) error {
	for _, segment := range segments {
		id, _ := apikit.Lookup(segment, "id").(string)
		address, err := apikit.Expand("/segments/{id}", func(string) string { return id })
		if err != nil {
			return fmt.Errorf("segments: %w", err)
		}
		if _, err := c.send(request{method: http.MethodPost, path: contact + address}, map[string]any{}); err != nil {
			return err
		}
	}
	return nil
}

func importContacts(c *call) (map[string]any, error) {
	data, err := c.load()
	if err != nil {
		return nil, err
	}
	given, err := c.fields(c.op.params, c.info.Input.Get)
	if err != nil {
		return nil, err
	}
	// Resend takes the objects of this form as JSON text.
	fields := make(map[string]string, len(given))
	for name, value := range given {
		text, ok := value.(string)
		if !ok {
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, fmt.Errorf("encode %s: %w", name, err)
			}
			text = string(encoded)
		}
		fields[name] = text
	}
	r := request{method: http.MethodPost, path: "/contacts/imports"}
	r.body, r.contentType, err = apikit.Form{Fields: fields, Field: "file", Name: "contacts.csv", ContentType: "text/csv", Data: data}.Encode()
	if err != nil {
		return nil, err
	}
	answer, err := c.send(r, nil)
	if err != nil {
		return nil, err
	}
	return c.outputsFrom(answer), nil
}

func contactPropertyOperations() []operation {
	property := path("propertyId", "Id of the property")
	fallback := body("fallback", typeAny, "fallback_value", "Value for contacts that have none")
	return []operation{
		post("create", "/contact-properties", "property",
			body("key", typeString, "key", "Name of the property").needed(),
			body("type", typeString, "type", "string, number or boolean").oneOf("string", "number", "boolean").needed(), fallback),
		get("get", "/contact-properties/{propertyId}", []param{property}, idOutput("property"), out("key", typeString, "key", "Name of the property"),
			out("type", typeString, "type", "Its type"), out("fallback", typeAny, "fallback_value", "Value for contacts that have none")),
		list("list", "/contact-properties"),
		patch("update", "/contact-properties/{propertyId}", "property", property, fallback.needed()),
		remove("delete", "/contact-properties/{propertyId}", "property", property),
	}
}

func segmentOperations() []operation {
	segment := path("segmentId", "Id of the segment")
	name := body("name", typeString, "name", "Name of the segment").needed()
	return []operation{
		post("create", "/segments", "segment", name, body("filter", typeMap, "filter", "Rule that puts contacts in the segment by themselves, as Resend writes it")),
		get("get", "/segments/{segmentId}", []param{segment}, idOutput("segment"), out("name", typeString, "name", "Name"),
			out("filter", typeMap, "filter", "Rule of the segment"), out("createdAt", typeString, "created_at", "When it was created")),
		list("list", "/segments"),
		patch("update", "/segments/{segmentId}", "segment", segment, name),
		remove("delete", "/segments/{segmentId}", "segment", segment),
		list("list-contacts", "/segments/{segmentId}/contacts", segment),
	}
}

func topicOperations() []operation {
	topic := path("topicId", "Id of the topic")
	name := body("name", typeString, "name", "Name that people see on the page where they choose what to get")
	description := body("description", typeString, "description", "Description that people see")
	visibility := body("visibility", typeString, "visibility", "public shows the topic to everyone on that page, private only to who is in it")
	return []operation{
		post("create", "/topics", "topic", name.needed(),
			body("defaultSubscription", typeString, "default_subscription", "opt_in: people get it until they leave. opt_out: only who asks gets it. It cannot change later").needed(),
			description, visibility),
		get("get", "/topics/{topicId}", []param{topic}, idOutput("topic"), out("name", typeString, "name", "Name"),
			out("description", typeString, "description", "Description"), out("defaultSubscription", typeString, "default_subscription", "opt_in or opt_out"),
			out("visibility", typeString, "visibility", "public or private"), out("createdAt", typeString, "created_at", "When it was created")),
		list("list", "/topics"),
		patch("update", "/topics/{topicId}", "topic", topic, name, description, visibility),
		remove("delete", "/topics/{topicId}", "topic", topic),
	}
}

func suppressionOperations() []operation {
	suppression := path("suppression", "Id of the suppression, or the e-mail address")
	emails := code("emails", typeStrings, "E-mail addresses. Any number").needed()
	result := []output{out("ids", typeStrings, "", "Ids of the suppressions"), out("count", typeInt, "", "How many")}
	return []operation{
		{id: "add", params: []param{emails}, run: suppress("/suppressions/batch/add"), outputs: result},
		{id: "remove", params: []param{emails}, run: suppress("/suppressions/batch/remove"), outputs: result},
		get("get", "/suppressions/{suppression}", []param{suppression}, idOutput("suppression"), out("email", typeString, "email", "E-mail address"),
			out("origin", typeString, "origin", "bounce, complaint or manual"), out("sourceId", typeString, "source_id", "E-mail that caused it"),
			out("createdAt", typeString, "created_at", "When it was added")),
		list("list", "/suppressions", query("origin", typeString, "origin", "bounce, complaint or manual").oneOf("bounce", "complaint", "manual")),
	}
}

func suppress(address string) func(c *call) (map[string]any, error) {
	return func(c *call) (map[string]any, error) {
		given, err := addresses(c, c.info.Input.Get("emails"))
		if err != nil {
			return nil, err
		}
		emails, err := apikit.List(given)
		if err != nil {
			return nil, err
		}
		done := make([]string, 0, len(emails))
		err = c.inParts(emails, func(part []any, _ string) error {
			answer, err := c.send(request{method: http.MethodPost, path: address}, map[string]any{"emails": part})
			if err != nil {
				return err
			}
			items, _ := apikit.Lookup(answer, "data").([]any)
			for _, item := range items {
				id, _ := apikit.Lookup(item, "id").(string)
				done = append(done, id)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"ids": done, "count": len(done)}, nil
	}
}
