// Package azure provides Blob Storage and Service Bus functions on the official Azure SDK
// for Go. connectionString (or accountName and accountKey) comes from a credential
// (ADR-0031). With only accountUrl or namespace a node fails, unless the server sets
// CLOUD_ALLOW_AMBIENT_CREDENTIALS; then DefaultAzureCredential applies.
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
	cloud.Param("accountUrl", "string", "Account URL (https://<account>.blob.core.windows.net), for DefaultAzureCredential when the server allows ambient credentials", nil),
}

var serviceBusAuth = []workflow.ParameterSchema{
	cloud.Param("connectionString", "string", "Service Bus connection string. Map it from a credential", nil),
	cloud.Param("namespace", "string", "<name>.servicebus.windows.net, for DefaultAzureCredential when there is no connection string and the server allows ambient credentials", nil),
	cloud.Param("sessionId", "string", "Session id, for session enabled queues", nil),
	cloud.Param("contentType", "string", "Content type of the message", nil),
}

// New creates the Azure package. store may be nil, then only inline content works.
func New(store *files.Store, opts cloud.Options) *workflow.Package {
	fns := cloud.StorageFunctions(cloud.StorageNames{
		Get: BlobGetFunctionID, Put: BlobPutFunctionID, List: BlobListFunctionID,
		SignURL: BlobSASURLFunctionID, Bucket: "container",
	}, blobAuth, cloud.Guard(opts, hasBlobKey, openBlob), store, opts)
	fns = append(fns, cloud.PublishFunction(ServiceBusSendFunctionID,
		cloud.Param("queue", "string", "Queue or topic name", nil), serviceBusAuth,
		cloud.Guard(opts, hasConnectionString, openServiceBus), opts))
	return workflow.NewPackage(PackageID, fns...)
}

// hasBlobKey reports whether a node carries a connection string or an account key. Otherwise
// the client would use DefaultAzureCredential, the server's identity.
func hasBlobKey(input *workflow.FunctionInput) bool {
	return input.GetStr("connectionString") != "" || (input.GetStr("accountName") != "" && input.GetStr("accountKey") != "")
}

// hasConnectionString reports whether a node carries a Service Bus connection string.
func hasConnectionString(input *workflow.FunctionInput) bool {
	return input.GetStr("connectionString") != ""
}
