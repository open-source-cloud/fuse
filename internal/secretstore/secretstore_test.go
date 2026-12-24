package secretstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

const testSecret = "secret"

// countingStore answers with a value per environment and counts the lookups.
type countingStore struct {
	calls int
	err   error
}

func (s *countingStore) Resolve(_ context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	s.calls++
	return secrets.NewSecretValue(scope.Environment + ":" + name), s.err
}

func TestWithCache(t *testing.T) {
	next := &countingStore{}
	store := WithCache(next, 50*time.Millisecond)
	resolve := func(environment string) string {
		value, err := store.Resolve(t.Context(), secrets.Scope{Environment: environment}, "KEY")
		require.NoError(t, err)
		return value.Reveal()
	}

	assert.Equal(t, "staging:KEY", resolve("staging"))
	assert.Equal(t, "staging:KEY", resolve("staging"))
	assert.Equal(t, "production:KEY", resolve("production"), "environments do not share values")
	assert.Equal(t, 2, next.calls)

	time.Sleep(60 * time.Millisecond)
	resolve("staging")
	assert.Equal(t, 3, next.calls, "an old value is read again")
}

func TestWithCache_DoesNotKeepErrors(t *testing.T) {
	next := &countingStore{err: errors.New("sealed")}
	store := WithCache(next, time.Hour)

	_, err := store.Resolve(t.Context(), secrets.Scope{}, "KEY")
	require.Error(t, err)
	next.err = nil
	_, err = store.Resolve(t.Context(), secrets.Scope{}, "KEY")
	require.NoError(t, err)
}

func TestWithCache_Off(t *testing.T) {
	next := &countingStore{}
	assert.Same(t, next, WithCache(next, 0))
}
