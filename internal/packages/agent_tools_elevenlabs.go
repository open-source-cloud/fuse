package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/elevenlabs"
)

// isElevenLabsFunction reports whether fullID is in the ElevenLabs package. Every function there takes
// an API key as input and answers later, so none is an agent tool.
func isElevenLabsFunction(fullID string) bool {
	return strings.HasPrefix(fullID, elevenlabs.PackageID+"/")
}
