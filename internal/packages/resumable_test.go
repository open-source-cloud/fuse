package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/internal/packages/functions/elevenlabs"
	"github.com/open-source-cloud/fuse/internal/packages/functions/fiscal"
	"github.com/open-source-cloud/fuse/internal/packages/functions/higgsfield"
	"github.com/open-source-cloud/fuse/internal/packages/functions/logic"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Recovery runs a resumable step again, so a function that acts on the outside world must not be one.
// An agent can, because it goes on from its last saved turn (ADR-0070).
func TestMapToRegistryPackage_Resumable(t *testing.T) {
	aiPkg := ai.New(nil, nil, nil, ai.Options{})
	tests := []struct {
		pkg      *workflow.Package
		function string
		want     bool
	}{
		{aiPkg, ai.ChatFunctionID, true},
		{aiPkg, ai.DecideFunctionID, true},
		{aiPkg, ai.AgentFunctionID, true},
		{ocr.New(ocr.Options{}), ocr.TesseractFunctionID, true},
		{media.New(media.Options{}), media.RenderFunctionID, true},
		{higgsfield.New(higgsfield.Options{}), higgsfield.GenerateFunctionID, true},
		{logic.New(), logic.TimerFunctionID, true},
		{data.New(nil, nil), data.SortFunctionID, true},
		{data.NewStats(nil), data.DescribeFunctionID, true},
		{fiscal.New(nil, nil, nil), fiscal.ReadAnyXMLFunctionID, true},
		{elevenlabs.New(elevenlabs.Options{}), elevenlabs.SpeechFunctionID, true},
		{approval.New(approval.Options{}), "request", false},
	}
	for _, tt := range tests {
		id := tt.pkg.ID + "/" + tt.function
		t.Run(id, func(t *testing.T) {
			// Act
			fn, ok := MapToRegistryPackage(tt.pkg).Functions[id]

			// Assert
			require.True(t, ok)
			assert.Equal(t, tt.want, fn.Metadata.Resumable)
		})
	}
}
