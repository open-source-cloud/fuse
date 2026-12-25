package services

import (
	"crypto/subtle"
	"errors"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/rs/zerolog/log"
)

// ErrInvalidAPIKey is returned when a key is malformed, unknown, revoked or expired.
var ErrInvalidAPIKey = errors.New("invalid API key")

// AdminKeyID is the id reported for the static API_AUTH_ADMIN_KEY.
const AdminKeyID = "env-admin"

// lastUsedResolution bounds how often last_used_at is written for one key.
const lastUsedResolution = time.Minute

type (
	// APIKeyService creates, lists, revokes and authenticates API keys (ADR-0034).
	APIKeyService interface {
		// Create stores a new key and returns its plaintext, which is not retrievable later. A
		// key with the worker scope needs the packages it works for.
		Create(name string, scopes []auth.Scope, expiresAt *time.Time, packages ...string) (string, *auth.APIKey, error)
		List() ([]*auth.APIKey, error)
		Get(id string) (*auth.APIKey, error)
		Revoke(id string) error
		// Authenticate returns the active key matching plaintext, or ErrInvalidAPIKey.
		Authenticate(plaintext string) (*auth.APIKey, error)
	}

	// DefaultAPIKeyService is the default APIKeyService implementation.
	DefaultAPIKeyService struct {
		repo         repositories.APIKeyRepository
		adminKeyHash string
		now          func() time.Time
	}
)

// NewAPIKeyService returns a new APIKeyService.
func NewAPIKeyService(repo repositories.APIKeyRepository, cfg *config.Config) APIKeyService {
	svc := &DefaultAPIKeyService{repo: repo, now: time.Now}
	if cfg != nil && cfg.APIAuth.AdminKey != "" {
		svc.adminKeyHash = auth.HashKey(cfg.APIAuth.AdminKey)
	}
	return svc
}

// Create stores a new key and returns its plaintext.
func (s *DefaultAPIKeyService) Create(name string, scopes []auth.Scope, expiresAt *time.Time, packages ...string) (string, *auth.APIKey, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, errors.New("name is required")
	}
	if len(scopes) == 0 {
		scopes = []auth.Scope{auth.ScopeRead}
	}
	if err := auth.CheckPackages(scopes, packages); err != nil {
		return "", nil, err
	}
	plaintext, id, err := auth.GenerateKey()
	if err != nil {
		return "", nil, err
	}
	key := &auth.APIKey{
		ID:        id,
		Name:      name,
		Hash:      auth.HashKey(plaintext),
		Scopes:    scopes,
		Packages:  packages,
		CreatedAt: s.now().UTC(),
		ExpiresAt: expiresAt,
	}
	if err := s.repo.Save(key); err != nil {
		return "", nil, err
	}
	return plaintext, key, nil
}

// List returns every stored key.
func (s *DefaultAPIKeyService) List() ([]*auth.APIKey, error) {
	return s.repo.FindAll()
}

// Get returns a stored key by id.
func (s *DefaultAPIKeyService) Get(id string) (*auth.APIKey, error) {
	return s.repo.FindByID(id)
}

// Revoke revokes a stored key. Revocation takes effect on the next request.
func (s *DefaultAPIKeyService) Revoke(id string) error {
	return s.repo.Revoke(id, s.now().UTC())
}

// Authenticate returns the active key matching plaintext.
func (s *DefaultAPIKeyService) Authenticate(plaintext string) (*auth.APIKey, error) {
	if plaintext == "" {
		return nil, ErrInvalidAPIKey
	}
	hash := auth.HashKey(plaintext)
	if s.adminKeyHash != "" && subtle.ConstantTimeCompare([]byte(hash), []byte(s.adminKeyHash)) == 1 {
		return &auth.APIKey{ID: AdminKeyID, Name: "API_AUTH_ADMIN_KEY", Scopes: []auth.Scope{auth.ScopeAdmin}}, nil
	}

	id, err := auth.ParseKeyID(plaintext)
	if err != nil {
		return nil, ErrInvalidAPIKey
	}
	key, err := s.repo.FindByID(id)
	if err != nil {
		if errors.Is(err, repositories.ErrAPIKeyNotFound) {
			return nil, ErrInvalidAPIKey
		}
		return nil, err
	}
	now := s.now().UTC()
	if subtle.ConstantTimeCompare([]byte(hash), []byte(key.Hash)) != 1 || !key.Active(now) {
		return nil, ErrInvalidAPIKey
	}

	if key.LastUsedAt == nil || now.Sub(*key.LastUsedAt) >= lastUsedResolution {
		if touchErr := s.repo.TouchLastUsed(key.ID, now); touchErr != nil {
			log.Warn().Err(touchErr).Str("apiKey", key.ID).Msg("failed to record API key use")
		}
		key.LastUsedAt = &now
	}
	return key, nil
}
