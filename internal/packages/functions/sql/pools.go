package sql

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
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

// poolIdleTTL closes a pool that no node has used for this long.
const poolIdleTTL = 15 * time.Minute

// Pools keeps one small connection pool per connection string, so nodes that use the same
// credential share connections instead of opening one per call. Pools unused for poolIdleTTL
// are closed on the next use of any pool.
type Pools struct {
	mu  sync.Mutex
	dbs map[string]*pool
	now func() time.Time
}

type pool struct {
	db       *sql.DB
	lastUsed time.Time
}

// NewPools returns an empty set of pools.
func NewPools() *Pools {
	return &Pools{dbs: map[string]*pool{}, now: time.Now}
}

// defaultPools backs New, so every sql node in the engine shares one set of pools that
// CloseDefaultPools closes on shutdown.
var defaultPools = NewPools()

// CloseDefaultPools closes the pools used by New. The engine calls it on shutdown.
func CloseDefaultPools() error {
	return defaultPools.Close()
}

// Close closes every pool.
func (p *Pools) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	errs := make([]error, 0, len(p.dbs))
	for key, entry := range p.dbs {
		errs = append(errs, entry.db.Close())
		delete(p.dbs, key)
	}
	return errors.Join(errs...)
}

// Len returns the number of open pools.
func (p *Pools) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.dbs)
}

// evictIdle closes pools unused for poolIdleTTL. The caller holds the lock.
func (p *Pools) evictIdle(now time.Time) {
	for key, entry := range p.dbs {
		if now.Sub(entry.lastUsed) > poolIdleTTL {
			_ = entry.db.Close()
			delete(p.dbs, key)
		}
	}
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
	if err := checkNotInternal(name, dsn); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(name + "\x00" + dsn))
	key := hex.EncodeToString(sum[:])

	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.evictIdle(now)
	if entry, ok := p.dbs[key]; ok {
		entry.lastUsed = now
		return entry.db, nil
	}
	db, err := openHardened(name, dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxIdleConns)
	db.SetConnMaxIdleTime(connMaxIdleTime)
	db.SetConnMaxLifetime(connMaxLifetime)
	p.dbs[key] = &pool{db: db, lastUsed: now}
	return db, nil
}

// openHardened opens a pool with the options that could break sql/query's read-only promise
// forced off, whatever the dsn says. On MySQL: no multi statements, no local files and no values
// written into the text of a query. On Postgres: the extended protocol, with one statement per
// call. While the engine's database is blocked, every connection dials through guardedDialer, so
// DNS is checked again on each new connection.
func openHardened(name, dsn string) (*sql.DB, error) {
	switch name {
	case "mysql":
		cfg, err := mysql.ParseDSN(dsn)
		if err != nil {
			// the driver error can echo the dsn, so keep it out of node output
			return nil, errors.New("open mysql connection: invalid dsn")
		}
		cfg.MultiStatements = false
		cfg.AllowAllFiles = false
		cfg.InterpolateParams = false
		shared := sharesServer(name, dsn)
		if guarding() && !shared {
			cfg.DialFunc = guardedDialer(cfg.Timeout)
		}
		connector, err := mysql.NewConnector(cfg)
		if err != nil {
			return nil, errors.New("open mysql connection: invalid dsn")
		}
		if shared {
			return sql.OpenDB(isolatedConnector{connector}), nil
		}
		return sql.OpenDB(connector), nil
	default:
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			return nil, errors.New("open postgres connection: invalid dsn")
		}
		cfg.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
		if guarding() {
			cfg.LookupFunc = guardedLookup
			cfg.DialFunc = guardedDialer(cfg.ConnectTimeout)
		}
		return stdlib.OpenDB(*cfg), nil
	}
}
