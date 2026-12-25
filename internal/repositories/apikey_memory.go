package repositories

import (
	"sort"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/auth"
)

// MemoryAPIKeyRepository is the in-memory APIKeyRepository.
type MemoryAPIKeyRepository struct {
	mu   sync.RWMutex
	keys map[string]auth.APIKey
}

// NewMemoryAPIKeyRepository creates a new in-memory APIKeyRepository.
func NewMemoryAPIKeyRepository() *MemoryAPIKeyRepository {
	return &MemoryAPIKeyRepository{keys: make(map[string]auth.APIKey)}
}

// Save stores a copy of the key.
func (r *MemoryAPIKeyRepository) Save(key *auth.APIKey) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys[key.ID] = copyAPIKey(key)
	return nil
}

// FindByID returns a copy of the key with the given id.
func (r *MemoryAPIKeyRepository) FindByID(id string) (*auth.APIKey, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	key, ok := r.keys[id]
	if !ok {
		return nil, ErrAPIKeyNotFound
	}
	found := copyAPIKey(&key)
	return &found, nil
}

// FindAll returns every key, newest first.
func (r *MemoryAPIKeyRepository) FindAll() ([]*auth.APIKey, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]*auth.APIKey, 0, len(r.keys))
	for _, key := range r.keys {
		found := copyAPIKey(&key)
		keys = append(keys, &found)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].CreatedAt.After(keys[j].CreatedAt) })
	return keys, nil
}

// Revoke marks the key as revoked. Revoking an already revoked key keeps the first time.
func (r *MemoryAPIKeyRepository) Revoke(id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key, ok := r.keys[id]
	if !ok {
		return ErrAPIKeyNotFound
	}
	if key.RevokedAt == nil {
		key.RevokedAt = &at
		r.keys[id] = key
	}
	return nil
}

// TouchLastUsed records when the key was last used.
func (r *MemoryAPIKeyRepository) TouchLastUsed(id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	key, ok := r.keys[id]
	if !ok {
		return ErrAPIKeyNotFound
	}
	key.LastUsedAt = &at
	r.keys[id] = key
	return nil
}

func copyAPIKey(key *auth.APIKey) auth.APIKey {
	c := *key
	c.Scopes = append([]auth.Scope(nil), key.Scopes...)
	c.Packages = append([]string(nil), key.Packages...)
	return c
}
