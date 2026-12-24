package services

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newDataModelService(t *testing.T, values map[string]string) DataModelService {
	t.Helper()
	repo, store := repositories.NewMemoryDataModelRepository(), secrets.NewMemorySecretStore()
	for name, value := range values {
		require.NoError(t, store.Set(t.Context(), secrets.Scope{Environment: "default"}, name, value))
	}
	return NewDataModelService(repo, datamodel.NewRegistry(repo), store)
}

func TestDataModelService_SaveMakesAVersionOnlyWhenTheSchemaChanges(t *testing.T) {
	svc := newDataModelService(t, nil)

	first, created, err := svc.Save("customer", json.RawMessage(`{"type":"object","title":"A"}`))
	require.NoError(t, err)
	assert.True(t, created)
	same, createdAgain, err := svc.Save("customer", json.RawMessage(`{"title": "A", "type": "object"}`))
	require.NoError(t, err)
	changed, createdChanged, err := svc.Save("customer", json.RawMessage(`{"type":"object","title":"B"}`))
	require.NoError(t, err)

	assert.False(t, createdAgain)
	assert.Equal(t, first, same)
	assert.True(t, createdChanged)
	assert.Equal(t, 2, changed.Version)
	pinned, err := svc.Get("customer@1")
	require.NoError(t, err)
	assert.Equal(t, "A", pinned.Title)
}

func TestDataModelService_SaveRefusesAReferenceToNothing(t *testing.T) {
	svc := newDataModelService(t, nil)

	_, _, err := svc.Save("customer", json.RawMessage(`{"properties":{"home":{"$ref":"fuse://data-models/address"}}}`))

	require.ErrorIs(t, err, datamodel.ErrInvalidSchema)
	_, err = svc.Get("customer")
	assert.ErrorIs(t, err, datamodel.ErrNotFound)
}

// The connection strings below point at nothing: the driver the error comes from tells which one
// was used. "bad" cannot be parsed, so no connection is tried.
func TestDataModelService_FromSQL_FindsTheConnection(t *testing.T) {
	svc := newDataModelService(t, map[string]string{
		"cred/erp/dsn":      "bad",
		"cred/erp.prod/dsn": "bad",
		"cred/erp/url":      "bad",
		"ERP_DSN":           "bad",
	})
	tests := []struct {
		name string
		req  DataModelFromSQL
		want error
	}{
		{"the dsn field of a credential", DataModelFromSQL{Credential: "erp"}, ErrDescribeSQL},
		{"a credential whose id has a dot", DataModelFromSQL{Credential: "erp.prod"}, ErrDescribeSQL},
		{"another field", DataModelFromSQL{Credential: "erp.url"}, ErrDescribeSQL},
		{"a secret", DataModelFromSQL{Secret: "ERP_DSN"}, ErrDescribeSQL},
		{"none", DataModelFromSQL{}, ErrDataModelConnection},
		{"both", DataModelFromSQL{Credential: "erp", Secret: "ERP_DSN"}, ErrDataModelConnection},
		{"an unknown credential", DataModelFromSQL{Credential: "crm"}, ErrDataModelConnection},
		{"an unknown field", DataModelFromSQL{Credential: "erp.nope"}, ErrDataModelConnection},
		{"an unknown secret", DataModelFromSQL{Secret: "NOPE"}, ErrDataModelConnection},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.req.Environment, tt.req.Driver, tt.req.Table = "default", "mysql", "orders"

			_, _, err := svc.FromSQL(context.Background(), "order", tt.req)

			require.ErrorIs(t, err, tt.want)
		})
	}
}
