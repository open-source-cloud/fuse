package packages

import (
	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/gcp"
)

// cloudWriteFunctionIDs are cloud functions an agent must not call on its own: they write
// objects, send messages, or hand out signed URLs that grant access to third parties. A
// workflow can still use them as nodes. Reads (get, list) stay available as tools.
var cloudWriteFunctionIDs = map[string]struct{}{
	aws.PackageID + "/" + aws.S3PutFunctionID:              {},
	aws.PackageID + "/" + aws.S3PresignFunctionID:          {},
	aws.PackageID + "/" + aws.SQSSendFunctionID:            {},
	aws.PackageID + "/" + aws.SNSPublishFunctionID:         {},
	gcp.PackageID + "/" + gcp.StoragePutFunctionID:         {},
	gcp.PackageID + "/" + gcp.StorageSignedURLFunctionID:   {},
	gcp.PackageID + "/" + gcp.PubSubPublishFunctionID:      {},
	azure.PackageID + "/" + azure.BlobPutFunctionID:        {},
	azure.PackageID + "/" + azure.BlobSASURLFunctionID:     {},
	azure.PackageID + "/" + azure.ServiceBusSendFunctionID: {},
}
