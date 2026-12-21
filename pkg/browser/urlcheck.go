package browser

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
)

// ErrURLNotAllowed is returned for URLs a run may not open.
var ErrURLNotAllowed = errors.New("url not allowed")

// nonPublicPrefixes are ranges the worker must never reach, beyond what the net.IP helpers
// cover: shared address space (RFC 6598, carrier-grade NAT and some cloud networks), IETF
// protocol assignments, benchmarking, reserved and multicast ranges, and NAT64 prefixes, which
// can carry an internal IPv4 address inside an IPv6 one.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("ff00::/8"),
}

// PublicURLCheck allows http and https URLs. With blockPrivate, it also rejects hosts that
// resolve to loopback, private, link-local, shared or unspecified addresses, so a workflow cannot
// use the worker to reach services on its own network. It guards goto steps; PublicRequestCheck
// guards every request the page makes after that.
func PublicURLCheck(blockPrivate bool) URLCheck {
	return func(ctx context.Context, raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrURLNotAllowed, err)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("%w: scheme %q (only http and https)", ErrURLNotAllowed, u.Scheme)
		}
		if u.Hostname() == "" {
			return fmt.Errorf("%w: no host", ErrURLNotAllowed)
		}
		if !blockPrivate {
			return nil
		}
		return checkPublicHost(ctx, u.Hostname())
	}
}

// PublicRequestCheck rejects network requests (http, https, ws, wss) to hosts that resolve to
// non-public addresses. The engine runs it on every request of a page, so subresources,
// scripted fetches, click navigation and websockets cannot reach the worker's network either.
// Redirect hops and DNS answers that change after the check are not covered here: the worker
// also sends all browser traffic through an egress proxy (internal/browser/egress) that checks
// the address it actually dials. Other schemes (data, blob, about) do not touch
// the network and pass.
func PublicRequestCheck() URLCheck {
	return func(ctx context.Context, raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrURLNotAllowed, err)
		}
		switch u.Scheme {
		case "http", "https", "ws", "wss":
			return checkPublicHost(ctx, u.Hostname())
		default:
			return nil
		}
	}
}

func checkPublicHost(ctx context.Context, host string) error {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("%w: resolve %s: %w", ErrURLNotAllowed, host, err)
	}
	for _, a := range addrs {
		if !isPublicIP(a.IP) {
			return fmt.Errorf("%w: %s resolves to a non-public address", ErrURLNotAllowed, host)
		}
	}
	return nil
}

func isPublicIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return ok && IsPublicAddr(addr)
}

// IsPublicAddr reports whether addr is a public unicast address: not loopback, private,
// link-local, unspecified, shared, reserved, multicast or NAT64. IPv4-mapped IPv6 addresses are
// checked as IPv4.
func IsPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsUnspecified() ||
		addr.IsMulticast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}
