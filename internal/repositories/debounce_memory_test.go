package repositories_test

import (
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestMemoryDebounceRepository(t *testing.T) {
	repotest.Debounces(t, func(*testing.T) repotest.DebounceStores {
		var ahead time.Duration
		return repotest.DebounceStores{
			Debounces:    repositories.NewMemoryDebounceRepositoryAt(func() time.Time { return time.Now().Add(ahead) }),
			SaveWorkflow: func(*testing.T, string) {},
			AgeWindows:   func(_ *testing.T, by time.Duration) { ahead += by },
		}
	})
}
