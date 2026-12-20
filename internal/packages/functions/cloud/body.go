package cloud

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// ErrNoBody is returned when a message has no body
var ErrNoBody = errors.New("body is required")

// Body turns a node input into message bytes: text as is, anything else as JSON.
func Body(v any) ([]byte, error) {
	switch b := v.(type) {
	case nil:
		return nil, ErrNoBody
	case string:
		if b == "" {
			return nil, ErrNoBody
		}
		return []byte(b), nil
	case secrets.SecretValue:
		return []byte(b.Reveal()), nil
	case []byte:
		return b, nil
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return nil, fmt.Errorf("encode body: %w", err)
		}
		return data, nil
	}
}
