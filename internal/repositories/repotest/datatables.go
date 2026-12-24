package repotest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// DataTables checks a DataTableRepository that starts empty.
func DataTables(t *testing.T, repo repositories.DataTableRepository) {
	t.Helper()
	products := &datamodel.DataTable{
		Name: "products", DataModel: "product@2", Driver: "mysql", Credential: "erp", Environment: "default",
		Table: "sales.products", Key: []string{"code", "validFrom", "address.city"},
	}

	require.NoError(t, repo.Save(products))
	require.NoError(t, repo.Save(&datamodel.DataTable{Name: "codes", DataModel: "code", Driver: "postgres", Secret: "ERP_DSN", Table: "codes", Key: []string{"id"}}))

	found, err := repo.Find("products")
	require.NoError(t, err)
	assert.Equal(t, products, found)
	assert.WithinDuration(t, time.Now(), found.CreatedAt, time.Minute)
	all, err := repo.List()
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, "ERP_DSN", all[0].Secret)
	assert.Equal(t, products, all[1])

	replaced := &datamodel.DataTable{Name: "products", DataModel: "product", Driver: "postgres", Credential: "crm", Table: "products", Key: []string{"validFrom", "code"}}
	require.NoError(t, repo.Save(replaced))
	found, err = repo.Find("products")
	require.NoError(t, err)
	assert.Equal(t, replaced, found)
	assert.Equal(t, products.CreatedAt, found.CreatedAt)

	require.NoError(t, repo.Delete("products"))
	_, err = repo.Find("products")
	require.ErrorIs(t, err, datamodel.ErrTableNotFound)
	require.ErrorIs(t, repo.Delete("products"), datamodel.ErrTableNotFound)
	_, err = repo.Find("codes")
	require.NoError(t, err)
}
