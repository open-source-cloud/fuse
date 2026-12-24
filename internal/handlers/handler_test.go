package handlers

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandler_SendBadRequest_SaysWhatIsWrong(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "with an error", err: errors.New("unexpected EOF"), want: `"message":"failed to read request: unexpected EOF"`},
		{name: "with fields only", want: `"message":"workflow must be in error state"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &Handler{}
			h.Process = awakeablesProcess{}
			w := httptest.NewRecorder()

			require.NoError(t, h.SendBadRequest(w, tt.err, []string{"workflow must be in error state"}))

			assert.Contains(t, w.Body.String(), tt.want)
		})
	}
}
