package workflow

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
)

// RunEndSecretPrefix marks a signing secret written in base64, as the Standard Webhooks
// specification does.
const RunEndSecretPrefix = "whsec_"

// maxRunEndNotify is the most destinations one list can have.
const maxRunEndNotify = 10

// ErrInvalidRunEndNotify is returned when a destination of a notice about the end of a run is not usable.
var ErrInvalidRunEndNotify = errors.New("invalid run end notice")

type (
	// OnEndConfig says which systems are told when a run ends, whatever its result (ADR-0099). The
	// destinations of the engine (RUN_END_NOTIFY) are told too.
	OnEndConfig struct {
		Notify []RunEndNotify `json:"notify" validate:"required"`
	}

	// RunEndNotify is a webhook that gets a signed POST. The strings may hold {{secret:NAME}} and
	// {{credential:ID.FIELD}}.
	RunEndNotify struct {
		URL string `json:"url" validate:"required"`
		// Secret signs the notice. The receiver needs the same one to check it.
		Secret  string            `json:"secret" validate:"required"`
		Headers map[string]string `json:"headers,omitempty"`
	}
)

// ValidateRunEndNotify checks a list of destinations. Its errors never quote a value, which can hold
// a password.
func ValidateRunEndNotify(list []RunEndNotify) error {
	if len(list) > maxRunEndNotify {
		return fmt.Errorf("%w: at most %d destinations", ErrInvalidRunEndNotify, maxRunEndNotify)
	}
	for i, n := range list {
		if !isWebURL(n.URL) {
			return fmt.Errorf("%w: notify[%d]: url must be an http or https address", ErrInvalidRunEndNotify, i)
		}
		if n.Secret == "" {
			return fmt.Errorf("%w: notify[%d]: secret is required", ErrInvalidRunEndNotify, i)
		}
		if !strings.Contains(n.Secret, "{{") {
			if _, err := RunEndSigningKey(n.Secret); err != nil {
				return fmt.Errorf("%w: notify[%d]: %w", ErrInvalidRunEndNotify, i, err)
			}
		}
		for name := range n.Headers {
			if strings.HasPrefix(http.CanonicalHeaderKey(name), "Webhook-") {
				return fmt.Errorf("%w: notify[%d]: headers that start with webhook- are set by the engine", ErrInvalidRunEndNotify, i)
			}
		}
	}
	return nil
}

// RunEndSigningKey returns the key a secret stands for: the bytes after whsec_ in base64, or the text
// itself when it has no such prefix.
func RunEndSigningKey(secret string) ([]byte, error) {
	encoded, isBase64 := strings.CutPrefix(secret, RunEndSecretPrefix)
	key := []byte(secret)
	if isBase64 {
		var err error
		if key, err = base64.StdEncoding.DecodeString(encoded); err != nil {
			return nil, errors.New("the secret must be base64 after " + RunEndSecretPrefix)
		}
	}
	if len(key) == 0 {
		return nil, errors.New("the secret is empty")
	}
	return key, nil
}

func (c *OnEndConfig) clone() *OnEndConfig {
	if c == nil {
		return nil
	}
	notify := make([]RunEndNotify, len(c.Notify))
	for i, n := range c.Notify {
		n.Headers = maps.Clone(n.Headers)
		notify[i] = n
	}
	return &OnEndConfig{Notify: notify}
}
