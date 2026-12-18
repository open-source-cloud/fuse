package auth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateKey_RoundTripsThroughParseKeyID(t *testing.T) {
	plaintext, id, err := auth.GenerateKey()
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(plaintext, "fuse_"+id+"_"))
	parsed, err := auth.ParseKeyID(plaintext)
	require.NoError(t, err)
	assert.Equal(t, id, parsed)
}

func TestGenerateKey_ProducesDistinctKeys(t *testing.T) {
	a, _, err := auth.GenerateKey()
	require.NoError(t, err)
	b, _, err := auth.GenerateKey()
	require.NoError(t, err)
	assert.NotEqual(t, a, b)
	assert.NotEqual(t, auth.HashKey(a), auth.HashKey(b))
}

func TestParseKeyID_RejectsMalformedKeys(t *testing.T) {
	for _, value := range []string{"", "token", "fuse_", "fuse_abc_def", "fuse_zzzzzzzzzzzz_secret", "fuse_0123456789ab_", "Bearer fuse_0123456789ab_x"} {
		_, err := auth.ParseKeyID(value)
		assert.ErrorIs(t, err, auth.ErrMalformedKey, value)
	}
}

func TestParseScopes(t *testing.T) {
	tests := []struct {
		name    string
		input   []string
		want    []auth.Scope
		wantErr bool
	}{
		{name: "empty defaults to read", input: nil, want: []auth.Scope{auth.ScopeRead}},
		{name: "normalises and dedupes", input: []string{" Write", "write", "read"}, want: []auth.Scope{auth.ScopeWrite, auth.ScopeRead}},
		{name: "unknown scope", input: []string{"root"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := auth.ParseScopes(tt.input)
			if tt.wantErr {
				assert.ErrorIs(t, err, auth.ErrUnknownScope)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAPIKeyAllows_HigherScopesImplyLowerOnes(t *testing.T) {
	tests := []struct {
		scope    auth.Scope
		required auth.Scope
		want     bool
	}{
		{auth.ScopeRead, auth.ScopeRead, true},
		{auth.ScopeRead, auth.ScopeWrite, false},
		{auth.ScopeWrite, auth.ScopeRead, true},
		{auth.ScopeWrite, auth.ScopeAdmin, false},
		{auth.ScopeAdmin, auth.ScopeWrite, true},
	}
	for _, tt := range tests {
		key := &auth.APIKey{Scopes: []auth.Scope{tt.scope}}
		assert.Equal(t, tt.want, key.Allows(tt.required), "%s allows %s", tt.scope, tt.required)
	}
}

func TestAPIKeyActive(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Minute), now.Add(time.Minute)

	assert.True(t, (&auth.APIKey{}).Active(now))
	assert.True(t, (&auth.APIKey{ExpiresAt: &future}).Active(now))
	assert.False(t, (&auth.APIKey{ExpiresAt: &past}).Active(now))
	assert.False(t, (&auth.APIKey{RevokedAt: &past}).Active(now))
}
