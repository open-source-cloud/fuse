package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
	"github.com/stretchr/testify/assert"
)

func TestListTools_CloudReadsOnly(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(aws.New(nil))
	reg.Register(gcp.New(nil))
	reg.Register(azure.New(nil))

	ids := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	for _, id := range []string{
		aws.PackageID + "/" + aws.S3GetFunctionID, aws.PackageID + "/" + aws.S3ListFunctionID,
		gcp.PackageID + "/" + gcp.StorageGetFunctionID, azure.PackageID + "/" + azure.BlobListFunctionID,
	} {
		assert.Contains(t, ids, id)
	}
	for id := range cloudWriteFunctionIDs {
		assert.NotContains(t, ids, id)
	}
}
