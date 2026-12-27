package email

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConnection_FillsInWhatIsLeftOut(t *testing.T) {
	tests := []struct {
		name         string
		port         int
		security     string
		wantPort     int
		wantSecurity string
	}{
		{"nothing", 0, "", 587, ""},
		{"only tls", 0, "tls", 465, "tls"},
		{"only port 465", 465, "", 465, "tls"},
		{"another port", 2525, "", 2525, ""},
		{"both", 465, "starttls", 465, "starttls"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			port, security := connection(tt.port, tt.security)
			assert.Equal(t, tt.wantPort, port)
			assert.Equal(t, tt.wantSecurity, security)
		})
	}
}
