package sql

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
)

// ErrInternalDatabase is returned when a dsn points at the engine's own database. Workflows must
// never read or write the engine's state (schemas, runs, credentials, API keys), whatever
// credential they hold.
var ErrInternalDatabase = errors.New("this connection points at the FUSE engine's own database, which workflows may not use")

// target is one database server a dsn reaches.
type target struct {
	host     string // lower case, no trailing dot
	port     string
	database string
	options  string // postgres runtime "options" (Neon reads the endpoint id from it)
}

// internalTargets is the engine's own database, set once at startup by BlockInternalDatabases.
var (
	internalMu      sync.RWMutex
	internalTargets []target
)

// BlockInternalDatabases makes every sql function refuse connection strings that reach the given
// databases (the engine's DB_POSTGRES_DSN, DB_MYSQL_DSN or DATABASE_URL). Empty or unparsable
// entries are ignored.
func BlockInternalDatabases(dsns ...string) {
	targets := make([]target, 0, len(dsns))
	for _, dsn := range dsns {
		if strings.TrimSpace(dsn) == "" {
			continue
		}
		for _, driver := range []string{"pgx", DriverMySQL} {
			targets = append(targets, parseTargets(driver, dsn)...)
		}
	}
	internalMu.Lock()
	internalTargets = targets
	internalMu.Unlock()
}

// checkNotInternal refuses a dsn that reaches one of the blocked databases. It compares parsed
// hosts, so spelling, parameter order or a different user do not get around it.
func checkNotInternal(driver, dsn string) error {
	internalMu.RLock()
	blocked := internalTargets
	internalMu.RUnlock()
	if len(blocked) == 0 {
		return nil
	}
	for _, t := range parseTargets(driver, dsn) {
		for _, b := range blocked {
			if sameServer(t, b) {
				return ErrInternalDatabase
			}
		}
	}
	return nil
}

func sameServer(t, b target) bool {
	// Neon routes by endpoint id, which can also be passed in options on a shared host.
	if id := neonEndpoint(b.host); id != "" && (strings.Contains(t.host, id) || strings.Contains(strings.ToLower(t.options), id)) {
		return true
	}
	if t.port != b.port {
		return false
	}
	if t.host == b.host {
		return true
	}
	if isLoopback(t.host) && isLoopback(b.host) {
		return true
	}
	// An IP literal for the engine's host.
	if net.ParseIP(t.host) != nil && !isLoopback(b.host) {
		addrs, err := net.LookupHost(b.host)
		if err == nil {
			for _, a := range addrs {
				if net.ParseIP(a).Equal(net.ParseIP(t.host)) {
					return true
				}
			}
		}
	}
	return false
}

func neonEndpoint(host string) string {
	label, _, _ := strings.Cut(host, ".")
	label = strings.TrimSuffix(label, "-pooler")
	if strings.HasPrefix(label, "ep-") && strings.Contains(host, "neon") {
		return label
	}
	return ""
}

func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func normHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.Trim(h, "[]")), ".")
}

// parseTargets lists the servers a dsn reaches for one driver, or nothing when it does not parse.
func parseTargets(driver, dsn string) []target {
	switch driver {
	case DriverMySQL:
		if strings.Contains(dsn, "://") {
			if u, err := url.Parse(dsn); err == nil && (u.Scheme == DriverMySQL || u.Scheme == "mariadb") {
				port := u.Port()
				if port == "" {
					port = "3306"
				}
				return []target{{host: normHost(u.Hostname()), port: port, database: strings.TrimPrefix(u.Path, "/")}}
			}
			return nil
		}
		cfg, err := mysql.ParseDSN(dsn)
		if err != nil {
			return nil
		}
		if cfg.Net == "unix" {
			return []target{{host: "localhost", port: "3306", database: cfg.DBName}}
		}
		host, port, err := net.SplitHostPort(cfg.Addr)
		if err != nil {
			host, port = cfg.Addr, "3306"
		}
		return []target{{host: normHost(host), port: port, database: cfg.DBName}}
	default:
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			return nil
		}
		opts := cfg.RuntimeParams["options"]
		out := []target{pgTarget(cfg.Host, cfg.Port, cfg.Database, opts)}
		for _, fb := range cfg.Fallbacks {
			out = append(out, pgTarget(fb.Host, fb.Port, cfg.Database, opts))
		}
		return out
	}
}

func pgTarget(host string, port uint16, database, options string) target {
	if strings.HasPrefix(host, "/") {
		host = "localhost" // unix socket
	}
	return target{host: normHost(host), port: itoa(port), database: database, options: options}
}

func itoa(p uint16) string {
	if p == 0 {
		return "5432"
	}
	return strconv.Itoa(int(p))
}
