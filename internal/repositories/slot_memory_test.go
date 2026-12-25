package repositories_test

import (
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestMemorySlotRepository(t *testing.T) {
	repotest.Slots(t, func(*testing.T) repotest.SlotStores {
		var ahead time.Duration
		return repotest.SlotStores{
			Slots:        repositories.NewMemorySlotRepositoryAt(func() time.Time { return time.Now().Add(ahead) }),
			SaveWorkflow: func(*testing.T, string) {},
			AgeQueue:     func(_ *testing.T, by time.Duration) { ahead += by },
		}
	})
}
