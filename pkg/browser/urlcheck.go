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

// sharedAddressSpace is 100.64.0.0/10 (RFC 6598), used by carrier-grade NAT and some cloud
// internal networks; net.IP.IsPrivate does not cover it.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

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
// Redirect hops are not seen by request routing. Other schemes (data, blob, about) do not touch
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
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		addr := netip.AddrFrom4([4]byte(v4))
		return !sharedAddressSpace.Contains(addr) && v4[0] != 0
	}
	return true
}
