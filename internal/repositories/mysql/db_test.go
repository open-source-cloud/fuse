package mysql

import (
	"errors"
	"fmt"
	"testing"
	"time"

	driver "github.com/go-sql-driver/mysql"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDSN(t *testing.T) {
	tests := []struct {
		name       string
		dsn        string
		wantUser   string
		wantPass   string
		wantAddr   string
		wantDBName string
		wantTLS    string
	}{
		{
			name:       "driver DSN is parsed as is",
			dsn:        "fuse:secret@tcp(localhost:3306)/fuse",
			wantUser:   "fuse",
			wantPass:   "secret",
			wantAddr:   "localhost:3306",
			wantDBName: "fuse",
		},
		{
			name:       "mysql URL is converted to a driver config",
			dsn:        "mysql://fuse:secret@db.example.com:3307/engine",
			wantUser:   "fuse",
			wantPass:   "secret",
			wantAddr:   "db.example.com:3307",
			wantDBName: "engine",
		},
		{
			name:       "mysql URL without port defaults to 3306",
			dsn:        "mysql://fuse:secret@db.example.com/engine",
			wantUser:   "fuse",
			wantPass:   "secret",
			wantAddr:   "db.example.com:3306",
			wantDBName: "engine",
		},
		{
			name:       "mysql URL with ssl-mode required enables TLS",
			dsn:        "mysql://fuse:p%40ss@db.example.com:3306/engine?ssl-mode=REQUIRED",
			wantUser:   "fuse",
			wantPass:   "p@ss",
			wantAddr:   "db.example.com:3306",
			wantDBName: "engine",
			wantTLS:    "true",
		},
		{
			name:       "mariadb URL is accepted",
			dsn:        "mariadb://fuse:secret@localhost/fuse?tls=false",
			wantUser:   "fuse",
			wantPass:   "secret",
			wantAddr:   "localhost:3306",
			wantDBName: "fuse",
			wantTLS:    "false",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := ParseDSN(tt.dsn)

			require.NoError(t, err)
			assert.Equal(t, tt.wantUser, cfg.User)
			assert.Equal(t, tt.wantPass, cfg.Passwd)
			assert.Equal(t, tt.wantAddr, cfg.Addr)
			assert.Equal(t, tt.wantDBName, cfg.DBName)
			assert.Equal(t, tt.wantTLS, cfg.TLSConfig)
		})
	}
}

func TestParseDSN_ForcesSettingsTheRepositoriesRelyOn(t *testing.T) {
	cfg, err := ParseDSN("fuse:secret@tcp(localhost:3306)/fuse?parseTime=false&loc=Local")

	require.NoError(t, err)
	assert.True(t, cfg.ParseTime)
	assert.Equal(t, time.UTC, cfg.Loc)
	assert.True(t, cfg.ClientFoundRows)
	assert.Equal(t, "'+00:00'", cfg.Params["time_zone"])
	assert.Equal(t, "'READ-COMMITTED'", cfg.Params["transaction_isolation"])
}

func TestParseDSN_RejectsEmptyDSN(t *testing.T) {
	_, err := ParseDSN("")

	assert.Error(t, err)
}

func TestInPlaceholders(t *testing.T) {
	assert.Equal(t, "?", inPlaceholders(1))
	assert.Equal(t, "?, ?, ?", inPlaceholders(3))
}

func TestPackageObjectKey(t *testing.T) {
	tests := []struct {
		id   string
		want string
	}{
		{"system", "packages/system/definition.json"},
		{"fuse/pkg/debug", "packages/debug/definition.json"},
		{"acme/foo", "packages/acme/foo/definition.json"},
		{"fuse/pkg", "packages/fuse/pkg/definition.json"},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			assert.Equal(t, tt.want, packageObjectKey(tt.id))
		})
	}
}

func TestIsRetryable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"deadlock", &driver.MySQLError{Number: 1213}, true},
		{"lock wait timeout", &driver.MySQLError{Number: 1205}, true},
		{"wrapped deadlock", fmt.Errorf("insert: %w", &driver.MySQLError{Number: 1213}), true},
		{"duplicate key", &driver.MySQLError{Number: 1062}, false},
		{"other error", errors.New("boom"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isRetryable(tt.err))
		})
	}
}
