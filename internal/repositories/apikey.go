package repositories

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/auth"
)

// ErrAPIKeyNotFound is returned when an API key is not found.
var ErrAPIKeyNotFound = errors.New("api key not found")

type (
	// APIKeyRepository stores API keys (ADR-0034). Only the hash of a key is stored.
	APIKeyRepository interface {
		Save(key *auth.APIKey) error
		FindByID(id string) (*auth.APIKey, error)
		FindAll() ([]*auth.APIKey, error)
		Revoke(id string, at time.Time) error
		TouchLastUsed(id string, at time.Time) error
	}
)
