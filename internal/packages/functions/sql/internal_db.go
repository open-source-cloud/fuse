package sql

import (
	"context"
	"crypto/sha256"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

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
// internalAddrs holds its private addresses and internalLoopbackPorts the ports it listens on when
// it is on loopback, both checked again when a connection dials. internalCreds holds a hash of
// each user and password the engine logs in with.
var (
	internalMu            sync.RWMutex
	internalTargets       []target
	internalAddrs         map[netip.AddrPort]struct{}
	internalLoopbackPorts map[uint16]struct{}
	internalCreds         map[[32]byte]struct{}
)

// schemeMariaDB is the URL scheme MariaDB connection strings use.
const schemeMariaDB = "mariadb"

// lookupHost resolves host names for the guard; tests replace it.
var lookupHost = net.DefaultResolver.LookupHost

const internalLookupTimeout = 5 * time.Second

// BlockInternalDatabases makes every sql function refuse connection strings that reach the given
// databases (the engine's DB_POSTGRES_DSN, DB_MYSQL_DSN or DATABASE_URL). Empty or unparsable
// entries are ignored.
func BlockInternalDatabases(dsns ...string) {
	targets := make([]target, 0, len(dsns))
	creds := map[[32]byte]struct{}{}
	for _, dsn := range dsns {
		if strings.TrimSpace(dsn) == "" {
			continue
		}
		for _, driver := range []string{"pgx", DriverMySQL} {
			targets = append(targets, parseTargets(driver, dsn)...)
			if user, password := dsnCredentials(driver, dsn); password != "" {
				creds[credKey(user, password)] = struct{}{}
			}
		}
	}
	addrs, loopbackPorts := resolveInternal(targets)
	internalMu.Lock()
	internalTargets = targets
	internalAddrs = addrs
	internalLoopbackPorts = loopbackPorts
	internalCreds = creds
	internalMu.Unlock()
}

// resolveInternal learns the addresses of the internal hosts once, at startup. Only private and
// loopback addresses are kept: managed databases (Neon and others) put many customers behind the
// same public proxy addresses, so those are matched by host name only.
func resolveInternal(targets []target) (map[netip.AddrPort]struct{}, map[uint16]struct{}) {
	addrs := map[netip.AddrPort]struct{}{}
	loopbackPorts := map[uint16]struct{}{}
	for _, t := range targets {
		port, err := strconv.ParseUint(t.port, 10, 16)
		if err != nil {
			continue
		}
		if isLoopback(t.host) {
			loopbackPorts[uint16(port)] = struct{}{}
			continue
		}
		ips := []string{t.host}
		if net.ParseIP(t.host) == nil {
			ctx, cancel := context.WithTimeout(context.Background(), internalLookupTimeout)
			ips, _ = lookupHost(ctx, t.host)
			cancel()
		}
		for _, s := range ips {
			ip, err := netip.ParseAddr(s)
			if err != nil {
				continue
			}
			ip = ip.Unmap()
			switch {
			case ip.IsLoopback() || ip.IsUnspecified():
				loopbackPorts[uint16(port)] = struct{}{}
			case ip.IsPrivate() || ip.IsLinkLocalUnicast():
				addrs[netip.AddrPortFrom(ip, uint16(port))] = struct{}{}
			}
		}
	}
	return addrs, loopbackPorts
}

// blockedAddr reports whether a resolved address is the internal database.
func blockedAddr(ip netip.Addr, port uint16) bool {
	internalMu.RLock()
	defer internalMu.RUnlock()
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() {
		_, ok := internalLoopbackPorts[port]
		return ok
	}
	_, ok := internalAddrs[netip.AddrPortFrom(ip, port)]
	return ok
}

// guarding reports whether an internal database is blocked.
func guarding() bool {
	internalMu.RLock()
	defer internalMu.RUnlock()
	return len(internalTargets) > 0
}

// guardedDialer returns a dial function that resolves addr itself, refuses it when any of its
// addresses is the internal database, and dials an address it checked. A host name that
// resolves to the engine's database, now or after a DNS change, is refused.
func guardedDialer(timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			return nil, err
		}
		ips := []string{host}
		if net.ParseIP(host) == nil {
			if ips, err = lookupHost(ctx, host); err != nil {
				return nil, err
			}
		}
		checked := make([]netip.Addr, 0, len(ips))
		for _, s := range ips {
			ip, perr := netip.ParseAddr(s)
			if perr != nil {
				continue
			}
			if blockedAddr(ip, uint16(port)) {
				return nil, ErrInternalDatabase
			}
			checked = append(checked, ip)
		}
		if len(checked) == 0 {
			return nil, errors.New("no address to connect to")
		}
		d := net.Dialer{Timeout: timeout}
		var lastErr error
		for _, ip := range checked {
			conn, derr := d.DialContext(ctx, network, netip.AddrPortFrom(ip, uint16(port)).String())
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
}

// guardedLookup resolves through lookupHost, so pgx and the guarded dialer see the same answers.
func guardedLookup(ctx context.Context, host string) ([]string, error) {
	return lookupHost(ctx, host)
}

// dsnCredentials returns the user and password of a dsn, or nothing when it does not parse.
func dsnCredentials(driver, dsn string) (string, string) {
	if driver == DriverMySQL {
		if strings.Contains(dsn, "://") {
			if u, err := url.Parse(dsn); err == nil && (u.Scheme == DriverMySQL || u.Scheme == schemeMariaDB) {
				password, _ := u.User.Password()
				return u.User.Username(), password
			}
			return "", ""
		}
		if cfg, err := mysql.ParseDSN(dsn); err == nil {
			return cfg.User, cfg.Passwd
		}
		return "", ""
	}
	if cfg, err := pgx.ParseConfig(dsn); err == nil {
		return cfg.User, cfg.Password
	}
	return "", ""
}

func credKey(user, password string) [32]byte {
	return sha256.Sum256([]byte(user + "\x00" + password))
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
	if user, password := dsnCredentials(driver, dsn); password != "" {
		internalMu.RLock()
		_, reused := internalCreds[credKey(user, password)]
		internalMu.RUnlock()
		if reused {
			return ErrInternalDatabase
		}
	}
	if onInternalServer(parseTargets(driver, dsn), blocked) && !sharesServer(driver, dsn) {
		return ErrInternalDatabase
	}
	return nil
}

func onInternalServer(targets, blocked []target) bool {
	for _, t := range targets {
		for _, b := range blocked {
			if sameServer(t, b) {
				return true
			}
		}
	}
	return false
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
	// 0.0.0.0 and :: connect to the local host on Linux
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func normHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.Trim(h, "[]")), ".")
}

// parseTargets lists the servers a dsn reaches for one driver, or nothing when it does not parse.
func parseTargets(driver, dsn string) []target {
	switch driver {
	case DriverMySQL:
		if strings.Contains(dsn, "://") {
			if u, err := url.Parse(dsn); err == nil && (u.Scheme == DriverMySQL || u.Scheme == schemeMariaDB) {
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
