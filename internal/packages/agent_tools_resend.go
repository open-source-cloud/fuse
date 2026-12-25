package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/resend"
)

// isResendFunction reports whether fullID is in a Resend package. Every function there takes an API
// key as input, so none is an agent tool.
func isResendFunction(fullID string) bool {
	return strings.HasPrefix(fullID, resend.Prefix)
}
