package netguard

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheck(t *testing.T) {
	office := []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")}
	tests := []struct {
		name    string
		address string
		allowed []netip.Prefix
		ok      bool
	}{
		{"public", "93.184.216.34:443", nil, true},
		{"loopback", "127.0.0.1:80", nil, false},
		{"loopback as IPv6", "[::1]:80", nil, false},
		{"private", "10.20.1.1:443", nil, false},
		{"private and allowed", "10.20.1.1:443", office, true},
		{"private and allowed, mapped to IPv6", "[::ffff:10.20.1.1]:443", office, true},
		{"private outside the allowed network", "10.21.1.1:443", office, false},
		{"cloud metadata", "169.254.169.254:80", office, false},
		{"not an address", "localhost", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Check(tt.address, tt.allowed)
			if tt.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrAddressBlocked)
			}
		})
	}
}
