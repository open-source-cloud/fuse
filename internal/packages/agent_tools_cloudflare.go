package packages

import "strings"

// cloudflarePrefix starts the id of every Cloudflare package.
const cloudflarePrefix = "fuse/pkg/cloudflare/"

// isCloudflareFunction reports whether fullID is in a Cloudflare package. Every function there
// takes an API token as input, so none is an agent tool.
func isCloudflareFunction(fullID string) bool {
	return strings.HasPrefix(fullID, cloudflarePrefix)
}
