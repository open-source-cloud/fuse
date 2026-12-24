package email

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset" // decode non UTF-8 bodies (ISO-8859-1, Windows-1252, ...)
	gomail "github.com/emersion/go-message/mail"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

const maxPartSize = 25 << 20

// ErrUnparseable is returned when a message is not valid MIME. Sending it again will not help,
// so the SMTP receiver answers with a permanent error.
var ErrUnparseable = errors.New("parse email")

// Parse reads a raw RFC 5322 message into plain data: sender, recipients, subject, bodies and
// attachments. Attachments are saved in the object store under email/<id>/ and listed by key, so
// the message itself stays small. It is used by email/parse and by the SMTP receiver.
func Parse(ctx context.Context, raw []byte, store *files.Store) (map[string]any, error) {
	r, err := gomail.CreateReader(strings.NewReader(string(raw)))
	if err != nil && !message.IsUnknownCharset(err) {
		return nil, fmt.Errorf("%w: %w", ErrUnparseable, err)
	}
	h := r.Header
	subject, _ := h.Subject()
	messageID, _ := h.MessageID()
	date, _ := h.Date()
	out := map[string]any{
		"from":        list(h, "From"),
		"to":          list(h, "To"),
		"cc":          list(h, "Cc"),
		"replyTo":     list(h, "Reply-To"),
		"subject":     subject,
		"messageId":   messageID,
		"inReplyTo":   strings.Trim(h.Get("In-Reply-To"), "<> "),
		"date":        "",
		"text":        "",
		"html":        "",
		"attachments": []any{},
	}
	if !date.IsZero() {
		out["date"] = date.UTC().Format(time.RFC3339)
	}
	if froms, _ := out["from"].([]any); len(froms) > 0 {
		out["fromAddress"] = froms[0].(map[string]any)["address"]
	}

	sum := sha256.Sum256(raw)
	folder := "email/" + hex.EncodeToString(sum[:8]) + "/"
	attachments := []any{}
	for {
		part, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if message.IsUnknownCharset(err) {
				continue
			}
			return nil, fmt.Errorf("%w: part: %w", ErrUnparseable, err)
		}
		data, err := io.ReadAll(io.LimitReader(part.Body, maxPartSize))
		if err != nil {
			return nil, fmt.Errorf("read email part: %w", err)
		}
		switch ph := part.Header.(type) {
		case *gomail.InlineHeader:
			contentType, _, _ := ph.ContentType()
			key := map[string]string{"text/plain": "text", "text/html": "html"}[contentType]
			if key != "" && out[key] == "" {
				out[key] = string(data)
				continue
			}
			if contentType == "" || strings.HasPrefix(contentType, "text/") {
				continue
			}
			_, params, _ := ph.ContentType()
			name := params["name"]
			att, saveErr := saveAttachment(ctx, store, folder, len(attachments)+1, name, contentType, data)
			if saveErr != nil {
				return nil, saveErr
			}
			attachments = append(attachments, att)
		case *gomail.AttachmentHeader:
			contentType, _, _ := ph.ContentType()
			name, _ := ph.Filename()
			att, saveErr := saveAttachment(ctx, store, folder, len(attachments)+1, name, contentType, data)
			if saveErr != nil {
				return nil, saveErr
			}
			attachments = append(attachments, att)
		}
	}
	out["attachments"] = attachments
	return out, nil
}

func list(h gomail.Header, key string) []any {
	addrs, err := h.AddressList(key)
	out := []any{}
	if err != nil {
		return out
	}
	for _, a := range addrs {
		out = append(out, map[string]any{"name": a.Name, "address": a.Address})
	}
	return out
}

// saveAttachment stores one attachment under <folder><n>/<name>, so two attachments with the
// same file name do not overwrite each other. An attachment the store cannot keep has an empty file.
func saveAttachment(ctx context.Context, store *files.Store, folder string, n int, name, contentType string, data []byte) (map[string]any, error) {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == "/" || name == ".." {
		name = "attachment"
	}
	att := map[string]any{"filename": name, "contentType": contentType, "size": len(data), "file": ""}
	if store == nil {
		return att, nil
	}
	key, err := store.Put(ctx, folder+strconv.Itoa(n)+"/"+name, data)
	if err != nil {
		if errors.Is(err, files.ErrNoStore) || errors.Is(err, objectstore.ErrHTMLRefused) {
			return att, nil
		}
		return nil, err
	}
	att["file"] = key
	return att, nil
}
