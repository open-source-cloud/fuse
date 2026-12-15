package browser

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
)

// ErrURLNotAllowed is returned for URLs a run may not open.
var ErrURLNotAllowed = errors.New("url not allowed")

// PublicURLCheck allows http and https URLs. With blockPrivate, it also rejects hosts that
// resolve to loopback, private, link-local or unspecified addresses, so a workflow cannot use
// the worker to reach services on its own network. Redirects are not re-checked.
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
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
		if err != nil {
			return fmt.Errorf("%w: resolve %s: %w", ErrURLNotAllowed, u.Hostname(), err)
		}
		for _, a := range addrs {
			ip := a.IP
			if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
				return fmt.Errorf("%w: %s resolves to a private address", ErrURLNotAllowed, u.Hostname())
			}
		}
		return nil
	}
}
