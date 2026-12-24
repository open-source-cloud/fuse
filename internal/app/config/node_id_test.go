package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNodeIDFromHostname(t *testing.T) {
	tests := []struct{ name, hostname, want string }{
		{name: "a hostname of its own", hostname: "fuse-7d9f", want: "fuse-7d9f"},
		{name: "every replica is localhost", hostname: "localhost", want: "node-abc"},
		{name: "no hostname", hostname: "", want: "node-abc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, nodeIDFromHostname(tt.hostname, "abc"))
		})
	}
}
