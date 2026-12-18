package sql

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	// database/sql drivers for the supported engines
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	maxOpenConns    = 5
	maxIdleConns    = 2
	connMaxIdleTime = 5 * time.Minute
	connMaxLifetime = 30 * time.Minute
)

// Supported drivers
const (
	DriverPostgres = "postgres"
	DriverMySQL    = "mysql"
)

var (
	// ErrDSNRequired is returned when the dsn input is missing
	ErrDSNRequired = errors.New("dsn is required: map it from a credential")
	// ErrBadDriver is returned for an unsupported driver
	ErrBadDriver = errors.New("driver must be postgres or mysql")
)

// Pools keeps one small connection pool per connection string, so nodes that use the same
// credential share connections instead of opening one per call.
type Pools struct {
	mu  sync.Mutex
	dbs map[string]*sql.DB
}

// NewPools returns an empty set of pools.
func NewPools() *Pools {
	return &Pools{dbs: map[string]*sql.DB{}}
}

// Close closes every pool.
func (p *Pools) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	errs := make([]error, 0, len(p.dbs))
	for key, db := range p.dbs {
		errs = append(errs, db.Close())
		delete(p.dbs, key)
	}
	return errors.Join(errs...)
}

func driverName(driver string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case DriverPostgres, "postgresql", "pgx", "":
		return "pgx", nil
	case DriverMySQL, "mariadb":
		return "mysql", nil
	}
	return "", ErrBadDriver
}

// get returns the pool for the driver and dsn, opening it on first use. The map key is a hash, so
// the plaintext connection string is not kept as a key.
func (p *Pools) get(driver, dsn string) (*sql.DB, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, ErrDSNRequired
	}
	name, err := driverName(driver)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(name + "\x00" + dsn))
	key := hex.EncodeToString(sum[:])

	p.mu.Lock()
	defer p.mu.Unlock()
	if db, ok := p.dbs[key]; ok {
		return db, nil
	}
	db, err := sql.Open(name, dsn)
	if err != nil {
		// the driver error can echo the dsn, so keep it out of node output
		return nil, fmt.Errorf("open %s connection: invalid dsn", name)
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxIdleConns)
	db.SetConnMaxIdleTime(connMaxIdleTime)
	db.SetConnMaxLifetime(connMaxLifetime)
	p.dbs[key] = db
	return db, nil
}
