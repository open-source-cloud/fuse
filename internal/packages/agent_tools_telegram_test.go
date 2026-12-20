package packages

import (
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/telegram"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListTools_NoTelegramFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(telegram.New(nil))
	require.NotEmpty(t, reg.packages)

	for id := range toolIDSet(NewAgentToolRegistry(reg).ListTools()) {
		assert.False(t, strings.HasPrefix(id, telegram.PackageID+"/"), "telegram function %s must not be an agent tool", id)
	}
}
