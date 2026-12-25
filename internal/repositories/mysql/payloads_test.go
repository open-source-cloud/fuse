package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestPayloadsInRows(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-payloads")
	repotest.PayloadsInRows(t, repotest.PayloadStores{
		Workflows: mysql.NewWorkflowRepository(db, store),
		Journal:   mysql.NewJournalRepository(db, store),
		Traces:    mysql.NewTraceRepository(db, store),
		Exec: func(t *testing.T, statement string) {
			t.Helper()
			_, err := db.ExecContext(t.Context(), statement)
			require.NoError(t, err)
		},
	}, "wf-payloads")
}
