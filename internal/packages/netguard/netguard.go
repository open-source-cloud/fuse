// Package netguard keeps nodes that connect to an address written in a workflow away from the
// engine's internal network: only public addresses are dialed, plus the networks an operator allows.
package netguard

import (
	"errors"
	"fmt"
	"net/netip"
	"syscall"

	"github.com/open-source-cloud/fuse/pkg/browser"
)

// ErrAddressBlocked is returned when a host resolves to an address the engine may not reach
var ErrAddressBlocked = errors.New("address is not public")

// Control returns a net.Dialer Control function. It runs after name resolution, on the address the
// socket is about to use, so a name that resolves to an internal address is refused too.
func Control(allowed []netip.Prefix) func(network, address string, conn syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		return Check(address, allowed)
	}
}

// Check refuses an "ip:port" address that is neither public nor in one of the allowed networks.
func Check(address string, allowed []netip.Prefix) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrAddressBlocked, address)
	}
	addr := ap.Addr().Unmap().WithZone("")
	if browser.IsPublicAddr(addr) {
		return nil
	}
	for _, network := range allowed {
		if network.Contains(addr) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrAddressBlocked, addr)
}
