package repositories_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestMemorySlotRepository(t *testing.T) {
	repotest.Slots(t, func(*testing.T) repotest.SlotStores {
		return repotest.SlotStores{
			Slots:        repositories.NewMemorySlotRepository(),
			SaveWorkflow: func(*testing.T, string) {},
		}
	})
}
