package packages

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsReservedID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		id   string
		want bool
	}{
		{id: "fuse/pkg/logic", want: true},
		{id: "fuse", want: true},
		{id: "system", want: true},
		{id: "system/extra", want: true},
		{id: "acme/greeter", want: false},
		{id: "fusebox/pkg", want: false},
		{id: "systems", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, IsReservedID(tt.id))
		})
	}
}
