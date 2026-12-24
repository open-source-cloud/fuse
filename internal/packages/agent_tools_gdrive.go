package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/gdrive"
)

// isGoogleDriveFunction reports whether fullID is in the Google Drive package. Every function
// there takes a service account key or an OAuth token as input, so none is an agent tool.
func isGoogleDriveFunction(fullID string) bool {
	return strings.HasPrefix(fullID, gdrive.PackageID+"/")
}
