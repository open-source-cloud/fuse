// Package gcp provides Cloud Storage and Pub/Sub functions on the official Google Cloud
// client libraries. serviceAccountJson comes from a credential (ADR-0031); when it is empty
// Application Default Credentials apply. STORAGE_EMULATOR_HOST and PUBSUB_EMULATOR_HOST work.
package gcp

import (
	"os"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"google.golang.org/api/option"
)

// PackageID is the id of the GCP package
const PackageID = "fuse/pkg/gcp"

// Function ids
const (
	StorageGetFunctionID       = "storage-get"
	StoragePutFunctionID       = "storage-put"
	StorageListFunctionID      = "storage-list"
	StorageSignedURLFunctionID = "storage-signed-url"
	PubSubPublishFunctionID    = "pubsub-publish"
)

var authParams = []workflow.ParameterSchema{
	cloud.Param("serviceAccountJson", "string", "Service account key JSON. Map it from a credential; required unless the server allows ambient credentials or points at an emulator", nil),
}

// New creates the GCP package. store may be nil, then only inline content works.
func New(store *files.Store, opts cloud.Options) *workflow.Package {
	fns := cloud.StorageFunctions(cloud.StorageNames{
		Get: StorageGetFunctionID, Put: StoragePutFunctionID, List: StorageListFunctionID,
		SignURL: StorageSignedURLFunctionID, Bucket: "bucket",
	}, authParams, cloud.Guard(opts, explicitOr("STORAGE_EMULATOR_HOST"), openStorage), store, opts)
	fns = append(fns, cloud.PublishFunction(PubSubPublishFunctionID,
		cloud.Param("topic", "string", "Topic id, or projects/<project>/topics/<id>", nil),
		append([]workflow.ParameterSchema{
			cloud.Param("project", "string", "GCP project id (required unless topic is a full name)", nil),
			cloud.Param("orderingKey", "string", "Ordering key, for topics with message ordering", nil),
		}, authParams...), cloud.Guard(opts, explicitOr("PUBSUB_EMULATOR_HOST"), openPubSub), opts))
	return workflow.NewPackage(PackageID, fns...)
}

// explicitOr reports whether a node carries a service account key, or the server points the
// client at an emulator (which needs no credentials) with the given variable.
func explicitOr(emulatorEnv string) func(input *workflow.FunctionInput) bool {
	return func(input *workflow.FunctionInput) bool {
		return input.GetStr("serviceAccountJson") != "" || os.Getenv(emulatorEnv) != ""
	}
}

func clientOptions(input *workflow.FunctionInput) []option.ClientOption {
	if js := input.GetStr("serviceAccountJson"); js != "" {
		return []option.ClientOption{option.WithAuthCredentialsJSON(option.ServiceAccount, []byte(js))}
	}
	return nil
}
