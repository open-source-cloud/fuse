// Package auth holds API key authentication for the HTTP API (ADR-0034).
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Scope is a permission carried by an API key.
type Scope string

const (
	// ScopeRead allows read-only requests (GET, HEAD, OPTIONS).
	ScopeRead Scope = "read"
	// ScopeWrite allows requests that change state: triggering workflows, upserting schemas,
	// delivering results. It implies ScopeRead.
	ScopeWrite Scope = "write"
	// ScopeAdmin allows managing API keys. It implies ScopeWrite and ScopeRead.
	ScopeAdmin Scope = "admin"
	// ScopeWorker allows taking steps and sending their results, for the packages of the key and
	// nothing else (ADR-0097). ScopeWrite and ScopeAdmin allow it for every package.
	ScopeWorker Scope = "worker"
)

// keyPrefix starts every key, so a leaked key is easy to recognise in logs and secret scanners.
const keyPrefix = "fuse_"

const (
	idBytes     = 6  // 12 hex chars, the public lookup id
	secretBytes = 32 // 256 bits of entropy
)

var (
	// ErrMalformedKey is returned when a value does not have the fuse_<id>_<secret> shape.
	ErrMalformedKey = errors.New("malformed API key")
	// ErrUnknownScope is returned when a scope name is not read, write, admin or worker.
	ErrUnknownScope = errors.New("unknown scope")
	// ErrWorkerPackages is returned when the scopes and the packages of a key do not fit together.
	ErrWorkerPackages = errors.New(`a key with the scope "worker" has no other scope and needs a list of packages, which no other key has`)
)

// APIKey is the stored form of an API key. The plaintext is never stored, only its SHA-256 hash.
type APIKey struct {
	ID     string
	Name   string
	Hash   string
	Scopes []Scope
	// Packages are the ones a key with ScopeWorker works for. Other keys have none.
	Packages   []string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
}

// Active reports whether the key can authenticate at the given time.
func (k *APIKey) Active(now time.Time) bool {
	if k.RevokedAt != nil {
		return false
	}
	return k.ExpiresAt == nil || now.Before(*k.ExpiresAt)
}

// Allows reports whether the key grants the required scope.
func (k *APIKey) Allows(required Scope) bool {
	for _, s := range k.Scopes {
		if s == required || rank(s) > rank(required) {
			return true
		}
	}
	return false
}

// WorksFor reports whether the key may take the steps of a package.
func (k *APIKey) WorksFor(packageID string) bool {
	return k.Allows(ScopeWrite) || (k.Allows(ScopeWorker) && slices.Contains(k.Packages, packageID))
}

// CheckPackages rejects a worker key without packages, or that could do more than work for them.
func CheckPackages(scopes []Scope, packages []string) error {
	isWorker := slices.Contains(scopes, ScopeWorker)
	if isWorker != (len(packages) > 0) || (isWorker && len(scopes) > 1) {
		return ErrWorkerPackages
	}
	return nil
}

// rank orders the scopes: one implies those with a lower rank. ScopeRead and ScopeWorker do not imply
// each other.
func rank(s Scope) int {
	switch s {
	case ScopeRead, ScopeWorker:
		return 1
	case ScopeWrite:
		return 2
	case ScopeAdmin:
		return 3
	default:
		return 0
	}
}

// ParseScopes validates scope names, dropping duplicates. An empty list means read only.
func ParseScopes(names []string) ([]Scope, error) {
	if len(names) == 0 {
		return []Scope{ScopeRead}, nil
	}
	seen := make(map[Scope]bool, len(names))
	scopes := make([]Scope, 0, len(names))
	for _, name := range names {
		s := Scope(strings.ToLower(strings.TrimSpace(name)))
		if rank(s) == 0 {
			return nil, fmt.Errorf("%w: %q", ErrUnknownScope, name)
		}
		if !seen[s] {
			seen[s] = true
			scopes = append(scopes, s)
		}
	}
	return scopes, nil
}

// GenerateKey returns a new plaintext key of the form fuse_<id>_<secret> and its id.
func GenerateKey() (plaintext, id string, err error) {
	idRaw := make([]byte, idBytes)
	if _, err = rand.Read(idRaw); err != nil {
		return "", "", fmt.Errorf("generate key id: %w", err)
	}
	secretRaw := make([]byte, secretBytes)
	if _, err = rand.Read(secretRaw); err != nil {
		return "", "", fmt.Errorf("generate key secret: %w", err)
	}
	id = hex.EncodeToString(idRaw)
	plaintext = keyPrefix + id + "_" + base64.RawURLEncoding.EncodeToString(secretRaw)
	return plaintext, id, nil
}

// ParseKeyID returns the public id embedded in a plaintext key.
func ParseKeyID(plaintext string) (string, error) {
	rest, ok := strings.CutPrefix(plaintext, keyPrefix)
	if !ok {
		return "", ErrMalformedKey
	}
	id, secret, ok := strings.Cut(rest, "_")
	if !ok || len(id) != idBytes*2 || secret == "" {
		return "", ErrMalformedKey
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", ErrMalformedKey
	}
	return id, nil
}

// HashKey returns the hex SHA-256 of a plaintext key. Keys carry 256 bits of entropy, so a fast
// hash is enough; a slow password hash would only add latency to every request.
func HashKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}
