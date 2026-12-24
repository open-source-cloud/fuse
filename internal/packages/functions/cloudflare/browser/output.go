package browser

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// maxInline caps what a node returns without a file key. Node outputs are kept in the journal.
const maxInline = 1 << 20

// ErrTooLargeInline is returned when a result without a file key is over 1 MiB
var ErrTooLargeInline = errors.New("the result is larger than 1 MiB: set file to save it to the object store")

// saveOr stores data under the file input, or calls inline when there is no file input.
func (c *call) saveOr(data []byte, out map[string]any, inline func()) error {
	out["size"] = len(data)
	key := c.input.GetStr("file")
	if key == "" {
		if len(data) > maxInline {
			return ErrTooLargeInline
		}
		inline()
		return nil
	}
	saved, err := c.files.Put(c.ctx, key, data)
	if err != nil {
		return err
	}
	out["file"] = saved
	return nil
}

// putValue returns value as the output name, or saves it: text as it is, anything else as JSON.
func (c *call) putValue(name string, value any, out map[string]any) error {
	data := []byte(nil)
	if text, ok := value.(string); ok {
		data = []byte(text)
	} else {
		var err error
		if data, err = json.Marshal(value); err != nil {
			return fmt.Errorf("encode result: %w", err)
		}
	}
	return c.saveOr(data, out, func() { out[name] = value })
}

func (c *call) putBinary(a *answer, out map[string]any) error {
	out["contentType"] = a.contentType
	return c.saveOr(a.body, out, func() { out["contentBase64"] = base64.StdEncoding.EncodeToString(a.body) })
}

// reveal copies a value with the credentials inside it in clear, for the request body. Encoding a
// SecretValue writes a mask instead.
func reveal(value any) any {
	switch v := value.(type) {
	case secrets.SecretValue:
		return v.Reveal()
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = reveal(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = reveal(item)
		}
		return out
	default:
		return value
	}
}
