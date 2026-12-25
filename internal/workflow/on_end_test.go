package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func onEndSchema(notify ...RunEndNotify) *GraphSchema {
	schema := onFailureSchema()
	schema.OnFailure = nil
	schema.OnEnd = &OnEndConfig{Notify: append([]RunEndNotify{}, notify...)}
	return schema
}

func TestGraphSchema_Validate_OnEnd(t *testing.T) {
	const url = "https://example.com/runs"
	tests := []struct {
		name    string
		notify  []RunEndNotify
		wantErr string
	}{
		{name: "empty list", notify: []RunEndNotify{}},
		{name: "text secret", notify: []RunEndNotify{{URL: url, Secret: "hunter2"}}},
		{name: "base64 secret", notify: []RunEndNotify{{URL: url, Secret: "whsec_aHVudGVyMg=="}}},
		{name: "references", notify: []RunEndNotify{{URL: "{{secret:hook}}", Secret: "{{credential:console.secret}}"}}},
		{name: "not http", notify: []RunEndNotify{{URL: "file:///etc/passwd", Secret: "hunter2"}}, wantErr: "http or https"},
		{name: "no secret", notify: []RunEndNotify{{URL: url}}, wantErr: "secret is required"},
		{name: "secret that is not base64", notify: []RunEndNotify{{URL: url, Secret: "whsec_hunter2!"}}, wantErr: "base64"},
		{name: "empty base64 secret", notify: []RunEndNotify{{URL: url, Secret: "whsec_"}}, wantErr: "empty"},
		{name: "signature header", notify: []RunEndNotify{{URL: url, Secret: "hunter2", Headers: map[string]string{"webhook-id": "1"}}}, wantErr: "set by the engine"},
		{name: "too many", notify: make([]RunEndNotify, maxRunEndNotify+1), wantErr: "at most"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := onEndSchema(tt.notify...).Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrInvalidRunEndNotify)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.NotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestGraphSchema_Clone_OnEndIsIndependent(t *testing.T) {
	original := onEndSchema(RunEndNotify{URL: "https://example.com", Secret: "s", Headers: map[string]string{"X-A": "1"}})

	clone := original.Clone()
	clone.OnEnd.Notify[0].Headers["X-A"] = "2"

	assert.Equal(t, "1", original.OnEnd.Notify[0].Headers["X-A"])
}
