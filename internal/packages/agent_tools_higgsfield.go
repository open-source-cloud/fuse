package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/higgsfield"
)

// isHiggsfieldFunction reports whether fullID is in the Higgsfield package. Every function there takes
// the key as input and answers later, and a generation costs money, so none is an agent tool.
func isHiggsfieldFunction(fullID string) bool {
	return strings.HasPrefix(fullID, higgsfield.PackageID+"/")
}
