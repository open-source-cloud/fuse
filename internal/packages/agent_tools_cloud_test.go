package packages

import (
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListTools_NoCloudFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(aws.New(nil, cloud.Options{}))
	reg.Register(gcp.New(nil, cloud.Options{}))
	reg.Register(azure.New(nil, cloud.Options{}))
	require.NotEmpty(t, reg.packages)

	ids := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	for id := range ids {
		for _, pkg := range cloudPackageIDs {
			assert.False(t, strings.HasPrefix(id, pkg+"/"), "cloud function %s must not be an agent tool", id)
		}
	}
	for _, id := range []string{
		aws.PackageID + "/" + aws.S3GetFunctionID, aws.PackageID + "/" + aws.S3ListFunctionID,
		gcp.PackageID + "/" + gcp.StorageGetFunctionID, gcp.PackageID + "/" + gcp.StorageListFunctionID,
		azure.PackageID + "/" + azure.BlobGetFunctionID, azure.PackageID + "/" + azure.BlobListFunctionID,
	} {
		assert.NotContains(t, ids, id)
	}
}
