package services_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestAcceptedWorkflows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
		require.NoError(t, err)
		accepted := services.NewAcceptedWorkflows()
		keep := func() *workflow.Workflow {
			wf := workflow.New(pkgwf.NewID(), graph, "default")
			accepted.Keep(wf, time.Now())
			return wf
		}

		wf := keep()
		assert.Same(t, wf, accepted.Take(wf.ID(), time.Second))
		assert.Nil(t, accepted.Take(wf.ID(), time.Second), "a workflow starts once")

		old := keep()
		time.Sleep(2 * time.Second)
		assert.Nil(t, accepted.Take(old.ID(), time.Second), "another node may own it by now")

		forgotten := keep()
		time.Sleep(2 * time.Minute)
		keep()
		assert.Nil(t, accepted.Take(forgotten.ID(), time.Hour), "a start that never comes keeps no memory")
	})
}
