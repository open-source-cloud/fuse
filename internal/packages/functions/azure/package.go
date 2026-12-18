// Package azure provides Blob Storage and Service Bus functions on the official Azure SDK
// for Go. connectionString (or accountName and accountKey) comes from a credential
// (ADR-0031); with only accountUrl or namespace, DefaultAzureCredential applies.
package azure

import (
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the Azure package
const PackageID = "fuse/pkg/azure"

// Function ids
const (
	BlobGetFunctionID        = "blob-get"
	BlobPutFunctionID        = "blob-put"
	BlobListFunctionID       = "blob-list"
	BlobSASURLFunctionID     = "blob-sas-url"
	ServiceBusSendFunctionID = "servicebus-send"
)

var blobAuth = []workflow.ParameterSchema{
	cloud.Param("connectionString", "string", "Storage account connection string. Map it from a credential", nil),
	cloud.Param("accountName", "string", "Storage account name, with accountKey, when there is no connection string", nil),
	cloud.Param("accountKey", "string", "Storage account key. Map it from a credential", nil),
	cloud.Param("accountUrl", "string", "Account URL (https://<account>.blob.core.windows.net), for DefaultAzureCredential", nil),
}

var serviceBusAuth = []workflow.ParameterSchema{
	cloud.Param("connectionString", "string", "Service Bus connection string. Map it from a credential", nil),
	cloud.Param("namespace", "string", "<name>.servicebus.windows.net, for DefaultAzureCredential when there is no connection string", nil),
	cloud.Param("sessionId", "string", "Session id, for session enabled queues", nil),
	cloud.Param("contentType", "string", "Content type of the message", nil),
}

// New creates the Azure package. store may be nil, then only inline content works.
func New(store *files.Store) *workflow.Package {
	fns := cloud.StorageFunctions(cloud.StorageNames{
		Get: BlobGetFunctionID, Put: BlobPutFunctionID, List: BlobListFunctionID,
		SignURL: BlobSASURLFunctionID, Bucket: "container",
	}, blobAuth, openBlob, store)
	fns = append(fns, cloud.PublishFunction(ServiceBusSendFunctionID,
		cloud.Param("queue", "string", "Queue or topic name", nil), serviceBusAuth, openServiceBus))
	return workflow.NewPackage(PackageID, fns...)
}
