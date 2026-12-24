package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare"
)

// isCloudflareFunction reports whether fullID is in a Cloudflare package. Every function there
// takes an API token (or a secret key) as input, so none is an agent tool.
func isCloudflareFunction(fullID string) bool {
	return strings.HasPrefix(fullID, cloudflare.Prefix)
}
