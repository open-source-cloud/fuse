package email

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"path"
	"strings"
	"time"

	gomail "github.com/emersion/go-message/mail"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	// ErrFromRequired is returned when from is missing
	ErrFromRequired = errors.New("from is required")
	// ErrNoRecipients is returned when to, cc and bcc are all empty
	ErrNoRecipients = errors.New("to is required")
	// ErrNoBody is returned when both text and html are empty
	ErrNoBody = errors.New("text or html is required")
)

// attachment is a file attached to an outgoing message
type attachment struct {
	filename    string
	contentType string
	data        []byte
}

// outgoing is a message to send, independent of the driver
type outgoing struct {
	from        *mail.Address
	to, cc, bcc []*mail.Address
	replyTo     []*mail.Address
	subject     string
	text, html  string
	headers     map[string]string
	attachments []attachment
	// key is the same each time the step runs again.
	key string
}

func (m *outgoing) recipients() []string {
	all := make([]string, 0, len(m.to)+len(m.cc)+len(m.bcc))
	for _, list := range [][]*mail.Address{m.to, m.cc, m.bcc} {
		for _, a := range list {
			all = append(all, a.Address)
		}
	}
	return all
}

// addresses reads a list of addresses from a string ("a@x, B <b@y>") or a list of strings.
func addresses(v any) ([]*mail.Address, error) {
	var raw []string
	switch value := v.(type) {
	case nil:
		return nil, nil
	case string:
		if strings.TrimSpace(value) == "" {
			return nil, nil
		}
		list, err := mail.ParseAddressList(value)
		if err != nil {
			return nil, fmt.Errorf("invalid address list %q: %w", value, err)
		}
		return list, nil
	case []string:
		raw = value
	case []any:
		for _, item := range value {
			raw = append(raw, fmt.Sprint(item))
		}
	default:
		return nil, fmt.Errorf("invalid address list: %v", v)
	}
	out := make([]*mail.Address, 0, len(raw))
	for _, s := range raw {
		a, err := mail.ParseAddress(s)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", s, err)
		}
		out = append(out, a)
	}
	return out, nil
}

func outgoingFrom(ctx context.Context, input *workflow.FunctionInput, store *files.Store) (*outgoing, error) {
	m := &outgoing{subject: input.GetStr("subject"), text: input.GetStr("text"), html: input.GetStr("html"), headers: input.GetMapStr("headers")}
	from := input.GetStr("from")
	if from == "" {
		return nil, ErrFromRequired
	}
	var err error
	if m.from, err = mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("invalid from %q: %w", from, err)
	}
	for _, f := range []struct {
		key string
		dst *[]*mail.Address
	}{{"to", &m.to}, {"cc", &m.cc}, {"bcc", &m.bcc}, {"replyTo", &m.replyTo}} {
		if *f.dst, err = addresses(input.Get(f.key)); err != nil {
			return nil, err
		}
	}
	if len(m.to)+len(m.cc)+len(m.bcc) == 0 {
		return nil, ErrNoRecipients
	}
	if m.text == "" && m.html == "" {
		return nil, ErrNoBody
	}
	if m.attachments, err = attachmentsFrom(ctx, input.Get("attachments"), store); err != nil {
		return nil, err
	}
	return m, nil
}

// attachmentsFrom loads attachments given as object store keys or as {file, filename, contentType}.
func attachmentsFrom(ctx context.Context, v any, store *files.Store) ([]attachment, error) {
	items, ok := v.([]any)
	if !ok {
		if v == nil {
			return nil, nil
		}
		return nil, errors.New("attachments must be a list of file keys or {file, filename, contentType}")
	}
	out := make([]attachment, 0, len(items))
	for _, item := range items {
		var key, name, contentType string
		switch a := item.(type) {
		case string:
			key = a
		case map[string]any:
			key, _ = a["file"].(string)
			name, _ = a["filename"].(string)
			contentType, _ = a["contentType"].(string)
		}
		if key == "" {
			return nil, errors.New("each attachment needs a file key")
		}
		data, err := store.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		if name == "" {
			name = path.Base(key)
		}
		if contentType == "" {
			contentType = mime.TypeByExtension(path.Ext(name))
		}
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		out = append(out, attachment{filename: name, contentType: contentType, data: data})
	}
	return out, nil
}

func toGoMail(list []*mail.Address) []*gomail.Address {
	out := make([]*gomail.Address, len(list))
	for i, a := range list {
		out[i] = &gomail.Address{Name: a.Name, Address: a.Address}
	}
	return out
}

// mimeMessage renders the message as RFC 5322 with text and HTML alternatives and attachments.
// Bcc is never written to the headers.
func (m *outgoing) mimeMessage(now time.Time) ([]byte, string, error) {
	var h gomail.Header
	h.SetDate(now)
	h.SetAddressList("From", toGoMail([]*mail.Address{m.from}))
	if len(m.to) > 0 {
		h.SetAddressList("To", toGoMail(m.to))
	}
	if len(m.cc) > 0 {
		h.SetAddressList("Cc", toGoMail(m.cc))
	}
	if len(m.replyTo) > 0 {
		h.SetAddressList("Reply-To", toGoMail(m.replyTo))
	}
	h.SetSubject(m.subject)
	// A repeated step sends the same Message-ID, by which some mailboxes hide the second copy.
	if m.key != "" {
		h.SetMessageID(m.key + "@" + domainOf(m.from.Address))
	} else if err := h.GenerateMessageIDWithHostname(domainOf(m.from.Address)); err != nil {
		return nil, "", err
	}
	for k, v := range m.headers {
		h.Set(k, v)
	}
	id, _ := h.MessageID()

	var buf bytes.Buffer
	w, err := gomail.CreateWriter(&buf, h)
	if err != nil {
		return nil, "", err
	}
	inline, err := w.CreateInline()
	if err != nil {
		return nil, "", err
	}
	for _, part := range []struct{ contentType, body string }{{"text/plain", m.text}, {"text/html", m.html}} {
		if part.body == "" {
			continue
		}
		var ih gomail.InlineHeader
		ih.SetContentType(part.contentType, map[string]string{"charset": "utf-8"})
		pw, err := inline.CreatePart(ih)
		if err != nil {
			return nil, "", err
		}
		if _, err := io.WriteString(pw, part.body); err != nil {
			return nil, "", err
		}
		_ = pw.Close()
	}
	_ = inline.Close()
	for _, a := range m.attachments {
		var ah gomail.AttachmentHeader
		ah.SetContentType(a.contentType, nil)
		ah.SetFilename(a.filename)
		aw, err := w.CreateAttachment(ah)
		if err != nil {
			return nil, "", err
		}
		if _, err := aw.Write(a.data); err != nil {
			return nil, "", err
		}
		_ = aw.Close()
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), id, nil
}

func domainOf(address string) string {
	if i := strings.LastIndex(address, "@"); i >= 0 {
		return address[i+1:]
	}
	return "localhost"
}

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}
