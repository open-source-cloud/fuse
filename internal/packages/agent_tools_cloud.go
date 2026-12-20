package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
)

// cloudPackageIDs are the cloud packages no agent may call on its own. Every function in them
// takes credentials as input (access keys, a service account, a connection string) and an
// endpoint or account URL, and with ambient credentials on, a model that picks the endpoint
// could send the engine's own identity token to any host. A workflow can still use them as
// nodes, with values the schema author chose.
var cloudPackageIDs = []string{aws.PackageID, gcp.PackageID, azure.PackageID}

func isCloudFunction(fullID string) bool {
	for _, id := range cloudPackageIDs {
		if strings.HasPrefix(fullID, id+"/") {
			return true
		}
	}
	return false
}
