package mysql_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

func TestSecretStore_EncryptsValuesAtRest(t *testing.T) {
	db := openTestDB(t)
	cipher, err := secrets.NewCipherFromBase64Key("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	require.NoError(t, err)
	store := mysql.NewSecretStore(db, cipher)
	ctx := context.Background()
	scope := secrets.Scope{Environment: "default"}

	require.NoError(t, store.Set(ctx, scope, "API_KEY", "first"))
	require.NoError(t, store.Set(ctx, scope, "API_KEY", "second"))
	value, err := store.Resolve(ctx, scope, "API_KEY")
	require.NoError(t, err)
	names, err := store.List(ctx, "default")
	require.NoError(t, err)
	var stored []byte
	require.NoError(t, db.QueryRow("SELECT encrypted_value FROM secrets WHERE name = 'API_KEY'").Scan(&stored))

	assert.Equal(t, "second", value.Reveal())
	assert.Equal(t, []string{"API_KEY"}, names)
	assert.NotContains(t, string(stored), "second")
	require.NoError(t, store.Delete(ctx, scope, "API_KEY"))
	_, err = store.Resolve(ctx, scope, "API_KEY")
	assert.ErrorIs(t, err, secrets.ErrSecretNotFound)
}
