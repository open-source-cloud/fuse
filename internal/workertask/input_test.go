package workertask_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

func TestInput_SecretsAreStoredAsReferences(t *testing.T) {
	values := map[string]any{
		"number": 7,
		"token":  secrets.NewSecretValue("s3cret").WithRef(secrets.Ref{Name: "erp token"}),
		"db": map[string]any{
			"hosts": []any{"a", secrets.NewSecretValue("pg://u:s3cret@h").WithRef(secrets.Ref{Template: "pg://{{credential:db.user}}:{{secret:PW}}@h"})},
		},
	}
	stored, err := workertask.NewInput(values)
	require.NoError(t, err)
	raw, err := json.Marshal(stored)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "s3cret")

	var loaded workertask.Input
	require.NoError(t, json.Unmarshal(raw, &loaded))
	revealed, err := loaded.Reveal(func(name string) (string, error) {
		return map[string]string{"erp token": "new", "cred/db/user": "u", "PW": "new"}[name], nil
	})

	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"number": 7.0, "token": "new", "db": map[string]any{"hosts": []any{"a", "pg://u:new@h"}},
	}, revealed, "a secret that changed since is read again")
	assert.IsType(t, secrets.SecretValue{}, values["token"], "the caller keeps its input")
}

func TestInput_SecretErrors(t *testing.T) {
	_, err := workertask.NewInput(map[string]any{"token": secrets.NewSecretValue("s3cret")})
	require.ErrorIs(t, err, workertask.ErrSecretWithoutSource)
	assert.NotContains(t, err.Error(), "s3cret")

	gone := errors.New("gone")
	in, err := workertask.NewInput(map[string]any{"token": secrets.NewSecretValue("x").WithRef(secrets.Ref{Name: "T"})})
	require.NoError(t, err)
	_, err = in.Reveal(func(string) (string, error) { return "", gone })
	assert.ErrorIs(t, err, gone)
}

func TestInput_Has(t *testing.T) {
	in, err := workertask.NewInput(map[string]any{"files": []any{map[string]any{"key": "out/a.pdf"}}})
	require.NoError(t, err)

	assert.True(t, in.Has("out/a.pdf"))
	assert.False(t, in.Has("out/b.pdf"))
	assert.False(t, in.Has("key"), "names are not values")
}
