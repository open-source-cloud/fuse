package resend_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/resend"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNew_EveryFunctionTakesTheKeyAndHasATypeAndText(t *testing.T) {
	seen := map[string]bool{}
	for _, pkg := range resend.New(resend.Options{}) {
		for _, fn := range pkg.Functions {
			id := pkg.ID + "/" + fn.ID
			assert.False(t, seen[id], "%s is there twice", id)
			seen[id] = true
			names := map[string]bool{}
			for _, p := range fn.Metadata.Input.Parameters {
				assert.False(t, names[p.Name], "%s has %s twice", id, p.Name)
				names[p.Name] = true
				assert.NotEmpty(t, p.Type, "%s %s", id, p.Name)
				assert.NotEmpty(t, p.Description, "%s %s", id, p.Name)
			}
			assert.True(t, names["apiKey"], id)
			assert.NotEmpty(t, fn.Metadata.Output.Parameters, id)
		}
	}
}

func TestSend_Body(t *testing.T) {
	f := newFake(t)
	_, err := f.store.Put(t.Context(), "reports/dezembro.csv", []byte("a,b"))
	require.NoError(t, err)

	out := f.ok("emails/send", map[string]any{
		"from": "Loja São João <loja@example.com>", "to": "a@example.com, Bia <b@example.com>", "subject": "Oi", "html": "<p>Oi</p>",
		"replyTo": []any{"c@example.com"}, "tags": map[string]any{"kind": "report", "month": 12}, "scheduledAt": "in 1 hour",
		"attachments": []any{"reports/dezembro.csv", map[string]any{"url": "https://example.com/logo.png", "contentId": "logo"}},
	})

	assert.Equal(t, map[string]any{"id": "id-1"}, out)
	assert.Equal(t, "POST /emails", f.calls[0].call)
	assert.Equal(t, "step-key", f.calls[0].key)
	assert.JSONEq(t, `{
		"from": "Loja São João <loja@example.com>", "to": ["a@example.com", "Bia <b@example.com>"], "subject": "Oi", "html": "<p>Oi</p>",
		"reply_to": ["c@example.com"], "tags": [{"name": "kind", "value": "report"}, {"name": "month", "value": "12"}], "scheduled_at": "in 1 hour",
		"attachments": [{"filename": "dezembro.csv", "content": "YSxi"}, {"path": "https://example.com/logo.png", "content_id": "logo"}]
	}`, f.calls[0].body)
}

func TestSend_NameThatNeedsQuotes(t *testing.T) {
	f := newFake(t)

	f.ok("emails/send", map[string]any{"from": `"Silva, Ana" <a@example.com>`, "to": "b@example.com", "subject": "x", "text": "x"})

	assert.Contains(t, f.calls[0].body, `"from":"\"Silva, Ana\" \u003ca@example.com\u003e"`)
}

func TestSend_Template(t *testing.T) {
	f := newFake(t)

	f.ok("emails/send", map[string]any{"to": "a@example.com", "template": "welcome", "variables": map[string]any{"NAME": "Ana", "TOTAL": 3}})

	assert.JSONEq(t, `{"to": ["a@example.com"], "template": {"id": "welcome", "variables": {"NAME": "Ana", "TOTAL": 3}}}`, f.calls[0].body)
}

func TestSend_RefusedBeforeTheCall(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
		want  string
	}{
		{"no recipient", map[string]any{"html": "x"}, "to is required"},
		{"no content", map[string]any{"to": "a@example.com", "from": "b@example.com", "subject": "x"}, "set html, text or template"},
		{"template and html", map[string]any{"to": "a@example.com", "template": "t", "html": "x"}, "not both"},
		{"no sender", map[string]any{"to": "a@example.com", "subject": "x", "html": "x"}, "from is required without a template"},
		{"bad address", map[string]any{"to": "nobody", "template": "t"}, "invalid address list"},
		{"attachment without a file", map[string]any{"to": "a@example.com", "template": "t", "attachments": []any{map[string]any{"filename": "x"}}}, "needs a file key"},
		{"no key", map[string]any{"apiKey": "", "to": "a@example.com", "template": "t"}, "apiKey is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)

			got := f.run("emails/send", tt.input)

			data, err := json.Marshal(got.Data)
			require.NoError(t, err)
			assert.Contains(t, string(data), tt.want)
			assert.Empty(t, f.calls)
		})
	}
}

func TestSendBatch_SharesFieldsAndSplits(t *testing.T) {
	emails := make([]any, 101)
	var first, second []string
	for i := range emails {
		emails[i] = map[string]any{"to": fmt.Sprintf("p%d@example.com", i), "variables": map[string]any{"N": i}}
		id := fmt.Sprintf(`{"id":"e%d"}`, i)
		if i < 100 {
			first = append(first, id)
		} else {
			second = append(second, id)
		}
	}
	f := newFake(t, answered(`{"data":[`+strings.Join(first, ",")+`]}`), answered(`{"data":[`+strings.Join(second, ",")+`]}`))

	out := f.ok("emails/send-batch", map[string]any{"emails": emails, "template": "bulletin", "variables": map[string]any{"DAY": "25/12", "N": -1}})

	assert.Equal(t, 101, out["count"])
	assert.Equal(t, "e100", out["ids"].([]string)[100])
	require.Equal(t, []string{"POST /emails/batch", "POST /emails/batch"}, f.made())
	assert.Equal(t, "step-key", f.calls[0].key)
	assert.Equal(t, "step-key-1", f.calls[1].key)
	assert.JSONEq(t, `[{"to": ["p100@example.com"], "template": {"id": "bulletin", "variables": {"DAY": "25/12", "N": 100}}}]`, f.calls[1].body)
}

func TestSendBatch_OneBadEmailSendsNone(t *testing.T) {
	f := newFake(t)

	got := f.fails("emails/send-batch", map[string]any{"template": "t", "to": "shared@example.com", "emails": []any{
		map[string]any{"to": "a@example.com"}, map[string]any{},
	}})

	assert.Contains(t, got, "e-mail 1: to is required")
	assert.Empty(t, f.calls)
}

func TestSendBatch_NoAttachments(t *testing.T) {
	f := newFake(t)

	got := f.fails("emails/send-batch", map[string]any{"template": "t", "emails": []any{
		map[string]any{"to": "a@example.com", "attachments": []any{map[string]any{"url": "https://example.com/x.pdf"}}},
	}})

	assert.Contains(t, got, "no attachments in a batch")
	assert.Empty(t, f.calls)
}

func TestCall_WaitsWhenTooFast(t *testing.T) {
	tooFast := answer{status: http.StatusTooManyRequests, header: http.Header{"Retry-After": {"0"}}, body: `{"name":"rate_limit_exceeded","message":"Too many requests"}`}
	f := newFake(t, tooFast, tooFast)

	f.ok("emails/get", map[string]any{"emailId": "e"})

	assert.Len(t, f.calls, 3)
}

func TestCall_QuotaIsNotTriedAgain(t *testing.T) {
	f := newFake(t, answer{status: http.StatusTooManyRequests, body: `{"name":"daily_quota_exceeded","message":"You have reached your daily email quota."}`})

	got := f.fails("emails/get", map[string]any{"emailId": "e"})

	assert.Contains(t, got, "HTTP 429: daily_quota_exceeded: You have reached your daily email quota.")
	assert.Len(t, f.calls, 1)
}

func TestList_Pages(t *testing.T) {
	f := newFake(t, answered(`{"has_more":true,"data":[{"id":"a"},{"id":"b"}]}`), answered(`{"has_more":false,"data":[]}`))

	first := f.ok("contacts/list", map[string]any{"limit": "2"})
	last := f.ok("contacts/list", map[string]any{"after": first["next"]})

	assert.Equal(t, "2", f.calls[0].query.Get("limit"))
	assert.Equal(t, "b", f.calls[1].query.Get("after"))
	assert.Equal(t, true, first["hasMore"])
	assert.Equal(t, map[string]any{"items": []any{}, "count": 0, "hasMore": false, "next": ""}, last)
}

func TestMetrics_ListsAsText(t *testing.T) {
	f := newFake(t, answered(`{"totals":{"sent":3}}`))

	out := f.ok("emails/metrics", map[string]any{"metrics": []any{"sent", "opened"}, "dimensions": "domain"})

	assert.Equal(t, "sent,opened", f.calls[0].query.Get("metrics"))
	assert.Equal(t, "domain", f.calls[0].query.Get("dimensions"))
	assert.Equal(t, map[string]any{"sent": float64(3)}, out["totals"])
}

func TestSaveTemplate(t *testing.T) {
	input := map[string]any{"alias": "bulletin", "name": "Bulletin", "html": "<p>{{{DAY}}}</p>", "variables": []any{map[string]any{"key": "DAY", "type": "string"}}}

	t.Run("new", func(t *testing.T) {
		f := newFake(t, notFound)

		out := f.ok("templates/save", input)

		assert.Equal(t, map[string]any{"id": "id-1", "created": true, "published": true}, out)
		assert.Equal(t, []string{"GET /templates/bulletin", "POST /templates", "POST /templates/bulletin/publish"}, f.made())
		assert.JSONEq(t, `{"alias": "bulletin", "name": "Bulletin", "html": "<p>{{{DAY}}}</p>", "variables": [{"key": "DAY", "type": "string"}]}`, f.calls[1].body)
	})
	t.Run("there, as a draft", func(t *testing.T) {
		f := newFake(t)
		input := map[string]any{"alias": "bulletin", "name": "Bulletin", "html": "x", "draft": true}

		out := f.ok("templates/save", input)

		assert.Equal(t, map[string]any{"id": "id-1", "created": false, "published": false}, out)
		assert.Equal(t, []string{"GET /templates/bulletin", "PATCH /templates/bulletin"}, f.made())
	})
	t.Run("another error creates nothing", func(t *testing.T) {
		f := newFake(t, answer{status: http.StatusInternalServerError})

		f.fails("templates/save", input)

		assert.Equal(t, []string{"GET /templates/bulletin"}, f.made())
	})
}

func TestSaveContact(t *testing.T) {
	input := map[string]any{
		"email": "ana@example.com", "firstName": "Ana", "unsubscribed": false,
		"segments": []any{"s1"}, "topics": map[string]any{"t1": "opt_in"},
	}

	t.Run("new", func(t *testing.T) {
		f := newFake(t, notFound)

		out := f.ok("contacts/save", input)

		assert.Equal(t, map[string]any{"id": "id-1", "created": true}, out)
		assert.Equal(t, []string{"GET /contacts/ana@example.com", "POST /contacts"}, f.made())
		assert.JSONEq(t, `{"email": "ana@example.com", "first_name": "Ana", "unsubscribed": false,
			"segments": [{"id": "s1"}], "topics": [{"id": "t1", "subscription": "opt_in"}]}`, f.calls[1].body)
	})
	t.Run("there", func(t *testing.T) {
		f := newFake(t)

		out := f.ok("contacts/save", input)

		assert.Equal(t, map[string]any{"id": "id-1", "created": false}, out)
		assert.Equal(t, []string{
			"GET /contacts/ana@example.com", "PATCH /contacts/ana@example.com",
			"POST /contacts/ana@example.com/segments/s1", "PATCH /contacts/ana@example.com/topics",
		}, f.made())
		assert.JSONEq(t, `{"first_name": "Ana", "unsubscribed": false}`, f.calls[1].body)
		assert.JSONEq(t, `[{"id": "t1", "subscription": "opt_in"}]`, f.calls[3].body)
	})
}

func TestImportContacts_Form(t *testing.T) {
	f := newFake(t)

	out := f.ok("contacts/import", map[string]any{"content": "E-mail\na@example.com", "columns": map[string]any{"email": "E-mail"}, "segments": []any{"s1"}})

	assert.Equal(t, "id-1", out["id"])
	assert.Equal(t, "POST /contacts/imports", f.calls[0].call)
	assert.True(t, strings.HasPrefix(f.calls[0].kind, "multipart/form-data"))
	for _, part := range []string{`{"email":"E-mail"}`, `[{"id":"s1"}]`, "E-mail\na@example.com"} {
		assert.Contains(t, f.calls[0].body, part)
	}
}

func TestSuppressions_Add(t *testing.T) {
	f := newFake(t, answered(`{"data":[{"id":"x"},{"id":"y"}]}`))

	out := f.ok("suppressions/add", map[string]any{"emails": []any{"a@example.com", "b@example.com"}})

	assert.Equal(t, map[string]any{"ids": []string{"x", "y"}, "count": 2}, out)
	assert.JSONEq(t, `{"emails": ["a@example.com", "b@example.com"]}`, f.calls[0].body)
}

func TestUpdate_NothingToChange(t *testing.T) {
	f := newFake(t)

	assert.Contains(t, f.fails("topics/update", map[string]any{"topicId": "t"}), "nothing to change")
	assert.Empty(t, f.calls)
}

func TestPath_StaysInTheAPI(t *testing.T) {
	f := newFake(t)

	assert.Contains(t, f.fails("domains/delete", map[string]any{"domainId": ".."}), "invalid value")
	f.ok("domains/delete", map[string]any{"domainId": "a/../b"})

	assert.Equal(t, []string{"DELETE /domains/a%2F..%2Fb"}, f.made())
}

func TestCreateWebhook_KeepsTheSecretOutOfTheOutput(t *testing.T) {
	input := map[string]any{"endpoint": "https://fuse.example.com/v1/hooks/resend", "events": []any{"email.received"}, "credentialId": "resend-hook"}
	made := answered(`{"id":"w1","signing_secret":"whsec_abc"}`)

	t.Run("saved", func(t *testing.T) {
		f := newFake(t, made)

		out := f.ok("webhooks/create", input)

		assert.Equal(t, map[string]any{"id": "w1", "credentialId": "resend-hook"}, out)
		assert.Equal(t, map[string]string{"signingSecret": "whsec_abc"}, f.saver.fields)
		assert.Equal(t, "resend-hook", f.saver.cred.ID)
		assert.JSONEq(t, `{"endpoint": "https://fuse.example.com/v1/hooks/resend", "events": ["email.received"]}`, f.calls[0].body)
	})
	t.Run("not saved, so deleted", func(t *testing.T) {
		f := newFake(t, made)
		f.saver.err = errors.New("store is away")

		got := f.fails("webhooks/create", input)

		assert.Contains(t, got, "store is away")
		assert.NotContains(t, got, "whsec_abc")
		assert.Equal(t, []string{"POST /webhooks", "DELETE /webhooks/w1"}, f.made())
	})
	t.Run("no store", func(t *testing.T) {
		f := newFake(t)
		f.saver = nil

		assert.Contains(t, f.fails("webhooks/create", input), "no secret store")
		assert.Empty(t, f.calls)
	})
}

func TestCreateAPIKey_KeepsTheKeyOutOfTheOutput(t *testing.T) {
	f := newFake(t, answered(`{"id":"k1","token":"re_new"}`))

	out := f.ok("api-keys/create", map[string]any{"name": "shop", "permission": "sending_access", "credentialId": "shop"})

	assert.Equal(t, map[string]any{"id": "k1", "credentialId": "shop"}, out)
	assert.Equal(t, map[string]string{"apiKey": "re_new"}, f.saver.fields)
}

func TestRequest(t *testing.T) {
	t.Run("call", func(t *testing.T) {
		f := newFake(t, answered(`{"data":[{"id":"w","signing_secret":"whsec_abc"}]}`))

		out := f.ok("api/request", map[string]any{"path": "/webhooks", "query": map[string]any{"limit": 5}})

		assert.Equal(t, "GET /webhooks", f.calls[0].call)
		assert.Equal(t, "5", f.calls[0].query.Get("limit"))
		assert.Equal(t, map[string]any{"data": []any{map[string]any{"id": "w"}}}, out["response"])
	})
	for name, input := range map[string]map[string]any{
		"leaves the API":  {"path": "/a/../b"},
		"other host":      {"path": "@example.com"},
		"query in path":   {"path": "/logs?x=1"},
		"bad method":      {"path": "/logs", "method": "TRACE"},
		"new API key":     {"path": "/api-keys/", "method": "post"},
		"new secret":      {"path": "/webhooks/w/signing-secret/rotate", "method": "POST"},
		"escaped address": {"path": "/%61pi-keys", "method": "POST"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)

			f.fails("api/request", input)

			assert.Empty(t, f.calls)
		})
	}
}
