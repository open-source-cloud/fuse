// Package secretstore reads secrets from external managers (ADR-0031). The stores are read-only:
// values are written with the manager's own tools.
package secretstore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// requestTimeout bounds one lookup, so a manager that does not answer fails the node instead of
// holding the workflow.
const requestTimeout = 15 * time.Second

// ErrInvalidName is returned for a name that could point outside of its environment.
var ErrInvalidName = errors.New("invalid secret name: use letters, digits, _ . @ + = - and / between parts")

// location says where a Fuse secret lives in an external manager. A plain secret NAME is one entry
// in the environment's folder. The fields of a credential are entries of the folder cred/<id>.
type location struct {
	folder string // "" or "cred/<id>"
	key    string
}

// partPattern is what an environment and each part of a name may be. A path of an external store is
// built from them, so "..", an empty part or a "?" could lead to the secrets of another environment.
var partPattern = regexp.MustCompile(`^[A-Za-z0-9_.@+=-]+$`)

func isPart(s string) bool { return partPattern.MatchString(s) && s != "." && s != ".." }

// locate reads a secret name. Every store calls it before it asks its service: a workflow can map
// any name, and the service may let Fuse read more than the environment of that workflow.
func locate(scope secrets.Scope, name string) (location, error) {
	if !isPart(scope.Environment) {
		return location{}, fmt.Errorf("%w: environment %q", ErrInvalidName, scope.Environment)
	}
	for part := range strings.SplitSeq(name, "/") {
		if !isPart(part) {
			return location{}, fmt.Errorf("%w: %q", ErrInvalidName, name)
		}
	}
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return location{folder: name[:i], key: name[i+1:]}, nil
	}
	return location{key: name}, nil
}

// cached keeps resolved values for a while, so a workflow does not ask the manager again for every
// node. A rotated secret is used once the entry expires.
type cached struct {
	next secrets.SecretStore
	ttl  time.Duration

	mu      sync.Mutex
	entries map[cacheKey]cacheEntry
}

type cacheKey struct{ environment, name string }

type cacheEntry struct {
	value     secrets.SecretValue
	expiresAt time.Time
}

// WithCache returns store with its found values kept in memory for ttl. A ttl of 0 or less returns
// store itself.
func WithCache(store secrets.SecretStore, ttl time.Duration) secrets.SecretStore {
	if ttl <= 0 {
		return store
	}
	return &cached{next: store, ttl: ttl, entries: map[cacheKey]cacheEntry{}}
}

// Resolve returns the kept value, or asks the store.
func (c *cached) Resolve(ctx context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	key := cacheKey{scope.Environment, name}
	now := time.Now()
	c.mu.Lock()
	entry, ok := c.entries[key]
	c.mu.Unlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.value, nil
	}
	value, err := c.next.Resolve(ctx, scope, name)
	if err != nil {
		return secrets.SecretValue{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, k)
		}
	}
	c.entries[key] = cacheEntry{value: value, expiresAt: now.Add(c.ttl)}
	return value, nil
}
