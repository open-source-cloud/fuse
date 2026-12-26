package workflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWaitKey(t *testing.T) {
	tests := []struct {
		name      string
		value     any
		want      string
		wantError string
	}{
		{name: "text", value: " order:7 ", want: "order:7"},
		{name: "a phone number read from JSON", value: 5541999999999.0, want: "5541999999999"},
		{name: "int", value: 7, want: "7"},
		{name: "json.Number", value: json.Number("12"), want: "12"},
		{name: "the longest", value: strings.Repeat("é", 255), want: strings.Repeat("é", 255)},
		{name: "too long", value: strings.Repeat("a", 256), wantError: "longer than 255"},
		{name: "empty", value: "  ", wantError: "empty"},
		{name: "a value that is not there", value: nil, wantError: "empty"},
		{name: "object", value: map[string]any{}, wantError: "text or a number"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, err := WaitKey(tt.value)

			if tt.wantError != "" {
				require.ErrorContains(t, err, tt.wantError)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, key)
		})
	}
}

func TestCheckWaitFilter(t *testing.T) {
	for _, filter := range []string{"", "data.order == 7", `data.status in ["paid", "late"]`, "data.paid"} {
		assert.NoError(t, CheckWaitFilter(filter), filter)
	}
	for _, filter := range []string{"data.order ==", "order == 7", "1 + 1"} {
		assert.Error(t, CheckWaitFilter(filter), filter)
	}
}

func TestAwakeable_Accepts(t *testing.T) {
	tests := []struct {
		name, filter string
		data         map[string]any
		want         bool
	}{
		{name: "no filter", want: true},
		{name: "true", filter: "data.order == 7", data: map[string]any{"order": 7.0}, want: true},
		{name: "false", filter: "data.order == 7", data: map[string]any{"order": 999.0}},
		{name: "the field is not there", filter: "data.order.id == 7", data: map[string]any{}},
		{name: "no data", filter: "data.order == 7"},
		{name: "not true or false", filter: "data.order", data: map[string]any{"order": "yes"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (&Awakeable{Filter: tt.filter}).Accepts(tt.data)

			if tt.want {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrNotTheAnswer)
		})
	}
}
