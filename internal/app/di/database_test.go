package di

import (
	"bytes"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogPgxPoolCreated_LeavesCredentialsOut(t *testing.T) {
	// Arrange
	poolCfg, err := pgxpool.ParseConfig("postgres://fuse_user:example-password@db.example.com:5433/fuse?sslmode=require")
	require.NoError(t, err)
	var out bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&out)
	t.Cleanup(func() { log.Logger = previous })

	// Act
	logPgxPoolCreated(poolCfg)

	// Assert
	assert.JSONEq(t, `{"level":"info","host":"db.example.com","port":5433,"database":"fuse","message":"PostgreSQL pool created"}`, out.String())
	assert.NotContains(t, out.String(), "example-password")
}
