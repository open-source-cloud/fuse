package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
)

// builtinNamespaces are the package ID namespaces of the code-backed packages compiled into the
// engine. Only the engine registers packages there; the API rejects them so a registration
// cannot redirect a built-in function to a worker.
var builtinNamespaces = []string{"fuse", system.PackageID}

// IsReservedID reports whether id is in a namespace reserved for built-in packages.
func IsReservedID(id string) bool {
	for _, ns := range builtinNamespaces {
		if id == ns || strings.HasPrefix(id, ns+"/") {
			return true
		}
	}
	return false
}
