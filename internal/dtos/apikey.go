package dtos

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/auth"
)

// CreateAPIKeyRequest is the body of POST /v1/api-keys.
type CreateAPIKeyRequest struct {
	Name   string   `json:"name" example:"uranus-cloud-prod"`
	Scopes []string `json:"scopes" example:"read,write"`
	// Packages are the ones a key with the worker scope works for. Other keys have none.
	Packages  []string   `json:"packages,omitempty" example:"acme/erp"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// APIKeyDTO is an API key without its secret.
type APIKeyDTO struct {
	ID         string     `json:"id" example:"3f9a1c0b7d2e"`
	Name       string     `json:"name" example:"uranus-cloud-prod"`
	Scopes     []string   `json:"scopes" example:"read,write"`
	Packages   []string   `json:"packages,omitempty" example:"acme/erp"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

// CreateAPIKeyResponse returns the new key. Key is the plaintext, shown only once.
type CreateAPIKeyResponse struct {
	APIKeyDTO
	Key string `json:"key" example:"fuse_3f9a1c0b7d2e_..."`
}

// APIKeyListResponse lists API keys.
type APIKeyListResponse struct {
	Items []APIKeyDTO `json:"items"`
}

// ToAPIKeyDTO maps a stored key to its DTO.
func ToAPIKeyDTO(key *auth.APIKey) APIKeyDTO {
	scopes := make([]string, len(key.Scopes))
	for i, s := range key.Scopes {
		scopes[i] = string(s)
	}
	return APIKeyDTO{
		ID:         key.ID,
		Name:       key.Name,
		Scopes:     scopes,
		Packages:   key.Packages,
		CreatedAt:  key.CreatedAt,
		LastUsedAt: key.LastUsedAt,
		ExpiresAt:  key.ExpiresAt,
		RevokedAt:  key.RevokedAt,
	}
}
