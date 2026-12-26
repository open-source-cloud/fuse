package resend

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/mail"
	pathpkg "path"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
)

var (
	errAttachment = errors.New("each one needs a file key, or a url that Resend can open")
	errPairs      = errors.New("must be an object of names and values, or a list of objects")
)

// texts reads a list of texts.
func texts(v any) ([]string, error) {
	items, err := apikit.List(v)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text := strings.TrimSpace(fmt.Sprint(item)); item != nil && text != "" {
			out = append(out, text)
		}
	}
	return out, nil
}

// textsOrOne reads a list of texts, or one text.
func textsOrOne(_ *call, v any) (any, error) {
	if text, ok := v.(string); ok {
		return []string{text}, nil
	}
	return texts(v)
}

// addresses reads a comma separated text or a list, and writes each address the way Resend takes it:
// it refuses angle brackets around an address without a name.
func addresses(_ *call, v any) (any, error) {
	var parsed []*mail.Address
	if text, ok := v.(string); ok {
		var err error
		if parsed, err = mail.ParseAddressList(text); err != nil {
			return nil, fmt.Errorf("invalid address list %q: %w", text, err)
		}
	} else {
		items, err := texts(v)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			a, err := mail.ParseAddress(item)
			if err != nil {
				return nil, fmt.Errorf("invalid address %q: %w", item, err)
			}
			parsed = append(parsed, a)
		}
	}
	out := make([]string, len(parsed))
	for i, a := range parsed {
		out[i] = written(a)
	}
	return out, nil
}

// written is the address as Resend documents it. The name stays as it is, with its accents: Resend
// encodes it for the message.
func written(a *mail.Address) string {
	if a.Name == "" {
		return a.Address
	}
	name := a.Name
	if strings.ContainsAny(name, `"\\()<>[]:;@,.`) {
		name = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `"`
	}
	return name + " <" + a.Address + ">"
}

// address reads one address.
func address(c *call, v any) (any, error) {
	list, err := addresses(c, v)
	if err != nil {
		return nil, err
	}
	if one, _ := list.([]string); len(one) == 1 {
		return one[0], nil
	}
	return nil, errors.New("must be one address")
}

// pairs turns {name: value} into a list of objects with the given field names, and passes a list on.
func pairs(name, value string) func(*call, any) (any, error) {
	return func(_ *call, v any) (any, error) {
		switch v := v.(type) {
		case map[string]any:
			out := make([]any, 0, len(v))
			for _, key := range slices.Sorted(maps.Keys(v)) {
				out = append(out, map[string]any{name: key, value: fmt.Sprint(v[key])})
			}
			return out, nil
		case []any:
			return v, nil
		}
		return nil, errPairs
	}
}

// ids turns a list of ids into a list of {id}, and passes objects on.
func ids(_ *call, v any) (any, error) {
	items, err := apikit.List(v)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(items))
	for i, item := range items {
		if text, ok := item.(string); ok {
			item = map[string]any{"id": text}
		}
		out[i] = item
	}
	return out, nil
}

// attachments reads object store keys, or {file, url, filename, contentType, contentId}.
func attachments(c *call, v any) (any, error) {
	items, err := apikit.List(v)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(items))
	for i, item := range items {
		if key, ok := item.(string); ok {
			item = map[string]any{"file": key}
		}
		given, _ := item.(map[string]any)
		if out[i], err = c.attachment(given); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *call) attachment(given map[string]any) (map[string]any, error) {
	text := func(name string) string { s, _ := given[name].(string); return s }
	key, address := text("file"), text("url")
	if (key == "") == (address == "") {
		return nil, errAttachment
	}
	out := map[string]any{}
	for name, as := range map[string]string{"filename": "filename", "contentType": "content_type", "contentId": "content_id"} {
		if value := text(name); value != "" {
			out[as] = value
		}
	}
	if address != "" {
		// Resend fetches it, not the engine.
		out["path"] = address
		return out, nil
	}
	data, err := c.files.Get(c.ctx, key)
	if err != nil {
		return nil, err
	}
	if out["filename"] == nil {
		out["filename"] = pathpkg.Base(key)
	}
	out["content"] = base64.StdEncoding.EncodeToString(data)
	return out, nil
}
