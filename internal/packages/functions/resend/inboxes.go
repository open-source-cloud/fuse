package resend

import "net/http"

func inboxOperations() []operation {
	inbox := path("inbox", "Id or e-mail address of the inbox")
	name := body("name", typeString, "name", "Name that only you see")
	fromName := body("fromName", typeString, "from_name", "Name that people see as the sender")
	return []operation{
		post("create", "/inboxes", "inbox", body("email", typeString, "email_address", "Address of the inbox, on a domain of the account").needed(), name, fromName,
			body("forwarding", typeBool, "forwarding", "true makes an address to forward mail to, so that the domain needs no MX record. get returns it")),
		get("get", "/inboxes/{inbox}", []param{inbox}, idOutput("inbox"), out("email", typeString, "email_address", "Address"), out("name", typeString, "name", "Name"),
			out("fromName", typeString, "from_name", "Name that people see"), out("unread", typeInt, "unread", "Unread threads"),
			out("receivingAddress", typeString, "receiving_address", "Address to forward mail to")),
		list("list", "/inboxes"),
		patch("update", "/inboxes/{inbox}", "inbox", inbox, name, fromName),
		remove("delete", "/inboxes/{inbox}", "inbox", inbox),
	}
}

func threadFilters() []param {
	return []param{
		query("folders", typeStrings, "folders", "inbox (default), archive, spam, sent or trash"),
		query("labels", typeStrings, "labels", "Ids of labels"),
		query("read", typeBool, "read", "true for read threads, false for unread ones"),
	}
}

// threadOperations work on the conversations of an inbox.
func threadOperations() []operation {
	inbox := path("inbox", "Id or e-mail address of the inbox")
	thread := path("threadId", "Id of the thread")
	email := path("emailId", "Id of the e-mail in the thread")
	labels := body("labels", typeStrings, "labels", "Ids of labels").with(textsOrOne).needed()
	text := []param{
		body("html", typeString, "html", "HTML body"),
		body("text", typeString, "text", "Plain text body"),
		body("subject", typeString, "subject", "Subject. Default: the one of the thread"),
		body("cc", typeAny, "cc", "Cc recipients").with(addresses),
		body("bcc", typeAny, "bcc", "Bcc recipients").with(addresses),
		body("attachments", typeList, "attachments", "Object store keys, or {file or url, filename, contentType, contentId}").with(attachments),
	}
	reply := post("reply", "/inboxes/{inbox}/threads/{threadId}/emails/{emailId}/reply", "e-mail", append([]param{inbox, thread, email,
		body("replyAll", typeBool, "reply_all", "true answers everyone")}, text...)...)
	forward := post("forward", "/inboxes/{inbox}/threads/{threadId}/emails/{emailId}/forward", "e-mail", append([]param{inbox, thread, email,
		body("to", typeAny, "to", "Recipients").with(addresses).needed()}, text...)...)
	reply.once, forward.once = true, true
	return []operation{
		list("list-threads", "/inboxes/{inbox}/threads", append([]param{inbox}, threadFilters()...)...),
		list("search-threads", "/inboxes/{inbox}/threads/search", append([]param{
			inbox,
			query("query", typeString, "query", "Text to look for"),
			query("from", typeStrings, "from", "Senders"),
			query("to", typeStrings, "to", "Recipients"),
			query("hasAttachment", typeBool, "has_attachment", "Only threads with files"),
			query("startDate", typeString, "start_date", "From this day on"),
			query("endDate", typeString, "end_date", "Until this day"),
		}, threadFilters()...)...),
		list("list-emails", "/inboxes/{inbox}/threads/{threadId}/emails", inbox, thread),
		reply,
		forward,
		patch("update-thread", "/inboxes/{inbox}/threads/{threadId}", "thread", inbox, thread,
			body("read", typeBool, "read", "true marks it as read"),
			body("folder", typeString, "folder", "Move it to inbox, archive, spam or trash").oneOf("inbox", "archive", "spam", "trash")),
		post("create-label", "/inboxes/{inbox}/labels", "label", inbox, body("name", typeString, "name", "Name of the label").needed(),
			body("color", typeString, "color", "Color, such as #E93D82")),
		get("list-labels", "/inboxes/{inbox}/labels", []param{inbox}, out("items", typeList, "data", "The labels: {id, name, color}")),
		{
			id: "add-labels", method: http.MethodPost, path: "/inboxes/{inbox}/threads/{threadId}/labels", params: []param{inbox, thread, labels},
			outputs: []output{out("labels", typeList, "data", "Labels of the thread")},
		},
	}
}

func draftOperations() []operation {
	inbox := path("inbox", "Id or e-mail address of the inbox")
	draft := path("draftId", "Id of the draft")
	create := post("create-draft", "/inboxes/{inbox}/drafts", "draft", inbox,
		body("to", typeAny, "to", "Recipients").with(addresses),
		body("cc", typeAny, "cc", "Cc recipients").with(addresses),
		body("bcc", typeAny, "bcc", "Bcc recipients").with(addresses),
		body("subject", typeString, "subject", "Subject"),
		body("html", typeString, "html", "HTML body"),
		body("text", typeString, "text", "Plain text body"),
		body("attachments", typeList, "attachments", "Object store keys, or {file or url, filename, contentType}").with(attachments),
		body("threadId", typeString, "thread_id", "Thread to answer in"),
		body("replyToEmailId", typeString, "reply_to_email_id", "E-mail of the thread to answer"))
	send := post("send-draft", "/inboxes/{inbox}/drafts/{draftId}/send", "e-mail", inbox, draft)
	create.once, send.once = true, true
	return []operation{
		create,
		list("list-drafts", "/inboxes/{inbox}/drafts", inbox),
		send,
		remove("delete-draft", "/inboxes/{inbox}/drafts/{draftId}", "draft", inbox, draft),
	}
}
