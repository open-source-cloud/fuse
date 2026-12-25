package cli

import (
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
)

func TestLogLevel_TheFlagWinsOverTheEnvironment(t *testing.T) {
	before, params := zerolog.GlobalLevel(), config.Instance().Params
	t.Cleanup(func() {
		zerolog.SetGlobalLevel(before)
		config.Instance().Params = params
	})
	for _, tt := range []struct {
		name, env string
		args      []string
		want      zerolog.Level
	}{
		{"default", "", nil, zerolog.InfoLevel},
		{"environment", "warn", nil, zerolog.WarnLevel},
		{"flag", "warn", []string{"-l", "error"}, zerolog.ErrorLevel},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config.Instance().Params.LogLevel = tt.env
			root := newRoot()
			require.NoError(t, root.ParseFlags(tt.args))

			setupGlobalConfig(root)

			assert.Equal(t, tt.want, zerolog.GlobalLevel())
		})
	}
}
